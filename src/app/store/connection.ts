import { assetApi, dbApi, sessionApi, vaultApi, type Asset, type SessionInfo, type VaultStatus } from "../../ipc/commands";
import { describeError, ownError } from "../../ui/errorText";
import { useConnectHistory } from "../../features/explorer/connectHistory";
import { connectWithHostKeyConfirm } from "../hostKeys";
import { isPhoneApp } from "../phoneApp";
import { formatQuickConnectTarget, type QuickConnectTarget } from "../quickConnectTarget";
import { DB_KIND_LABEL, dbKindOf, makePane, nextTabId, rebindWorkspaceSession } from "./model";
import {
  assetConnectionProblemKey,
  getWorkspaceProblemResetGeneration,
  latestConnectionProblem,
  quickConnectionProblemKey,
  selectConnectionProblem,
} from "./problems";
import { promptQuickConnectPassword } from "./quickConnect";
import { dropGoneSession, reconnectSessionAndWait } from "./reconnect";
import { prepareDurableInBackground } from "./durableReadiness";
import { openTerminalTab } from "./tabActions";
import type {
  AppTab,
  ConnectAssetInput,
  ConnectAssetOptions,
  ConnectOutcome,
  QuickWorkspaceTarget,
  Workspace,
  WorkspaceProblem,
  WorkspaceProblemConnection,
  WorkspaceProblemTarget,
} from "./types";
import { useUi } from "./useUi";
import { reconnectRestoredWorkspace } from "./workspaceRestore";
import { confirmSuspectReconnect, reconnectWorkspaceConnection } from "./workspaceReconnect";
import { t } from "../../i18n";
import { KUBE_ASSET_KIND } from "../../ipc/kubeApi";
import { requestKubeConnect } from "../../features/kube/kubeFocus";
import { hideMobileHome } from "../shell/mobileHome";
import { withNote } from "../../ui/listText";

export async function ensureVaultUnlocked(reason: string, epoch?: number): Promise<boolean> {
  let st: VaultStatus;
  try {
    st = await vaultApi.status();
  } catch {
    return epoch === undefined || currentConnectionEpoch(epoch);
  }
  if (epoch !== undefined && !currentConnectionEpoch(epoch)) return false;
  if (!st.initialized || st.unlocked) return true;
  if (st.passwordless) {
    try {
      await vaultApi.unlock("");
      if (epoch !== undefined && !currentConnectionEpoch(epoch)) return false;
      return true;
    } catch (e) {
      if (epoch === undefined || currentConnectionEpoch(epoch)) useUi.getState().pushToast("error", t("Unlock failed: {value}", { value: describeError(e) }));
      return false;
    }
  }
  const { promptText } = await import("../../ui/dialogs");
  if (epoch !== undefined && !currentConnectionEpoch(epoch)) return false;
  const pwd = await promptText(reason, "", { secret: true });
  if (pwd === null || (epoch !== undefined && !currentConnectionEpoch(epoch))) return false;
  try {
    await vaultApi.unlock(pwd);
    if (epoch !== undefined && !currentConnectionEpoch(epoch)) return false;
    return true;
  } catch (e) {
    if (epoch === undefined || currentConnectionEpoch(epoch)) useUi.getState().pushToast("error", t("Unlock failed: {value}", { value: describeError(e) }));
    return false;
  }
}

export async function ensureVaultReadyFor(
  asset: { id?: string; name: string; credId?: string | null; groupId?: string | null },
  epoch?: number,
): Promise<boolean> {
  if (!asset.credId) {
    // An asset in a group may inherit its credential; the backend says whether the effective asset needs one.
    if (!asset.id || !asset.groupId) return true;
    let required = false;
    try {
      required = await assetApi.credentialRequired(asset.id);
    } catch {
      required = false;
    }
    if (!required) return true;
  }
  return ensureVaultUnlocked(t("Connecting to \"{name}\" requires credentials. Enter the protection password first:", { name: asset.name }), epoch);
}

export async function openConnectedAssetSession(
  info: SessionInfo,
  asset: { id: string; name: string; kind: string },
  options?: ConnectAssetOptions,
  quickTarget?: QuickWorkspaceTarget,
): Promise<void> {
  const { setSessions, sessions, workspaces } = useUi.getState();
  setSessions([...sessions.filter((s) => s.id !== info.id), info]);
  // A host workspace whose connection died keeps its panes and tabs: the fresh session is bound into it.
  const restored = asset.id
    ? workspaces.find((workspace) => workspace.kind === "session" && workspace.assetId === asset.id)
    : undefined;
  // Opening a host only opens its workspace: terminals are created by an explicit "new terminal", and the durable
  // helper is prepared in the background so that terminal can be durable. Existing durable terminals stay in the
  // background sessions list until the user takes them over.
  prepareDurableInBackground(info);
  if (restored) {
    useUi.setState((state) => {
      let rebound = rebindWorkspaceSession(state.workspaces, restored.id, restored.sessionId, info.id);
      if (asset.kind !== "ssh" && asset.kind !== "device") rebound = resetRestartedTerminals(rebound, restored.id);
      if (asset.kind === "docker") rebound = withDockerTab(rebound, restored.id, info.id);
      if (options?.preserveUserFocus) return { workspaces: rebound };
      return {
        activeWorkspaceId: restored.id,
        workspaces: rebound,
        connectFocusRevision: state.connectFocusRevision + 1,
      };
    });
    return;
  }
  if (options?.preserveUserFocus && workspaces.length > 0) return;
  const pane = makePane();
  if (asset.kind === "docker") {
    const tab: AppTab = { id: nextTabId(`docker-${info.id}`), kind: "docker", title: t("Containers"), sessionId: info.id, closable: true };
    pane.tabs = [tab];
    pane.activeTabId = tab.id;
  }
  const workspace: Workspace = {
    id: nextTabId("ws-session"), kind: "session", sessionId: info.id,
    title: info.name, assetId: asset.id, assetKind: asset.kind, quickTarget,
    panes: [pane], activePaneId: pane.id, closable: true,
  };
  useUi.setState((state) => ({
    workspaces: [...state.workspaces, workspace],
    activeWorkspaceId: workspace.id,
    connectFocusRevision: state.connectFocusRevision + 1,
  }));
  // A quick connection (typing user@host) still opens a terminal right away, unlike opening a saved host.
  if ((quickTarget || options?.openTerminal) && asset.kind !== "docker" && asset.kind !== "device") {
    await openTerminalTab(info, undefined, pane.id);
  }
}

// resetRestartedTerminals clears the dead marks of a host without durable terminals once its new session is bound, as
// the workspace reconnect does: a terminal reopens on the new session, and a container shell waits for an explicit
// restart because its exec ended with the old connection.
function resetRestartedTerminals(workspaces: Workspace[], workspaceId: string): Workspace[] {
  return workspaces.map((workspace) => workspace.id !== workspaceId ? workspace : {
    ...workspace,
    panes: workspace.panes.map((pane) => ({
      ...pane,
      tabs: pane.tabs.map((tab) => {
        if (tab.kind !== "terminal") return tab;
        if (tab.containerId) return { ...tab, tabId: undefined, restorePending: true, dead: undefined, exited: true };
        return { ...tab, dead: false };
      }),
    })),
  });
}

// withDockerTab gives a reconnected container workspace its container list back when that tab was closed.
function withDockerTab(workspaces: Workspace[], workspaceId: string, sessionId: string): Workspace[] {
  return workspaces.map((workspace) => {
    if (workspace.id !== workspaceId || workspace.panes.some((pane) => pane.tabs.some((tab) => tab.kind === "docker"))) {
      return workspace;
    }
    const tab: AppTab = { id: nextTabId(`docker-${sessionId}`), kind: "docker", title: t("Containers"), sessionId, closable: true };
    const paneId = workspace.panes.some((pane) => pane.id === workspace.activePaneId) ? workspace.activePaneId : workspace.panes[0]?.id;
    return {
      ...workspace,
      panes: workspace.panes.map((pane) => (pane.id === paneId ? { ...pane, tabs: [...pane.tabs, tab], activeTabId: tab.id } : pane)),
    };
  });
}

// focusConnectedWorkspace shows the workspace a host click resolved to. The focus revision also closes an overlay
// drawer on narrow layouts, so the workspace (and its "New terminal" empty state) is not left covered.
function focusConnectedWorkspace(workspaceId: string): void {
  useUi.getState().setActiveWorkspace(workspaceId);
  useUi.getState().bumpConnectFocusRevision();
}

const inflightConnects = new Map<string, Promise<ConnectOutcome>>();
const connectingAssetCounts = new Map<string, number>();
const restoreWorkspaceIds = new WeakMap<Workspace, number>();
let restoreWorkspaceIdSeq = 0;

export function currentConnectionEpoch(epoch: number): boolean {
  return useUi.getState().workspaceRuntimeEpoch === epoch;
}

// discardStaleSession disconnects a session whose attempt was superseded. The backend keeps one session per host, so
// an open workspace may already use this very session; it is then left connected.
export async function discardStaleSession(session: SessionInfo): Promise<ConnectOutcome> {
  if (useUi.getState().workspaces.some((item) => item.sessionId === session.id)) return { ok: false, canceled: true };
  await sessionApi.disconnect(session.id).catch(() => undefined);
  return { ok: false, canceled: true };
}

async function discardStaleDatabase(connId: string): Promise<ConnectOutcome> {
  await dbApi.disconnect(connId).catch(() => undefined);
  return { ok: false, canceled: true };
}

function pendingWorkspaceKey(assetId: string): number | null {
  const workspace = useUi.getState().workspaces.find((item) => item.assetId === assetId && item.restorePending);
  if (!workspace) return null;
  let id = restoreWorkspaceIds.get(workspace);
  if (id === undefined) {
    id = ++restoreWorkspaceIdSeq;
    restoreWorkspaceIds.set(workspace, id);
  }
  return id;
}

function inflightAssetKey(assetId: string, epoch: number, options?: ConnectAssetOptions): string {
  return JSON.stringify([
    assetId,
    epoch,
    pendingWorkspaceKey(assetId),
    options?.silent === true,
    options?.preserveUserFocus === true,
    options?.newConnection === true,
  ]);
}

function setAssetConnecting(assetId: string, connecting: boolean, epoch: number): void {
  const key = JSON.stringify([epoch, assetId]);
  const current = connectingAssetCounts.get(key) ?? 0;
  const next = connecting ? current + 1 : Math.max(0, current - 1);
  if (next === 0) connectingAssetCounts.delete(key);
  else connectingAssetCounts.set(key, next);
  if (!currentConnectionEpoch(epoch)) return;
  useUi.setState((s) => ({
    connectingAssetIds:
      next > 0
        ? s.connectingAssetIds.includes(assetId)
          ? s.connectingAssetIds
          : [...s.connectingAssetIds, assetId]
        : s.connectingAssetIds.filter((id) => id !== assetId),
  }));
}

export function isAssetConnecting(assetId: string): boolean {
  return useUi.getState().connectingAssetIds.includes(assetId);
}

export function useConnectionProblem(
  connectionKey: string | null,
  fallbackToLatest = false,
): WorkspaceProblem | undefined {
  return useUi((state) => {
    if (connectionKey) {
      const problem = selectConnectionProblem(state, connectionKey);
      if (problem) return problem;
    }
    return fallbackToLatest ? latestConnectionProblem(state) : undefined;
  });
}

interface ConnectionAttemptContext {
  resetGeneration: number;
}

export function captureConnectionAttempt(): ConnectionAttemptContext {
  return { resetGeneration: getWorkspaceProblemResetGeneration() };
}

function settleConnectionOutcome(
  context: ConnectionAttemptContext,
  outcome: ConnectOutcome,
  operation: string,
  target: WorkspaceProblemTarget,
  connection: WorkspaceProblemConnection,
  workspaceId?: string,
): void {
  if (context.resetGeneration !== getWorkspaceProblemResetGeneration()) return;
  const connectionKey = connection.kind === "asset"
    ? assetConnectionProblemKey(connection.asset.id)
    : quickConnectionProblemKey(connection.target);
  if (outcome.ok) {
    useUi.getState().clearConnectionProblem(connectionKey);
    return;
  }
  if (outcome.canceled) return;
  const error = outcome.error ?? t("Connection failed");
  useUi.getState().recordConnectionProblem({
    connectionKey,
    workspaceId,
    resetGeneration: context.resetGeneration,
    createdAt: Date.now(),
    source: "connect",
    operation,
    target,
    summary: error,
    detail: error,
    canRetryRead: false,
    connection,
  });
}

function settleAssetConnectionOutcome(
  context: ConnectionAttemptContext,
  asset: ConnectAssetInput,
  outcome: ConnectOutcome,
  workspaceId?: string,
): void {
  const addressed = asset as ConnectAssetInput & { host?: unknown; port?: unknown };
  const host = typeof addressed.host === "string" ? addressed.host : "";
  const port = typeof addressed.port === "number" ? addressed.port : undefined;
  settleConnectionOutcome(
    context,
    outcome,
    t("Connect"),
    {
      title: asset.name,
      identity: host ? `${asset.name} · ${host}${port ? `:${port}` : ""}` : asset.name,
      kind: asset.kind,
      assetId: asset.id,
    },
    { kind: "asset", asset: { ...asset } },
    workspaceId,
  );
}

export function settleQuickConnectionOutcome(
  context: ConnectionAttemptContext,
  target: QuickConnectTarget,
  outcome: ConnectOutcome,
  mode: "temporary" | "save" = "temporary",
  workspaceId?: string,
): void {
  const label = formatQuickConnectTarget(target);
  settleConnectionOutcome(
    context,
    outcome,
    mode === "save" ? t("Save and connect") : t("Temporary connection"),
    { title: label, identity: label, kind: "ssh" },
    { kind: "quick", mode, target: { ...target }, label },
    workspaceId,
  );
}

export function settleWorkspaceConnectionOutcome(
  context: ConnectionAttemptContext,
  workspace: Pick<Workspace, "assetId" | "assetKind" | "title" | "quickTarget">,
  outcome: ConnectOutcome,
  workspaceId?: string,
): void {
  if (workspace.assetId) {
    settleAssetConnectionOutcome(
      context,
      { id: workspace.assetId, name: workspace.title, kind: workspace.assetKind ?? "ssh" },
      outcome,
      workspaceId,
    );
  } else if (workspace.quickTarget) {
    settleQuickConnectionOutcome(context, workspace.quickTarget, outcome, "temporary", workspaceId);
  }
}

export async function connectAsset(
  asset: ConnectAssetInput,
  options?: ConnectAssetOptions,
): Promise<ConnectOutcome> {
  const epoch = useUi.getState().workspaceRuntimeEpoch;
  const key = inflightAssetKey(asset.id, epoch, options);
  const inflight = inflightConnects.get(key);
  if (inflight) return inflight;
  const context = captureConnectionAttempt();
  const promise = runConnectAsset(asset, options, epoch).finally(() => {
    if (inflightConnects.get(key) === promise) inflightConnects.delete(key);
    setAssetConnecting(asset.id, false, epoch);
    if (currentConnectionEpoch(epoch) && !isAssetConnecting(asset.id)) useUi.getState().setConnectProgress(asset.id, null);
  });
  inflightConnects.set(key, promise);
  setAssetConnecting(asset.id, true, epoch);
  const outcome = await promise;
  if (currentConnectionEpoch(epoch)) settleAssetConnectionOutcome(context, asset, outcome);
  return outcome;
}

const LIVE_SESSION_STATUSES = new Set(["connecting", "connected", "reconnecting"]);

// The asset fields a connected session took when it connected; the name, tags, note and icon only change the display.
const CONNECTION_FIELDS = ["kind", "host", "port", "username", "authKind", "keyPath", "credId", "groupId"] as const;
const DISPLAY_OPTIONS = new Set(["icon"]);

function stableJson(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map(stableJson).join(",")}]`;
  if (value && typeof value === "object") {
    const entries = Object.entries(value as Record<string, unknown>)
      .filter(([, item]) => item !== undefined)
      .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
    return `{${entries.map(([key, item]) => `${JSON.stringify(key)}:${stableJson(item)}`).join(",")}}`;
  }
  return JSON.stringify(value ?? null);
}

type EditedAsset = Pick<Asset, "id" | "options" | (typeof CONNECTION_FIELDS)[number]>;

export function assetConnectionChanged(before: EditedAsset, after: EditedAsset): boolean {
  if (CONNECTION_FIELDS.some((field) => (before[field] ?? null) !== (after[field] ?? null))) return true;
  const connectionOptions = (options: Record<string, unknown> | undefined) =>
    Object.fromEntries(Object.entries(options ?? {}).filter(([key]) => !DISPLAY_OPTIONS.has(key)));
  return stableJson(connectionOptions(before.options)) !== stableJson(connectionOptions(after.options));
}

// noticeLiveAssetEdit tells the user that a saved connection change does not reach a host already connected with the
// asset: the session keeps the settings it connected with until it reconnects, which reloads the stored asset.
export function noticeLiveAssetEdit(before: EditedAsset, after: EditedAsset | undefined): void {
  if (!after || !assetConnectionChanged(before, after)) return;
  const st = useUi.getState();
  const live = st.workspaces.find(
    (workspace) =>
      workspace.kind === "session" &&
      workspace.assetId === after.id &&
      st.sessions.some((session) => session.id === workspace.sessionId && LIVE_SESSION_STATUSES.has(session.status)),
  );
  if (live) {
    st.pushToast("info", t("Saved; the current connection still uses the old settings"), {
      label: t("Reconnect"),
      onSelect: () => {
        void (async () => {
          if (await confirmSuspectReconnect(live.id)) await reconnectWorkspaceConnection(live.id);
        })();
      },
    });
    return;
  }
  // An open remote desktop read the asset when its tab opened; reopening the tab reads the saved settings.
  const desktop = st.workspaces.find(
    (workspace) =>
      workspace.kind === "remote" &&
      workspace.assetId === after.id &&
      workspace.panes.some((pane) => pane.tabs.some((tab) => tab.kind === "remote")),
  );
  if (!desktop) return;
  st.pushToast("info", t("Saved; the current connection still uses the old settings"), {
    label: t("Reconnect"),
    onSelect: () => void reopenRemoteDesktopWithSavedSettings(desktop.id),
  });
}

async function reopenRemoteDesktopWithSavedSettings(workspaceId: string): Promise<void> {
  const workspace = useUi.getState().workspaces.find((item) => item.id === workspaceId);
  const pane = workspace?.panes.find((item) => item.tabs.some((tab) => tab.kind === "remote"));
  const tab = pane?.tabs.find((item) => item.kind === "remote");
  if (!workspace || !pane || !tab) return;
  let outcome: ConnectOutcome;
  try {
    await useUi.getState().closeTab(tab.id);
    // Closing the last tab may close the workspace; then a fresh connection opens the desktop instead.
    outcome = useUi.getState().workspaces.some((item) => item.id === workspaceId)
      ? await reopenRemoteDesktopTab(workspaceId, pane.id)
      : workspace.assetId
        ? await connectAsset(await assetApi.get(workspace.assetId))
        : { ok: false, error: t("The remote desktop target was lost. Reconnect from the asset tree.") };
  } catch (error) {
    outcome = { ok: false, error: describeError(error) };
  }
  if (!outcome.ok && !outcome.canceled) {
    useUi.getState().pushToast("error", t("Reconnect failed: {value}", { value: outcome.error ?? t("Unknown error") }));
  }
}

async function runConnectAsset(
  asset: ConnectAssetInput,
  options?: ConnectAssetOptions,
  epoch = useUi.getState().workspaceRuntimeEpoch,
): Promise<ConnectOutcome> {
  if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
  const { pushToast } = useUi.getState();

  if (asset.kind === KUBE_ASSET_KIND) return openKubeCluster(asset, epoch);

  // A remote desktop is not a session of the terminal system: it opens its own workspace. Like other hosts, connecting
  // again shows the workspace already open for the asset (reopening its desktop if that tab was closed); a second
  // connection to the same asset is asked for explicitly and gets a second workspace.
  if (asset.kind === "rdp" || asset.kind === "vnc") {
    const open = options?.newConnection
      ? undefined
      : useUi.getState().workspaces.find((w) => w.kind === "remote" && w.assetId === asset.id && !w.deletedTarget);
    if (!open) return openRemoteDesktopWorkspace(asset, epoch);
    if (!open.panes.some((pane) => pane.tabs.some((tab) => tab.kind === "remote"))) {
      const outcome = await reopenRemoteDesktopTab(open.id);
      if (outcome.ok && currentConnectionEpoch(epoch)) useUi.getState().bumpConnectFocusRevision();
      return outcome;
    }
    focusConnectedWorkspace(open.id);
    useConnectHistory.getState().record(asset.id);
    return { ok: true };
  }

  const existing = useUi.getState().workspaces.find((w) => w.assetId === asset.id);
  if (existing?.restorePending) {
    const outcome = await reconnectRestoredWorkspace(existing.id);
    if (outcome.ok && !options?.preserveUserFocus && currentConnectionEpoch(epoch)) useUi.getState().bumpConnectFocusRevision();
    return outcome;
  }
  const restoreDatabaseWorkspace =
    existing?.kind === "db" &&
    !existing.panes.some((pane) => pane.tabs.some((tab) => tab.kind === "db"));
  if (existing) {
    const session = useUi.getState().sessions.find((s) => s.id === existing.sessionId);
    const live =
      !restoreDatabaseWorkspace &&
      (existing.kind === "db" ||
        (session !== undefined && LIVE_SESSION_STATUSES.has(session.status)));
    if (live) {
      focusConnectedWorkspace(existing.id);
      if (session) prepareDurableInBackground(session);
      return { ok: true };
    }
    if (session) {
      if (!(await ensureVaultReadyFor(asset, epoch)) || !currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
      try {
        const fresh = await reconnectSessionAndWait(session);
        if (!currentConnectionEpoch(epoch)) return fresh ? discardStaleSession(fresh) : { ok: false, canceled: true };
        if (!fresh) {
          pushToast("info", t("Connection canceled"));
          return { ok: false, canceled: true };
        }
        const { sessions, setSessions } = useUi.getState();
        setSessions([...sessions.filter((s) => s.id !== fresh.id), fresh]);
        focusConnectedWorkspace(existing.id);
        prepareDurableInBackground(fresh);
        useConnectHistory.getState().record(asset.id);
        return { ok: true };
      } catch (error) {
        if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
        if ((error as { code?: string } | null)?.code !== "not_found") {
          const message = describeError(error);
          pushToast("error", t("Connection failed: {message}", { message }));
          return { ok: false, error: message };
        }
        await dropGoneSession(session.id, error, () => currentConnectionEpoch(epoch));
        if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
      }
    }
    // A dead host workspace stays open and the new session is bound into it below; only a workspace of another kind
    // left over for this asset is replaced.
    if (!restoreDatabaseWorkspace && existing.kind !== "session" && asset.kind !== "ssh" && asset.kind !== "device") {
      await useUi.getState().closeWorkspace(existing.id);
      if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
      if (useUi.getState().workspaces.some((w) => w.id === existing.id)) {
        return { ok: false, canceled: true };
      }
    }
  }

  const dbKind = dbKindOf(asset.kind);
  if (dbKind) {
    try {
      if (!(await ensureVaultReadyFor(asset, epoch)) || !currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
      const { connId } = await dbApi.connect(asset.id);
      if (!currentConnectionEpoch(epoch)) return discardStaleDatabase(connId);
      const title = `${asset.name} · ${DB_KIND_LABEL[dbKind]}`;
      const tab: AppTab = {
        id: nextTabId(`db-${connId}`),
        kind: "db",
        title: DB_KIND_LABEL[dbKind],
        connId,
        dbKind,
        closable: true,
      };
      if (restoreDatabaseWorkspace && existing) {
        useUi.setState((state) => {
          const runtime = state.workspaceRuntime[existing.id];
          return {
            activeWorkspaceId: existing.id,
            workspaces: state.workspaces.map((workspace) =>
              workspace.id === existing.id ? { ...workspace, connId, dbKind, title } : workspace,
            ),
            workspaceRuntime: runtime?.sqlDraft
              ? {
                  ...state.workspaceRuntime,
                  [existing.id]: {
                    ...runtime,
                    sqlDraft: { ...runtime.sqlDraft, connId },
                  },
                }
              : state.workspaceRuntime,
          };
        });
        useUi.getState().addTab(tab, existing.activePaneId);
      } else {
        const { addTab, ensureWorkspace } = useUi.getState();
        ensureWorkspace({ kind: "db", connId, dbKind, title, assetId: asset.id });
        addTab(tab);
      }
      useConnectHistory.getState().record(asset.id);
      return { ok: true };
    } catch (e) {
      if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
      if (!options?.silent) pushToast("error", describeError(e));
      return { ok: false, error: describeError(e) };
    }
  }

  try {
    if (!(await ensureVaultReadyFor(asset, epoch)) || !currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
    const info = await connectWithHostKeyConfirm(() => sessionApi.connect(asset.id, false), () => currentConnectionEpoch(epoch));
    if (!currentConnectionEpoch(epoch)) return info ? discardStaleSession(info) : { ok: false, canceled: true };
    if (!info) {
      pushToast("info", t("Connection canceled"));
      return { ok: false, canceled: true };
    }
    await openConnectedAssetSession(info, asset, options);
    useConnectHistory.getState().record(asset.id);
    if (!options?.silent) void noteMissingAgentForwarding(asset);
    return { ok: true };
  } catch (e) {
    if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
    const err = e as { message?: string };
    const message = err.message || describeError(e);
    if (!options?.silent) pushToast("error", message);
    return { ok: false, error: message };
  }
}

// The backend leaves agent forwarding out on a phone, where there is no SSH agent; the user has to know that.
async function noteMissingAgentForwarding(asset: ConnectAssetInput): Promise<void> {
  if (asset.kind !== "ssh" || !isPhoneApp()) return;
  const stored = await assetApi.get(asset.id).catch(() => null);
  if (stored?.options?.forwardAgent !== true) return;
  useUi.getState().pushToast("info", t("{name} is connected without agent forwarding: phones and tablets have no SSH agent", { name: asset.name }));
}

// openKubeCluster opens the cluster tab of a Kubernetes asset. The cluster is reached through its SSH jump host's
// connected session, so a jump host that is not connected is connected first (it opens its own workspace).
async function openKubeCluster(asset: ConnectAssetInput, epoch: number): Promise<ConnectOutcome> {
  if (!(await ensureVaultReadyFor(asset, epoch)) || !currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
  let stored: Asset;
  try {
    stored = await assetApi.get(asset.id);
  } catch (e) {
    const message = describeError(e);
    useUi.getState().pushToast("error", message);
    return { ok: false, error: message };
  }
  if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
  const via = typeof stored.options?.viaAssetId === "string" ? stored.options.viaAssetId : "";
  if (via && !useUi.getState().sessions.some((session) => session.assetId === via && session.status === "connected")) {
    let jump: Asset;
    try {
      jump = await assetApi.get(via);
    } catch (e) {
      const message = describeError(e);
      useUi.getState().pushToast("error", t("The SSH jump host of the cluster cannot be read: {message}", { message }));
      return { ok: false, error: message };
    }
    if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
    const outcome = await connectAsset(jump, { preserveUserFocus: true });
    if (!outcome.ok || !currentConnectionEpoch(epoch)) return outcome;
  }
  hideMobileHome();
  // One cluster tab per asset: opening the asset again focuses it.
  requestKubeConnect(asset.id);
  useUi.getState().addTab({ id: `kube:${asset.id}`, kind: "kube", title: stored.name, assetId: asset.id, closable: true });
  useConnectHistory.getState().record(asset.id);
  return { ok: true };
}

async function openRemoteDesktopWorkspace(asset: ConnectAssetInput, epoch: number): Promise<ConnectOutcome> {
  if (!(await ensureVaultReadyFor(asset, epoch)) || !currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
  const state = useUi.getState();
  const sameAsset = state.workspaces.filter((workspace) => workspace.kind === "remote" && workspace.assetId === asset.id).length;
  const title = sameAsset > 0 ? withNote(asset.name, String(sameAsset + 1)) : asset.name;
  const workspaceId = state.ensureWorkspace({ kind: "remote", title, assetId: asset.id, assetKind: asset.kind });
  const paneId = useUi.getState().workspaces.find((workspace) => workspace.id === workspaceId)?.panes[0]?.id;
  state.addTab(
    { id: nextTabId(`remote-${asset.id}`), kind: "remote", title: t("Remote desktop"), assetId: asset.id, closable: true },
    paneId,
  );
  useConnectHistory.getState().record(asset.id);
  return { ok: true };
}

// Reopens the remote desktop of an existing remote workspace whose tab was closed, in the same workspace and pane.
export async function reopenRemoteDesktopTab(workspaceId: string, paneId?: string): Promise<ConnectOutcome> {
  const epoch = useUi.getState().workspaceRuntimeEpoch;
  const workspace = useUi.getState().workspaces.find((item) => item.id === workspaceId);
  if (!workspace || workspace.kind !== "remote" || !workspace.assetId) {
    return { ok: false, error: t("The remote desktop target was lost. Reconnect from the asset tree.") };
  }
  if (workspace.deletedTarget) return { ok: false, error: t("The original asset was deleted; choose another target from the asset tree") };
  let asset: Awaited<ReturnType<typeof assetApi.get>>;
  try {
    asset = await assetApi.get(workspace.assetId);
  } catch (e) {
    return { ok: false, error: describeError(e) };
  }
  if (!(await ensureVaultReadyFor(asset, epoch)) || !currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
  const current = useUi.getState().workspaces.find((item) => item.id === workspaceId);
  if (!current || current.assetId !== workspace.assetId) return { ok: false, canceled: true };
  // Another empty pane may have reopened the desktop while this call waited.
  if (current.panes.some((pane) => pane.tabs.some((tab) => tab.kind === "remote"))) return { ok: false, canceled: true };
  if (asset.kind !== "rdp" && asset.kind !== "vnc") return { ok: false, error: t("This asset is not a remote desktop type. Reconnect from the asset tree.") };
  const targetPane = current.panes.find((pane) => pane.id === paneId) ?? current.panes.find((pane) => pane.id === current.activePaneId) ?? current.panes[0];
  useUi.getState().addTab(
    { id: nextTabId(`remote-${asset.id}`), kind: "remote", title: t("Remote desktop"), assetId: asset.id, closable: true },
    targetPane?.id,
  );
  useUi.setState({ activeWorkspaceId: workspaceId });
  useConnectHistory.getState().record(asset.id);
  return { ok: true };
}

// deviceAssetId is the pseudo asset id of a device session in the session system (matching the
// asset.ID of the backend session_connect_device); devices are not asset table records, so credential/host-key flows never apply.
export function deviceAssetId(deviceId: string): string {
  return `device/${deviceId}`;
}

// connectDevice opens the full workspace of a fleet device: the session is established via session_connect_device
// (the server enforces owner/revocation/terminal-switch authorization). Opening the workspace preserves its panes;
// a shell is created only when requested through the terminal action. Workspace dedup/reconnect mirrors connectAsset.
export async function connectDevice(
  device: { id: string; name: string },
  options?: ConnectAssetOptions,
): Promise<ConnectOutcome> {
  const epoch = useUi.getState().workspaceRuntimeEpoch;
  const assetId = deviceAssetId(device.id);
  const key = inflightAssetKey(assetId, epoch, options);
  const inflight = inflightConnects.get(key);
  if (inflight) return inflight;
  const context = captureConnectionAttempt();
  const promise = runConnectDevice(device, options, epoch).finally(() => {
    if (inflightConnects.get(key) === promise) inflightConnects.delete(key);
    setAssetConnecting(assetId, false, epoch);
  });
  inflightConnects.set(key, promise);
  setAssetConnecting(assetId, true, epoch);
  const outcome = await promise;
  if (currentConnectionEpoch(epoch)) {
    settleAssetConnectionOutcome(
      context,
      { id: assetId, name: device.name, kind: "device" },
      outcome,
    );
  }
  return outcome;
}

function activateDeviceWorkspace(workspaceId: string, options?: ConnectAssetOptions): void {
  if (options?.preserveUserFocus) return;
  useUi.setState((state) => ({
    activeWorkspaceId: workspaceId,
    connectFocusRevision: state.connectFocusRevision + 1,
  }));
}

async function runConnectDevice(
  device: { id: string; name: string },
  options?: ConnectAssetOptions,
  epoch = useUi.getState().workspaceRuntimeEpoch,
): Promise<ConnectOutcome> {
  if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
  const { pushToast } = useUi.getState();
  const assetId = deviceAssetId(device.id);

  const existing = useUi.getState().workspaces.find((w) => w.assetId === assetId);
  if (existing?.restorePending) {
    const outcome = await reconnectRestoredWorkspace(existing.id);
    if (outcome.ok && currentConnectionEpoch(epoch)) activateDeviceWorkspace(existing.id, options);
    return outcome;
  }
  if (existing) {
    const session = useUi.getState().sessions.find((s) => s.id === existing.sessionId);
    const live = session !== undefined && LIVE_SESSION_STATUSES.has(session.status);
    if (live) {
      activateDeviceWorkspace(existing.id, options);
      return { ok: true };
    }
    if (session) {
      try {
        const fresh = await reconnectSessionAndWait(session);
        if (!currentConnectionEpoch(epoch)) return fresh ? discardStaleSession(fresh) : { ok: false, canceled: true };
        if (!fresh) {
          pushToast("info", t("Connection canceled"));
          return { ok: false, canceled: true };
        }
        const { sessions, setSessions } = useUi.getState();
        setSessions([...sessions.filter((s) => s.id !== fresh.id), fresh]);
        activateDeviceWorkspace(existing.id, options);
        return { ok: true };
      } catch (error) {
        if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
        if ((error as { code?: string } | null)?.code !== "not_found") {
          const message = describeError(error);
          pushToast("error", t("Connection failed: {message}", { message }));
          return { ok: false, error: message };
        }
        await dropGoneSession(session.id, error, () => currentConnectionEpoch(epoch));
        if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
      }
    }
  }

  try {
    const info = await sessionApi.connectDevice(device.id, device.name);
    if (!currentConnectionEpoch(epoch)) return discardStaleSession(info);
    await openConnectedAssetSession(info, { id: assetId, name: device.name, kind: "device" }, options);
    if (existing) activateDeviceWorkspace(existing.id, options);
    return { ok: true };
  } catch (e) {
    if (!currentConnectionEpoch(epoch)) return { ok: false, canceled: true };
    const err = e as { message?: string };
    const message = err.message || describeError(e);
    if (!options?.silent) pushToast("error", message);
    return { ok: false, error: message };
  }
}

// reconnectDeadHost establishes a fresh session for a workspace whose session was deleted on the server (the
// dead-session reconnect of the file panels and the terminal dead-tab overlay). A device workspace's assetId is the
// pseudo device/<deviceId> with no asset table record, so it reconnects through the same fleet device connect as the
// original open. Quick connections retain their non-secret target and request fresh credentials.
export async function reconnectDeadHost(
  ws: Pick<Workspace, "assetId" | "assetKind" | "title" | "quickTarget" | "deletedTarget">,
  options?: { isCurrent?: () => boolean; automatic?: boolean; superseded?: () => boolean },
): Promise<SessionInfo | null> {
  const automatic = options?.automatic ?? false;
  const epoch = useUi.getState().workspaceRuntimeEpoch;
  const context = captureConnectionAttempt();
  const isCurrent = () => currentConnectionEpoch(epoch) && (options?.isCurrent?.() ?? true);
  const finish = async (pending: Promise<SessionInfo | null>): Promise<SessionInfo | null> => {
    try {
      const session = await pending;
      if (isCurrent()) {
        if (session) settleWorkspaceConnectionOutcome(context, ws, { ok: true });
        return session;
      }
      // The attempt that replaced this one gets the same session from the backend.
      if (session && !options?.superseded?.()) await discardStaleSession(session);
      return null;
    } catch (error) {
      if (!isCurrent()) return null;
      settleWorkspaceConnectionOutcome(context, ws, { ok: false, error: describeError(error) });
      throw error;
    }
  };
  if (!isCurrent()) return null;
  if (ws.deletedTarget) throw ownError(t("The asset for \"{title}\" has been deleted; choose another asset or close the workspace", { title: ws.title }));
  if (ws.assetKind === "device" && ws.assetId) {
    return finish(sessionApi.connectDevice(ws.assetId.slice("device/".length), ws.title));
  }
  if (ws.assetId) return finish(connectWithHostKeyConfirm(() => sessionApi.connect(ws.assetId as string, automatic), isCurrent));
  // A quick connection has no record of its own, and its jump host may have changed since: it waits for the user.
  if (ws.quickTarget && automatic) throw ownError(t("Reconnect \"{title}\" by hand", { title: ws.title }));
  if (ws.quickTarget) {
    const target = ws.quickTarget;
    const password = target.authKind === "password"
      ? await promptQuickConnectPassword(formatQuickConnectTarget(target))
      : "";
    if (!isCurrent()) return null;
    if (password === null) return null;
    if (target.authKind === "password" && !password) throw ownError(t("This quick connection needs the password entered again"));
    return finish(connectWithHostKeyConfirm(() => sessionApi.connectQuick({
      host: target.host,
      port: target.port,
      ...(target.username ? { username: target.username } : {}),
      authKind: target.authKind,
      ...(password ? { password } : {}),
      ...(target.authKind === "key" && target.keyPath ? { keyPath: target.keyPath } : {}),
      ...(target.certPath ? { certPath: target.certPath } : {}),
      ...(target.agentSocket ? { agentSocket: target.agentSocket } : {}),
      ...(target.forwardAgent ? { forwardAgent: true } : {}),
      ...(target.proxyCommand ? { proxyCommand: target.proxyCommand } : {}),
      ...(target.jumpAssetId ? { jumpAssetId: target.jumpAssetId } : {}),
    }), isCurrent));
  }
  if (ws.assetKind === "local") return finish(sessionApi.connectLocal(automatic));
  throw ownError(t("\"{title}\" has no recoverable host target; reconnect from the asset tree", { title: ws.title }));
}
