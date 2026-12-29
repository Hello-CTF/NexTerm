import { useSyncExternalStore } from "react";
import { editList, liveItems, mergeLists, parseMergedList, type MergedItem, type MergedList } from "./mergedList";
import {
  accountPreferencesReady,
  getAccountOverrides,
  getAccountPreferenceStore,
  subscribeAccountOverrides,
  type AccountPreferenceStore,
} from "./preferences";
import { createSyncedPreference } from "./syncedPreference";

// A muted session's needs_me and just_finished states are hidden everywhere: no notification, no inbox entry, no
// badge; its output does not light the unread dot on its tab either. The list follows the account as a CRDT merge set
// (internal/mergeset), so concurrent mute/unmute edits across devices converge entry by entry without overwriting each
// other; a durable terminal keeps its tab id on every device that takes it over.
export const MUTED_SESSIONS_PREFERENCE_KEY = "terminal.mutedSessionSet";
export const LEGACY_MUTED_SESSIONS_PREFERENCE_KEY = "terminal.mutedSessions";
const STORAGE_KEY = "nexterm.mutedSessions.v1";

// Bounds the live muted sessions kept by the client; muting past it forgets the oldest entries, which mostly name
// sessions that ended long ago.
export const MUTED_SESSIONS_LIMIT = 200;

// A Docker exec tab's id is 32 lowercase hex characters; any other terminal's is the 26-character id the backend
// generates with ids.New. internal/account/preferences.go accepts exactly these two forms.
const TAB_ID = /^(?:[0-9a-f]{32}|[0-9A-Za-z]{26})$/;

export function parseMutedSessions(value: unknown): string[] | null {
  if (!Array.isArray(value)) return null;
  const ids: string[] = [];
  for (const entry of value) {
    if (typeof entry === "string" && TAB_ID.test(entry) && !ids.includes(entry)) ids.push(entry);
  }
  return ids.slice(-MUTED_SESSIONS_LIMIT);
}

function trimMutedItems(items: MergedItem[]): MergedItem[] {
  const live = items.filter((item) => !item.removed);
  const removed = items.filter((item) => item.removed);
  if (live.length <= MUTED_SESSIONS_LIMIT && removed.length <= MUTED_SESSIONS_LIMIT) return items;
  const newestFirst = (a: MergedItem, b: MergedItem) => (b.at !== a.at ? b.at - a.at : a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
  const keptLive = live.length > MUTED_SESSIONS_LIMIT ? [...live].sort(newestFirst).slice(0, MUTED_SESSIONS_LIMIT) : live;
  const keptRemoved = removed.length > MUTED_SESSIONS_LIMIT ? [...removed].sort(newestFirst).slice(0, MUTED_SESSIONS_LIMIT) : removed;
  return [...keptLive, ...keptRemoved].sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
}

export function parseMutedSessionSet(raw: unknown): MergedList | null {
  const parsed = parseMergedList(
    raw,
    (value) => (value === undefined ? undefined : null),
    (entry) => (typeof entry === "string" && TAB_ID.test(entry) ? { id: entry } : null),
  );
  if (!parsed) return null;
  const valid = parsed.items.filter((item) => TAB_ID.test(item.id));
  return { items: trimMutedItems(valid) };
}

const mutedSessions = createSyncedPreference<MergedList>({
  key: MUTED_SESSIONS_PREFERENCE_KEY,
  localKey: STORAGE_KEY,
  parse: parseMutedSessionSet,
  fallback: () => ({ items: [] }),
  reconcile: (account, saved) => ({ items: trimMutedItems(mergeLists(account, saved).items) }),
});

// One-time migration from the legacy LWW array key ("terminal.mutedSessions") when an account has not yet populated
// "terminal.mutedSessionSet". Older clients still read the legacy key without error.
let migratedStore: AccountPreferenceStore | null = null;
function maybeMigrateLegacyMutedSessions(): void {
  const store = getAccountPreferenceStore();
  if (!store) {
    migratedStore = null;
    return;
  }
  if (!accountPreferencesReady() || migratedStore === store) return;
  const overrides = getAccountOverrides();
  const current = MUTED_SESSIONS_PREFERENCE_KEY in overrides ? parseMutedSessionSet(overrides[MUTED_SESSIONS_PREFERENCE_KEY]) : null;
  if (current && current.items.length > 0) {
    migratedStore = store;
    return;
  }
  if (!(LEGACY_MUTED_SESSIONS_PREFERENCE_KEY in overrides)) return;
  const legacyIds = parseMutedSessions(overrides[LEGACY_MUTED_SESSIONS_PREFERENCE_KEY]);
  if (!legacyIds || legacyIds.length === 0) {
    migratedStore = store;
    return;
  }
  migratedStore = store;
  const migrated = mergeLists(mutedSessions.get(), { items: legacyIds.map((id) => ({ id, at: 1 })) });
  mutedSessions.set({ items: trimMutedItems(migrated.items) }).catch(() => {
    if (migratedStore === store) migratedStore = null;
  });
}

subscribeAccountOverrides(maybeMigrateLegacyMutedSessions);
maybeMigrateLegacyMutedSessions();

let cachedList: MergedList | null = null;
let cachedSet: ReadonlySet<string> = new Set();

function mutedSet(): ReadonlySet<string> {
  const list = mutedSessions.get();
  if (list !== cachedList) {
    cachedList = list;
    cachedSet = new Set(liveItems(list).map((item) => item.id));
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
  await mutedSessions.update((list) => {
    const edited = editList(list, tabId, muted ? {} : { removed: true });
    return { items: trimMutedItems(edited.items) };
  });
}

export function useMutedSessionSet(): ReadonlySet<string> {
  return useSyncExternalStore(mutedSessions.subscribe, mutedSet);
}
