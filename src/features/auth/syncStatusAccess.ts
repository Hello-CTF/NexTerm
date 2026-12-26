import { useEffect, useSyncExternalStore } from "react";
import { syncApi } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import { startPolling } from "../../app/usePolling";
import { onShellSyncStatus } from "../../app/syncEvents";
import { useUi } from "../../app/store";
import type { AccountLink, SyncStatus } from "../../ipc/types";

// Components without a guaranteed QueryClientProvider (TerminalPane, BackgroundSessions) and the status bar share one
// desktop sync status/link subscription: AppShell's single sync://status listener, the auto-sync round-complete feed
// and one slow backup poll instead of per-view intervals and query invalidations.
const SYNC_STATUS_POLL_MS = 60_000;

// DesktopSyncHealth mirrors a query pair: the last successful status/link reads plus the latest read errors.
export interface DesktopSyncHealth {
  loaded: boolean;
  status: SyncStatus | undefined;
  statusError: unknown;
  link: AccountLink | undefined;
  linkError: unknown;
}

const EMPTY_HEALTH: DesktopSyncHealth = {
  loaded: false,
  status: undefined,
  statusError: null,
  link: undefined,
  linkError: null,
};

interface SyncAccessSnapshot {
  loggedIn: boolean;
  signInAgain: boolean;
  scope: string | null;
  // checking masks the previous account's rows only until the first scope answer, or after a runtime reset.
  checking: boolean;
  statusLoaded: boolean;
  scopeLoaded: boolean;
  epoch: number;
  health: DesktopSyncHealth;
  // identity is the account the last fully successful status+link read named; undefined until one succeeds.
  identity: string | undefined;
}

const EMPTY_SNAPSHOT: SyncAccessSnapshot = {
  loggedIn: false,
  signInAgain: false,
  scope: null,
  checking: true,
  statusLoaded: false,
  scopeLoaded: false,
  epoch: -1,
  health: EMPTY_HEALTH,
  identity: undefined,
};

function scopeOf(status: SyncStatus | null, link: AccountLink | null): string | null {
  return status?.loggedIn && status.userId && status.username && link?.url && link.username === status.username
    ? JSON.stringify([link.url, status.userId, status.username])
    : null;
}

function errorSignature(error: unknown): string {
  if (error === null || error === undefined) return "";
  if (typeof error === "object") {
    const { code, message } = error as { code?: unknown; message?: unknown };
    return `${String(code ?? "")}:${String(message ?? "")}`;
  }
  return String(error);
}

function healthSignature(health: DesktopSyncHealth): string {
  return JSON.stringify([
    health.loaded,
    health.status ?? null,
    errorSignature(health.statusError),
    health.link ?? null,
    errorSignature(health.linkError),
  ]);
}

type Settled<T> = { ok: true; value: T } | { ok: false; error: unknown };

function settle<T>(read: () => Promise<T>): Promise<Settled<T>> {
  return Promise.resolve()
    .then(read)
    .then(
      (value): Settled<T> => ({ ok: true, value }),
      (error: unknown): Settled<T> => ({ ok: false, error }),
    );
}

let snapshot = EMPTY_SNAPSHOT;
const statusListeners = new Set<() => void>();
const scopeListeners = new Set<() => void>();
const healthListeners = new Set<() => void>();
const identityHandlers = new Set<() => void>();
let unlisten: (() => void) | undefined;
let stopPoll: (() => void) | undefined;
let listening: Promise<void> | null = null;
let generation = 0;
let ready = false;
let statusInFlight: Promise<void> | null = null;
let statusDirty = false;
let fullInFlight: Promise<void> | null = null;
let fullDirty = false;

function notify(listeners: Set<() => void>): void {
  for (const listener of [...listeners]) listener();
}

function hasListeners(): boolean {
  return statusListeners.size > 0 || scopeListeners.size > 0 || healthListeners.size > 0;
}

function needsFullRead(): boolean {
  return scopeListeners.size > 0 || healthListeners.size > 0;
}

// refreshStatus reads sync_status alone for loggedIn-only consumers. A refresh forced by an event while a read is in
// flight cannot trust that read (it may predate the change), so it marks the store dirty and one more read follows.
function refreshStatus(markDirty = false): Promise<void> {
  if (statusInFlight) {
    if (markDirty) statusDirty = true;
    return statusInFlight;
  }
  const current = generation;
  const read: Promise<void> = Promise.resolve()
    .then(() => syncApi.status())
    .then(
      (status) => ({ loggedIn: status?.loggedIn === true, signInAgain: status?.signInAgain === true }),
      () => ({ loggedIn: false, signInAgain: false }),
    )
    .then(({ loggedIn, signInAgain }) => {
      if (current !== generation) return;
      if (snapshot.statusLoaded && snapshot.loggedIn === loggedIn && snapshot.signInAgain === signInAgain) return;
      snapshot = { ...snapshot, loggedIn, signInAgain, statusLoaded: true };
      notify(statusListeners);
    })
    .finally(() => {
      if (statusInFlight === read) statusInFlight = null;
      if (current !== generation || !statusDirty) return;
      statusDirty = false;
      if (hasListeners()) void refreshActive(false);
    });
  statusInFlight = read;
  return read;
}

// refreshFull reads status and link together for scope, health and identity consumers (see refreshStatus for markDirty).
// fromEvent marks a read caused by a sync event: only such a read may report an account change. The backup poll can
// land inside a 401 re-login, where the session reads as logged out for a moment, so it never reports one.
function refreshFull(force = false, markDirty = false, fromEvent = false): Promise<void> {
  if (fullInFlight) {
    if (markDirty) fullDirty = true;
    return fullInFlight;
  }
  const epoch = useUi.getState().workspaceRuntimeEpoch;
  if (!force && snapshot.scopeLoaded && snapshot.epoch === epoch && (healthListeners.size === 0 || snapshot.health.loaded)) {
    return Promise.resolve();
  }
  const current = generation;
  const read: Promise<void> = Promise.all([settle(() => syncApi.status()), settle(() => syncApi.linkGet())])
    .then(([statusRead, linkRead]) => {
      if (current !== generation) return;
      const status = statusRead.ok ? statusRead.value : null;
      const link = linkRead.ok ? linkRead.value : null;
      const currentEpoch = useUi.getState().workspaceRuntimeEpoch;
      const scope = scopeOf(status, link);
      const loggedIn = status?.loggedIn ?? false;
      const signInAgain = status?.signInAgain === true;
      const statusChanged = !snapshot.statusLoaded || snapshot.loggedIn !== loggedIn || snapshot.signInAgain !== signInAgain;
      const scopeChanged = snapshot.epoch !== currentEpoch || snapshot.scope !== scope || snapshot.checking;
      const nextHealth: DesktopSyncHealth = {
        loaded: true,
        status: status ?? snapshot.health.status,
        statusError: statusRead.ok ? null : statusRead.error,
        link: link ?? snapshot.health.link,
        linkError: linkRead.ok ? null : linkRead.error,
      };
      const healthChanged = healthSignature(nextHealth) !== healthSignature(snapshot.health);
      // Only a pair of successful reads names an account: a failed read is unknown, not logged out. A read that no
      // event caused only sets the first baseline, so the next event-caused read still sees any change.
      const observed = status && link
        ? JSON.stringify([status.loggedIn, status.userId ?? "", status.username ?? "", link.url, link.username])
        : undefined;
      const identity = observed !== undefined && (fromEvent || snapshot.identity === undefined) ? observed : snapshot.identity;
      const identityChanged = snapshot.identity !== undefined && identity !== snapshot.identity;
      snapshot = {
        ...snapshot,
        loggedIn,
        signInAgain,
        statusLoaded: true,
        health: healthChanged ? nextHealth : snapshot.health,
        identity,
        ...(currentEpoch === epoch ? { scope, checking: false, scopeLoaded: true, epoch } : {}),
      };
      if (statusChanged) notify(statusListeners);
      if (scopeChanged) notify(scopeListeners);
      if (healthChanged) notify(healthListeners);
      if (identityChanged) notify(identityHandlers);
    })
    .finally(() => {
      if (fullInFlight === read) fullInFlight = null;
      if (current !== generation) return;
      if (fullDirty) {
        fullDirty = false;
        if (needsFullRead()) void refreshFull(true, false, true);
        else if (statusListeners.size > 0) void refreshStatus();
        return;
      }
      if (scopeListeners.size > 0 && snapshot.epoch !== useUi.getState().workspaceRuntimeEpoch) void refreshFull();
    });
  fullInFlight = read;
  return read;
}

// markDirty is set for event-caused refreshes (see refreshStatus and refreshFull).
function refreshActive(markDirty: boolean): Promise<void> {
  if (needsFullRead()) return refreshFull(true, markDirty, markDirty);
  if (statusListeners.size > 0) return refreshStatus(markDirty);
  return Promise.resolve();
}

function ensureStarted(): void {
  if (listening) return;
  const current = ++generation;
  ready = false;
  listening = Promise.resolve()
    .then(() => onShellSyncStatus(() => void refreshActive(true)))
    .then(
      (off) => {
        if (current !== generation || !hasListeners()) {
          off();
          return;
        }
        unlisten = off;
      },
      () => undefined,
    )
    .finally(() => {
      if (current !== generation) return;
      ready = true;
      if (!hasListeners()) return;
      stopPoll = startPolling(() => refreshActive(false), { intervalMs: SYNC_STATUS_POLL_MS, immediate: false });
      void refreshActive(false);
    });
}

function release(): void {
  if (hasListeners()) return;
  generation += 1;
  unlisten?.();
  unlisten = undefined;
  stopPoll?.();
  stopPoll = undefined;
  listening = null;
  ready = false;
  statusDirty = false;
  fullDirty = false;
  statusInFlight = null;
  fullInFlight = null;
  snapshot = EMPTY_SNAPSHOT;
}

function subscribeStatus(listener: () => void): () => void {
  if (WEB) return () => {};
  statusListeners.add(listener);
  ensureStarted();
  if (ready && !needsFullRead()) void refreshStatus();
  return () => {
    statusListeners.delete(listener);
    release();
  };
}

function subscribeScope(listener: () => void): () => void {
  if (WEB) return () => {};
  scopeListeners.add(listener);
  ensureStarted();
  if (ready) void refreshFull();
  return () => {
    scopeListeners.delete(listener);
    release();
  };
}

function subscribeHealth(listener: () => void): () => void {
  if (WEB) return () => {};
  healthListeners.add(listener);
  ensureStarted();
  if (ready) void refreshFull();
  return () => {
    healthListeners.delete(listener);
    release();
  };
}

const getLoggedIn = () => snapshot.loggedIn;
const getSignInAgain = () => snapshot.signInAgain;
const getScope = () => snapshot.scope;
const getEpoch = () => snapshot.epoch;
const getChecking = () => snapshot.checking;
const getHealth = () => snapshot.health;
const getEmptyHealth = () => EMPTY_HEALTH;

export function useDesktopSyncLoggedIn(): boolean {
  return useSyncExternalStore(subscribeStatus, getLoggedIn);
}

export function useDesktopSyncSignInAgain(): boolean {
  return useSyncExternalStore(subscribeStatus, getSignInAgain);
}

export function useDesktopSyncScope(): { scope: string | null; checking: boolean } {
  const runtimeEpoch = useUi((state) => state.workspaceRuntimeEpoch);
  const scope = useSyncExternalStore(subscribeScope, getScope);
  const epoch = useSyncExternalStore(subscribeScope, getEpoch);
  const checking = useSyncExternalStore(subscribeScope, getChecking);
  const staleEpoch = epoch !== runtimeEpoch;
  useEffect(() => {
    if (!WEB && staleEpoch && ready) void refreshFull();
  }, [staleEpoch, runtimeEpoch]);
  return { scope: WEB || staleEpoch ? null : scope, checking: !WEB && (checking || staleEpoch) };
}

// useDesktopSyncHealth is the status bar's sync status and link; it stays at the empty value in the browser.
export function useDesktopSyncHealth(): DesktopSyncHealth {
  return useSyncExternalStore(subscribeHealth, WEB ? getEmptyHealth : getHealth);
}

// refreshDesktopSyncAccess rereads the shared status after a sync round; a read already in flight is followed by one more.
export function refreshDesktopSyncAccess(): void {
  if (WEB || !hasListeners() || !ready) return;
  void refreshActive(true);
}

// onDesktopSyncIdentityChange calls handler when a successful status+link read names a different account or login
// state than the previous successful one (never for the first read). It keeps the shared reads running meanwhile.
export function onDesktopSyncIdentityChange(handler: () => void): () => void {
  if (WEB) return () => {};
  const keepAlive = () => {};
  identityHandlers.add(handler);
  const unsubscribe = subscribeHealth(keepAlive);
  return () => {
    identityHandlers.delete(handler);
    unsubscribe();
  };
}

export function resetDesktopSyncAccessForTest(): void {
  statusListeners.clear();
  scopeListeners.clear();
  healthListeners.clear();
  identityHandlers.clear();
  release();
}
