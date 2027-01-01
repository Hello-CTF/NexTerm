/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { registerAccountPreferenceStore, type AccountPreferenceView } from "../../app/preferences";
import {
  DEFAULT_NOTIFICATION_PREFS,
  getNotificationPrefs,
  reconcileNotificationCategory,
  resetNotificationPrefsForTest,
  setNotificationPrefs,
} from "../../features/inbox/notificationPrefs";
import { flushMacrotask } from "./reactTestUtils";

const LEGACY = "nexterm.notifications.v1";

function memoryStore(initial: Record<string, unknown> = {}, options: { failPuts?: number; pulled?: boolean } = {}) {
  const data = { ...initial };
  let failures = options.failPuts ?? 0;
  const store = {
    data,
    puts: [] as Record<string, unknown>[],
    async getView(): Promise<AccountPreferenceView> {
      return { defaults: {}, overrides: { ...data }, pulled: options.pulled };
    },
    async putOverrides(set: Record<string, unknown>) {
      store.puts.push(set);
      if (failures > 0) {
        failures -= 1;
        throw new Error("offline");
      }
      Object.assign(data, set);
    },
    async deleteOverrides(keys: string[]) {
      for (const key of keys) delete data[key];
    },
  };
  return store;
}

async function signIn(store: ReturnType<typeof memoryStore>) {
  registerAccountPreferenceStore(store);
  await flushMacrotask();
  await flushMacrotask();
}

// Seeds device-local notification settings before an account signs in.
function seedLocalPrefs(prefs: Partial<typeof DEFAULT_NOTIFICATION_PREFS>) {
  if (prefs.system !== undefined) localStorage.setItem(LEGACY, JSON.stringify({ system: prefs.system }));
  for (const cat of ["needsMe", "finished", "ai", "deviceAlerts"] as const) {
    if (prefs[cat] !== undefined && prefs[cat] !== DEFAULT_NOTIFICATION_PREFS[cat]) {
      localStorage.setItem(`nexterm.notifications.${cat}.v1`, JSON.stringify(prefs[cat]));
    }
  }
  resetNotificationPrefsForTest();
  getNotificationPrefs();
}

function sentKeys(store: ReturnType<typeof memoryStore>): string[] {
  return store.puts.flatMap((set) => Object.keys(set));
}

beforeEach(() => {
  registerAccountPreferenceStore(null);
  localStorage.clear();
  resetNotificationPrefsForTest();
});

afterEach(() => {
  registerAccountPreferenceStore(null);
  localStorage.clear();
});

describe("synced notification types", () => {
  it("copies the categories chosen on this device into an account that has none, once", async () => {
    seedLocalPrefs({ system: false, needsMe: false, finished: true, ai: false, deviceAlerts: true });
    const store = memoryStore();
    await signIn(store);

    expect(store.data).toEqual({ "notifications.needsMe": false, "notifications.ai": false });
    // The device switch stays on the device, in the shape earlier versions wrote.
    expect(JSON.parse(localStorage.getItem(LEGACY)!)).toEqual({ system: false });
    expect(getNotificationPrefs()).toEqual({ system: false, needsMe: false, finished: true, ai: false, deviceAlerts: true });

    // Loading the account again (a sync round, a restart) does not copy anything a second time.
    const puts = store.puts.length;
    resetNotificationPrefsForTest();
    await signIn(store);
    expect(store.puts).toHaveLength(puts);
  });

  it("waits for the desktop's first pull, so a category another device synced is not overwritten", async () => {
    seedLocalPrefs({ needsMe: false });
    const before = memoryStore({}, { pulled: false });
    await signIn(before);
    expect(before.puts).toEqual([]);
    expect(getNotificationPrefs().needsMe).toBe(false);

    const after = memoryStore({ "notifications.needsMe": true }, { pulled: true });
    await signIn(after);
    expect(after.puts).toEqual([]);
    expect(getNotificationPrefs().needsMe).toBe(true);
  });

  it("does not import a category saved on the device with its default value", async () => {
    await setNotificationPrefs({ ai: true });
    const store = memoryStore();
    await signIn(store);
    expect(store.puts).toEqual([]);
  });

  it("does not overwrite a category that already came from sync", async () => {
    seedLocalPrefs({ system: true, needsMe: false, deviceAlerts: false });
    const store = memoryStore({ "notifications.needsMe": true });
    await signIn(store);

    expect(store.data["notifications.needsMe"]).toBe(true);
    expect(store.data["notifications.deviceAlerts"]).toBe(false);
    expect(sentKeys(store)).not.toContain("notifications.needsMe");
    expect(getNotificationPrefs()).toMatchObject({ needsMe: true, deviceAlerts: false });
  });

  it("keeps a category on the device when the copy fails and tries again on the next load", async () => {
    seedLocalPrefs({ finished: false });
    const store = memoryStore({}, { failPuts: 1 });
    await signIn(store);
    expect(store.data["notifications.finished"]).toBeUndefined();
    expect(getNotificationPrefs().finished).toBe(false);

    await signIn(store);
    expect(store.data["notifications.finished"]).toBe(false);
    expect(getNotificationPrefs().finished).toBe(false);
  });

  it("saves categories to the account and never sends the device switch", async () => {
    const store = memoryStore();
    await signIn(store);

    await setNotificationPrefs({ system: false, ai: false });
    await setNotificationPrefs({ system: true });
    expect(store.puts).toEqual([{ "notifications.ai": false }]);
    expect(sentKeys(store).some((key) => key.includes("system"))).toBe(false);
    expect(JSON.parse(localStorage.getItem(LEGACY)!)).toEqual({ system: true });

    // Another device of the account sees the category but keeps its own switch.
    registerAccountPreferenceStore(null);
    localStorage.clear();
    resetNotificationPrefsForTest();
    localStorage.setItem(LEGACY, JSON.stringify({ system: false }));
    await signIn(memoryStore({ ...store.data }));
    expect(getNotificationPrefs()).toEqual({ ...DEFAULT_NOTIFICATION_PREFS, system: false, ai: false });
  });

  it("shows the account value again and rejects when saving a category fails", async () => {
    const store = memoryStore({ "notifications.deviceAlerts": true }, { failPuts: 1 });
    await signIn(store);
    await expect(setNotificationPrefs({ deviceAlerts: false })).rejects.toThrow("offline");
    expect(getNotificationPrefs().deviceAlerts).toBe(true);
  });

  it("keeps the last confirmed value while the account view loads after a restart", async () => {
    await signIn(memoryStore({ "notifications.ai": false }));
    expect(getNotificationPrefs().ai).toBe(false);

    // A new start: the modules load again and the account view has not arrived yet.
    vi.resetModules();
    const preferences = await import("../../app/preferences");
    const prefs = await import("../../features/inbox/notificationPrefs");
    preferences.registerAccountPreferenceStore({
      getView: () => new Promise<AccountPreferenceView>(() => undefined),
      putOverrides: async () => undefined,
      deleteOverrides: async () => undefined,
    });
    expect(prefs.getNotificationPrefs().ai).toBe(false);
    preferences.registerAccountPreferenceStore(null);
  });

  it("lets a choice made while the account was loading win only when it changed the shown value", () => {
    expect(reconcileNotificationCategory(true, false, true)).toBe(false);
    expect(reconcileNotificationCategory(false, false, true)).toBe(false);
    expect(reconcileNotificationCategory(true, true, true)).toBe(true);
    // A device value from before the account never replaces the account's.
    expect(reconcileNotificationCategory(true, false, null)).toBe(true);
  });
});
