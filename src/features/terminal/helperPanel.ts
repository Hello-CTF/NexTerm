import { create } from "zustand";
import { useUi } from "../../app/store";
import { terminalApi, type HelperOperationResult } from "../../ipc/commands";
import { ask, promptText } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";
import { helperSessionCount } from "./helperSessionCount";
import { helperDeferText } from "./HelperOperationView";

// The persistent terminal component of one connected session: its last status, the action in flight and the offline
// file being checked. One window shows it, opened from a terminal pane or from the workspace tab, so it is kept per
// session rather than per pane and works without any terminal open.
export interface HelperPanelEntry {
  // deviceAgent marks a managed device, whose agent is the component; only its status can be read.
  deviceAgent: boolean;
  details: HelperOperationResult | null;
  error: string | null;
  loading: boolean;
  busy: boolean;
  busyLabel: string;
  offlinePath: string | null;
  // generation changes with every request and when the session is forgotten; a result of an older request is dropped.
  generation: number;
}

interface HelperPanelState {
  openSessionId: string | null;
  entries: Record<string, HelperPanelEntry>;
}

export const useHelperPanel = create<HelperPanelState>(() => ({ openSessionId: null, entries: {} }));

let generations = 0;

function entryOf(sessionId: string): HelperPanelEntry | undefined {
  return useHelperPanel.getState().entries[sessionId];
}

function patch(sessionId: string, change: Partial<HelperPanelEntry>) {
  useHelperPanel.setState((state) => {
    const entry = state.entries[sessionId];
    if (!entry) return state;
    return { entries: { ...state.entries, [sessionId]: { ...entry, ...change } } };
  });
}

function ensureEntry(sessionId: string, deviceAgent: boolean): HelperPanelEntry {
  const existing = entryOf(sessionId);
  if (existing) {
    if (existing.deviceAgent !== deviceAgent) patch(sessionId, { deviceAgent });
    return entryOf(sessionId)!;
  }
  const entry: HelperPanelEntry = {
    deviceAgent, details: null, error: null, loading: false, busy: false, busyLabel: t("Working…"), offlinePath: null, generation: ++generations,
  };
  useHelperPanel.setState((state) => ({ entries: { ...state.entries, [sessionId]: entry } }));
  return entry;
}

function nextGeneration(sessionId: string): number {
  const generation = ++generations;
  patch(sessionId, { generation });
  return generation;
}

function isCurrent(sessionId: string, generation: number): boolean {
  return entryOf(sessionId)?.generation === generation;
}

function setOpen(sessionId: string | null) {
  useHelperPanel.setState({ openSessionId: sessionId });
}

export function closeHelperPanel() {
  setOpen(null);
}

// forgetHelperPanel drops what is known about a session's component, closes its window and discards the results
// still on their way, as when a pane is bound to another session after a reconnect.
export function forgetHelperPanel(sessionId: string) {
  useHelperPanel.setState((state) => {
    if (!state.entries[sessionId] && state.openSessionId !== sessionId) return state;
    const entries = { ...state.entries };
    delete entries[sessionId];
    return { entries, openSessionId: state.openSessionId === sessionId ? null : state.openSessionId };
  });
}

async function runAction(sessionId: string, generation: number, label: string, action: () => Promise<void>) {
  if (entryOf(sessionId)?.busy) return;
  patch(sessionId, { busy: true, loading: false, busyLabel: label });
  try {
    await action();
  } catch (error) {
    if (isCurrent(sessionId, generation)) {
      patch(sessionId, { error: describeError(error) });
      useUi.getState().pushToast("error", t("Persistent terminal component operation failed: {value}", { value: describeError(error) }));
    }
  } finally {
    if (isCurrent(sessionId, generation)) patch(sessionId, { busy: false });
  }
}

// refreshHelperStatus reads the component's status into the window. While an action runs it only opens the window,
// which shows that action's progress.
export async function refreshHelperStatus(sessionId: string) {
  const entry = entryOf(sessionId);
  if (!entry) return;
  setOpen(sessionId);
  if (entry.busy) return;
  const generation = nextGeneration(sessionId);
  patch(sessionId, { error: null, loading: true });
  try {
    const result = await terminalApi.helperOperation(sessionId, "", "status");
    if (!isCurrent(sessionId, generation)) return;
    patch(sessionId, { details: result, offlinePath: null });
  } catch (error) {
    if (!isCurrent(sessionId, generation)) return;
    const message = describeError(error);
    patch(sessionId, { error: message });
    useUi.getState().pushToast("error", t("Failed to read the persistent terminal component status: {message}", { message }));
  } finally {
    if (isCurrent(sessionId, generation)) patch(sessionId, { loading: false });
  }
}

// openHelperPanel opens the component window of an SSH host or managed device and reads its status.
export function openHelperPanel(sessionId: string, options: { deviceAgent?: boolean } = {}) {
  ensureEntry(sessionId, options.deviceAgent === true);
  return refreshHelperStatus(sessionId);
}

function rollbackResultFromError(error: unknown): HelperOperationResult | null {
  if (!error || typeof error !== "object") return null;
  const detail = (error as { detail?: unknown }).detail;
  if (!detail || typeof detail !== "object") return null;
  const candidate = detail as Partial<HelperOperationResult>;
  if (typeof candidate.sessionId !== "string" || candidate.update?.rolledBack !== true) return null;
  return candidate as HelperOperationResult;
}

export function updateHelper(sessionId: string, interruptActive: boolean) {
  const entry = entryOf(sessionId);
  if (!entry || entry.busy) return;
  const generation = nextGeneration(sessionId);
  return runAction(sessionId, generation, t("Updating persistent terminal component…"), async () => {
    try {
      // The session count comes from the last status or update that read it; without one it is unknown.
      const checked = entryOf(sessionId)?.details?.update;
      const agreed = checked?.activityKnown === true && typeof checked.activeSessions === "number" ? checked.activeSessions : -1;
      if (interruptActive) {
        const sessions = helperSessionCount(checked?.activeSessions, checked?.activityKnown);
        const confirmed = await ask(t("Updating ends the {sessions} running in persistent terminals on this host; they cannot be recovered and unsaved work is lost. Interrupt them and update?", { sessions }), {
          title: t("Interrupt the process and update"), kind: "warning",
        });
        if (!confirmed || !isCurrent(sessionId, generation)) return;
      }
      const result = await terminalApi.helperUpdate(sessionId, interruptActive, agreed);
      if (!isCurrent(sessionId, generation)) return;
      patch(sessionId, { details: result, error: null });
      const status = result.update?.status;
      const pushToast = useUi.getState().pushToast;
      if (status === "current" || status === "updated" || (status === "interrupted" && result.update?.updated)) {
        closeHelperPanel();
        pushToast("success", status === "current" ? t("The persistent terminal component is up to date") : t("Persistent terminal component updated"));
      } else if (status === "deferred" && result.update) {
        closeHelperPanel();
        pushToast("info", helperDeferText(result.update), {
          label: t("View"), onSelect: () => {
            if (isCurrent(sessionId, generation)) setOpen(sessionId);
          },
        });
      } else {
        patch(sessionId, { error: result.update?.detail || t("Cannot confirm the update result right now. Check the component status again.") });
      }
    } catch (error) {
      if (!isCurrent(sessionId, generation)) return;
      const rollback = rollbackResultFromError(error);
      if (!rollback) throw error;
      patch(sessionId, { details: rollback, error: describeError(error) });
    }
  });
}

export function deferHelperUpdate(sessionId: string) {
  const current = entryOf(sessionId)?.details;
  if (current?.update) patch(sessionId, { details: { ...current, update: { status: "deferred", detail: t("Update postponed") } } });
  closeHelperPanel();
  useUi.getState().pushToast("info", t("Do not update now. You will be prompted again the next time you check the persistent terminal status."));
}

export function endUnreachableHelper(sessionId: string) {
  const entry = entryOf(sessionId);
  const unreachable = entry?.details?.unreachable;
  if (!entry || entry.busy || !unreachable?.consentToken) return;
  const consentToken = unreachable.consentToken;
  const generation = nextGeneration(sessionId);
  return runAction(sessionId, generation, t("Working…"), async () => {
    const sessions = helperSessionCount(unreachable.sessions, unreachable.sessionsKnown);
    const confirmed = await ask(t("The persistent terminal component on this host cannot be reached. Ending it ends its running {sessions}; they cannot be recovered and unsaved work is lost.\nA new component starts afterward. End it?", { sessions }), {
      title: t("End unreachable persistent terminal component"), kind: "warning",
    });
    if (!confirmed || !isCurrent(sessionId, generation)) return;
    const result = await terminalApi.helperEndUnreachable(sessionId, consentToken);
    if (!isCurrent(sessionId, generation)) return;
    patch(sessionId, { details: result, error: null });
    if (!result.unreachable) useUi.getState().pushToast("info", t("The unreachable persistent terminal component was ended"));
  });
}

// importOfflineHelper asks for an offline component file and checks it; it is used only after confirmOfflineHelper.
export async function importOfflineHelper(sessionId: string) {
  ensureEntry(sessionId, false);
  if (entryOf(sessionId)?.busy) return;
  const selected = await promptText(t("Local path of the offline component file (verify the SHA-256 and protocol first; it will not be used for deployment until confirmed)"), "");
  // The session may have been forgotten, or another action started, while the path was asked for.
  if (!selected?.trim() || !entryOf(sessionId) || entryOf(sessionId)?.busy) return;
  const path = selected.trim();
  setOpen(sessionId);
  const generation = nextGeneration(sessionId);
  await runAction(sessionId, generation, t("Working…"), async () => {
    const result = await terminalApi.helperOffline(sessionId, path);
    if (!isCurrent(sessionId, generation)) return;
    patch(sessionId, { details: result, offlinePath: path, error: null });
  });
}

export function confirmOfflineHelper(sessionId: string) {
  const entry = entryOf(sessionId);
  const offline = entry?.details?.offline;
  const offlinePath = entry?.offlinePath;
  if (!entry || entry.busy || !offline || !offlinePath) return;
  const generation = nextGeneration(sessionId);
  return runAction(sessionId, generation, t("Working…"), async () => {
    const result = await terminalApi.helperOffline(sessionId, offlinePath, offline.sha256, true);
    if (!isCurrent(sessionId, generation)) return;
    const current = entryOf(sessionId)?.details;
    patch(sessionId, { details: current ? { ...current, offline: result.offline } : result });
    if (result.offline?.trusted) {
      closeHelperPanel();
      useUi.getState().pushToast("success", t("Trusted the selected offline component file; later connections will use it"));
    }
  });
}
