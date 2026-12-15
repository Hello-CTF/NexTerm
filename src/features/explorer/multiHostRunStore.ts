import { useSyncExternalStore } from "react";
import type { Asset, SessionInfo } from "../../ipc/commands";
import { createRunbookId, runbookApi, type RunbookConfirmationPolicy, type RunbookRunState } from "../../ipc/runbookApi";
import { describeError, errorSearchText, ownError } from "../../ui/errorText";
import { beginSnippetRun, type SnippetRunHandle } from "./snippetRuns";
import { renderSnippetForTargets, type SnippetVariableValues } from "./snippetVariables";
import { t } from "../../i18n";

// Multi-host snippet runs are owned by this module, not by MultiHostRunPanel. The panel lives under views that
// unmount for unrelated reasons (the left dock swaps when a connection completes, narrow screens collapse it),
// so unmounting must detach from the run instead of canceling it. A remounted panel re-attaches by snippet id.
// Only cancelMultiHostRun (an explicit user action) and discardMultiHostRun cancel the backend run.

export interface MultiHostRenderContext {
  sessions: ReadonlyMap<string, SessionInfo>;
  assets: ReadonlyMap<string, Asset>;
  labels: ReadonlyMap<string, string>;
}

export interface MultiHostRunSnapshot {
  run: RunbookRunState | null;
  busy: boolean;
  canceling: boolean;
  error: string | null;
}

interface Slot {
  snapshot: MultiHostRunSnapshot;
  epoch: number;
  pendingRunId: string | null;
  transitioning: boolean;
  values: SnippetVariableValues;
  context: MultiHostRenderContext;
  timer: ReturnType<typeof setInterval> | null;
  indicator: SnippetRunHandle | null;
  responding: number;
  respondGeneration: number;
  abortPrompt: (() => void) | null;
  pollFailures: number;
}

const EMPTY: MultiHostRunSnapshot = { run: null, busy: false, canceling: false, error: null };
const EMPTY_CONTEXT: MultiHostRenderContext = { sessions: new Map(), assets: new Map(), labels: new Map() };
const POLL_MS = 700;
// Consecutive failed polls after which the backend run is treated as gone (restart, reaped).
const MAX_POLL_FAILURES = 5;

const slots = new Map<string, Slot>();
const listeners = new Set<() => void>();

export function terminalRun(status: string): boolean {
  return status === "success" || status === "failed" || status === "canceled";
}

function emit() {
  for (const listener of [...listeners]) listener();
}

function getSlot(id: string): Slot {
  let slot = slots.get(id);
  if (!slot) {
    slot = {
      snapshot: EMPTY, epoch: 0, pendingRunId: null, transitioning: false, values: {}, context: EMPTY_CONTEXT,
      timer: null, indicator: null, responding: 0, respondGeneration: 0, abortPrompt: null, pollFailures: 0,
    };
    slots.set(id, slot);
  }
  return slot;
}

function setSnapshot(slot: Slot, patch: Partial<MultiHostRunSnapshot>) {
  slot.snapshot = { ...slot.snapshot, ...patch };
  emit();
}

export function getMultiHostRun(snippetId: string): MultiHostRunSnapshot {
  return slots.get(snippetId)?.snapshot ?? EMPTY;
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useMultiHostRun(snippetId: string): MultiHostRunSnapshot {
  return useSyncExternalStore(subscribe, () => getMultiHostRun(snippetId), () => EMPTY);
}

// The panel keeps the label and asset lookups current so a run driven while it is unmounted still renders
// commands with the latest data it saw.
export function setMultiHostRenderContext(snippetId: string, context: MultiHostRenderContext) {
  getSlot(snippetId).context = context;
}

function stopPoll(slot: Slot) {
  if (slot.timer !== null) clearInterval(slot.timer);
  slot.timer = null;
}

function endIndicator(slot: Slot) {
  slot.indicator?.end();
  slot.indicator = null;
}

function isActive(slot: Slot, epoch: number): boolean {
  return slot.epoch === epoch;
}

function applyRun(id: string, slot: Slot, next: RunbookRunState, epoch: number): RunbookRunState | null {
  if (!isActive(slot, epoch)) return null;
  const current = slot.snapshot.run;
  if (current && current.runId !== next.runId) return null;
  if (!current && slot.pendingRunId !== next.runId) return null;
  if (!current) slot.pollFailures = 0;
  if (current?.runId === next.runId && terminalRun(current.status) && !terminalRun(next.status)) return current;
  setSnapshot(slot, { run: next });
  slot.indicator?.update({ step: next.currentStep });
  if (terminalRun(next.status)) {
    stopPoll(slot);
    endIndicator(slot);
  } else if (next.status === "running") {
    startPoll(id, slot);
  }
  return next;
}

// The backend no longer answers for this run: finish it locally so the indicator and poll do not linger.
function markLost(slot: Slot) {
  const run = slot.snapshot.run;
  stopPoll(slot);
  endIndicator(slot);
  if (!run || terminalRun(run.status)) return;
  setSnapshot(slot, { run: { ...run, status: "failed" }, error: t("The backend can no longer find this run; it has ended"), busy: false, canceling: false });
}

function isNotFound(cause: unknown): boolean {
  const code = (cause as { code?: unknown } | null)?.code;
  return code === "not_found" || /not[ _]?found/i.test(errorSearchText(cause));
}

function noteLost(slot: Slot, epoch: number) {
  if (!isActive(slot, epoch)) return;
  slot.pollFailures += 1;
  if (slot.pollFailures >= MAX_POLL_FAILURES) markLost(slot);
}

function startPoll(id: string, slot: Slot) {
  if (slot.timer !== null) return;
  const epoch = slot.epoch;
  let inFlight = false;
  slot.timer = setInterval(() => {
    const run = slot.snapshot.run;
    if (!isActive(slot, epoch) || !run || run.status !== "running") {
      stopPoll(slot);
      return;
    }
    if (inFlight) return;
    inFlight = true;
    const generation = slot.respondGeneration;
    void Promise.resolve(runbookApi.get(run.runId))
      .then((next) => {
        if (!isActive(slot, epoch)) return;
        if (!next) {
          noteLost(slot, epoch);
          return;
        }
        slot.pollFailures = 0;
        const current = slot.snapshot.run;
        if (slot.responding > 0 || slot.respondGeneration !== generation) return;
        if (!next || next.status !== "running" || !current || current.runId !== run.runId || current.status !== "running") return;
        applyRun(id, slot, next, epoch);
      })
      .catch(() => { noteLost(slot, epoch); })
      .finally(() => { inFlight = false; });
  }, POLL_MS);
}

async function prepareState(id: string, slot: Slot, state: RunbookRunState, epoch: number): Promise<RunbookRunState | null> {
  if (!isActive(slot, epoch)) return null;
  const step = state.steps[state.currentStep - 1];
  if (!step) throw ownError(t("The current step does not exist"));
  const current = slot.snapshot.run;
  if (!current || current.runId !== state.runId || terminalRun(current.status)) return null;
  const { sessions, assets, labels } = slot.context;
  const rendered = renderSnippetForTargets(step.step.command, slot.values, state.sessionIds.map((sessionId) => {
    const session = sessions.get(sessionId);
    const asset = session?.assetId ? assets.get(session.assetId) : undefined;
    return { id: sessionId, label: labels.get(sessionId) ?? session?.name ?? sessionId, asset };
  }));
  for (const target of rendered) {
    if (!target.command.trim()) throw ownError(t("The rendered command for target \"{id}\" cannot be empty", { id: target.id }));
    if (/[\r\n\0]/.test(target.command)) {
      throw ownError(t("The command for target \"{id}\" contains line breaks or null characters after variables are filled in. Multi-host runs only support single-line commands.", { id: target.id }));
    }
  }
  if (!isActive(slot, epoch)) return null;
  const prepared = await runbookApi.prepare({
    runId: state.runId,
    stepNumber: state.currentStep,
    commands: rendered.map((target) => ({ sessionId: target.id, command: target.command })),
  });
  return applyRun(id, slot, prepared, epoch);
}

interface ProductionConfirmationInput {
  confirmed: true;
  targetSetHash: string;
  commandHash: string;
  environmentNames?: string[];
}

async function advanceState(
  id: string,
  slot: Slot,
  state: RunbookRunState,
  confirmed: boolean,
  epoch: number,
  productionConfirmation?: ProductionConfirmationInput,
): Promise<RunbookRunState | null> {
  if (!isActive(slot, epoch) || slot.snapshot.run?.runId !== state.runId) return null;
  const next = await runbookApi.advance({
    runId: state.runId,
    stepNumber: state.currentStep,
    confirmed,
    ...(productionConfirmation ? { productionConfirmation } : {}),
  });
  return applyRun(id, slot, next, epoch);
}

async function drive(id: string, slot: Slot, initial: RunbookRunState, epoch: number) {
  let state: RunbookRunState | null = initial;
  while (state && isActive(slot, epoch) && slot.snapshot.run?.runId === state.runId && !terminalRun(state.status)) {
    if (state.status === "awaiting_render") {
      state = await prepareState(id, slot, state, epoch);
      continue;
    }
    if (
      state.status === "awaiting_confirmation" &&
      state.confirmationPolicy === "production_only" &&
      state.steps[state.currentStep - 1]?.step.confirm !== true
    ) {
      state = await advanceState(id, slot, state, false, epoch);
      continue;
    }
    return;
  }
}

async function transition(slot: Slot, work: (epoch: number) => Promise<void>) {
  if (slot.transitioning) return;
  const epoch = slot.epoch;
  slot.transitioning = true;
  setSnapshot(slot, { busy: true, error: null });
  try {
    await work(epoch);
  } catch (cause) {
    if (isActive(slot, epoch)) setSnapshot(slot, { error: describeError(cause) });
  } finally {
    if (isActive(slot, epoch)) {
      slot.transitioning = false;
      setSnapshot(slot, { busy: false });
    }
  }
}

export interface StartMultiHostRunInput {
  snippetId: string;
  snippetName: string;
  stepCount: number;
  sessionIds: string[];
  policy: RunbookConfirmationPolicy;
  stopOnFailure: boolean;
  // Asks for the shared variable values (null when the user cancels the form).
  collectValues: () => Promise<SnippetVariableValues | null>;
}

export function startMultiHostRun(input: StartMultiHostRunInput): Promise<void> {
  const id = input.snippetId;
  const slot = getSlot(id);
  return transition(slot, async (epoch) => {
    const values = await new Promise<SnippetVariableValues | null>((resolve, reject) => {
      slot.abortPrompt = () => resolve(null);
      input.collectValues().then(resolve, reject);
    }).finally(() => { slot.abortPrompt = null; });
    if (!isActive(slot, epoch)) return;
    if (values === null) {
      setSnapshot(slot, { error: t("Variable entry canceled; nothing was run") });
      return;
    }
    slot.values = values;
    const runId = createRunbookId();
    slot.pendingRunId = runId;
    try {
      const initial = await runbookApi.start({
        runId, snippetId: id,
        sessionIds: input.sessionIds,
        confirmationPolicy: input.policy,
        stopOnFailure: input.stopOnFailure,
        timeoutMs: 30000,
        maxConcurrent: 4,
      });
      if (!isActive(slot, epoch) || slot.pendingRunId !== runId) {
        void runbookApi.cancel(runId).catch(() => undefined);
        return;
      }
      endIndicator(slot);
      slot.indicator = beginSnippetRun({
        name: input.snippetName,
        total: input.stepCount,
        cancel: () => void cancelMultiHostRun(id),
      });
      const applied = applyRun(id, slot, initial, epoch);
      if (!applied) {
        endIndicator(slot);
        void runbookApi.cancel(runId).catch(() => undefined);
        return;
      }
      await drive(id, slot, applied, epoch);
    } finally {
      if (slot.pendingRunId === runId) slot.pendingRunId = null;
    }
  });
}

export function confirmMultiHostStep(snippetId: string): Promise<void> {
  const slot = getSlot(snippetId);
  const run = slot.snapshot.run;
  if (!run) return Promise.resolve();
  return transition(slot, async (epoch) => {
    const next = await advanceState(snippetId, slot, run, true, epoch);
    if (next) await drive(snippetId, slot, next, epoch);
  });
}

export function retryMultiHostPrepare(snippetId: string): Promise<void> {
  const slot = getSlot(snippetId);
  const run = slot.snapshot.run;
  if (!run) return Promise.resolve();
  return transition(slot, (epoch) => drive(snippetId, slot, run, epoch));
}

export function confirmMultiHostProduction(snippetId: string, environmentNames?: string[]): Promise<void> {
  const slot = getSlot(snippetId);
  const run = slot.snapshot.run;
  const challenge = run?.productionChallenge;
  if (!run || !challenge) return Promise.resolve();
  return transition(slot, async (epoch) => {
    const next = await advanceState(snippetId, slot, run, false, epoch, {
      confirmed: true,
      targetSetHash: challenge.targetSetHash,
      commandHash: challenge.commandHash,
      ...(environmentNames ? { environmentNames } : {}),
    });
    if (next) await drive(snippetId, slot, next, epoch);
  });
}

// The only path (besides discardMultiHostRun) that stops a run.
export async function cancelMultiHostRun(snippetId: string): Promise<void> {
  const slot = slots.get(snippetId);
  const current = slot?.snapshot.run;
  if (!slot || !current || terminalRun(current.status) || slot.snapshot.canceling) return;
  const epoch = slot.epoch;
  setSnapshot(slot, { canceling: true, error: null });
  try {
    const canceled = await runbookApi.cancel(current.runId);
    if (isActive(slot, epoch) && slot.snapshot.run?.runId === current.runId) applyRun(snippetId, slot, canceled, epoch);
  } catch (cause) {
    if (isActive(slot, epoch)) {
      if (slot.pollFailures >= MAX_POLL_FAILURES || isNotFound(cause)) markLost(slot);
      else setSnapshot(slot, { error: t("Cancel failed: {value}", { value: describeError(cause) }) });
    }
  } finally {
    if (isActive(slot, epoch)) setSnapshot(slot, { canceling: false });
  }
}

export async function respondToMultiHostPrompt(
  snippetId: string,
  promptId: string,
  value: string,
  applyAll: boolean,
): Promise<void> {
  const slot = slots.get(snippetId);
  const current = slot?.snapshot.run;
  if (!slot || !current) return;
  const epoch = slot.epoch;
  setSnapshot(slot, { error: null });
  slot.responding += 1;
  try {
    const next = await runbookApi.respond({ runId: current.runId, promptId, value, ...(applyAll ? { applyAll: true } : {}) });
    if (next && next.status === "running" && slot.snapshot.run?.status === "running") applyRun(snippetId, slot, next, epoch);
  } catch (cause) {
    if (isActive(slot, epoch)) setSnapshot(slot, { error: t("Failed to submit the answer: {value}", { value: describeError(cause) }) });
  } finally {
    slot.responding -= 1;
    slot.respondGeneration += 1;
  }
}

// Back to an idle slot; the epoch bump orphans any transition still in flight. The render context is kept.
function resetSlot(slot: Slot) {
  slot.epoch += 1;
  stopPoll(slot);
  endIndicator(slot);
  slot.pendingRunId = null;
  slot.pollFailures = 0;
  slot.transitioning = false;
  slot.values = {};
  slot.snapshot = EMPTY;
  emit();
}

// The panel unmounted while its variable form was open: nothing is left to answer it.
export function abortMultiHostPrompt(snippetId: string) {
  slots.get(snippetId)?.abortPrompt?.();
}

// Forget a finished run (the panel's "back" button).
export function dismissMultiHostRun(snippetId: string) {
  const slot = slots.get(snippetId);
  if (!slot) return;
  if (slot.snapshot.run && !terminalRun(slot.snapshot.run.status)) return;
  resetSlot(slot);
}

// The user closed the panel or went back to the snippet list while a run was live: stop it, as the footer
// promises. Unmounting alone never reaches this.
export function discardMultiHostRun(snippetId: string) {
  const slot = slots.get(snippetId);
  if (!slot) return;
  const runIds = new Set<string>();
  if (slot.pendingRunId) runIds.add(slot.pendingRunId);
  const current = slot.snapshot.run;
  if (current && !terminalRun(current.status)) runIds.add(current.runId);
  resetSlot(slot);
  for (const runId of runIds) void runbookApi.cancel(runId).catch(() => undefined);
}

// Account switch or logout: another account must not see or drive these runs.
export function discardAllMultiHostRuns() {
  for (const id of [...slots.keys()]) discardMultiHostRun(id);
  slots.clear();
}

export function resetMultiHostRunStoreForTests() {
  for (const slot of slots.values()) {
    slot.epoch += 1;
    stopPoll(slot);
    endIndicator(slot);
  }
  slots.clear();
}
