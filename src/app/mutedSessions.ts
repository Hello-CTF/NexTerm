import { useSyncExternalStore } from "react";
import { createSyncedPreference } from "./syncedPreference";

// A muted session's needs_me and just_finished states are hidden everywhere: no notification, no inbox entry, no
// badge; its output does not light the unread dot on its tab either. The list follows the account, so muting on one device mutes on all of them; a durable terminal keeps its
// tab id on every device that takes it over.
export const MUTED_SESSIONS_PREFERENCE_KEY = "terminal.mutedSessions";
const STORAGE_KEY = "nexterm.mutedSessions.v1";

// The limit internal/account/preferences.go enforces; muting past it forgets the oldest entries, which mostly name
// sessions that ended long ago.
export const MUTED_SESSIONS_LIMIT = 200;

// A temporary terminal's tab id is 32 lowercase hex characters; a durable terminal's is the 26-character id the backend
// generates with ids.New, the same on every device. internal/account/preferences.go accepts exactly these two forms.
const TAB_ID = /^(?:[0-9a-f]{32}|[0-9A-Za-z]{26})$/;

export function parseMutedSessions(value: unknown): string[] | null {
  if (!Array.isArray(value)) return null;
  const ids: string[] = [];
  for (const entry of value) {
    if (typeof entry === "string" && TAB_ID.test(entry) && !ids.includes(entry)) ids.push(entry);
  }
  return ids.slice(-MUTED_SESSIONS_LIMIT);
}

// reconcileMutedSessions replays what this device changed while the account view was not loaded (the difference
// between the list it showed then and the one it saved) onto the account's list, so a mute or unmute made in that
// window is kept and changes made on other devices meanwhile are not undone. A device list from before the account
// has no base and is added as a whole.
export function reconcileMutedSessions(account: string[], saved: string[], base: string[] | null): string[] {
  const before = new Set(base ?? []);
  const after = new Set(saved);
  const added = saved.filter((id) => !before.has(id));
  const removed = new Set(base ? base.filter((id) => !after.has(id)) : []);
  const next = account.filter((id) => !removed.has(id));
  for (const id of added) if (!next.includes(id)) next.push(id);
  return next.slice(-MUTED_SESSIONS_LIMIT);
}

const mutedSessions = createSyncedPreference<string[]>({
  key: MUTED_SESSIONS_PREFERENCE_KEY,
  localKey: STORAGE_KEY,
  parse: parseMutedSessions,
  fallback: () => [],
  reconcile: reconcileMutedSessions,
});

let cachedList: readonly string[] | null = null;
let cachedSet: ReadonlySet<string> = new Set();

function mutedSet(): ReadonlySet<string> {
  const list = mutedSessions.get();
  if (list !== cachedList) {
    cachedList = list;
    cachedSet = new Set(list);
  }
  return cachedSet;
}

export function isSessionMuted(tabId: string | undefined): boolean {
  return Boolean(tabId) && mutedSet().has(tabId as string);
}

export function subscribeMutedSessions(listener: () => void): () => void {
  return mutedSessions.subscribe(listener);
}

export function useSessionMuted(tabId: string | undefined): boolean {
  return useSyncExternalStore(mutedSessions.subscribe, () => isSessionMuted(tabId));
}

// setSessionMuted rejects when the tab id cannot be stored or the account write fails; the previous list is shown
// again then.
export async function setSessionMuted(tabId: string, muted: boolean): Promise<void> {
  if (!TAB_ID.test(tabId)) throw new Error(`unsupported terminal tab id: ${tabId}`);
  // Applied to the account's current list, so a session muted on another device since the last refresh stays muted.
  await mutedSessions.update((list) => {
    const next = list.filter((id) => id !== tabId);
    if (muted) next.push(tabId);
    return next.slice(-MUTED_SESSIONS_LIMIT);
  });
}

export function useMutedSessionSet(): ReadonlySet<string> {
  return useSyncExternalStore(mutedSessions.subscribe, mutedSet);
}
