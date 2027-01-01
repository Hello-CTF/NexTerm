import type { SyncedPreferenceKey } from "../../app/syncedPreferenceKeys";
import { useSyncExternalStore } from "react";
import { createSyncedPreference, type SyncedPreference } from "../../app/syncedPreference";

// Which attention states pop a system notification is the user's choice and follows the account to its other devices
// (account preferences notifications.*). Whether this device shows system notifications at all stays on the device:
// it goes with the operating system's permission, which each phone, browser or desktop grants on its own, and a
// user who silences one machine (a shared screen, a muted laptop) still wants the others to notify.
export interface NotificationPrefs {
  // system lets this device show operating system notifications at all. Device only.
  system: boolean;
  // needsMe: a session rang the bell, sent a notification, reported a progress error or matched a state rule that
  // asks for the user.
  needsMe: boolean;
  // finished: a long command (the helper's notable threshold) finished.
  finished: boolean;
  // ai: the AI assistant's notify tool.
  ai: boolean;
  // deviceAlerts: a managed device crossed an alert rule or recovered.
  deviceAlerts: boolean;
}

export type NotificationCategory = Exclude<keyof NotificationPrefs, "system">;

export const DEFAULT_NOTIFICATION_PREFS: NotificationPrefs = { system: true, needsMe: true, finished: true, ai: true, deviceAlerts: true };

export const NOTIFICATION_CATEGORIES: readonly NotificationCategory[] = ["needsMe", "finished", "ai", "deviceAlerts"];

// The account preference key of each category, declared in internal/account/preferences.go.
export const NOTIFICATION_PREFERENCE_KEYS: Record<NotificationCategory, SyncedPreferenceKey> = {
  needsMe: "notifications.needsMe",
  finished: "notifications.finished",
  ai: "notifications.ai",
  deviceAlerts: "notifications.deviceAlerts",
};

// Device-only storage for the system notification switch.
const STORAGE_KEY = "nexterm.notifications.v1";

function categoryLocalKey(category: NotificationCategory): string {
  return `nexterm.notifications.${category}.v1`;
}

const parseBoolean = (value: unknown): boolean | null => (typeof value === "boolean" ? value : null);

// A choice saved while the account view was not loaded wins when it changed what the device showed; a device value
// from before the account (no base) never replaces the account's.
export function reconcileNotificationCategory(account: boolean, saved: boolean, base: boolean | null): boolean {
  return base !== null && saved !== base ? saved : account;
}

function readSystemStorage(): Record<string, unknown> | null {
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    if (!raw) return null;
    const parsed: unknown = JSON.parse(raw);
    return typeof parsed === "object" && parsed !== null && !Array.isArray(parsed) ? (parsed as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

const categoryPreferences = Object.fromEntries(
  NOTIFICATION_CATEGORIES.map((category) => [
    category,
    createSyncedPreference<boolean>({
      key: NOTIFICATION_PREFERENCE_KEYS[category],
      localKey: categoryLocalKey(category),
      parse: parseBoolean,
      fallback: () => DEFAULT_NOTIFICATION_PREFS[category],
      // The last value the account confirmed keeps applying while the account view loads (a desktop start, a locked
      // vault), so a type turned off does not pop notifications in that window.
      reconcile: reconcileNotificationCategory,
    }),
  ]),
) as Record<NotificationCategory, SyncedPreference<boolean>>;

// The system switch chosen in this session, kept in memory too so it applies when the device storage cannot be written.
let systemChoice: boolean | null = null;
const listeners = new Set<() => void>();
let snapshot: NotificationPrefs | null = null;
let snapshotSignature = "";

function readSystem(): boolean {
  if (systemChoice !== null) return systemChoice;
  const value = readSystemStorage()?.system;
  return typeof value === "boolean" ? value : DEFAULT_NOTIFICATION_PREFS.system;
}

export function getNotificationPrefs(): NotificationPrefs {
  const next: NotificationPrefs = {
    system: readSystem(),
    needsMe: categoryPreferences.needsMe.get(),
    finished: categoryPreferences.finished.get(),
    ai: categoryPreferences.ai.get(),
    deviceAlerts: categoryPreferences.deviceAlerts.get(),
  };
  // The previous object is returned while nothing changed, which keeps useSyncExternalStore stable.
  const signature = JSON.stringify(next);
  if (snapshot === null || signature !== snapshotSignature) {
    snapshot = next;
    snapshotSignature = signature;
  }
  return snapshot;
}

/**
 * Saves the system switch on this device and each category to the account when one is signed in (on the device
 * otherwise). The change shows at once; the promise rejects when the account write fails, and the category then
 * shows the value the account holds again.
 */
export function setNotificationPrefs(patch: Partial<NotificationPrefs>): Promise<void> {
  if (patch.system !== undefined) {
    systemChoice = patch.system;
    try {
      localStorage.setItem(STORAGE_KEY, JSON.stringify({ system: patch.system }));
    } catch {
      // Storage may be unavailable (private mode); the choice still applies until reload.
    }
    for (const listener of listeners) listener();
  }
  const writes = NOTIFICATION_CATEGORIES.flatMap((category) => {
    const value = patch[category];
    return value === undefined ? [] : [categoryPreferences[category].set(value)];
  });
  return Promise.all(writes).then(() => undefined);
}

export function subscribeNotificationPrefs(listener: () => void): () => void {
  listeners.add(listener);
  const stops = NOTIFICATION_CATEGORIES.map((category) => categoryPreferences[category].subscribe(listener));
  return () => {
    listeners.delete(listener);
    for (const stop of stops) stop();
  };
}

export function useNotificationPrefs(): NotificationPrefs {
  return useSyncExternalStore(subscribeNotificationPrefs, getNotificationPrefs, getNotificationPrefs);
}

export function resetNotificationPrefsForTest(): void {
  systemChoice = null;
  snapshot = null;
  snapshotSignature = "";
}
