import { useEffect, useSyncExternalStore } from "react";
import { syncApi } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import { startPolling } from "../../app/usePolling";
import { onShellSyncStatus } from "../../app/syncEvents";
import { useUi } from "../../app/store";
import type { AccountLink, SyncStatus } from "../../ipc/types";

// Components without a guaranteed QueryClientProvider (TerminalPane, BackgroundSessions) share one desktop sync
// status/scope subscription: one sync://status listener and one slow backup poll instead of per-pane intervals.
const SYNC_STATUS_POLL_MS = 30_000;

interface SyncAccessSnapshot {
  loggedIn: boolean;
  scope: string | null;
  // checking masks the previous account's rows only until the first scope answer, or after a runtime reset.
  checking: boolean;
  statusLoaded: boolean;
  scopeLoaded: boolean;
  epoch: number;
}

const EMPTY_SNAPSHOT: SyncAccessSnapshot = {
  loggedIn: false,
  scope: null,
  checking: true,
  statusLoaded: false,
  scopeLoaded: false,
  epoch: -1,
};

function scopeOf(status: SyncStatus | null, link: AccountLink | null): string | null {
  return status?.loggedIn && status.userId && status.username && link?.url && link.username === status.username
    ? JSON.stringify([link.url, status.userId, status.username])
    : null;
}

let snapshot = EMPTY_SNAPSHOT;
const statusListeners = new Set<() => void>();
const scopeListeners = new Set<() => void>();
let unlisten: (() => void) | undefined;
let stopPoll: (() => void) | undefined;
let listening: Promise<void> | null = null;
let generation = 0;
let ready = false;
let statusInFlight: Promise<void> | null = null;
let scopeInFlight: Promise<void> | null = null;

function notify(listeners: Set<() => void>): void {
  for (const listener of [...listeners]) listener();
}

function refreshStatus(): Promise<void> {
  if (statusInFlight) return statusInFlight;
  statusInFlight = Promise.resolve()
    .then(() => syncApi.status())
    .then(
      (status) => status?.loggedIn === true,
      () => false,
    )
    .then((loggedIn) => {
      if (snapshot.statusLoaded && snapshot.loggedIn === loggedIn) return;
      snapshot = { ...snapshot, loggedIn, statusLoaded: true };
      notify(statusListeners);
    })
    .finally(() => {
      statusInFlight = null;
    });
  return statusInFlight;
}

function refreshScope(force = false): Promise<void> {
  if (scopeInFlight) return scopeInFlight;
  const epoch = useUi.getState().workspaceRuntimeEpoch;
  if (!force && snapshot.scopeLoaded && snapshot.epoch === epoch) return Promise.resolve();
  scopeInFlight = Promise.all([
    Promise.resolve().then(() => syncApi.status()).catch(() => null),
    Promise.resolve().then(() => syncApi.linkGet()).catch(() => null),
  ])
    .then(([status, link]) => {
      const currentEpoch = useUi.getState().workspaceRuntimeEpoch;
      const scope = scopeOf(status, link);
      const loggedIn = status?.loggedIn ?? false;
      const statusChanged = !snapshot.statusLoaded || snapshot.loggedIn !== loggedIn;
      const scopeChanged = snapshot.epoch !== currentEpoch || snapshot.scope !== scope || snapshot.checking;
      snapshot = {
        ...snapshot,
        loggedIn,
        statusLoaded: true,
        ...(currentEpoch === epoch ? { scope, checking: false, scopeLoaded: true, epoch } : {}),
      };
      if (statusChanged) notify(statusListeners);
      if (scopeChanged) notify(scopeListeners);
    })
    .finally(() => {
      scopeInFlight = null;
      if (scopeListeners.size > 0 && snapshot.epoch !== useUi.getState().workspaceRuntimeEpoch) void refreshScope();
    });
  return scopeInFlight;
}

function refreshActive(): void {
  if (scopeListeners.size > 0) void refreshScope(true);
  else if (statusListeners.size > 0) void refreshStatus();
}

function ensureStarted(): void {
  if (listening) return;
  const current = ++generation;
  ready = false;
  listening = Promise.resolve()
    .then(() => onShellSyncStatus(refreshActive))
    .then(
      (off) => {
        if (current !== generation || (statusListeners.size === 0 && scopeListeners.size === 0)) {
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
      if (statusListeners.size === 0 && scopeListeners.size === 0) return;
      stopPoll = startPolling(refreshActive, { intervalMs: SYNC_STATUS_POLL_MS, immediate: false });
      refreshActive();
    });
}

function release(): void {
  if (statusListeners.size > 0 || scopeListeners.size > 0) return;
  generation += 1;
  unlisten?.();
  unlisten = undefined;
  stopPoll?.();
  stopPoll = undefined;
  listening = null;
  ready = false;
  snapshot = EMPTY_SNAPSHOT;
}

function subscribeStatus(listener: () => void): () => void {
  if (WEB) return () => {};
  statusListeners.add(listener);
  ensureStarted();
  if (ready && scopeListeners.size === 0) void refreshStatus();
  return () => {
    statusListeners.delete(listener);
    release();
  };
}

function subscribeScope(listener: () => void): () => void {
  if (WEB) return () => {};
  scopeListeners.add(listener);
  ensureStarted();
  if (ready) void refreshScope();
  return () => {
    scopeListeners.delete(listener);
    release();
  };
}

const getLoggedIn = () => snapshot.loggedIn;
const getScope = () => snapshot.scope;
const getEpoch = () => snapshot.epoch;
const getChecking = () => snapshot.checking;

export function useDesktopSyncLoggedIn(): boolean {
  return useSyncExternalStore(subscribeStatus, getLoggedIn);
}

export function useDesktopSyncScope(): { scope: string | null; checking: boolean } {
  const runtimeEpoch = useUi((state) => state.workspaceRuntimeEpoch);
  const scope = useSyncExternalStore(subscribeScope, getScope);
  const epoch = useSyncExternalStore(subscribeScope, getEpoch);
  const checking = useSyncExternalStore(subscribeScope, getChecking);
  const staleEpoch = epoch !== runtimeEpoch;
  useEffect(() => {
    if (!WEB && staleEpoch && ready) void refreshScope();
  }, [staleEpoch, runtimeEpoch]);
  return { scope: WEB || staleEpoch ? null : scope, checking: !WEB && (checking || staleEpoch) };
}
