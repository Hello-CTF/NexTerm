import { create } from "zustand";
import { terminalApi } from "../ipc/commands";
import { EVENTS, listenEvent, type TerminalSessionsEvent } from "../ipc/events";
import type { AggregateHostStatus, AggregateList, AggregateSession } from "../ipc/generated/types";
import { onEventsResync } from "../ipc/webTransport";
import { startPolling } from "./usePolling";
import type { Workspace } from "./store";
import type { RemoteEntry } from "../features/remote/remoteStatus";
import type { RemoteStatus } from "../features/remote/remoteTypes";

// The durable sessions of every host this client can reach, as the backend aggregates them: connected SSH and device
// sessions, the local helper, and the account's devices through the server even when no workspace here holds them.
// It covers sessions the awareness store does not know, so the inbox and the background list can show a session
// that needs the user on a host this client never opened.

// The first answer waits this long for slow hosts; the rest arrive as terminal://sessions events.
export const AGGREGATE_WAIT_MS = 1500;
// Periodic background refreshes pass -1 so the backend returns its cached snapshot immediately and pushes updates via events.
export const AGGREGATE_NON_BLOCKING_WAIT_MS = -1;
export const AGGREGATE_REFRESH_MS = 30_000;
// An answer with hosts still pending is asked again with backoff, for hosts whose result arrives as no event
// (devices a desktop or phone lists through its server). A complete answer resets the backoff.
export const AGGREGATE_FOLLOW_UP_DELAYS_MS = [2000, 5000, 15_000] as const;
export const AGGREGATE_FOLLOW_UP_MS = AGGREGATE_FOLLOW_UP_DELAYS_MS[0];

export interface AggregateRow {
  session: AggregateSession;
  host: AggregateHostStatus;
}

interface SessionAggregateState {
  // Keyed by host key, in the backend's order.
  hosts: ReadonlyMap<string, AggregateHostStatus>;
  sessionsByHost: ReadonlyMap<string, readonly AggregateSession[]>;
  loaded: boolean;
  // The last listing request failed; cleared by the next successful one.
  error: boolean;
}

const EMPTY: SessionAggregateState = { hosts: new Map(), sessionsByHost: new Map(), loaded: false, error: false };

export const useSessionAggregate = create<SessionAggregateState>(() => EMPTY);

let started = false;
let stopEvents: (() => void) | undefined;
let stopResync: (() => void) | undefined;
let stopPoll: (() => void) | undefined;
// epoch discards replies an account reset or a newer reload has overtaken.
let epoch = 0;
let inFlight = false;
let inFlightLoad: Promise<void> | null = null;
// Events that arrive while a reload is in flight are applied after its reply, which may predate them.
let buffered: TerminalSessionsEvent[] | null = null;
let followUp: ReturnType<typeof setTimeout> | undefined;
let pendingFollowUps = 0;
// Sessions this client ended (forgetAggregateSession), newest last; a listing read before the end still names them.
const ENDED_LIMIT = 256;
const ended = new Set<string>();

function withoutEnded(sessions: readonly AggregateSession[]): readonly AggregateSession[] {
  return ended.size > 0 && sessions.some((session) => ended.has(session.tabId))
    ? sessions.filter((session) => !ended.has(session.tabId))
    : sessions;
}

// newer: the known state of a host was learned after the incoming one, which then must not replace it. Every answer
// (a listing, a failure, offline) carries when it was learned; a pending host carries none and replaces no answer.
function newer(a: AggregateHostStatus | undefined, b: AggregateHostStatus): boolean {
  return a !== undefined && (a.answeredAt ?? 0) > (b.answeredAt ?? 0);
}

// Content equality ignores fetchedAt/answeredAt: a refresh that learned the same state is not a state change.
function sameHostContent(a: AggregateHostStatus, b: AggregateHostStatus): boolean {
  return a.key === b.key && a.kind === b.kind && a.name === b.name &&
    a.sessionId === b.sessionId && a.assetId === b.assetId && a.deviceId === b.deviceId && a.deviceKind === b.deviceKind &&
    a.stateDigest === b.stateDigest && a.helperInstanceId === b.helperInstanceId &&
    a.status === b.status && a.error === b.error && a.errorCode === b.errorCode && Boolean(a.stale) === Boolean(b.stale);
}

function sameSessionContent(a: AggregateSession, b: AggregateSession): boolean {
  const pa = a.attention, pb = b.attention;
  return a.hostKey === b.hostKey && a.tabId === b.tabId && a.title === b.title && a.windowTitle === b.windowTitle &&
    a.createdAt === b.createdAt && a.cols === b.cols && a.rows === b.rows && Boolean(a.dead) === Boolean(b.dead) &&
    (a.exitCode ?? null) === (b.exitCode ?? null) && a.lastOutputAt === b.lastOutputAt &&
    a.detachedAt === b.detachedAt && Boolean(a.attached) === Boolean(b.attached) &&
    pa.tabId === pb.tabId && pa.state === pb.state && pa.confidence === pb.confidence && pa.source === pb.source &&
    pa.reason === pb.reason && pa.since === pb.since && Boolean(pa.seen) === Boolean(pb.seen) &&
    Boolean(pa.notable) === Boolean(pb.notable) && (pa.exitCode ?? null) === (pb.exitCode ?? null) &&
    pa.title === pb.title && pa.body === pb.body && pa.progress?.state === pb.progress?.state &&
    (pa.progress?.value ?? null) === (pb.progress?.value ?? null) && pa.lastInputClient === pb.lastInputClient &&
    pa.version === pb.version;
}

function sameSessionsContent(a: readonly AggregateSession[], b: readonly AggregateSession[]): boolean {
  return a.length === b.length && a.every((item, index) => sameSessionContent(item, b[index]));
}

// applyAggregateList replaces the listing with a reply. A host whose known listing was read after the reply's keeps
// it: an event delivered it while the request was in flight.
export function applyAggregateList(list: AggregateList): void {
  useSessionAggregate.setState((current) => {
    const hosts = new Map<string, AggregateHostStatus>();
    const sessionsByHost = new Map<string, readonly AggregateSession[]>();
    const replied = new Map<string, AggregateSession[]>();
    for (const session of list.sessions) {
      const group = replied.get(session.hostKey) ?? [];
      group.push(session);
      replied.set(session.hostKey, group);
    }
    let changed = !current.loaded || current.error || current.hosts.size !== list.hosts.length;
    for (const host of list.hosts) {
      const known = current.hosts.get(host.key);
      const previous = current.sessionsByHost.get(host.key) ?? [];
      if (known && newer(known, host)) {
        hosts.set(host.key, known);
        sessionsByHost.set(host.key, previous);
        continue;
      }
      const sessions = withoutEnded(replied.get(host.key) ?? []);
      if (known && sameHostContent(known, host) && sameSessionsContent(previous, sessions)) {
        hosts.set(host.key, known);
        sessionsByHost.set(host.key, previous);
        continue;
      }
      changed = true;
      hosts.set(host.key, host);
      sessionsByHost.set(host.key, sessions);
    }
    return changed ? { hosts, sessionsByHost, loaded: true, error: false } : current;
  });
}

// applyAggregateUpdate replaces what is known of one host, unless what is known was read later or already matches.
export function applyAggregateUpdate(update: TerminalSessionsEvent): void {
  if (buffered) {
    buffered.push(update);
    return;
  }
  useSessionAggregate.setState((current) => {
    const known = current.hosts.get(update.host.key);
    if (newer(known, update.host)) return current;
    const sessions = withoutEnded(update.sessions);
    if (known && sameHostContent(known, update.host) && sameSessionsContent(current.sessionsByHost.get(update.host.key) ?? [], sessions)) {
      return current;
    }
    const hosts = new Map(current.hosts);
    hosts.set(update.host.key, update.host);
    const sessionsByHost = new Map(current.sessionsByHost);
    sessionsByHost.set(update.host.key, sessions);
    return { hosts, sessionsByHost, loaded: current.loaded, error: current.error };
  });
  if (update.host.status !== "pending" && ![...useSessionAggregate.getState().hosts.values()].some((host) => host.status === "pending")) {
    pendingFollowUps = 0;
    clearFollowUp();
  }
}

// forgetAggregateSession drops a session this client just ended. Terminal ids are never reused, so a reply or a
// buffered event that still lists it was read before the end (a host cache, or a reload in flight) and it stays out.
export function forgetAggregateSession(tabId: string): void {
  ended.add(tabId);
  if (ended.size > ENDED_LIMIT) ended.delete(ended.values().next().value as string);
  useSessionAggregate.setState((current) => {
    let sessionsByHost: Map<string, readonly AggregateSession[]> | undefined;
    for (const [key, sessions] of current.sessionsByHost) {
      if (!sessions.some((session) => session.tabId === tabId)) continue;
      sessionsByHost ??= new Map(current.sessionsByHost);
      sessionsByHost.set(key, sessions.filter((session) => session.tabId !== tabId));
    }
    return sessionsByHost ? { ...current, sessionsByHost } : current;
  });
}

// patchAggregateSessionTitle immediately updates a matching session's canonical title in the aggregate store
// before the next host listing poll arrives.
export function patchAggregateSessionTitle(tabId: string, title: string, titleCustom: boolean): void {
  const nextTitle = titleCustom ? title : "";
  useSessionAggregate.setState((current) => {
    let sessionsByHost: Map<string, readonly AggregateSession[]> | undefined;
    for (const [key, sessions] of current.sessionsByHost) {
      const index = sessions.findIndex((session) => session.tabId === tabId);
      if (index < 0) continue;
      const existing = sessions[index];
      if (existing.title === nextTitle) continue;
      sessionsByHost ??= new Map(current.sessionsByHost);
      const updated = sessions.slice();
      updated[index] = { ...existing, title: nextTitle };
      sessionsByHost.set(key, updated);
    }
    return sessionsByHost ? { ...current, sessionsByHost } : current;
  });
}

// aggregateRows lists every aggregated session with its host, each session once.
export function aggregateRows(state: Pick<SessionAggregateState, "hosts" | "sessionsByHost">): AggregateRow[] {
  const rows: AggregateRow[] = [];
  const seen = new Set<string>();
  for (const [key, host] of state.hosts) {
    for (const session of state.sessionsByHost.get(key) ?? []) {
      if (seen.has(session.tabId)) continue;
      seen.add(session.tabId);
      rows.push({ session, host });
    }
  }
  return rows;
}

function clearFollowUp(): void {
  if (followUp !== undefined) clearTimeout(followUp);
  followUp = undefined;
}

// reloadSessionAggregate lists every host again. A call while a listing is in flight waits for that one instead.
export function reloadSessionAggregate(waitMs = AGGREGATE_WAIT_MS): Promise<void> {
  if (inFlight && inFlightLoad) return inFlightLoad;
  inFlightLoad = runReload(waitMs);
  return inFlightLoad;
}

async function runReload(waitMs: number): Promise<void> {
  if (inFlight) return;
  inFlight = true;
  clearFollowUp();
  const current = epoch;
  buffered = [];
  let list: AggregateList | undefined;
  try {
    list = await terminalApi.sessionsAggregate(waitMs);
  } catch {
    // The listing is a supplement; the inbox keeps what the awareness store knows. The failure is recorded so the
    // status wall can say so instead of waiting forever.
  }
  if (current !== epoch) return;
  inFlight = false;
  if (!list) useSessionAggregate.setState({ error: true });
  const pending = buffered;
  buffered = null;
  if (list) applyAggregateList(list);
  for (const update of pending) applyAggregateUpdate(update);
  if (list && [...useSessionAggregate.getState().hosts.values()].some((host) => host.status === "pending")) {
    const delay = AGGREGATE_FOLLOW_UP_DELAYS_MS[Math.min(pendingFollowUps, AGGREGATE_FOLLOW_UP_DELAYS_MS.length - 1)];
    pendingFollowUps += 1;
    followUp = setTimeout(() => {
      followUp = undefined;
      void reloadSessionAggregate();
    }, delay);
  } else if (list) {
    pendingFollowUps = 0;
  }
}

export function startSessionAggregateTracking(): void {
  if (started) return;
  started = true;
  const current = epoch;
  void listenEvent<TerminalSessionsEvent>(EVENTS.terminalSessions, applyAggregateUpdate).then((off) => {
    if (current !== epoch || !started) {
      off();
      return;
    }
    stopEvents = off;
  });
  stopResync = onEventsResync(() => void reloadSessionAggregate());
  // Polling stops while the app is hidden and reloads at once when it comes back, as a phone does when opened.
  // Once loaded, periodic polls use a non-blocking snapshot (-1) since live updates arrive over terminal://sessions.
  stopPoll = startPolling(
    () => reloadSessionAggregate(useSessionAggregate.getState().loaded ? AGGREGATE_NON_BLOCKING_WAIT_MS : AGGREGATE_WAIT_MS),
    { intervalMs: AGGREGATE_REFRESH_MS },
  );
}

function resetState(): void {
  epoch += 1;
  inFlight = false;
  buffered = null;
  ended.clear();
  pendingFollowUps = 0;
  clearFollowUp();
  useSessionAggregate.setState(EMPTY);
}

// resetSessionAggregate drops everything listed for the previous account and lists the current one's.
export function resetSessionAggregate(): void {
  resetState();
  if (started) void reloadSessionAggregate();
}

export function resetSessionAggregateForTest(): void {
  started = false;
  stopEvents?.();
  stopEvents = undefined;
  stopResync?.();
  stopResync = undefined;
  stopPoll?.();
  stopPoll = undefined;
  resetState();
}

// A remote desktop is a session of this client's own workspaces: no host lists it, so it joins the overview from the
// open workspaces instead of the cross-host listing.
export interface RemoteOverviewRow {
  // The UI tab id.
  tabId: string;
  title: string;
  hostName: string;
  protocol: "rdp" | "vnc";
  status: RemoteStatus;
  thumb?: string;
}

export function remoteOverviewRows(
  workspaces: readonly Workspace[],
  entries: Readonly<Record<string, RemoteEntry>>,
): RemoteOverviewRow[] {
  const rows: RemoteOverviewRow[] = [];
  for (const workspace of workspaces) {
    if (workspace.kind !== "remote") continue;
    for (const pane of workspace.panes) {
      for (const tab of pane.tabs) {
        if (tab.kind !== "remote") continue;
        const entry = entries[tab.id];
        rows.push({
          tabId: tab.id,
          title: tab.title,
          hostName: workspace.title,
          protocol: workspace.assetKind === "vnc" ? "vnc" : "rdp",
          status: entry?.status ?? "disconnected",
          thumb: entry?.thumb,
        });
      }
    }
  }
  return rows;
}
