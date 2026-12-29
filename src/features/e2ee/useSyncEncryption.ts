import { useSyncExternalStore } from "react";
import { syncApi } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import { listenEvent } from "../../ipc/events";
import type { SyncStatus } from "../../ipc/types";

/** A locked vault hides the state of the account. The last known one stays, so that no open window is lost over it. */
function encryptedStatus(status: SyncStatus | undefined, last: SyncStatus | null): SyncStatus | null {
  if (status?.encryption) return status;
  const paused = status?.paused === true;
  return paused && last && (!status?.userId || !last.userId || status.userId === last.userId) ? last : null;
}

/** What a round of sync can change about the account, without its counters and times. */
const accountOf = (status: SyncStatus | null) =>
  JSON.stringify(status && [status.loggedIn, !!status.paused, status.userId, status.username, status.encryption, !!status.encryptionEnding, status.encryptionServer, status.encryptionElsewhere, status.encryptionMembers]);

interface Read {
  status: SyncStatus | null;
  latest: SyncStatus | null;
  version: number;
}

const INITIAL_READ: Read = { status: null, latest: null, version: 0 };

let currentRead: Read = INITIAL_READ;
const listeners = new Set<() => void>();
let sequence = 0;
// Kept until an answer arrives, so that the end of a round cannot swallow a change of the devices.
let changed = false;
let dirtyWhileHidden = false;
let generation = 0;
let unlisteners: (() => void)[] = [];
let visibilityListening = false;

function notify(): void {
  for (const listener of listeners) listener();
}

function load(force: boolean): void {
  if (WEB) return;
  changed ||= force;
  const mine = ++sequence;
  syncApi.status().then(
    (status) => {
      if (mine !== sequence) return;
      const forced = changed;
      changed = false;
      const nextLatest = status ?? null;
      if (forced || accountOf(nextLatest) !== accountOf(currentRead.latest)) {
        currentRead = {
          status: encryptedStatus(status, currentRead.status),
          latest: nextLatest,
          version: currentRead.version + 1,
        };
        notify();
      }
    },
    () => undefined, // The account card reports that the status cannot be read; the last known one stays here.
  );
}

const reload = (): void => load(true);

function onVisibilityChange(): void {
  if (typeof document === "undefined" || document.hidden || !dirtyWhileHidden) return;
  dirtyWhileHidden = false;
  load(false);
}

function start(): void {
  if (WEB) return;
  const current = ++generation;
  const listen = (topic: string, handler: () => void) =>
    void listenEvent(topic, handler).then((off) => {
      if (current === generation) unlisteners.push(off);
      else off();
    });
  listen("sync://status", reload);
  listen("sync://round-complete", () => {
    if (typeof document !== "undefined" && document.hidden) {
      dirtyWhileHidden = true;
      return;
    }
    load(false);
  });
  if (typeof document !== "undefined" && !visibilityListening) {
    visibilityListening = true;
    document.addEventListener("visibilitychange", onVisibilityChange);
  }
  reload();
}

function stop(): void {
  generation += 1;
  sequence += 1;
  changed = false;
  dirtyWhileHidden = false;
  for (const off of unlisteners) off();
  unlisteners = [];
  if (visibilityListening && typeof document !== "undefined") {
    document.removeEventListener("visibilitychange", onVisibilityChange);
  }
  visibilityListening = false;
  currentRead = INITIAL_READ;
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  if (listeners.size === 1) start();
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0) stop();
  };
}

function getSnapshot(): Read {
  return currentRead;
}

export function resetSyncEncryptionForTest(): void {
  listeners.clear();
  stop();
}

/**
 * The sync status of an account this device knows as end-to-end encrypted, or null for every other account and in the
 * browser. `latest` is the last answer for any account. `version` rises with every reading after "sync://status", also
 * when only the devices of the account changed. A background round reports only its end, although it is what learns of a
 * removal, a device added elsewhere, a switch on another device or a restored server, so the status is read then as well; without a change of the
 * account nothing follows from it.
 */
export function useSyncEncryption(): Read & { reload: () => void } {
  const read = useSyncExternalStore(subscribe, getSnapshot);
  return { ...read, reload };
}
