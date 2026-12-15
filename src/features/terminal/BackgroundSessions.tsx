import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { terminalApi } from "../../ipc/commands";
import { useDesktopSyncScope } from "../auth/syncStatusAccess";
import { STATE_HINTS, STATE_LABELS } from "./backgroundStates";
import {
  aggregateBackgroundTabs,
  aggregateTerminatePath,
  backgroundTabKey,
  backgroundTabName,
  backgroundWindowTitle,
  backgroundTargets,
  groupBackgroundTabs,
  listBackgroundTabs,
  openTerminalTabIds,
  resolveHostGate,
  takeOverAggregateSession,
  takeOverBackgroundTab,
  terminateAggregateSession,
  unknownHostText,
  visibleBackgroundTabs,
  workspaceHostKey,
  workspaceSessionMatches,
  type BackgroundHostGroup,
  type BackgroundScope,
  type BackgroundTab,
  type KnownDurableTab,
} from "./backgroundSessionsAccess";
import { TabAttentionBadge } from "../../app/workspace/tabStrip";
import type { AwarenessBadge } from "../../app/sessionAwarenessStore";
import { setSessionMuted, useMutedSessionSet } from "../../app/mutedSessions";
import type { AggregateHostStatus } from "../../ipc/generated/types";
import type { SessionInfo } from "../../ipc/commands";
import {
  reconnectDeadHost,
  reconnectLiveSession,
  reconnectWorkspaceSession,
  useSessionList,
  useUi,
  type Workspace,
} from "../../app/store";
import { aggregateRows, forgetAggregateSession, useSessionAggregate } from "../../app/sessionAggregate";
import { apiBase, TRANSPORT } from "../../ipc/env";
import { useAuth } from "../auth/store";
import { ask } from "../../ui/dialogs";
import { startPolling } from "../../app/usePolling";
import { describeError } from "../../ui/errorText";
import "../../ui/skeleton.css";
import "./backgroundSessions.css";
import { localDurableEnabled, useLocalHelperStatus } from "./localHelperStatus";
import {
  IconActivity,
  IconBell,
  IconBellOff,
  IconGamepad,
  IconRefresh,
  IconTerminal,
  IconTrash,
} from "../../ui/icons";
import { t as tr } from "../../i18n";
import { labeled } from "../../ui/listText";

const POLL_MS = 5000;
const COLUMN_COUNT = 5;
const NO_WORKSPACES: Workspace[] = [];
const NO_HOSTS: ReadonlyMap<string, AggregateHostStatus> = new Map();

interface PendingTab {
  key: string;
  workspaceId?: string;
  hostName: string;
  title: string;
  waitingForConnection?: boolean;
}

const TAKEOVER_HELP = tr("\"Take over\" returns to the original terminal and fills in the output produced while you were away; it does not open a new terminal.");

function persistenceFootnote(scope: "remote" | "local" | "all"): string {
  if (scope === "local") {
    return tr("Background sessions on this device are kept only while the app is running and end when you quit the app. {TAKEOVER_HELP}", { TAKEOVER_HELP });
  }
  if (TRANSPORT === "web") {
    return tr("A persistent terminal runs on the target host and can still be found after you close the page or switch devices. {TAKEOVER_HELP}", { TAKEOVER_HELP });
  }
  if (scope === "all") {
    return tr("Persistent terminals of SSH and managed devices are kept running by the target host and remain after you quit the app; background sessions on this device end when the app quits. {TAKEOVER_HELP}", { TAKEOVER_HELP });
  }
  return tr("A persistent terminal is kept running by the target host and can still be found after you quit the app or switch devices. {TAKEOVER_HELP}", { TAKEOVER_HELP });
}

function summaryCopy(count: number): string {
  return tr("{count} can be taken over", { count });
}

function ago(ms: number): string {
  if (!Number.isFinite(ms) || ms < 1000) return tr("just now");
  const s = Math.floor(ms / 1000);
  if (s < 60) return tr("{s} sec ago", { s });
  const m = Math.floor(s / 60);
  if (m < 60) return tr("{m} min ago", { m });
  const h = Math.floor(m / 60);
  if (h < 24) return tr("{h} hr ago", { h });
  return tr("{floor} days ago", { floor: Math.floor(h / 24) });
}

interface StatusView {
  label: string;
  hint: string;
  tone: "accent" | "muted" | "normal";
}

function statusView(tab: BackgroundTab, muted: boolean): StatusView {
  const state = tab.state;
  if (state && Object.hasOwn(STATE_LABELS, state)) {
    return {
      label: muted ? tr("{label} (muted)", { label: STATE_LABELS[state] }) : STATE_LABELS[state],
      hint: muted ? tr("Muted: no notifications, and no alerts in the inbox or on tabs") : STATE_HINTS[state],
      tone: state === "needs_me" && !muted ? "accent" : state === "exited" ? "muted" : "normal",
    };
  }
  // A state a newer helper added is reported, just not understood here.
  if (state) return { label: "—", hint: tr("Unknown status"), tone: "muted" };
  if (tab.exited) return { label: STATE_LABELS.exited, hint: STATE_HINTS.exited, tone: "muted" };
  return {
    label: "—",
    hint: tab.durable || tab.remote
      ? tr("Status detection is not enabled in the persistent terminal component on this host")
      : tr("Temporary terminals do not report status"),
    tone: "muted",
  };
}

// backgroundBadge is the tab strip's badge for a row's state, so a session reads the same in both places. Unlike a
// tab, a row keeps its needs_me or just_finished badge after the state was seen: the list shows the state itself.
export function backgroundBadge(tab: Pick<BackgroundTab, "state" | "exitCode">, muted = false): AwarenessBadge | null {
  if (muted && (tab.state === "needs_me" || tab.state === "just_finished")) return null;
  switch (tab.state) {
    case "needs_me":
      return { kind: "needs_me", label: tr("Needs attention") };
    case "just_finished": {
      const code = tab.exitCode;
      const failed = typeof code === "number" && code !== 0;
      return { kind: "just_finished", label: failed ? tr("Command just finished, exit code {code}", { code }) : tr("Command just finished"), outcome: failed ? "failed" : "ok" };
    }
    case "running":
      return { kind: "running", label: tr("Running") };
    default:
      return null;
  }
}

// hostStatusText describes a host whose sessions the cross-host listing could not list just now.
function hostStatusText(status: AggregateHostStatus | undefined): string | null {
  switch (status?.status) {
    case "offline":
    case "failed":
      return unknownHostText(status);
    case "pending":
      return tr("Querying…");
    case "ok":
      return status.stale ? tr("The list may be out of date") : null;
    default:
      return null;
  }
}

function terminateTitle(tab: BackgroundTab, sessions: readonly SessionInfo[]): string {
  if (!tab.aggregateHost) return tab.sessionId ? tr("End the program running in this terminal; this cannot be undone") : tr("Take over before you can end this terminal here");
  switch (aggregateTerminatePath(tab.aggregateHost, sessions)) {
    case "direct":
      return tr("End the program running in this terminal; this cannot be undone");
    case "connect_device":
      return tr("Connect to the device first, then end the program running in this terminal; this cannot be undone");
    default:
      return tr("The host is not connected: connect to it from the asset tree before ending this");
  }
}

// HostGroupHeader names a host in the all-hosts view, with its listing status when its sessions are not all known.
function HostGroupHeader({ group }: { group: BackgroundHostGroup }) {
  const detail = [group.tabs.length > 0 ? tr("{length} items", { length: group.tabs.length }) : null, hostStatusText(group.status)]
    .filter(Boolean)
    .join(" · ");
  return (
    <tr className="nx-bg-group" data-background-group={group.key} data-host-status={group.status?.status ?? "listed"}>
      <th scope="colgroup" colSpan={COLUMN_COUNT}>
        <div className="flex min-w-0 items-baseline gap-2">
          <span className="truncate font-medium text-[var(--nx-fg-strong)]" title={group.name} data-testid="background-host-name">
            {group.name}
          </span>
          <span className="truncate text-[11px] font-normal text-[var(--nx-fg-soft)]" data-testid="background-host-status">
            {detail}
          </span>
        </div>
      </th>
    </tr>
  );
}

// Hover tooltips do not reach touch screens, so the gaps a tooltip explains are also stated once below the table.
const NEEDS_ME_NOTE = tr("\"Needs attention\" means the program is waiting for a response: it rang the bell, sent a notification or showed a prompt that needs a choice");

const STATUS_TONE_CLASS: Record<StatusView["tone"], string> = {
  accent: "font-medium text-blue-300",
  muted: "text-[var(--nx-fg-soft)]",
  normal: "text-[var(--nx-fg)]",
};

function pad(value: number): string {
  return String(value).padStart(2, "0");
}

function absoluteTime(ms: number): string {
  const at = new Date(ms);
  return `${at.getFullYear()}-${pad(at.getMonth() + 1)}-${pad(at.getDate())} ${pad(at.getHours())}:${pad(at.getMinutes())}:${pad(at.getSeconds())}`;
}

interface TimeView {
  output: string;
  detached: string;
  tooltip: string;
}

interface MomentView {
  // How long ago, on this device's clock.
  age: number;
  // When, on this device's clock unless hostClock.
  at: number;
}

// moment prefers the backend's age, measured on the clock that recorded the time, and rebases it
// to this device's clock; without an age the raw time is used as is.
function moment(at: number | undefined, msAgo: number | undefined, fetchedAt: number, now: number): MomentView | null {
  if (msAgo !== undefined && msAgo >= 0) {
    return { age: msAgo + Math.max(0, now - fetchedAt), at: fetchedAt - msAgo };
  }
  if (at !== undefined && at > 0) return { age: now - at, at };
  return null;
}

function timeView(tab: BackgroundTab, now: number): TimeView {
  const createdLabel = tab.createdOnHost ? tr("Created (host time)") : tr("Created");
  const created = tab.createdAt && tab.createdAt > 0 ? labeled(createdLabel, absoluteTime(tab.createdAt)) : null;
  const noActivity =
    tab.lastOutputAt === undefined && tab.lastOutputMsAgo === undefined && !tab.attachedElsewhere &&
    tab.detachedAt === undefined && tab.detachedMsAgo === undefined;
  if (noActivity) return { output: "—", detached: "—", tooltip: created ?? "" };
  const fetchedAt = tab.fetchedAt ?? now;
  const lines: string[] = [];
  let output: string;
  if (tab.lastOutputAt !== undefined && tab.lastOutputAt <= 0) {
    output = tr("No output yet");
    lines.push(tr("Latest output: none yet"));
  } else {
    const last = moment(tab.lastOutputAt, tab.lastOutputMsAgo, fetchedAt, now);
    output = tr("Output {ago}", { ago: ago(last?.age ?? 0) });
    if (last) {
      lines.push(
        tab.hostClock
          ? tr("Latest output (host time): {time}", { time: absoluteTime(last.at) })
          : tr("Latest output: {time}", { time: absoluteTime(last.at) }),
      );
    }
  }
  let detached: string;
  const left = moment(tab.detachedAt, tab.detachedAt ? tab.detachedMsAgo : undefined, fetchedAt, now);
  if (tab.attachedElsewhere) {
    detached = tr("Devices are still connected");
    lines.push(tr("Moved to background: a device is still connected to this terminal"));
  } else if (left && tab.detachedSinceOpen) {
    detached = tr("Moved to the background {ago} or earlier", { ago: ago(left.age) });
    lines.push(tr("Moved to background: no later than {value} (since this app reopened the terminal)", { value: absoluteTime(left.at) }));
  } else if (left) {
    detached = tr("Moved to the background {ago}", { ago: ago(left.age) });
    lines.push(
      tab.hostClock
        ? tr("Moved to background (host time): {time}", { time: absoluteTime(left.at) })
        : tr("Moved to background: {time}", { time: absoluteTime(left.at) }),
    );
  } else {
    detached = "—";
    lines.push(tr("Moved to background: time unknown"));
  }
  if (created) lines.push(created);
  return { output, detached, tooltip: lines.join("\n") };
}

export function BackgroundSessions({
  visible = true,
  workspaceId,
  sessionId,
}: {
  visible?: boolean;
  workspaceId?: string;
  sessionId?: string;
}) {
  const pushToast = useUi((s) => s.pushToast);
  const mutedSessions = useMutedSessionSet();
  const runtimeEpoch = useUi((s) => s.workspaceRuntimeEpoch);
  const webUserId = useAuth((s) => s.user?.id ?? null);
  const { scope: desktopScope, checking: desktopChecking } = useDesktopSyncScope();
  const [knownState, setKnownState] = useState<{
    scope: string | null;
    epoch: number;
    tabs: Record<string, KnownDurableTab[]>;
  }>({ scope: null, epoch: runtimeEpoch, tabs: {} });
  const [quickState, setQuickState] = useState<{
    scope: string | null;
    epoch: number;
    sessions: Record<string, string>;
  }>({ scope: null, epoch: runtimeEpoch, sessions: {} });
  const [itemsScope, setItemsScope] = useState<string | null>(null);
  const accountScope = TRANSPORT === "web"
    ? (webUserId ? JSON.stringify([apiBase() || window.location.origin, webUserId]) : null)
    : desktopScope;
  const memoryKnown = useMemo(
    () => (!desktopChecking && knownState.scope === accountScope && knownState.epoch === runtimeEpoch ? knownState.tabs : {}),
    [desktopChecking, knownState, accountScope, runtimeEpoch],
  );
  const verifiedQuickSessions = useMemo(
    () => (quickState.scope === accountScope && quickState.epoch === runtimeEpoch ? quickState.sessions : {}),
    [quickState, accountScope, runtimeEpoch],
  );
  const ownerWorkspace = useUi((s) => {
    const id = workspaceId ?? (sessionId === undefined ? s.activeWorkspaceId : undefined);
    return id === undefined ? undefined : s.workspaces.find((workspace) => workspace.id === id);
  });
  // Identity of the owner for loading: tab/title/split changes must not restart polling, so load() depends on this
  // primitive key and reads the live workspace from the store.
  const ownerKey = ownerWorkspace
    ? JSON.stringify([
      ownerWorkspace.id, ownerWorkspace.kind, ownerWorkspace.sessionId ?? null, ownerWorkspace.assetId ?? null,
      ownerWorkspace.assetKind ?? null, workspaceHostKey(ownerWorkspace) ?? null,
    ])
    : null;
  const ownerId = ownerWorkspace?.id;
  const workspaceSessionId =
    ownerWorkspace?.kind === "session" ? (ownerWorkspace.sessionId ?? null) : null;
  const hostSessionId = workspaceSessionId ?? sessionId ?? null;
  const showAll = hostSessionId === null && ownerWorkspace?.kind === "tools";
  // A single-host view follows only its own sessions; the all-hosts view follows every session and workspace.
  const sessions = useSessionList(showAll ? undefined : [hostSessionId, ownerWorkspace?.sessionId]);
  const workspaces = useUi((s) => (showAll ? s.workspaces : NO_WORKSPACES));
  const hostSession = sessions.find((session) => session.id === hostSessionId);
  const localHelper = useLocalHelperStatus(showAll || hostSession?.kind === "local");
  const { remoteOwner, identityMismatch: hostIdentityMismatch, needsReconnect } =
    resolveHostGate(ownerWorkspace, hostSession, verifiedQuickSessions);
  const hostName = hostSessionId
    ? (hostSession?.name ?? ownerWorkspace?.title ?? hostSessionId)
    : (ownerWorkspace?.title ?? null);
  const [items, setItems] = useState<BackgroundTab[] | null>(null);
  // What the direct listing covered, so the cross-host listing adds only the rest.
  const [covered, setCovered] = useState<{ listedSessionIds: Set<string>; coveredTabIds: Set<string> } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const [reconnecting, setReconnecting] = useState(false);
  const [busy, setBusy] = useState<Record<string, "takeover" | "kill">>({});
  const loadGenerationRef = useRef(0);
  const ownerGenerationRef = useRef(0);
  const scopedItems = !desktopChecking && itemsScope === accountScope ? items : null;
  const scopedError = !desktopChecking && itemsScope === accountScope ? error : null;

  useEffect(() => {
    loadGenerationRef.current += 1;
    ownerGenerationRef.current += 1;
    setItems(null);
    setError(null);
    setBusy({});
    setReconnecting(false);
    setKnownState((previous) => previous.scope === accountScope && previous.epoch === runtimeEpoch
      ? previous : { scope: accountScope, epoch: runtimeEpoch, tabs: {} });
    setQuickState((previous) => previous.scope === accountScope && previous.epoch === runtimeEpoch
      ? previous : { scope: accountScope, epoch: runtimeEpoch, sessions: {} });
  }, [runtimeEpoch, accountScope]);

  const load = useCallback(async () => {
    const generation = ++loadGenerationRef.current;
    if (desktopChecking) {
      setItems(null);
      setError(null);
      setLoading(false);
      return;
    }
    if (!hostSessionId && !showAll) {
      setItems(null);
      setError(null);
      setLoading(false);
      return;
    }
    setLoading(true);
    setItemsScope(accountScope);
    try {
      const st = useUi.getState();
      // Fetches read the current session list: deduplication and host keys may involve other sessions.
      const scope: BackgroundScope = {
        sessions: st.sessions, workspaces: st.workspaces, verified: verifiedQuickSessions, localDurable: localDurableEnabled(localHelper),
      };
      const owner = ownerId === undefined ? undefined : st.workspaces.find((workspace) => workspace.id === ownerId);
      const targets = backgroundTargets(scope, { showAll, hostSessionId, owner, remoteOwner });
      const { collected, liveFailed, liveError } = await listBackgroundTabs(
        scope,
        targets,
        openTerminalTabIds(showAll ? st.workspaces : owner ? [owner] : []),
      );
      if (generation !== loadGenerationRef.current) return;
      const errors: string[] = [];
      if (liveFailed) errors.push(describeError(liveError));
      for (const failure of collected.failedRemote) errors.push(`${failure.session.name}: ${describeError(failure.reason)}`);
      const { list, knownTabsByHost, incompleteHosts } = collected;
      if (knownTabsByHost.size > 0) {
        setKnownState((previous) => {
          const previousTabs = previous.scope === accountScope && previous.epoch === runtimeEpoch ? previous.tabs : {};
          const updatedTabs: Record<string, KnownDurableTab[]> = {};
          for (const [hostKey, tabs] of knownTabsByHost) {
            const merged = new Map<string, KnownDurableTab>();
            if (incompleteHosts.has(hostKey)) {
              for (const tab of previousTabs[hostKey] ?? []) merged.set(tab.id, tab);
            }
            for (const tab of tabs.values()) merged.set(tab.id, tab);
            updatedTabs[hostKey] = [...merged.values()];
          }
          return { scope: accountScope, epoch: runtimeEpoch, tabs: { ...previousTabs, ...updatedTabs } };
        });
      }
      setItems(list);
      setCovered({ listedSessionIds: collected.listedSessionIds, coveredTabIds: collected.coveredTabIds });
      setError(errors.length > 0 ? errors.join("; ") : null);
    } catch (e) {
      if (generation === loadGenerationRef.current) setError(describeError(e));
    } finally {
      if (generation === loadGenerationRef.current) setLoading(false);
    }
    // ownerKey is a deliberate trigger: the owner's identity fields are read from the store inside load.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hostSessionId, showAll, remoteOwner, ownerKey, ownerId, accountScope, runtimeEpoch, desktopChecking, verifiedQuickSessions, localHelper]);

  useEffect(() => {
    ownerGenerationRef.current += 1;
    setItems(null);
    setError(null);
    setBusy({});
    setReconnecting(false);
    return () => {
      ownerGenerationRef.current += 1;
    };
  }, [workspaceId, showAll, ownerWorkspace?.assetId, ownerWorkspace?.assetKind, ownerWorkspace?.quickTarget?.id]);

  const pendingTabs = useMemo(() => {
    const selected = showAll
      ? workspaces.filter((workspace) => workspace.kind === "session")
      : ownerWorkspace ? [ownerWorkspace] : [];
    const rows: PendingTab[] = [];
    const hostWorkspaces = new Map<string, Workspace[]>();
    for (const workspace of selected) {
      const hostKey = workspaceHostKey(workspace);
      if (!hostKey || workspace.deletedTarget) continue;
      const group = hostWorkspaces.get(hostKey) ?? [];
      group.push(workspace);
      hostWorkspaces.set(hostKey, group);
    }
    for (const [hostKey, group] of hostWorkspaces) {
      const sessionFor = (workspace: Workspace) => sessions.find((item) =>
        item.id === workspace.sessionId && workspaceSessionMatches(workspace, item, verifiedQuickSessions));
      if (group.some((workspace) => sessionFor(workspace)?.status === "connected")) continue;
      const workspace = group.find((candidate) => {
        const status = sessionFor(candidate)?.status;
        return status === "connecting" || status === "reconnecting";
      }) ?? group[0];
      const session = sessionFor(workspace);
      const known = new Map<string, string>();
      for (const tab of memoryKnown[hostKey] ?? []) {
        known.set(tab.id, tab.title || tr("Persistent terminal"));
      }
      for (const candidate of group) {
        for (const pane of candidate.panes) {
          for (const tab of pane.tabs) {
            if (tab.kind !== "terminal" || tab.containerId || tab.dead || tab.exited || (!tab.tabId && !tab.restorePending)) continue;
            known.set(tab.tabId ?? `layout:${tab.id}`, tab.title);
          }
        }
      }
      if (known.size === 0) known.set("undiscovered", tr("Terminals not found yet"));
      for (const [id, title] of known) {
        rows.push({
          key: JSON.stringify([hostKey, id]), workspaceId: workspace.id, hostName: workspace.title, title,
          waitingForConnection: session?.status === "connecting" || session?.status === "reconnecting",
        });
      }
    }
    return rows;
  }, [showAll, workspaces, ownerWorkspace, sessions, memoryKnown, verifiedQuickSessions]);

  // The all-hosts view adds the cross-host listing, whose hosts answer one by one; its updates only re-derive the rows.
  const aggregateHosts = useSessionAggregate((s) => (showAll ? s.hosts : null));
  const aggregateSessions = useSessionAggregate((s) => (showAll ? s.sessionsByHost : null));
  const shownItems = useMemo(() => {
    if (!scopedItems || !aggregateHosts || !aggregateSessions || !covered) return scopedItems;
    const extra = aggregateBackgroundTabs(
      aggregateRows({ hosts: aggregateHosts, sessionsByHost: aggregateSessions }),
      { ...covered, openTabIds: openTerminalTabIds(workspaces) },
    );
    return extra.length > 0 ? [...scopedItems, ...extra] : scopedItems;
  }, [scopedItems, aggregateHosts, aggregateSessions, covered, workspaces]);
  // A followed session that appears, goes away or changes connection state restarts polling, so the list reloads at
  // once; other session updates (tabs, titles, resync copies) leave the poll alone. load reads sessions from the store.
  const sessionsKey = useMemo(() => sessions.map((session) => `${session.id}\u0000${session.status}`).join("\n"), [sessions]);
  useEffect(() => {
    if (!visible || (!hostSessionId && !showAll)) return;
    const stopPoll = startPolling(() => load(), { intervalMs: POLL_MS });
    return () => {
      stopPoll();
      loadGenerationRef.current += 1;
    };
  }, [visible, hostSessionId, showAll, load, sessionsKey]);

  const takeOver = async (info: BackgroundTab) => {
    const ownerGeneration = ownerGenerationRef.current;
    const key = backgroundTabKey(info);
    setBusy((b) => ({ ...b, [key]: "takeover" }));
    try {
      // A row from the cross-host listing is taken over through its host, opening a device workspace when needed.
      const result = info.aggregateHost
        ? await takeOverAggregateSession(info.aggregateHost, info.tabId, info.title, info.windowTitle)
        : await takeOverBackgroundTab(info, {
          isCurrent: () => ownerGeneration === ownerGenerationRef.current,
          guard: (session) => {
            if (remoteOwner && (!ownerWorkspace || !workspaceSessionMatches(ownerWorkspace, session, verifiedQuickSessions))) {
              throw new Error(tr("This terminal does not belong to the current host. Reconnect before taking it over."));
            }
          },
        });
      if (result.ok) {
        setItems((prev) => (prev ? prev.filter((t) => backgroundTabKey(t) !== key) : prev));
        pushToast("info", tr("Took over the terminal of \"{sessionName}\"", { sessionName: result.sessionName }));
      } else if ("error" in result) {
        pushToast("error", tr("Takeover failed: {error}", { error: result.error }));
      }
    } finally {
      if (ownerGeneration === ownerGenerationRef.current) {
        setBusy((b) => {
          const next = { ...b };
          delete next[key];
          return next;
        });
      }
    }
  };

  const reconnectHost = async (workspaceIdToReconnect: string) => {
    const target = useUi.getState().workspaces.find((workspace) => workspace.id === workspaceIdToReconnect);
    if (!target || !workspaceHostKey(target) || target.deletedTarget || reconnecting || desktopChecking) return;
    const identity = workspaceHostKey(target);
    const currentSession = useUi.getState().sessions.find((session) => session.id === target.sessionId);
    if (currentSession && workspaceSessionMatches(target, currentSession, verifiedQuickSessions) && currentSession.status === "connected") return;
    if (currentSession?.status === "connecting" || currentSession?.status === "reconnecting") return;
    const ownerGeneration = ownerGenerationRef.current;
    const connectionEpoch = runtimeEpoch;
    setReconnecting(true);
    setError(null);
    const isCurrent = () =>
      ownerGeneration === ownerGenerationRef.current && connectionEpoch === useUi.getState().workspaceRuntimeEpoch;
    try {
      const fresh = currentSession && workspaceSessionMatches(target, currentSession, verifiedQuickSessions)
        ? await reconnectWorkspaceSession(target, currentSession, { isCurrent })
        : await reconnectDeadHost(target, { isCurrent });
      if (!isCurrent()) return;
      if (!fresh) {
        pushToast("info", tr("Reconnect canceled"));
        return;
      }
      const currentTarget = useUi.getState().workspaces.find((workspace) => workspace.id === workspaceIdToReconnect);
      const verifiedFresh = currentTarget?.quickTarget && !currentTarget.assetId
        ? fresh.kind === "ssh" && !fresh.assetId
        : Boolean(currentTarget && workspaceSessionMatches(currentTarget, fresh, verifiedQuickSessions));
      if (!currentTarget || workspaceHostKey(currentTarget) !== identity || !verifiedFresh) {
        throw new Error(tr("The reconnection went to a host other than the current one"));
      }
      if (currentTarget.quickTarget && identity) {
        setQuickState((previous) => ({
          scope: accountScope,
          epoch: runtimeEpoch,
          sessions: {
            ...(previous.scope === accountScope && previous.epoch === runtimeEpoch ? previous.sessions : {}),
            [identity]: fresh.id,
          },
        }));
      }
      const st = useUi.getState();
      st.setSessions([...st.sessions.filter((session) => session.id !== fresh.id), fresh]);
      if (currentTarget.sessionId !== fresh.id) st.updateWorkspaceSession(currentTarget.id, fresh.id);
      pushToast("success", tr("Connected to \"{name}\"; looking for background sessions", { name: fresh.name }));
    } catch (cause) {
      if (ownerGeneration === ownerGenerationRef.current) {
        pushToast("error", tr("Reconnect failed: {value}", { value: describeError(cause) }));
      }
    } finally {
      if (ownerGeneration === ownerGenerationRef.current) setReconnecting(false);
    }
  };

  const kill = async (info: BackgroundTab) => {
    const ownerGeneration = ownerGenerationRef.current;
    const key = backgroundTabKey(info);
    // Ending always asks: the process ends, unlike closing a tab, which leaves it running in the background.
    const path = info.aggregateHost ? aggregateTerminatePath(info.aggregateHost, useUi.getState().sessions) : "direct";
    if (path === null) return;
    const connectFirst = path === "connect_device" ? tr("\n\nConnect to device \"{sessionName}\" first, then end this terminal.", { sessionName: info.sessionName }) : "";
    const ok = await ask(
      tr("End terminal \"{value}\" on \"{sessionName}\"?\n\nPrograms running in the terminal will be terminated and cannot be recovered. If you only want to leave, you do not need to end it; it keeps running in the background. {connectFirst}", { sessionName: info.sessionName, value: backgroundTabName(info), connectFirst }),
      { title: tr("End process"), kind: "warning" },
    );
    if (!ok || ownerGeneration !== ownerGenerationRef.current) return;
    setBusy((b) => ({ ...b, [key]: "kill" }));
    setItems((prev) => (prev ? prev.filter((t) => backgroundTabKey(t) !== key) : prev));
    // A row from the cross-host listing is derived from it, so it never left the list.
    const restore = () => {
      if (info.aggregateHost) return;
      setItems((prev) => {
        if (prev?.some((t) => backgroundTabKey(t) === key)) return prev;
        return [...(prev ?? []), info];
      });
    };
    try {
      if (info.aggregateHost) {
        const result = await terminateAggregateSession(info.aggregateHost, info.tabId, path);
        if (!result.ok) {
          if (ownerGeneration === ownerGenerationRef.current) {
            restore();
            if ("error" in result) pushToast("error", tr("Cannot end the program in the terminal: {error}", { error: result.error }));
          }
          return;
        }
      } else {
        await terminalApi.closeTab(info.tabId, "kill", info.sessionId);
      }
      forgetAggregateSession(info.tabId);
      if (ownerGeneration === ownerGenerationRef.current) pushToast("success", tr("Ended the program in the terminal"));
    } catch (e) {
      if (ownerGeneration === ownerGenerationRef.current) {
        restore();
        pushToast("error", tr("Cannot end the program in the terminal: {value}", { value: describeError(e) }));
      }
    } finally {
      void useUi.getState().resyncSessions({ silent: true });
      if (ownerGeneration === ownerGenerationRef.current) {
        setBusy((b) => {
          const next = { ...b };
          delete next[key];
          return next;
        });
      }
    }
  };

  if (!hostSessionId && !showAll && !needsReconnect) {
    return (
      <div className="nx-pane" data-background-view="local">
        <div className="nx-toolbar nx-wrap-toolbar">
          <IconActivity size={14} className="text-neutral-500" />
          <span className="nx-toolbar-title">{tr("Background sessions")}</span>
        </div>
        <div className="flex min-h-0 flex-1 items-center justify-center text-[12px] text-neutral-500">
          {tr("Cannot determine which host to view. Reopen the background session from the target host.")}
        </div>
      </div>
    );
  }

  const list = visibleBackgroundTabs(
    shownItems ?? [],
    { sessions, workspaces, verified: verifiedQuickSessions },
    { hostSessionId, showAll, blocked: hostIdentityMismatch || (remoteOwner && needsReconnect) },
  );
  const count = list.length;
  // In the all-hosts view, sessions that are not connected list nothing. When none is connected the empty list is
  // not "no background terminals", so the page says how many hosts must connect first and offers to connect them.
  const unconnectedSessions = showAll
    ? sessions.filter((item) => (item.kind === "ssh" || item.kind === "device") && item.status !== "connected")
    : [];
  const noHostConnected =
    showAll && unconnectedSessions.length > 0 && !sessions.some((item) => item.status === "connected");
  const connectAll = async () => {
    for (const item of unconnectedSessions) {
      const owner = useUi.getState().workspaces.find((workspace) => workspace.sessionId === item.id && workspaceHostKey(workspace));
      if (owner) {
        await reconnectHost(owner.id);
        continue;
      }
      try {
        const result = await reconnectLiveSession(item.id);
        if (result.kind === "canceled") pushToast("info", tr("Reconnect canceled"));
      } catch (cause) {
        pushToast("error", tr("Reconnect failed: {value}", { value: describeError(cause) }));
      }
    }
  };
  const hostLabel = showAll ? tr("All hosts") : (hostName ?? tr("Current host"));
  const now = Date.now();
  const hostScope = showAll ? "all" : hostSession?.kind === "local" || (!remoteOwner && ownerWorkspace?.assetKind === "local") ? "local" : "remote";
  // The all-hosts view groups rows by host; hosts the cross-host listing could not list show as unknown.
  const groups = showAll && scopedItems !== null ? groupBackgroundTabs(list, aggregateHosts ?? NO_HOSTS) : null;

  const renderRow = (t: BackgroundTab) => {
    const key = backgroundTabKey(t);
    const action = busy[key];
    const rowBusy = action !== undefined;
    const name = backgroundTabName(t);
    const windowTitle = backgroundWindowTitle(t);
    const muted = mutedSessions.has(t.tabId);
    const status = statusView(t, muted);
    const time = timeView(t, now);
    const terminable = t.aggregateHost ? aggregateTerminatePath(t.aggregateHost, sessions) !== null : Boolean(t.sessionId);
    return (
      <tr key={key} data-background-row={t.tabId}>
        <td className="nx-bg-name">
          <span className="block truncate font-medium text-[var(--nx-fg-strong)]" title={name} data-testid="background-name">
            {name}
          </span>
          {windowTitle && (
            <span className="block truncate text-[11px] text-[var(--nx-fg-soft)]" title={windowTitle} data-testid="background-window-title">
              {windowTitle}
            </span>
          )}
        </td>
        <td className={`nx-bg-status ${STATUS_TONE_CLASS[status.tone]}`} title={status.hint} data-testid="background-status" data-state={t.state ?? "none"}>
          <span className="inline-flex max-w-full items-center gap-1.5 whitespace-nowrap">
            <TabAttentionBadge badge={backgroundBadge(t, muted)} />
            <span className="min-w-0 truncate" data-testid="background-status-label">
              {status.label}
            </span>
          </span>
        </td>
        <td className="nx-bg-size font-mono text-[11.5px] text-[var(--nx-fg)]" data-label={tr("Size")} data-testid="background-size">
          {t.cols}×{t.rows}
        </td>
        <td className="nx-bg-time" title={time.tooltip} data-testid="background-time">
          <span className="block truncate text-[var(--nx-fg)]" data-testid="background-output">{time.output}</span>
          <span className="block truncate text-[11px] text-[var(--nx-fg-soft)]" data-testid="background-detached">{time.detached}</span>
        </td>
        <td className="nx-right">
          <div className="flex items-center justify-end gap-1.5 max-[640px]:justify-stretch">
            <button
              className="nx-btn nx-btn-primary nx-btn-xs"
              disabled={rowBusy}
              title={tr("Return to this terminal and catch up on the output while you were away")}
              onClick={() => void takeOver(t)}
            >
              {action === "takeover" ? (
                <IconRefresh size={11} className="animate-spin" />
              ) : (
                <IconGamepad size={11} />
              )}
              {tr("Take over")}
            </button>
            <button
              className="nx-btn nx-btn-ghost nx-btn-xs"
              aria-pressed={muted}
              data-testid="background-mute"
              title={muted ? tr("Restore notifications and alerts for this session") : tr("Stop notifying for this session and hide it from the inbox and tabs, on every device")}
              onClick={() => {
                setSessionMuted(t.tabId, !muted).catch((cause) => pushToast("error", tr("Could not save the mute setting: {value}", { value: describeError(cause) })));
              }}
            >
              {muted ? <IconBell size={11} /> : <IconBellOff size={11} />}
              {muted ? tr("Unmute") : tr("Mute")}
            </button>
            <button
              className="nx-btn nx-btn-danger nx-btn-xs"
              disabled={rowBusy || !terminable}
              title={terminateTitle(t, sessions)}
              onClick={() => void kill(t)}
            >
              {action === "kill" ? (
                <IconRefresh size={11} className="animate-spin" />
              ) : (
                <IconTrash size={11} />
              )}
              {tr("End process")}
            </button>
          </div>
        </td>
      </tr>
    );
  };

  return (
    <div className="nx-pane" data-background-view="local">
      <div className="nx-toolbar nx-wrap-toolbar">
        <IconActivity size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{tr("Background sessions")}</span>
        <span className="nx-hint" data-testid="background-host">
          {hostLabel}
        </span>
        <span className="nx-hint" data-testid="background-count">
          {scopedItems === null && pendingTabs.length === 0 ? (scopedError ? tr("Failed to read") : tr("Loading…")) : summaryCopy(count)}
        </span>
        <div className="nx-spacer" />
        {needsReconnect && ownerWorkspace && (
          <button className="nx-btn nx-btn-primary nx-btn-sm" disabled={desktopChecking || reconnecting || hostSession?.status === "connecting" || hostSession?.status === "reconnecting"} onClick={() => void reconnectHost(ownerWorkspace.id)}>
            {reconnecting ? tr("Connecting…") : tr("Connect and find")}
          </button>
        )}
        <button className="nx-btn nx-btn-ghost nx-btn-sm" title={tr("The list updates automatically, or you can refresh it now")} disabled={loading || (!hostSessionId && !showAll)} onClick={() => void load()}>
          <IconRefresh size={13} className={loading ? "animate-spin" : ""} />
          {tr("Refresh")}
        </button>
      </div>

      <div className="min-h-0 flex-1 overflow-auto">
        <table className="nx-table nx-table-cards nx-table-fixed nx-bg-sessions" data-testid="background-table">
          <colgroup>
            <col />
            <col style={{ width: 116 }} />
            <col style={{ width: 92 }} />
            <col style={{ width: 168 }} />
            <col style={{ width: 208 }} />
          </colgroup>
          <thead>
            <tr>
              <th scope="col">{tr("Name")}</th>
              <th scope="col">{tr("Status")}</th>
              <th scope="col">{tr("Size")}</th>
              <th scope="col">{tr("Time")}</th>
              <th scope="col"><span className="sr-only">{tr("Actions")}</span></th>
            </tr>
          </thead>
          <tbody>
            {scopedItems === null && !scopedError && pendingTabs.length === 0 && (
              <>
                {Array.from({ length: 4 }, (_, i) => (
                  <tr key={`skeleton-${i}`} aria-hidden="true">
                    <td className="nx-bg-name">
                      <span className="nx-skeleton w-4/5" />
                    </td>
                    <td className="nx-bg-status">
                      <span className="nx-skeleton w-3/5" />
                    </td>
                    <td>
                      <span className="nx-skeleton w-1/2" />
                    </td>
                    <td>
                      <span className="nx-skeleton w-2/3" />
                    </td>
                    <td>
                      <span className="nx-skeleton ml-auto w-32" />
                    </td>
                  </tr>
                ))}
              </>
            )}
            {!groups && list.map(renderRow)}
          </tbody>
          {/* Each host is its own row group, headed by the host. */}
          {groups?.map((group) => (
            <tbody key={`group-${group.key}`} data-background-group-body={group.key}>
              <HostGroupHeader group={group} />
              {group.tabs.map(renderRow)}
            </tbody>
          ))}
          <tbody>
            {pendingTabs.map((tab) => (
              <tr key={`pending-${tab.key}`} data-background-pending="">
                <td className="nx-bg-name">
                  <span className="block truncate font-medium text-[var(--nx-fg-strong)]" title={tab.title} data-testid="background-name">
                    {tab.title}
                  </span>
                  {showAll && (
                    <span className="block truncate text-[11px] text-[var(--nx-fg-soft)]" title={tab.hostName} data-testid="background-host-name">
                      {tab.hostName}
                    </span>
                  )}
                </td>
                <td className="nx-bg-status text-[var(--nx-fg)]" title={tr("Connect to the host to confirm whether it is still running")} data-testid="background-status" data-state="pending">
                  {tr("To verify")}
                </td>
                <td className="nx-bg-size font-mono text-[11.5px] text-[var(--nx-fg-soft)]" data-label={tr("Size")}>—</td>
                <td className="nx-bg-time text-[var(--nx-fg-soft)]">{tr("Connect to the host to confirm whether it is still running")}</td>
                <td className="nx-right">
                  {tab.workspaceId ? (
                    <button className="nx-btn nx-btn-primary nx-btn-xs" disabled={desktopChecking || reconnecting || tab.waitingForConnection} onClick={() => void reconnectHost(tab.workspaceId as string)}>
                      <IconRefresh size={11} className={reconnecting ? "animate-spin" : ""} />
                      {reconnecting || tab.waitingForConnection ? tr("Connecting…") : tr("Connect and find")}
                    </button>
                  ) : <span className="text-[11px] text-[var(--nx-fg-soft)]">{tr("Open this host from the asset tree first")}</span>}
                </td>
              </tr>
            ))}
            {scopedError && (
              <tr>
                <td colSpan={COLUMN_COUNT} className="nx-table-empty text-red-300">
                  {tr("Unable to read background sessions: {scopedError}", { scopedError })}
                </td>
              </tr>
            )}
            {!scopedError && scopedItems !== null && list.length === 0 && pendingTabs.length === 0 && (
              <tr>
                <td colSpan={COLUMN_COUNT} className="nx-table-empty text-[var(--nx-fg-soft)]">
                  {needsReconnect
                    ? tr("The host is not connected. Connect to view background sessions")
                    : noHostConnected
                      ? tr("{length} hosts are not connected. Connect them to view.", { length: unconnectedSessions.length })
                    : showAll
                      ? tr("No background sessions to take over")
                      : hostScope === "local"
                        ? tr("No terminals are running in the background on this device")
                        : tr("No terminals are running in the background on this host")}
                  <div className="mt-1.5 text-[11px] text-[var(--nx-fg-soft)]">
                    {needsReconnect
                      ? tr("The terminal may still be running on the host. The list updates automatically once the connection succeeds.")
                      : noHostConnected
                        ? tr("Terminals may still be running on these hosts. The list updates automatically once the connections succeed.")
                      : showAll
                        ? tr("Open the target host from the asset tree first to see its background sessions")
                        : hostScope === "local"
                          ? tr("Local terminals moved to the background or created in the background by the AI are listed here. They end when you quit the app.")
                          : ownerWorkspace?.assetKind === "ssh"
                            ? tr("A persistent terminal keeps running on the host after you close its tab and appears here; a temporary terminal ends when closed")
                            : tr("If you choose \"Move to background\" when closing a tab, the terminal keeps running on the host and appears here")}
                  </div>
                  {noHostConnected && !needsReconnect && (
                    <button className="nx-btn nx-btn-primary nx-btn-sm mt-2" disabled={desktopChecking || reconnecting} onClick={() => void connectAll()}>
                      {reconnecting ? tr("Connecting…") : tr("Connect and find")}
                    </button>
                  )}
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>

      <div className="shrink-0 border-t border-neutral-800/60 px-3 py-2 text-[11px] leading-relaxed text-[var(--nx-fg-soft)]">
        {list.some((t) => t.state === "needs_me" && !mutedSessions.has(t.tabId)) && (
          <p className="mb-1" data-testid="background-needs-me-note">{NEEDS_ME_NOTE}</p>
        )}
        <IconTerminal size={11} className="mr-1 inline align-[-1px]" />
        {persistenceFootnote(hostScope)}
      </div>
    </div>
  );
}
