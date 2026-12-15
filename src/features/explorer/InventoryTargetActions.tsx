import { useEffect, useRef, useState } from "react";
import { ProductionConfirmationDialog } from "../execbatch/ProductionConfirmationDialog";
import { describeError, ownError, ownText } from "../../ui/errorText";
import { dockerConfirmation, getDockerConfirmationChallenge, type DockerConfirmationChallenge } from "../docker/productionGuard";
import { inventoryExecCancelled, inventoryExecFailure, inventoryTargetApi } from "./inventoryTargetApi";
import type { DockerProductionConfirmation } from "../../ipc/commands";
import type { InventoryTargetExecRequest } from "../../ipc/generated/types";
import type { LiveOperation } from "./inventoryLiveOperationStore";
import { liveOperationStore } from "./inventoryLiveOperationStore";
import { formatInventoryCommand, parseInventoryCommand } from "./inventoryCommand";
import { Select } from "../../ui/Select";
import { t } from "../../i18n";

export interface InventoryTargetSession {
  id: string;
  name: string;
  assetId?: string | null;
}

export interface InventoryTargetActionsProps {
  kind: string;
  target: Record<string, unknown>;
  ownerKey: string;
  sessions?: InventoryTargetSession[];
  requireSession?: boolean;
}

function stringField(target: Record<string, unknown>, key: string): string {
  const value = target[key];
  return typeof value === "string" ? value : "";
}

function targetText(kind: string, target: Record<string, unknown>): string {
  if (kind === "docker-context") {
    const name = stringField(target, "name");
    return name ? `context/${name}` : "docker context";
  }
  if (kind === "kubernetes") {
    if (target.type === "pod") {
      return `${stringField(target, "namespace")}/${stringField(target, "pod")}`;
    }
    const name = stringField(target, "name");
    return name ? `context/${name}` : "kubernetes context";
  }
  return kind;
}

export function targetExecutable(kind: string, target: Record<string, unknown>): boolean {
  return kind === "docker-context" || (kind === "kubernetes" && target.type === "pod");
}

function targetIdentity(kind: string, target: Record<string, unknown>): string {
  return [
    kind,
    String(target.type ?? ""),
    stringField(target, "name"),
    stringField(target, "context"),
    stringField(target, "namespace"),
    stringField(target, "pod"),
  ].join("/");
}

// ResetLiveOperationRegistry clears the operation store; it exists for
// tests so each case starts without another case's live operation.
export function ResetLiveOperationRegistry() {
  liveOperationStore.reset();
}

// SetCancelTimeoutForTest overrides the cancel timeout; it exists for tests
// so they do not wait the full production timeout.
export function SetCancelTimeoutForTest(ms: number) {
  cancelTimeoutMs = ms;
}

let cancelTimeoutMs = 10000;

export function InventoryTargetActions({ kind, target, ownerKey, sessions = [], requireSession = false }: InventoryTargetActionsProps) {
  const executable = targetExecutable(kind, target);
  const isPod = kind === "kubernetes" && target.type === "pod";
  const containers = isPod && Array.isArray(target.containers)
    ? target.containers.filter((item): item is string => typeof item === "string")
    : [];
  const identity = targetIdentity(kind, target);
  const targetRef = useRef(target);
  targetRef.current = target;
  const identityRef = useRef(identity);
  identityRef.current = identity;
  const ownerRef = useRef(ownerKey);
  ownerRef.current = ownerKey;
  const [command, setCommand] = useState("");
  const [container, setContainer] = useState(isPod ? stringField(target, "container") : "");
  const [sessionId, setSessionId] = useState("");
  const [busy, setBusy] = useState(false);
  const [inputError, setInputError] = useState<string | null>(null);
  const [production, setProduction] = useState<{ challenge: DockerConfirmationChallenge; command: string; snapshot: InventoryTargetExecRequest; generation: number } | null>(null);
  const generationRef = useRef(0);
  // The live operation lives in a ref so its identity stays stable across
  // renders, mutations, and the store; a version counter drives renders.
  const liveOpRef = useRef<LiveOperation | null>(null);
  const [, setLiveOpVersion] = useState(0);
  const bumpLiveOp = () => setLiveOpVersion((version) => version + 1);

  // The outcome display is derived from the store's retained outcome for
  // the current owner and target, so it can never leak across contexts and
  // every view of the same owner and target stays consistent. An ignored
  // operation shows only its done notice, never its output.
  const outcome = liveOperationStore.getOutcome(ownerKey, identity);
  const derivedOutcomeRef = useRef<LiveOperation | null>(null);
  derivedOutcomeRef.current = outcome;
  const ignoredDone = outcome !== null && outcome.ignored === true && outcome.outcome !== "cancelled";
  const result = outcome?.outcome === "result" && outcome.ignored !== true ? outcome.result ?? null : null;
  const failure = outcome?.outcome === "failure" && outcome.ignored !== true ? outcome.failure ?? null : null;
  const cancelled = outcome?.outcome === "cancelled";

  // On mount and on owner/target switch, reset the target-scoped form
  // state and restore the owner+target's single unsettled operation, which
  // the store guarantees is unique per identity. A tracked operation stays
  // tracked across switches with its cancel control.
  useEffect(() => {
    generationRef.current++;
    setInputError(null);
    setProduction(null);
    setContainer(targetRef.current.type === "pod" ? stringField(targetRef.current, "container") : "");
    setSessionId("");
    const unsettled = liveOperationStore.getUnsettled(ownerKey, identity);
    if (unsettled !== null && unsettled !== liveOpRef.current) {
      liveOpRef.current = unsettled;
      bumpLiveOp();
    }
  }, [ownerKey, identity]);

  // Subscribe to the tracked operation's lifecycle: settle and clear end
  // its tracking, cancel and ignore re-render the shared status. The
  // subscribe read is atomic with the registration, so an operation that
  // settled or was removed between the restore scan and this subscription
  // is reconciled on the spot instead of leaving a stuck running notice.
  useEffect(() => {
    const op = liveOpRef.current;
    if (op === null) return;
    const { operation, unsubscribe } = liveOperationStore.subscribeOp(op.ownerKey, op.snapshot.operationId, (event) => {
      if (event.type === "settle" || event.type === "clear") {
        if (liveOpRef.current === event.operation) liveOpRef.current = null;
      }
      bumpLiveOp();
    });
    if (liveOpRef.current === op && (operation === null || operation.settled)) {
      liveOpRef.current = null;
      bumpLiveOp();
    }
    return () => {
      unsubscribe();
    };
  }, [liveOpRef.current?.snapshot.operationId, ownerKey, identity]);

  // Subscribe to the owner+target's outcome channel: an operation start
  // is adopted with full control, a settle or clear anywhere re-renders
  // the derived outcome, and a settle clears any stale pre-IPC rejection
  // hint so it never coexists with a result. The atomic read adopts the
  // identity's current unsettled operation and reconciles an outcome that
  // changed between the render and this subscription.
  useEffect(() => {
    const { operation, outcome: current, unsubscribe } = liveOperationStore.subscribeOutcome(ownerKey, identity, (event) => {
      if (event.type === "start" && liveOpRef.current === null) {
        liveOpRef.current = event.operation;
      }
      if (event.type === "settle") {
        setInputError(null);
      }
      bumpLiveOp();
    });
    if (liveOpRef.current === null && operation !== null) {
      liveOpRef.current = operation;
      bumpLiveOp();
    }
    if (derivedOutcomeRef.current !== current) {
      bumpLiveOp();
    }
    return () => {
      unsubscribe();
    };
  }, [ownerKey, identity]);

  // launch freezes the given snapshot as a live operation bound to the
  // current owner and target and runs it. The store rejects a replacement
  // for an identity that already has an unsettled operation, and rejects
  // at capacity, both visibly before any call is made.
  const launch = async (snapshot: InventoryTargetExecRequest) => {
    if (busy || liveOpRef.current !== null || ignoredDone) return;
    const generation = generationRef.current;
    setBusy(true);
    setInputError(null);
    const op: LiveOperation = { snapshot, ownerKey, identity, status: "running" };
    const storeError = liveOperationStore.store(op);
    if (storeError !== null) {
      setInputError(storeError.message);
      setBusy(false);
      return;
    }
    liveOpRef.current = op;
    bumpLiveOp();
    try {
      const response = await inventoryTargetApi.execTarget(snapshot);
      op.result = response;
      op.outcome = "result";
    } catch (cause) {
      if (inventoryExecCancelled(cause)) {
        op.outcome = "cancelled";
        return;
      }
      const challenge = getDockerConfirmationChallenge(cause);
      if (challenge) {
        // The challenge ends this operation without an outcome; remove its
        // registry entry so no stale record is kept. A challenge that
        // arrives after the launch generation, owner, or target moved on
        // only ends the original operation and never opens the dialog in
        // the new context.
        liveOperationStore.remove(op.ownerKey, op.snapshot.operationId);
        if (generation === generationRef.current && ownerRef.current === op.ownerKey && identityRef.current === op.identity) {
          setProduction({ challenge, command: formatInventoryCommand(op.snapshot.command), snapshot: op.snapshot, generation });
        }
        return;
      }
      const exitFailure = inventoryExecFailure(cause);
      if (exitFailure) {
        op.outcome = "failure";
        op.failure = {
          message: ownText(t("The command ran but returned a non-zero exit code ({exitCode})", { exitCode: exitFailure.exitCode })),
          exitCode: exitFailure.exitCode,
          output: exitFailure.output,
        };
        return;
      }
      op.outcome = "failure";
      op.failure = { message: describeError(cause) };
    } finally {
      // The operation's lifecycle ends only when the exec itself settles;
      // until then its snapshot and cancel control are retained. Settling
      // notifies every subscriber, and the registry keeps the settled
      // outcome until a user explicitly clears it, so no outcome is lost
      // between an unmount and a remount.
      liveOperationStore.markSettled(op);
      if (liveOpRef.current === op) liveOpRef.current = null;
      setBusy(false);
    }
  };

  const run = async (confirmation?: DockerProductionConfirmation) => {
    // A live operation blocks a replacement until it settles; an ignored
    // operation that already settled blocks until its done notice is
    // cleared, so a retry is never blind.
    if (busy || liveOpRef.current !== null || ignoredDone) return;
    let argv: string[];
    try {
      argv = parseInventoryCommand(command);
    } catch (cause) {
      setInputError(describeError(cause));
      return;
    }
    if (argv.length === 0) {
      setInputError(t("Enter the command to run"));
      return;
    }
    const resolvedContainer = container.trim();
    if (kind === "docker-context" && resolvedContainer === "") {
      setInputError(t("Enter a container name"));
      return;
    }
    if (requireSession && sessionId === "") {
      setInputError(t("Choose a managed session"));
      return;
    }
    // Each launch freezes an immutable snapshot of the full request
    // identity bound to the launching owner and target; cancel addresses
    // exactly that instance.
    await launch({
      kind,
      target,
      action: "exec",
      container: resolvedContainer === "" ? undefined : resolvedContainer,
      command: argv,
      sessionId: sessionId === "" ? undefined : sessionId,
      operationId: globalThis.crypto.randomUUID(),
      confirmation,
    });
  };

  // Ignoring discards the response while the command keeps running on the
  // target; the operation stays live and tracked until it settles. Ignore
  // is an operation-level latch orthogonal to the cancel lifecycle, so
  // cancel pending/failure/retry never clears it and the settle hides the
  // output; every subscribed view is notified and shows the same state.
  const ignoreResults = () => {
    const op = liveOpRef.current;
    if (op === null || op.status !== "running" || op.ignored === true) return;
    generationRef.current++;
    op.ignored = true;
    liveOperationStore.notifyIgnore(op);
    setBusy(false);
    bumpLiveOp();
  };

  // Real cancellation: the backend kills the in-flight command, so retry
  // is safe once the cancelled contract settles. This is distinct from
  // ignoring a result, which leaves the command running. The cancel reads
  // only the frozen launch snapshot, and only under the launching owner.
  // A permanently pending cancel times out into a retryable cancel-failed;
  // late settles are handled by the operation-level cancel sequence.
  const cancelExecution = async () => {
    const op = liveOpRef.current;
    if (op === null || op.ownerKey !== ownerKey || op.status === "cancel-pending") return;
    // The cancel sequence belongs to the operation, not the component
    // instance, so a late reject of an earlier cancel never clobbers the
    // state of a retry issued from another view.
    const seq = (op.cancelSeq ?? 0) + 1;
    op.cancelSeq = seq;
    op.status = "cancel-pending";
    op.cancelError = undefined;
    liveOperationStore.notifyCancel(op);
    try {
      await Promise.race([
        inventoryTargetApi.cancelExec(op.snapshot),
        new Promise((_, reject) => setTimeout(() => reject(ownError(t("The cancel request timed out; the result is unknown"))), cancelTimeoutMs)),
      ]);
    } catch (cause) {
      if (op.settled || op.cancelSeq !== seq) return;
      op.status = "cancel-failed";
      op.cancelError = describeError(cause);
      liveOperationStore.notifyCancel(op);
    }
  };

  // Clearing dismisses the dialog and any pre-IPC error and clears the
  // retained outcome through the store, so every view of the owner and
  // target drops it together and it does not revive on a later remount.
  const clearSettled = () => {
    setProduction(null);
    setInputError(null);
    if (outcome !== null) {
      liveOperationStore.remove(outcome.ownerKey, outcome.snapshot.operationId);
    }
  };

  const liveOp = liveOpRef.current;
  // Cancel control and the running notice derive from the live operation's
  // status, not from the busy display flag, so a restored operation always
  // has the right entries. The ignored latch is orthogonal to the cancel
  // status: it hides the running notice while the command runs ignored and
  // keeps the output hidden at settle.
  const isLive = liveOp !== null && !liveOp.settled;
  const isRunning = isLive && liveOp.status === "running";
  const isIgnored = isLive && liveOp.ignored === true;
  const isCancelPending = isLive && liveOp.status === "cancel-pending";
  const isCancelFailed = isLive && liveOp.status === "cancel-failed";
  const canCancel = isLive && liveOp.ownerKey === ownerKey && !isCancelPending;

  return (
    <div className="flex flex-col gap-2">
      <div className="text-[11px] text-neutral-400">
        {t("Target")} <span className="nx-badge nx-badge-purple">{targetText(kind, target)}</span>
      </div>
      {!executable && (
        <div className="text-[11px] text-amber-300">{t("This target does not support running commands")}</div>
      )}
      {executable && (
        <>
          <label className="flex items-center gap-2 text-[11px] text-neutral-400">
            {t("Commands")}
            <input
              aria-label={t("Commands")}
              className="nx-input flex-1"
              value={command}
              onChange={(event) => setCommand(event.target.value)}
              placeholder={t("For example uname -a")}
            />
          </label>
          <div className="text-[11px] text-neutral-500">{t("Quotes and escapes are supported; for pipes or redirection, use sh -c '…'.")}</div>
          {isPod && containers.length > 0 && (
            <div className="flex items-center gap-2 text-[11px] text-neutral-400">
              <span>{t("Containers")}</span>
              <Select
                ariaLabel={t("Containers")}
                className="flex-1"
                value={container}
                options={containers.map((name) => ({ value: name, label: name }))}
                onChange={setContainer}
              />
            </div>
          )}
          {kind === "docker-context" && (
            <label className="flex items-center gap-2 text-[11px] text-neutral-400">
              {t("Containers")}
              <input
                aria-label={t("Containers")}
                className="nx-input flex-1"
                value={container}
                onChange={(event) => setContainer(event.target.value)}
                placeholder={t("Container name or ID")}
              />
            </label>
          )}
          {requireSession && (
            <div className="flex items-center gap-2 text-[11px] text-neutral-400">
              <span>{t("Managed session")}</span>
              <Select
                ariaLabel={t("Managed session")}
                className="flex-1"
                value={sessionId}
                options={[
                  { value: "", label: t("Choose session") },
                  ...sessions.map((session) => ({ value: session.id, label: session.name })),
                ]}
                onChange={setSessionId}
              />
            </div>
          )}
          <div className="flex gap-2">
            <button type="button" className="nx-btn nx-btn-primary nx-btn-xs" disabled={liveOp !== null || ignoredDone} onClick={() => void run()}>
              {t("Run")}
            </button>
            {(isRunning || isCancelFailed) && canCancel && (
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" onClick={() => void cancelExecution()}>
                {isCancelFailed ? t("Retry cancel") : t("Cancel run")}
              </button>
            )}
            {isRunning && !isIgnored && (
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" onClick={ignoreResults}>
                {t("Ignore result")}
              </button>
            )}
            {(result || failure || cancelled || ignoredDone || inputError) && (
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" onClick={clearSettled}>
                {t("Clear")}
              </button>
            )}
          </div>
          {(isCancelPending || isCancelFailed || (isRunning && !isIgnored)) && <div className="text-[11px] text-neutral-400">{t("Running…")}</div>}
          {liveOp !== null && liveOp.ownerKey !== ownerKey && (
            <div role="note" className="text-[11px] text-amber-300">
              {t("The operation is still running on the target; switch back to the account that started it to cancel")}
            </div>
          )}
          {isIgnored && !isCancelPending && !isCancelFailed && (
            <div role="note" className="text-[11px] text-amber-300">
              {t("The command is still running on the target; the result was ignored and does not mean the command has stopped")}
            </div>
          )}
          {isCancelFailed && (
            <div role="note" className="text-[11px] text-amber-300">
              {t("Cancel failed: {error}; the command is still running on the target", { error: liveOp?.cancelError ?? "" })}
            </div>
          )}
          {isCancelPending && (
            <div role="note" className="text-[11px] text-amber-300">
              {t("The command is still running on the target; canceling…")}
            </div>
          )}
          {cancelled && (
            <div role="note" className="text-[11px] text-neutral-300">{t("Run canceled")}</div>
          )}
          {ignoredDone && (
            <div role="note" className="text-[11px] text-neutral-300">{t("Command finished; the result was ignored")}</div>
          )}
          {result && (
            <div role="status" className="text-[11px] text-neutral-300">
              <div>{t("Exit code {exitCode}", { exitCode: result.exitCode })}</div>
              <pre className="nx-pre max-h-56 overflow-auto whitespace-pre-wrap break-all text-[11px]">{result.output}</pre>
            </div>
          )}
          {inputError !== null && (
            <div role="alert" className="text-[11px] text-red-300">{inputError}</div>
          )}
          {failure && (
            <div role="alert" className="text-[11px] text-red-300">
              <div>{failure.message}</div>
              {failure.exitCode !== undefined && <div>{t("Exit code {exitCode}", { exitCode: failure.exitCode })}</div>}
              {failure.output !== undefined && (
                <pre className="nx-pre max-h-56 overflow-auto whitespace-pre-wrap break-all text-[11px]">{failure.output}</pre>
              )}
            </div>
          )}
        </>
      )}
      {production && (
        <ProductionConfirmationDialog
          challenge={production.challenge}
          contentHash={production.challenge.commandHash}
          command={production.command}
          onCancel={() => setProduction(null)}
          onConfirm={(environmentNames) => {
            const current = production;
            setProduction(null);
            if (current === null || current.generation !== generationRef.current) return;
            // The confirmation is bound to the original launch snapshot:
            // the retry re-issues exactly that request with a fresh
            // operationId, never the page's current inputs.
            void launch({
              ...current.snapshot,
              operationId: globalThis.crypto.randomUUID(),
              confirmation: dockerConfirmation(current.challenge, environmentNames),
            });
          }}
        />
      )}
    </div>
  );
}
