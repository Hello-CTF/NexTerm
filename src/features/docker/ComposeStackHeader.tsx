import { useEffect, useRef, useState } from "react";
import { ask } from "../../ui/dialogs";
import { dockerApi, type ComposeStack, type DockerProductionConfirmation } from "../../ipc/commands";
import { createBinaryChannel, disposeChannel } from "../../ipc/events";
import { terminalApi } from "../../ipc/commands";
import { describeError } from "../../ui/errorText";
import { useUi } from "../../app/store";
import { IconDownload, IconEdit, IconList, IconPlay, IconRefresh, IconRestart, IconStop } from "../../ui/icons";
import { ContextMenu, type ContextMenuState } from "../../ui/ContextMenu";
import { ProductionConfirmationDialog } from "../execbatch/ProductionConfirmationDialog";
import { dockerConfirmation, getDockerConfirmationChallenge, type DockerConfirmationChallenge } from "./productionGuard";
import { DockerStreamView, type DockerOutputStream } from "./DockerStreamView";
import { ComposeEditor } from "./ComposeEditor";
import { t, translateMessage } from "../../i18n";

type ComposeAction = "up" | "down" | "restart" | "pull";

// ComposeMetadataState is how the panel's read of the Compose metadata went: still loading, failed (with why), or
// done. A stack missing from a done read has no metadata on the host.
export type ComposeMetadataState = { state: "loading" } | { state: "failed"; error: string } | { state: "ready" };

function missingStackReason(metadata: ComposeMetadataState): string {
  if (metadata.state === "loading") return t("Reading Compose metadata…");
  if (metadata.state === "failed") return t("Failed to read Compose metadata: {error}", { error: metadata.error });
  return t("Configuration for this Compose project was not found");
}

type PendingProduction = {
  challenge: DockerConfirmationChallenge;
  command: string;
  retry: (confirmation: DockerProductionConfirmation) => Promise<void>;
};

export function ComposeStackHeader({
  sessionId,
  project,
  stack,
  onChanged,
  compact = false,
  metadata = { state: "ready" },
}: {
  sessionId: string;
  project: string;
  stack: ComposeStack | null;
  onChanged: () => void;
  compact?: boolean;
  metadata?: ComposeMetadataState;
}) {
  const pushToast = useUi((state) => state.pushToast);
  const [busy, setBusy] = useState<ComposeAction | "logs" | null>(null);
  const [output, setOutput] = useState<string | null>(null);
  const [stream, setStream] = useState<DockerOutputStream | null>(null);
  const [production, setProduction] = useState<PendingProduction | null>(null);
  const [editing, setEditing] = useState(false);
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const attachGeneration = useRef(0);
  const actionInFlight = useRef(false);
  const effective: ComposeStack = stack ?? {
    project,
    workingDir: "",
    configFiles: [],
    envPath: "",
    envExists: false,
    services: [],
    readOnly: true,
    reason: missingStackReason(metadata),
  };
  // Still loading is not a fault: the actions wait for the metadata without the read-only warning.
  const loading = stack === null && metadata.state === "loading";
  const unavailable = effective.readOnly || busy !== null;

  useEffect(() => () => {
    attachGeneration.current++;
  }, []);

  const execute = async (action: ComposeAction, confirmation?: DockerProductionConfirmation) => {
    if (actionInFlight.current) return;
    actionInFlight.current = true;
    setBusy(action);
    setOutput(null);
    try {
      const result = await dockerApi.composeAction(sessionId, project, action, confirmation);
      setOutput(result || t("The command finished with no output."));
      pushToast("success", t("{project} · {action} completed", { project, action }));
      onChanged();
    } catch (cause) {
      const challenge = getDockerConfirmationChallenge(cause);
      if (challenge) {
        setProduction({
          challenge,
          command: `docker compose ${action} · ${project}`,
          retry: (nextConfirmation) => execute(action, nextConfirmation),
        });
      } else {
        pushToast("error", t("{project} · {action} failed: {value}", { project, action, value: describeError(cause) }));
      }
    } finally {
      actionInFlight.current = false;
      setBusy(null);
    }
  };

  const startAction = async (action: ComposeAction) => {
    if (unavailable) return;
    if (action === "down" && !(await ask(
      t("Stop and remove the containers and default network of Compose stack {project}?\n\nNamed volumes are not deleted; in production you must also enter the actual environment name for each target.", { project }),
      { kind: "warning" },
    ))) return;
    await execute(action);
  };

  const openLogs = async () => {
    if (unavailable) return;
    const generation = ++attachGeneration.current;
    setBusy("logs");
    const sink = { onBytes: null as ((bytes: Uint8Array) => void) | null };
    const channel = createBinaryChannel((bytes) => sink.onBytes?.(bytes));
    try {
      const id = await dockerApi.composeLogsAttach(sessionId, project, 500, channel);
      if (generation !== attachGeneration.current) {
        void terminalApi.closeTab(id, "kill", sessionId).catch(() => undefined);
        disposeChannel(channel);
        return;
      }
      setStream({ id, sessionId, title: t("{project} · Compose logs (merged by service name)", { project }), channel, sink });
    } catch (cause) {
      disposeChannel(channel);
      pushToast("error", t("Failed to open logs for {project}: {value}", { project, value: describeError(cause) }));
    } finally {
      setBusy(null);
    }
  };

  return (
    <div className="bg-neutral-950/35 px-2 py-1.5">
      <div className="flex flex-wrap items-center gap-1.5">
        <ContextMenu state={menu} onClose={() => setMenu(null)} />
        <span className="nx-badge nx-badge-purple max-w-[60%] truncate" title={project}>{project}</span>
        <span className="text-[11px] text-neutral-500">{compact ? `${effective.services.length} services` : `Compose stack · ${effective.services.length} services`}</span>
        {loading ? (
          <span className="nx-badge" title={effective.reason ? translateMessage(effective.reason) : undefined} role="status">{t("Loading")}</span>
        ) : (
          effective.readOnly && <span className="nx-badge nx-badge-amber" title={effective.reason ? translateMessage(effective.reason) : undefined}>{t("Read-only")}</span>
        )}
        {effective.reason && (
          <span
            className={`${compact ? "max-w-full" : "max-w-[460px]"} truncate text-[11px] ${loading ? "text-neutral-400" : "text-amber-300"}`}
            title={translateMessage(effective.reason)}
          >
            {translateMessage(effective.reason)}
          </span>
        )}
        {compact ? (
          <>
        <div className="nx-spacer" />
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs pointer-coarse:h-8" disabled={unavailable} onClick={() => void startAction("up")}>
          <IconPlay size={11} />up -d
        </button>
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs pointer-coarse:h-8" disabled={unavailable} onClick={() => void openLogs()}>
          <IconList size={11} />logs
        </button>
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-xs pointer-coarse:h-8"
          aria-label={t("More Compose actions")}
          aria-haspopup="menu"
          disabled={unavailable}
          onClick={(e) => {
            const rect = e.currentTarget.getBoundingClientRect();
            setMenu({
              x: rect.right,
              y: rect.bottom,
              title: project,
              items: [
                { kind: "item", label: "down", icon: <IconStop size={13} />, onSelect: () => void startAction("down") },
                { kind: "item", label: "restart", icon: <IconRestart size={13} />, onSelect: () => void startAction("restart") },
                { kind: "item", label: "pull", icon: <IconDownload size={13} />, onSelect: () => void startAction("pull") },
                { kind: "item", label: "Edit and redeploy", icon: <IconEdit size={13} />, onSelect: () => setEditing(true) },
              ],
            });
          }}
        >
          <span aria-hidden="true">⋯</span>
        </button>
          </>
        ) : (
          <>
        <div className="nx-spacer" />
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={unavailable} onClick={() => void startAction("up")}>
          <IconPlay size={11} />up -d
        </button>
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={unavailable} onClick={() => void startAction("down")}>
          <IconStop size={11} />down
        </button>
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={unavailable} onClick={() => void startAction("restart")}>
          <IconRestart size={11} />restart
        </button>
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={unavailable} onClick={() => void startAction("pull")}>
          {busy === "pull" ? <IconRefresh size={11} className="animate-spin" /> : <IconDownload size={11} />}pull
        </button>
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={unavailable} onClick={() => void openLogs()}>
          <IconList size={11} />logs
        </button>
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={unavailable} onClick={() => setEditing(true)}>
          <IconEdit size={11} />Edit and redeploy
        </button>
          </>
        )}
      </div>
      {output && (
        <div className="relative mt-1.5">
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs absolute right-1 top-1 z-10" onClick={() => setOutput(null)}>{t("Close")}</button>
          <pre className="nx-pre max-h-56 overflow-auto whitespace-pre-wrap break-all pr-14 text-[11px]">{output}</pre>
        </div>
      )}
      {stream && <DockerStreamView stream={stream} onClose={() => setStream(null)} />}
      {production && (
        <ProductionConfirmationDialog
          challenge={production.challenge}
          contentHash={production.challenge.commandHash}
          command={production.command}
          onCancel={() => setProduction(null)}
          onConfirm={(environmentNames) => {
            const current = production;
            setProduction(null);
            void current.retry(dockerConfirmation(current.challenge, environmentNames));
          }}
        />
      )}
      {editing && !effective.readOnly && (
        <ComposeEditor sessionId={sessionId} stack={effective} onClose={() => setEditing(false)} onChanged={onChanged} />
      )}
    </div>
  );
}
