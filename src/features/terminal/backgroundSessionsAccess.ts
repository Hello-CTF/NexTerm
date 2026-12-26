import { useLayoutEffect, useMemo, useSyncExternalStore } from "react";
import { sessionApi, terminalApi, type LiveTabInfo, type SessionAttentionState, type SessionInfo } from "../../ipc/commands";
import type { AggregateHost, AggregateHostStatus, AttentionEvent } from "../../ipc/generated/types";
import { toAwareness } from "../../app/sessionAwarenessStore";
import { startPolling } from "../../app/usePolling";
import {
  connectDevice,
  deviceAssetId,
  findTab,
  nextTabId,
  sanitizeRemoteTabTitle,
  useUi,
  type ConnectAssetOptions,
  type Workspace,
} from "../../app/store";
import type { AggregateRow } from "../../app/sessionAggregate";
import { hideMobileHome } from "../../app/shell/mobileHome";
import { describeError } from "../../ui/errorText";
import { getLocalHelperStatus, localDurableEnabled, useLocalHelperStatus } from "./localHelperStatus";
import { t as tr } from "../../i18n";

export const COUNT_REFRESH_MS = 20_000;
const DISCONNECTED_RESYNC_MIN_GAP_MS = 5_000;
let lastDisconnectedResyncAt = Number.NEGATIVE_INFINITY;

function isDisconnectedError(err: unknown): boolean {
  if (!err) return false;
  if (typeof err === "object" && (err as { code?: unknown }).code === "disconnected") return true;
  return String(err).toLowerCase().includes("disconnected");
}

export function resetDisconnectedResyncForTest(): void {
  lastDisconnectedResyncAt = Number.NEGATIVE_INFINITY;
}

export type BackgroundTab = Omit<LiveTabInfo, "lastOutputMsAgo"> & {
  lastOutputMsAgo?: number;
  remote?: boolean;
  // A client is attached to the helper session right now, so it has no detach time.
  attachedElsewhere?: boolean;
  detachedMsAgo?: number;
  // When this device received the listing; ages are relative to it.
  fetchedAt?: number;
  // The times come from the host's clock without ages, so they are shown as host time.
  hostClock?: boolean;
  // createdAt is the helper's creation time, on the host's clock.
  createdOnHost?: boolean;
  // The row comes from the cross-host listing: its host has no session here that was listed directly, such as a
  // device reached through the server. Taking it over goes through this host.
  aggregateHost?: AggregateHost;
  // From the cross-host listing: the finished command's exit code.
  exitCode?: number | null;
};

export interface KnownDurableTab {
  id: string;
  title?: string;
}

type DurableList = Awaited<ReturnType<typeof terminalApi.listDurable>>;
type VerifiedQuickSessions = Record<string, string>;

export function durableHostKey(kind: string, assetId?: string, quickTargetId?: string): string | null {
  if (kind !== "ssh" && kind !== "device") return null;
  const target = assetId || (kind === "ssh" ? quickTargetId : undefined);
  return target ? JSON.stringify([kind, target]) : null;
}

export function workspaceHostKey(workspace: Workspace): string | null {
  return durableHostKey(workspace.assetKind ?? "", workspace.assetId, workspace.quickTarget?.id);
}

export function workspaceSessionMatches(
  workspace: Workspace,
  session: { id: string; assetId: string | null; kind: string },
  verifiedQuickSessions: VerifiedQuickSessions,
): boolean {
  if (session.kind !== workspace.assetKind) return false;
  if (workspace.assetId) return session.assetId === workspace.assetId;
  const key = workspaceHostKey(workspace);
  return Boolean(key && workspace.quickTarget && !session.assetId &&
    (workspace.sessionId === session.id || verifiedQuickSessions[key] === session.id));
}

export function backgroundTabKey(tab: Pick<BackgroundTab, "sessionId" | "tabId">): string {
  return JSON.stringify([tab.sessionId, tab.tabId]);
}

// Short, stable fallback name: the tail of a tab ID is its random part.
function shortTabId(tabId: string): string {
  const compact = tabId.replace(/[^0-9a-z]/gi, "");
  return (compact || tabId).slice(-6);
}

// The tab strip's rule: the custom title when there is one, otherwise the program's window title; either is
// sanitized the way the strip shows it. A helper listing carries only the custom title as `title`, so the window
// title it reports separately names a session nobody renamed. A taken-over tab opens under this same name.
export function backgroundTabName(tab: Pick<BackgroundTab, "tabId" | "title" | "windowTitle">): string {
  return sanitizeRemoteTabTitle(tab.title ?? "") || sanitizeRemoteTabTitle(tab.windowTitle ?? "") || tr("Terminal {value}", { value: shortTabId(tab.tabId) });
}

// backgroundWindowTitle is the program's window title shown under a name it does not already match, so a renamed
// session can still be found by what it is running.
export function backgroundWindowTitle(tab: Pick<BackgroundTab, "tabId" | "title" | "windowTitle">): string {
  const window = sanitizeRemoteTabTitle(tab.windowTitle ?? "");
  return window && window !== backgroundTabName(tab) ? window : "";
}

export interface HostGate {
  remoteOwner: boolean;
  identityMismatch: boolean;
  needsReconnect: boolean;
}

// resolveHostGate decides whether the owning workspace can currently be queried for background terminals.
export function resolveHostGate(
  owner: Workspace | undefined,
  hostSession: SessionInfo | undefined,
  verified: VerifiedQuickSessions,
): HostGate {
  const remoteOwner =
    owner?.kind === "session" &&
    (owner.assetKind === "ssh" || owner.assetKind === "device") &&
    Boolean(owner.assetId || owner.quickTarget);
  const identityMismatch = remoteOwner && Boolean(owner && hostSession && !workspaceSessionMatches(owner, hostSession, verified));
  const needsReconnect = remoteOwner && (!hostSession || identityMismatch || hostSession.status !== "connected");
  return { remoteOwner, identityMismatch, needsReconnect };
}

export interface BackgroundScope {
  sessions: SessionInfo[];
  workspaces: Workspace[];
  verified: VerifiedQuickSessions;
  // localDurable is set when local terminals run in the local helper, so they are listed from it.
  localDurable?: boolean;
}

// backgroundTargets lists the connected SSH/device sessions (and local sessions when a local helper runs)
// whose durable terminals belong to the selected host.
export function backgroundTargets(
  scope: BackgroundScope,
  opts: { showAll: boolean; hostSessionId: string | null; owner?: Workspace; remoteOwner: boolean },
): SessionInfo[] {
  return scope.sessions.filter((session) =>
    (opts.showAll || session.id === opts.hostSessionId) &&
    (!opts.remoteOwner || opts.showAll || (opts.owner && workspaceSessionMatches(opts.owner, session, scope.verified))) &&
    session.status === "connected" &&
    (session.kind === "ssh" || session.kind === "device" || (scope.localDurable === true && session.kind === "local")) &&
    (Boolean(session.assetId) || scope.workspaces.some((workspace) =>
      workspace.kind === "session" && workspace.sessionId === session.id &&
      workspaceSessionMatches(workspace, session, scope.verified))),
  );
}

export function hostKeyForSession(scope: BackgroundScope, session: SessionInfo): string | null {
  const matching = scope.workspaces.find((workspace) =>
    workspace.kind === "session" && workspace.sessionId === session.id && workspaceSessionMatches(workspace, session, scope.verified));
  return matching ? workspaceHostKey(matching) : durableHostKey(session.kind, session.assetId ?? undefined);
}

export function openTerminalTabIds(workspaces: Workspace[]): Set<string> {
  const ids = new Set<string>();
  for (const workspace of workspaces) {
    for (const pane of workspace.panes) {
      for (const tab of pane.tabs) {
        if (tab.kind === "terminal" && tab.tabId) ids.add(tab.tabId);
      }
    }
  }
  return ids;
}

export interface CollectedBackgroundTabs {
  list: BackgroundTab[];
  knownTabsByHost: Map<string, Map<string, KnownDurableTab>>;
  incompleteHosts: Set<string>;
  failedRemote: { session: SessionInfo; reason: unknown }[];
  // The sessions listed directly and every tab this app holds: the cross-host listing adds only what they miss.
  listedSessionIds: Set<string>;
  coveredTabIds: Set<string>;
}

// collectBackgroundTabs is the single place that decides which terminals are takeable. Both the page and the
// activity-bar badge go through it, so their numbers cannot drift apart.
export function collectBackgroundTabs(
  scope: BackgroundScope,
  input: {
    live: LiveTabInfo[] | null;
    // fetchedAt is when that listing arrived on this device's clock; ages in it are relative to it.
    remote: { session: SessionInfo; tabs: DurableList | null; reason?: unknown; fetchedAt?: number }[];
    openTabIds: Set<string>;
    // When the live listing arrived on this device's clock; defaults to now.
    liveFetchedAt?: number;
  },
): CollectedBackgroundTabs {
  const collectedAt = Date.now();
  const liveFetchedAt = input.liveFetchedAt ?? collectedAt;
  const list: BackgroundTab[] = [];
  const known = new Set<string>();
  const knownTabsByHost = new Map<string, Map<string, KnownDurableTab>>();
  const incompleteHosts = new Set<string>();
  const failedRemote: { session: SessionInfo; reason: unknown }[] = [];
  const keyForTab = (sessionId: string, tabId: string) => {
    const session = scope.sessions.find((item) => item.id === sessionId && item.status === "connected");
    const hostKey = session ? hostKeyForSession(scope, session) : null;
    return hostKey ? JSON.stringify([hostKey, tabId]) : backgroundTabKey({ sessionId, tabId });
  };
  // A durable tab this app still holds is listed live; the helper's listing adds what only it knows.
  const liveRows = new Map<string, BackgroundTab>();
  for (const tab of input.live ?? []) {
    if (tab.exited || input.openTabIds.has(tab.tabId)) continue;
    const key = keyForTab(tab.sessionId, tab.tabId);
    if (known.has(key)) continue;
    known.add(key);
    if (tab.subscribers === 0) {
      const row: BackgroundTab = { ...tab, fetchedAt: liveFetchedAt };
      // The backend leaves a zero age out; the live listing always sends one with a detach time.
      if (row.detachedAt) row.detachedMsAgo ??= 0;
      liveRows.set(key, row);
      list.push(row);
    }
  }
  for (const { session, tabs, reason, fetchedAt = collectedAt } of input.remote) {
    const hostKey = hostKeyForSession(scope, session);
    if (tabs === null) {
      if (hostKey) incompleteHosts.add(hostKey);
      failedRemote.push({ session, reason });
      continue;
    }
    if (hostKey) {
      const knownTabs = knownTabsByHost.get(hostKey) ?? new Map<string, KnownDurableTab>();
      for (const tab of tabs) {
        if (!tab.dead) knownTabs.set(tab.id, { id: tab.id, title: tab.title });
      }
      knownTabsByHost.set(hostKey, knownTabs);
    }
    for (const tab of tabs) {
      if (tab.dead || input.openTabIds.has(tab.id)) continue;
      const key = hostKey ? JSON.stringify([hostKey, tab.id]) : backgroundTabKey({ sessionId: session.id, tabId: tab.id });
      const live = liveRows.get(key);
      if (live) {
        live.state ??= tab.state;
        live.windowTitle ||= tab.windowTitle;
        // The helper created the session; this app may only have reattached to it.
        if (tab.createdAt > 0) {
          live.createdAt = tab.createdAt;
          live.createdOnHost = true;
        }
      }
      if (known.has(key)) continue;
      known.add(key);
      list.push({
        tabId: tab.id,
        sessionId: session.id,
        sessionName: session.name,
        sessionKind: session.kind,
        cols: tab.cols,
        rows: tab.rows,
        sizeOwner: null,
        subscribers: 0,
        viewers: 0,
        exited: false,
        title: tab.title,
        // A durable descriptor title is the canonical custom title.
        titleCustom: tab.title ? true : undefined,
        windowTitle: tab.windowTitle,
        remote: true,
        durable: true,
        createdAt: tab.createdAt > 0 ? tab.createdAt : undefined,
        createdOnHost: true,
        state: tab.state,
        fetchedAt,
        ...(tab.activity
          ? {
              // Zero means no output yet; a null detach time means a client is attached.
              lastOutputAt: tab.activity.lastOutputAt ?? 0,
              lastOutputMsAgo: tab.activity.lastOutputMsAgo,
              detachedAt: tab.activity.detachedAt ?? undefined,
              detachedMsAgo: tab.activity.detachedMsAgo,
              attachedElsewhere: tab.activity.attached || undefined,
            }
          : {}),
      });
    }
  }
  const listedSessionIds = new Set(input.remote.map(({ session }) => session.id));
  const coveredTabIds = new Set([...list.map((tab) => tab.tabId), ...(input.live ?? []).map((tab) => tab.tabId)]);
  return { list, knownTabsByHost, incompleteHosts, failedRemote, listedSessionIds, coveredTabIds };
}

// aggregateBackgroundTabs turns the cross-host listing into rows for the hosts the direct listing did not cover, such
// as a device reached only through the server. A tab open here, held by this app or already listed is left out.
export function aggregateBackgroundTabs(
  aggregate: readonly AggregateRow[],
  covered: { listedSessionIds: ReadonlySet<string>; coveredTabIds: ReadonlySet<string>; openTabIds: ReadonlySet<string> },
): BackgroundTab[] {
  const rows: BackgroundTab[] = [];
  const seen = new Set<string>();
  for (const { session: item, host } of aggregate) {
    if (item.dead || covered.openTabIds.has(item.tabId) || covered.coveredTabIds.has(item.tabId) || seen.has(item.tabId)) continue;
    if (host.sessionId && covered.listedSessionIds.has(host.sessionId)) continue;
    seen.add(item.tabId);
    rows.push({
      tabId: item.tabId,
      sessionId: host.sessionId ?? "",
      sessionName: host.name,
      sessionKind: host.kind,
      cols: item.cols,
      rows: item.rows,
      sizeOwner: null,
      subscribers: 0,
      viewers: 0,
      exited: false,
      title: item.title,
      titleCustom: item.title ? true : undefined,
      windowTitle: item.windowTitle,
      remote: true,
      durable: true,
      createdAt: item.createdAt || undefined,
      createdOnHost: true,
      state: attentionStateOf(item.attention),
      fetchedAt: host.fetchedAt || Date.now(),
      lastOutputAt: item.lastOutputAt ?? 0,
      detachedAt: item.detachedAt || undefined,
      hostClock: true,
      attachedElsewhere: item.attached || undefined,
      aggregateHost: host,
      exitCode: item.attention.exitCode ?? item.exitCode,
    });
  }
  return rows;
}

const ATTENTION_STATES: ReadonlySet<string> = new Set(["running", "needs_me", "just_finished", "idle", "exited"]);

// attentionStateOf reads a listed session's state through the awareness boundary, so a guessed state is never kept.
function attentionStateOf(attention: AttentionEvent): SessionAttentionState | undefined {
  const state = toAwareness(attention).state;
  return ATTENTION_STATES.has(state) ? (state as SessionAttentionState) : undefined;
}

export interface BackgroundListing {
  collected: CollectedBackgroundTabs;
  // liveFailed is set when this app's own live listing failed; liveError is its reason.
  liveFailed: boolean;
  liveError?: unknown;
}

// listBackgroundTabs fetches the live listing and the durable listing of every target host, then collects the
// takeable terminals. The page, the activity-bar badge and the jump palette all list through it.
export async function listBackgroundTabs(
  scope: BackgroundScope,
  targets: SessionInfo[],
  openTabIds: Set<string>,
): Promise<BackgroundListing> {
  // Each listing keeps its own arrival time: its ages count from when it answered, not from the slowest one.
  // Requests start synchronously; one that throws counts as a failed listing.
  const received = <T,>(request: () => Promise<T>) => {
    try {
      return request().then((value) => ({ value, at: Date.now() }));
    } catch (error) {
      return Promise.reject(error);
    }
  };
  const [live, ...remote] = await Promise.allSettled([
    received(() => terminalApi.listLive()),
    ...targets.map((session) => received(() => terminalApi.listDurable(session.id))),
  ]);
  const collected = collectBackgroundTabs(scope, {
    live: live.status === "fulfilled" ? (live.value.value as LiveTabInfo[]) : null,
    liveFetchedAt: live.status === "fulfilled" ? live.value.at : undefined,
    remote: targets.map((session, index) => {
      const result = remote[index];
      return {
        session,
        tabs: result.status === "fulfilled" ? (result.value.value as DurableList) : null,
        reason: result.status === "rejected" ? result.reason : undefined,
        fetchedAt: result.status === "fulfilled" ? result.value.at : undefined,
      };
    }),
    openTabIds,
  });
  return live.status === "rejected"
    ? { collected, liveFailed: true, liveError: live.reason }
    : { collected, liveFailed: false };
}

export type TakeOverResult =
  | { ok: true; sessionName: string }
  | { ok: false; canceled: true }
  | { ok: false; error: string };

// takeOverBackgroundTab opens a background terminal as a tab of its host workspace. guard may throw to refuse a
// host that no longer belongs to the caller; isCurrent lets the caller drop a result it no longer wants. A
// workspace runtime reset during the session refresh always cancels.
export async function takeOverBackgroundTab(
  info: BackgroundTab,
  opts: { guard?: (session: SessionInfo) => void; isCurrent?: () => boolean } = {},
): Promise<TakeOverResult> {
  const epoch = useUi.getState().workspaceRuntimeEpoch;
  const current = () => useUi.getState().workspaceRuntimeEpoch === epoch && (opts.isCurrent?.() ?? true);
  try {
    const list = await sessionApi.list();
    if (!current()) return { ok: false, canceled: true };
    const session = list.find((item) => item.id === info.sessionId);
    if (!session || session.status !== "connected") {
      throw new Error(tr("The host is not connected. Reconnect before taking over"));
    }
    opts.guard?.(session);
    const st = useUi.getState();
    st.setSessions(list);
    st.addTab({
      id: nextTabId(`term-${info.sessionId}`),
      kind: "terminal",
      // The name the background list showed, never the host's: the attach then reports the backend's title.
      title: backgroundTabName(info),
      // Only the backend's own decision time may lock the title; a listing without one
      // (a durable descriptor) leaves it unlocked until the attach reports the time.
      ...(info.title && info.titleCustom && info.titleChangedAt
        ? { renamedByUser: true, customTitleAt: info.titleChangedAt }
        : {}),
      sessionId: info.sessionId,
      tabId: info.tabId,
      closable: true,
    });
    hideMobileHome();
    return { ok: true, sessionName: session.name };
  } catch (e) {
    if (!current()) return { ok: false, canceled: true };
    return { ok: false, error: describeError(e) };
  }
}

export interface ReattachOutcome {
  taken: number;
  failed: number;
  // Terminals left alone because their host is not connected: nothing failed, they are taken back after it is.
  waiting: number;
  // The first failure reason, for a toast.
  error?: string;
}

// A host that just reconnected may not list a running terminal yet; one miss is asked again after this delay.
export const REATTACH_RELIST_DELAY_MS = 1500;

type DurableListing = Awaited<ReturnType<typeof terminalApi.listDurable>>;

// reattachLostTabs takes the open durable tabs that lost their attachment (tab ids of the store) back over: the
// host's durable listing confirms each process still runs, the stale tab is closed by detaching (never killing),
// and the same terminal is opened again through the background-session takeover. Only a listing that reports the
// terminal dead marks it lost: a terminal the host does not list (even after asking again) is left as it is, since
// a helper still starting lists nothing. Tabs of a host that is not connected wait and count as waiting.
export async function reattachLostTabs(storeTabIds: string[]): Promise<ReattachOutcome> {
  const outcome: ReattachOutcome = { taken: 0, failed: 0, waiting: 0 };
  const fail = (message: string) => {
    outcome.failed += 1;
    outcome.error ??= message;
  };
  const targets = storeTabIds
    .map((id) => findTab(id)?.tab)
    .filter((tab): tab is NonNullable<typeof tab> => Boolean(tab?.tabId && tab.sessionId));
  const listings = new Map<string, DurableListing | Error | null>();
  const list = async (sessionId: string): Promise<DurableListing | Error> => {
    try {
      return await terminalApi.listDurable(sessionId);
    } catch (e) {
      return new Error(describeError(e));
    }
  };
  for (const sessionId of new Set(targets.map((tab) => tab.sessionId as string))) {
    const session = useUi.getState().sessions.find((item) => item.id === sessionId);
    if (!session || session.status !== "connected") {
      listings.set(sessionId, null);
      continue;
    }
    let listing = await list(sessionId);
    const missing = (current: DurableListing | Error) =>
      !(current instanceof Error) && targets.some((tab) => tab.sessionId === sessionId && !current.some((item) => item.id === tab.tabId));
    if (missing(listing)) {
      await new Promise((resolve) => setTimeout(resolve, REATTACH_RELIST_DELAY_MS));
      listing = await list(sessionId);
    }
    listings.set(sessionId, listing);
  }
  for (const tab of targets) {
    const listing = listings.get(tab.sessionId as string);
    if (listing === null || listing === undefined) {
      outcome.waiting += 1;
      continue;
    }
    if (listing instanceof Error) {
      fail(listing.message);
      continue;
    }
    const descriptor = listing.find((item) => item.id === tab.tabId);
    if (descriptor?.dead) {
      useUi.getState().updateTab(tab.id, { durableLost: true });
      fail(tr("This terminal's process has ended on the host"));
      continue;
    }
    if (!descriptor) {
      fail(tr("The host does not list this terminal yet; try again later"));
      continue;
    }
    const session = useUi.getState().sessions.find((item) => item.id === tab.sessionId);
    if (!(await useUi.getState().closeTab(tab.id, "detach", true))) {
      fail(tr("Cannot close the old terminal tab"));
      continue;
    }
    const result = await takeOverBackgroundTab({
      tabId: tab.tabId as string,
      sessionId: tab.sessionId as string,
      sessionName: session?.name ?? "",
      sessionKind: session?.kind ?? "",
      cols: descriptor.cols,
      rows: descriptor.rows,
      sizeOwner: null,
      subscribers: 0,
      viewers: 0,
      exited: false,
      title: tab.title,
    });
    if (result.ok) outcome.taken += 1;
    else fail("canceled" in result ? tr("Take over canceled") : result.error);
  }
  return outcome;
}

// aggregateHostSession finds this client's connected session to a host from the cross-host listing: the session the
// listing names, the device's session, or for the local helper a connected local session. It never connects.
export function aggregateHostSession(host: AggregateHost, sessions: readonly SessionInfo[]): SessionInfo | undefined {
  const byId = host.sessionId ? sessions.find((item) => item.id === host.sessionId) : undefined;
  if (byId?.status === "connected") return byId;
  const assetId = host.deviceId ? deviceAssetId(host.deviceId) : undefined;
  if (assetId) return sessions.find((item) => item.assetId === assetId && item.status === "connected");
  if (host.kind === "local") return sessions.find((item) => item.kind === "local" && item.status === "connected");
  return undefined;
}

// AggregateTerminatePath is how a session known from the cross-host listing can be ended: through a connection this
// client already holds to its host (the local helper through this device's local session, opened without any network
// connection), after opening the device's workspace (the confirmation says so), or not until the user connects the
// host. An SSH host is never dialed for it.
export type AggregateTerminatePath = "direct" | "connect_device" | null;

export function aggregateTerminatePath(host: AggregateHost, sessions: readonly SessionInfo[]): AggregateTerminatePath {
  if (aggregateHostSession(host, sessions) || host.kind === "local") return "direct";
  return host.deviceId ? "connect_device" : null;
}

type AggregateConnection = { ok: true; session: SessionInfo } | { ok: false; canceled: true } | { ok: false; error: string };

// aggregateConnection finds or opens the connection to a listed host. With allowDevice false it never opens a device's
// workspace; deviceOptions are passed to that open.
async function aggregateConnection(
  host: AggregateHost,
  opts: { allowDevice?: boolean; deviceOptions?: ConnectAssetOptions } = {},
): Promise<AggregateConnection> {
  const { allowDevice = true, deviceOptions } = opts;
  let session = aggregateHostSession(host, useUi.getState().sessions);
  if (!session && host.kind === "local") {
    // The local helper's sessions are reached through this device's local session.
    try {
      const local = await sessionApi.connectLocal();
      const st = useUi.getState();
      st.setSessions([...st.sessions.filter((item) => item.id !== local.id), local]);
      session = local.status === "connected" ? local : undefined;
    } catch (e) {
      return { ok: false, error: describeError(e) };
    }
  }
  if (!session && host.deviceId && allowDevice) {
    const outcome = await connectDevice({ id: host.deviceId, name: host.name }, deviceOptions);
    if (!outcome.ok) return outcome.canceled ? { ok: false, canceled: true } : { ok: false, error: outcome.error ?? tr("Cannot connect to the device") };
    session = aggregateHostSession(host, useUi.getState().sessions);
  }
  if (!session) return { ok: false, error: tr("The host is not connected. Open it from the asset tree first") };
  return { ok: true, session };
}

// takeOverAggregateSession opens a session known from the cross-host listing as a tab: through its host's connected
// session, or, for a device no workspace here holds, after opening the device's workspace. title is the listed custom
// title and windowTitle the program's window title the listing reported, which name the tab like the list does.
export async function takeOverAggregateSession(
  host: AggregateHost,
  tabId: string,
  title?: string,
  windowTitle?: string,
): Promise<TakeOverResult> {
  const connection = await aggregateConnection(host);
  if (!connection.ok) return connection;
  const { session } = connection;
  return takeOverBackgroundTab({
    tabId, sessionId: session.id, sessionName: session.name, sessionKind: session.kind,
    cols: 0, rows: 0, sizeOwner: null, subscribers: 0, viewers: 0, exited: false, title, windowTitle,
  });
}

export type TerminateResult = { ok: true } | { ok: false; canceled: true } | { ok: false; error: string };

// terminateAggregateSession ends a session known from the cross-host listing through its host's connection, opening
// the device's workspace first when that is the only way. The caller confirms with the user first. The process ends.
// confirmed is the path the user agreed to: a "direct" confirmation never opens a device's workspace, so a connection
// lost in the meantime ends nothing. Opening the device keeps the user where they are and reports failures here only.
export async function terminateAggregateSession(
  host: AggregateHost,
  tabId: string,
  confirmed: Exclude<AggregateTerminatePath, null>,
): Promise<TerminateResult> {
  try {
    const connection = await aggregateConnection(host, {
      allowDevice: confirmed === "connect_device",
      deviceOptions: { preserveUserFocus: true, silent: true },
    });
    if (!connection.ok) return connection;
    await terminalApi.closeTab(tabId, "kill", connection.session.id);
    return { ok: true };
  } catch (error) {
    return { ok: false, error: describeError(error) };
  }
}

// unknownHostText says why a host's sessions are unknown right now, for a host the cross-host listing reports offline
// or failed. A host whose helper is not running is only listed once a terminal there starts it.
export function unknownHostText(status: Pick<AggregateHostStatus, "status" | "error" | "errorCode">): string {
  if (status.errorCode === "helper_not_ready") return tr("Session status unknown: the persistent terminal component is not running; open a terminal on this host to show it");
  if (status.status === "offline") return tr("Not connected; session status unknown");
  return status.error ? tr("Cannot read; session status unknown: {error}", { error: status.error }) : tr("Cannot read; session status unknown");
}

export interface BackgroundHostGroup {
  key: string;
  name: string;
  // The host's listing status from the cross-host listing, when it lists the host.
  status?: AggregateHostStatus;
  tabs: BackgroundTab[];
}

// backgroundHostKey is the cross-host listing's key for a row's host when the listing names it, otherwise a key of
// the row's own session.
function backgroundHostKey(tab: BackgroundTab, hosts: ReadonlyMap<string, AggregateHostStatus>): string {
  if (tab.aggregateHost) return tab.aggregateHost.key;
  for (const host of hosts.values()) {
    if (host.sessionId && host.sessionId === tab.sessionId) return host.key;
  }
  if (tab.sessionKind === "local" && hosts.has("local")) return "local";
  return `session:${tab.sessionId}`;
}

// groupBackgroundTabs groups the all-hosts list by host, in the cross-host listing's host order and then in the
// order rows first appear. A host the listing reports offline, failed or still answering gets a group without rows,
// so the user sees that its sessions are unknown rather than absent.
export function groupBackgroundTabs(
  tabs: readonly BackgroundTab[],
  hosts: ReadonlyMap<string, AggregateHostStatus>,
): BackgroundHostGroup[] {
  const groups = new Map<string, BackgroundHostGroup>();
  for (const [key, status] of hosts) {
    if (status.status !== "ok") groups.set(key, { key, name: status.name, status, tabs: [] });
  }
  for (const tab of tabs) {
    const key = backgroundHostKey(tab, hosts);
    let group = groups.get(key);
    if (!group) {
      group = { key, name: tab.aggregateHost?.name ?? tab.sessionName, status: hosts.get(key), tabs: [] };
      groups.set(key, group);
    }
    group.tabs.push(tab);
  }
  const order = [...hosts.keys()];
  const rank = (key: string) => {
    const index = order.indexOf(key);
    return index < 0 ? order.length : index;
  };
  // Array.prototype.sort is stable, so hosts the listing does not name keep their first-seen order.
  return [...groups.values()].sort((a, b) => rank(a.key) - rank(b.key));
}

// visibleBackgroundTabs narrows collected terminals to the selected host (or, for the all-hosts view, to
// every reachable host). Local terminals only appear when the local workspace itself is selected.
export function visibleBackgroundTabs(
  all: BackgroundTab[],
  scope: BackgroundScope,
  opts: { hostSessionId: string | null; showAll: boolean; blocked: boolean },
): BackgroundTab[] {
  if (opts.hostSessionId && !opts.blocked) return all.filter((t) => t.sessionId === opts.hostSessionId);
  if (!opts.showAll) return [];
  return all.filter((tab) => {
    // The cross-host listing only names hosts of this account.
    if (tab.aggregateHost) return true;
    if (tab.sessionKind !== "ssh" && tab.sessionKind !== "device") return true;
    const session = scope.sessions.find((candidate) => candidate.id === tab.sessionId);
    if (!session || session.status !== "connected") return false;
    return Boolean(session.assetId || scope.workspaces.some((workspace) =>
      workspace.sessionId === session.id && workspaceSessionMatches(workspace, session, scope.verified)));
  });
}


const observedRetainableSessions = new Set<string>();
const listeners = new Set<() => void>();

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function useBackgroundSessionsAccess(workspace: Workspace | null | undefined): boolean {
  const accountEpoch = useUi((state) => state.accountEpoch);
  const runtimeEpoch = useUi((state) => state.workspaceRuntimeEpoch);
  const kind = useUi((state) => state.sessions.find((session) => session.id === workspace?.sessionId)?.kind) ?? workspace?.assetKind;
  const key = `${accountEpoch}:${runtimeEpoch}:${workspace?.sessionId ?? ""}`;
  const observed = useSyncExternalStore(subscribe, () => observedRetainableSessions.has(key));
  const localHelper = useLocalHelperStatus(kind === "local");
  const tabs = workspace?.panes.flatMap((pane) => pane.tabs) ?? [];
  const retainable = tabs.some((tab) => tab.kind === "terminal" && tab.retainable === true);

  useLayoutEffect(() => {
    if (!workspace?.sessionId || !retainable || observedRetainableSessions.has(key)) return;
    observedRetainableSessions.add(key);
    for (const listener of listeners) listener();
  }, [key, retainable, workspace?.sessionId]);

  if (workspace?.kind !== "session" || !workspace.sessionId) return false;
  // Hosts that support durable terminals keep the entry even when every open tab is regular:
  // durable sessions created earlier may still be running there.
  if (kind === "ssh" || kind === "device") return true;
  // Local terminals of an earlier app run may still be running in the local helper.
  if (kind === "local" && localDurableEnabled(localHelper)) return true;
  return observed || retainable || tabs.some((tab) => tab.kind === "background");
}

interface HostListingSnapshot {
  live: LiveTabInfo[] | null;
  liveFetchedAt?: number;
  remote: { session: SessionInfo; tabs: DurableList | null; reason?: unknown; fetchedAt?: number }[];
  liveFailed: boolean;
  liveError?: unknown;
  targetCount: number;
  loaded: boolean;
}

interface HostListingEntry {
  snapshot: HostListingSnapshot;
  listeners: Set<() => void>;
  stop: (() => void) | null;
}

// Every reader of one host's background listing (the rail badge, the empty-pane list) shares a single poll per host.
// The entry lives only while subscribed, stops while document.hidden, and each reader filters with its own open tabs.
const hostListingEntries = new Map<string, HostListingEntry>();

function fetchHostListingEntry(key: string, sessionId: string, entry: HostListingEntry): void {
  const st = useUi.getState();
  const hostSession = st.sessions.find((session) => session.id === sessionId);
  if (!hostSession || hostSession.status !== "connected") return;
  const localDurable = localDurableEnabled(getLocalHelperStatus());
  const scope: BackgroundScope = { sessions: st.sessions, workspaces: st.workspaces, verified: {}, localDurable };
  const targets = backgroundTargets(scope, { showAll: false, hostSessionId: sessionId, remoteOwner: false });
  const received = <T,>(request: () => Promise<T>) => {
    try {
      return request().then((value) => ({ value, at: Date.now() }));
    } catch (error) {
      return Promise.reject(error);
    }
  };
  void Promise.allSettled([
    received(() => terminalApi.listLive()),
    ...targets.map((session) => received(() => terminalApi.listDurable(session.id))),
  ]).then(([live, ...remote]) => {
    if (hostListingEntries.get(key) !== entry) return;
    if (remote.some((item) => item.status === "rejected" && isDisconnectedError(item.reason))) {
      const now = Date.now();
      if (now - lastDisconnectedResyncAt >= DISCONNECTED_RESYNC_MIN_GAP_MS) {
        lastDisconnectedResyncAt = now;
        void useUi.getState().resyncSessions({ silent: true });
      }
    }
    const noneAnswered = live.status === "rejected" && targets.length === remote.length && remote.every((item) => item.status === "rejected");
    if (noneAnswered && entry.snapshot.loaded) return;
    entry.snapshot = {
      live: live.status === "fulfilled" ? (live.value.value as LiveTabInfo[]) : null,
      liveFetchedAt: live.status === "fulfilled" ? live.value.at : undefined,
      remote: targets.map((session, index) => {
        const result = remote[index];
        return {
          session,
          tabs: result.status === "fulfilled" ? (result.value.value as DurableList) : null,
          reason: result.status === "rejected" ? result.reason : undefined,
          fetchedAt: result.status === "fulfilled" ? result.value.at : undefined,
        };
      }),
      liveFailed: live.status === "rejected",
      liveError: live.status === "rejected" ? live.reason : undefined,
      targetCount: targets.length,
      loaded: true,
    };
    for (const listener of entry.listeners) listener();
  });
}

function subscribeHostListing(key: string, sessionId: string, listener: () => void): () => void {
  let entry = hostListingEntries.get(key);
  if (!entry) {
    const created: HostListingEntry = {
      snapshot: { live: null, remote: [], liveFailed: false, targetCount: 0, loaded: false },
      listeners: new Set(),
      stop: null,
    };
    hostListingEntries.set(key, created);
    created.stop = startPolling(() => fetchHostListingEntry(key, sessionId, created), { intervalMs: COUNT_REFRESH_MS });
    entry = created;
  }
  entry.listeners.add(listener);
  return () => {
    entry.listeners.delete(listener);
    if (entry.listeners.size === 0 && hostListingEntries.get(key) === entry) {
      entry.stop?.();
      hostListingEntries.delete(key);
    }
  };
}

export interface HostBackgroundListingView {
  tabs: BackgroundTab[];
  // null count: nothing has answered yet, or every listing failed.
  count: number | null;
}

export function useHostBackgroundListing(
  workspace: Workspace | null | undefined,
  enabled: boolean,
  allWorkspacesOpenTabs: boolean,
  refreshToken = 0,
): HostBackgroundListingView {
  const accountEpoch = useUi((state) => state.accountEpoch);
  const runtimeEpoch = useUi((state) => state.workspaceRuntimeEpoch);
  const sessionId = workspace?.kind === "session" ? workspace.sessionId : undefined;
  const status = useUi((state) => state.sessions.find((session) => session.id === sessionId)?.status);
  const kind = useUi((state) => state.sessions.find((session) => session.id === sessionId)?.kind);
  const localHelper = useLocalHelperStatus(kind === "local");
  const localDurable = localDurableEnabled(localHelper);
  const active = enabled && Boolean(sessionId) && status === "connected";
  const key = `${accountEpoch}:${runtimeEpoch}:${localDurable}:${sessionId ?? ""}:${refreshToken}`;
  const subscribe = useMemo(
    () => (active && sessionId ? (listener: () => void) => subscribeHostListing(key, sessionId, listener) : () => () => {}),
    [active, key, sessionId],
  );
  const snapshot = useSyncExternalStore(subscribe, () => hostListingEntries.get(key)?.snapshot);
  const workspaceTabsKey = workspace?.panes.flatMap((pane) => pane.tabs)
    .filter((tab) => tab.kind === "terminal" && tab.tabId)
    .map((tab) => tab.tabId)
    .sort()
    .join("\n") ?? "";
  const allTabsKey = useUi((state) =>
    allWorkspacesOpenTabs ? [...openTerminalTabIds(state.workspaces)].sort().join("\n") : "",
  );
  const openKey = allWorkspacesOpenTabs ? allTabsKey : workspaceTabsKey;
  const ownerId = workspace?.id;
  // ownerKey is a deliberate trigger: the owner's identity fields are read from the store inside the memo.
  const ownerKey = workspace
    ? `${workspace.sessionId ?? ""}:${workspace.assetId ?? ""}:${workspace.assetKind ?? ""}:${workspace.quickTarget?.id ?? ""}`
    : "";

  return useMemo(() => {
    if (!active || !sessionId || !snapshot?.loaded) return { tabs: [], count: null };
    const st = useUi.getState();
    const owner = st.workspaces.find((item) => item.id === ownerId);
    const scope: BackgroundScope = { sessions: st.sessions, workspaces: st.workspaces, verified: {}, localDurable };
    const gate = resolveHostGate(owner, st.sessions.find((session) => session.id === sessionId), scope.verified);
    if (gate.needsReconnect) return { tabs: [], count: null };
    // Nothing answered, so the count is unknown rather than zero.
    if (snapshot.liveFailed && snapshot.remote.every((item) => item.tabs === null) && snapshot.targetCount === snapshot.remote.length) {
      return { tabs: [], count: null };
    }
    const collected = collectBackgroundTabs(scope, {
      live: snapshot.live,
      liveFetchedAt: snapshot.liveFetchedAt,
      remote: snapshot.remote,
      openTabIds: new Set(openKey.split("\n").filter(Boolean)),
    });
    const tabs = visibleBackgroundTabs(collected.list, scope, { hostSessionId: sessionId, showAll: false, blocked: false });
    return { tabs, count: tabs.length };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, sessionId, snapshot, localDurable, openKey, ownerId, ownerKey]);
}

// useBackgroundSessionCount counts takeable background terminals of the workspace host with the same rules the
// page uses; null means unknown.
export function useBackgroundSessionCount(workspace: Workspace | null | undefined, enabled: boolean): number | null {
  return useHostBackgroundListing(workspace, enabled, false).count;
}
