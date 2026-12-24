import { assetApi, dbApi } from "../../ipc/commands";
import { describeError } from "../../ui/errorText";
import {
  captureConnectionAttempt,
  currentConnectionEpoch,
  discardStaleSession,
  ensureVaultReadyFor,
  reconnectDeadHost,
  settleWorkspaceConnectionOutcome,
} from "./connection";
import { dropGoneSession, reconnectSessionAndWait } from "./reconnect";
import { prepareDurableInBackground } from "./durableReadiness";
import type { ConnectOutcome, RestoreWorkspaceOptions, SessionRuntimeInfo, Workspace } from "./types";
import { useUi } from "./useUi";
import { t } from "../../i18n";

const inflightRestoreConnects = new Map<string, {
  workspace: Workspace;
  epoch: number;
  automatic: boolean;
  promise: Promise<ConnectOutcome>;
}>();

export function workspaceSessionIsDead(
  workspace: Pick<Workspace, "kind" | "sessionId">,
  sessions: SessionRuntimeInfo[],
): boolean {
  if (workspace.kind !== "session" || !workspace.sessionId) return false;
  const session = sessions.find((item) => item.id === workspace.sessionId);
  return !session || session.status === "disconnected" || session.status === "failed";
}

export function recordWorkspaceRestoreFailure(workspaceId: string, error: unknown): void {
  const workspace = useUi.getState().workspaces.find((item) => item.id === workspaceId);
  if (!workspace) return;
  settleWorkspaceConnectionOutcome(
    captureConnectionAttempt(),
    workspace,
    { ok: false, error: describeError(error) },
    workspaceId,
  );
}

// continuesAttempt reports whether a workspace is still the one a reconnect started for. A restore preview is compared
// by identity: withdrawn and applied again, it connects anew. An open workspace object changes with every tab switch or
// title update, so there the target is compared.
function continuesAttempt(item: Workspace, started: Workspace): boolean {
  if (item === started) return true;
  return !item.restorePending && !started.restorePending && item.id === started.id && item.sessionId === started.sessionId &&
    item.assetId === started.assetId && item.quickTarget?.id === started.quickTarget?.id && item.deletedTarget === started.deletedTarget;
}

// supersededOutcome ends an attempt whose workspace changed while it dialed: it succeeded when another attempt has
// already moved the workspace to a live session.
function supersededOutcome(started: Workspace, epoch: number): ConnectOutcome {
  const state = useUi.getState();
  const item = state.workspaces.find((workspace) => workspace.id === started.id);
  const moved = state.workspaceRuntimeEpoch === epoch && item !== undefined && item.sessionId !== started.sessionId &&
    item.assetId === started.assetId && item.quickTarget?.id === started.quickTarget?.id && !workspaceSessionIsDead(item, state.sessions);
  return moved ? { ok: true } : { ok: false, canceled: true };
}

export function reconnectRestoredWorkspace(
  workspaceId: string,
  options?: RestoreWorkspaceOptions,
): Promise<ConnectOutcome> {
  const state = useUi.getState();
  const epoch = state.workspaceRuntimeEpoch;
  const workspace = state.workspaces.find((item) => item.id === workspaceId);
  const inflight = inflightRestoreConnects.get(workspaceId);
  const automatic = options?.automatic ?? false;
  // As in reconnectSessionAndWait, what the user asks for replaces an automatic attempt.
  if (inflight && workspace && continuesAttempt(workspace, inflight.workspace) && epoch === inflight.epoch &&
    (automatic || !inflight.automatic)) return inflight.promise;
  let superseded = () => false;
  const context = captureConnectionAttempt();
  const attempt = connectRestoredWorkspace(workspaceId, options, () => superseded());
  const tracked = attempt.then((outcome) => {
    if (workspace && currentConnectionEpoch(epoch) && !superseded()) {
      settleWorkspaceConnectionOutcome(context, workspace, outcome, workspaceId);
    }
    return outcome;
  }).finally(() => {
    if (inflightRestoreConnects.get(workspaceId)?.promise === tracked) inflightRestoreConnects.delete(workspaceId);
  });
  if (workspace) {
    inflightRestoreConnects.set(workspaceId, { workspace, epoch, automatic, promise: tracked });
    superseded = () => {
      const latest = inflightRestoreConnects.get(workspaceId);
      return latest !== undefined && latest.promise !== tracked;
    };
  }
  return tracked;
}

async function connectRestoredWorkspace(
  workspaceId: string,
  options: RestoreWorkspaceOptions | undefined,
  superseded: () => boolean,
): Promise<ConnectOutcome> {
  const state = useUi.getState();
  const workspace = state.workspaces.find((item) => item.id === workspaceId);
  if (!workspace) return { ok: false, error: t("The workspace does not need to reconnect") };
  if (!workspace.restorePending) return reconnectDeadRestoredWorkspace(workspace, options, superseded);
  if (workspace.deletedTarget) return { ok: false, error: t("The original asset was deleted; choose another target from the asset tree") };
  const epoch = state.workspaceRuntimeEpoch;
  const stillPending = () => {
    const current = useUi.getState();
    return !superseded() && current.workspaceRuntimeEpoch === epoch &&
      current.workspaces.some((item) => item === workspace && item.restorePending &&
        item.assetId === workspace.assetId && item.quickTarget?.id === workspace.quickTarget?.id);
  };

  try {
    if (workspace.kind === "remote") {
      // Nothing is dialed here: the pane connects when it mounts, which is the user's explicit reconnect.
      if (!workspace.assetId) return { ok: false, error: t("The remote desktop target was lost. Reconnect from the asset tree.") };
      const asset = await assetApi.get(workspace.assetId);
      if (!stillPending()) return { ok: false, canceled: true };
      if (!(await ensureVaultReadyFor(asset, epoch))) return { ok: false, canceled: true };
      if (!stillPending()) return { ok: false, canceled: true };
      useUi.setState((current) => ({
        ...(options?.preserveUserFocus ? {} : { activeWorkspaceId: workspaceId }),
        workspaces: current.workspaces.map((item) => item.id === workspaceId ? {
          ...item,
          restorePending: undefined,
          panes: item.panes.map((pane) => ({
            ...pane,
            tabs: pane.tabs.map((tab) => ({ ...tab, restorePending: undefined })),
          })),
        } : item),
      }));
      return { ok: true };
    }
    if (workspace.kind === "db") {
      if (!workspace.assetId) return { ok: false, error: t("The database target is missing. Reconnect from the asset tree.") };
      const asset = await assetApi.get(workspace.assetId);
      if (!stillPending()) return { ok: false, canceled: true };
      if (!(await ensureVaultReadyFor(asset, epoch))) return { ok: false, canceled: true };
      if (!stillPending()) return { ok: false, canceled: true };
      const { connId } = await dbApi.connect(workspace.assetId);
      if (!stillPending()) {
        await dbApi.disconnect(connId).catch(() => undefined);
        return { ok: false, canceled: true };
      }
      useUi.setState((current) => ({
        ...(options?.preserveUserFocus ? {} : { activeWorkspaceId: workspaceId }),
        workspaces: current.workspaces.map((item) => item.id === workspaceId ? {
          ...item,
          connId,
          restorePending: undefined,
          panes: item.panes.map((pane) => ({
            ...pane,
            tabs: pane.tabs.map((tab) => ({
              ...tab,
              connId: tab.kind === "db" ? connId : tab.connId,
              restorePending: undefined,
            })),
          })),
        } : item),
      }));
      return { ok: true };
    }

    if (workspace.assetId && !workspace.assetId.startsWith("device/")) {
      const asset = await assetApi.get(workspace.assetId);
      if (!stillPending()) return { ok: false, canceled: true };
      if (!(await ensureVaultReadyFor(asset, epoch))) return { ok: false, canceled: true };
    }
    if (!stillPending()) return { ok: false, canceled: true };
    const session = await reconnectDeadHost(workspace, { isCurrent: stillPending, automatic: options?.automatic, superseded });
    if (!session) return { ok: false, canceled: true };
    if (!stillPending()) return discardStaleSession(session);
    useUi.setState((current) => ({
      ...(options?.preserveUserFocus ? {} : { activeWorkspaceId: workspaceId }),
      sessions: [...current.sessions.filter((item) => item.id !== session.id), session],
      workspaces: current.workspaces.map((item) => item.id === workspaceId ? {
        ...item,
        sessionId: session.id,
        restorePending: undefined,
        panes: item.panes.map((pane) => ({
          ...pane,
          tabs: pane.tabs.map((tab) => ({
            ...tab,
            sessionId: session.id,
            restorePending: tab.kind === "terminal" ? true : undefined,
          })),
        })),
      } : item),
    }));
    prepareDurableInBackground(session);
    return { ok: true };
  } catch (error) {
    if (!stillPending()) return { ok: false, canceled: true };
    return { ok: false, error: describeError(error) };
  }
}

async function reconnectDeadRestoredWorkspace(
  workspace: Workspace,
  options: RestoreWorkspaceOptions | undefined,
  superseded: () => boolean,
): Promise<ConnectOutcome> {
  const state = useUi.getState();
  if (!workspaceSessionIsDead(workspace, state.sessions)) {
    return { ok: false, error: t("The workspace does not need to reconnect") };
  }
  if (workspace.deletedTarget) return { ok: false, error: t("The original asset was deleted; choose another target from the asset tree") };
  const epoch = state.workspaceRuntimeEpoch;
  const existing = state.sessions.find((item) => item.id === workspace.sessionId);
  const stillCurrent = () => {
    const current = useUi.getState();
    return !superseded() && current.workspaceRuntimeEpoch === epoch && current.workspaces.some((item) => continuesAttempt(item, workspace));
  };
  try {
    if (workspace.assetId && !workspace.assetId.startsWith("device/")) {
      const asset = await assetApi.get(workspace.assetId);
      if (!stillCurrent()) return { ok: false, canceled: true };
      if (!(await ensureVaultReadyFor(asset, epoch))) return { ok: false, canceled: true };
    }
    if (!stillCurrent()) return { ok: false, canceled: true };
    if (existing) {
      let gone = false;
      const fresh = await reconnectSessionAndWait(existing, { isCurrent: stillCurrent, automatic: options?.automatic }).catch(async (error: unknown) => {
        gone = await dropGoneSession(existing.id, error, stillCurrent);
        if (!gone) throw error;
        return null;
      });
      if (!stillCurrent() || (!fresh && !gone)) return { ok: false, canceled: true };
      if (fresh) {
        useUi.setState((current) => ({
          ...(options?.preserveUserFocus ? {} : { activeWorkspaceId: workspace.id }),
          sessions: [...current.sessions.filter((item) => item.id !== fresh.id), fresh],
        }));
        prepareDurableInBackground(fresh);
        return { ok: true };
      }
    }

    const session = await reconnectDeadHost(workspace, { isCurrent: stillCurrent, automatic: options?.automatic, superseded });
    if (!session) return supersededOutcome(workspace, epoch);
    if (!stillCurrent()) {
      await discardStaleSession(session);
      return supersededOutcome(workspace, epoch);
    }
    useUi.setState((current) => ({
      ...(options?.preserveUserFocus ? {} : { activeWorkspaceId: workspace.id }),
      sessions: [...current.sessions.filter((item) => item.id !== session.id), session],
      workspaces: current.workspaces.map((item) => item.id === workspace.id ? {
        ...item,
        sessionId: session.id,
        panes: item.panes.map((pane) => ({
          ...pane,
          tabs: pane.tabs.map((tab) => {
            if (tab.kind !== "terminal") return { ...tab, sessionId: session.id, restorePending: undefined };
            if (tab.containerId) {
              return {
                ...tab,
                sessionId: session.id,
                tabId: undefined,
                restorePending: true,
                dead: undefined,
                exited: true,
              };
            }
            return { ...tab, sessionId: session.id, restorePending: undefined, dead: false };
          }),
        })),
      } : item),
    }));
    prepareDurableInBackground(session);
    return { ok: true };
  } catch (error) {
    if (!stillCurrent()) return { ok: false, canceled: true };
    return { ok: false, error: describeError(error) };
  }
}
