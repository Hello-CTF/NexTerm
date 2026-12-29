/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { registerAccountPreferenceStore, type AccountPreferenceView } from "../../app/preferences";
import {
  DEFAULT_TERMINAL_KEY_IDS,
  loadTerminalKeyConfig,
  resetTerminalKeyConfig,
  saveTerminalKeyConfig,
} from "../../features/terminal/terminalKeys";
import {
  getQuickCommands,
  parseQuickCommands,
  quickCommandError,
  quickCommandListError,
  saveQuickCommands,
  type QuickCommand,
} from "../../features/terminal/quickCommands";
import { flushMacrotask } from "./reactTestUtils";
import {
  isSessionMuted,
  LEGACY_MUTED_SESSIONS_PREFERENCE_KEY,
  MUTED_SESSIONS_PREFERENCE_KEY,
  setSessionMuted,
} from "../../app/mutedSessions";
import { liveItems, mergeLists, type MergedList } from "../../app/mergedList";

const LEGACY_KEY_BAR = "nexterm.terminalKeys.v1";

function memoryStore(initial: Record<string, unknown> = {}, options: { failPuts?: number; deviceOnly?: boolean } = {}) {
  const data = { ...initial };
  let failures = options.failPuts ?? 0;
  const store = {
    data,
    puts: [] as Record<string, unknown>[],
    async getView(): Promise<AccountPreferenceView> {
      return { defaults: {}, overrides: { ...data }, deviceOnly: options.deviceOnly };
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

beforeEach(() => {
  registerAccountPreferenceStore(null);
  localStorage.clear();
});

afterEach(() => {
  registerAccountPreferenceStore(null);
  localStorage.clear();
});

describe("key bar layout preference", () => {
  it("imports the device layout into an account that has none, then drops the device copy", async () => {
    const layout = ["tab", "escape", "digit-1", "y", "n"];
    localStorage.setItem(LEGACY_KEY_BAR, JSON.stringify(layout));
    const store = memoryStore();
    await signIn(store);
    expect(store.puts).toEqual([{ "terminal.keyBar": layout }]);
    expect(localStorage.getItem(LEGACY_KEY_BAR)).toBeNull();
    expect(loadTerminalKeyConfig()).toEqual(layout);

    // Another device signed in to the same account gets the imported layout.
    registerAccountPreferenceStore(null);
    expect(loadTerminalKeyConfig()).toEqual(DEFAULT_TERMINAL_KEY_IDS);
    await signIn(memoryStore({ ...store.data }));
    expect(loadTerminalKeyConfig()).toEqual(layout);
  });

  it("keeps the device layout when the import fails and retries on the next load", async () => {
    const layout = ["escape", "enter"];
    localStorage.setItem(LEGACY_KEY_BAR, JSON.stringify(layout));
    const store = memoryStore({}, { failPuts: 1 });
    await signIn(store);
    expect(store.puts).toHaveLength(1);
    expect(localStorage.getItem(LEGACY_KEY_BAR)).toBe(JSON.stringify(layout));
    expect(loadTerminalKeyConfig()).toEqual(layout);

    await signIn(store);
    expect(store.data["terminal.keyBar"]).toEqual(layout);
    expect(localStorage.getItem(LEGACY_KEY_BAR)).toBeNull();
    expect(loadTerminalKeyConfig()).toEqual(layout);
  });

  it("does not overwrite an account layout with the device one", async () => {
    localStorage.setItem(LEGACY_KEY_BAR, JSON.stringify(["escape"]));
    const store = memoryStore({ "terminal.keyBar": ["tab", "up"] });
    await signIn(store);
    expect(store.puts).toEqual([]);
    expect(loadTerminalKeyConfig()).toEqual(["tab", "up"]);
  });

  it("stays on the device without a sync account", async () => {
    const store = memoryStore({}, { deviceOnly: true });
    await signIn(store);
    await saveTerminalKeyConfig(["escape", "digit-2"]);
    expect(store.puts).toEqual([]);
    expect(JSON.parse(localStorage.getItem(LEGACY_KEY_BAR) ?? "null")).toEqual(["escape", "digit-2"]);
  });

  it("saves to the account, reverts a failed write, and resets to the defaults explicitly", async () => {
    const store = memoryStore({ "terminal.keyBar": ["escape"] });
    await signIn(store);
    await saveTerminalKeyConfig(["escape", "tab"]);
    expect(store.data["terminal.keyBar"]).toEqual(["escape", "tab"]);
    expect(localStorage.getItem(LEGACY_KEY_BAR)).toBeNull();

    const failing = memoryStore({ "terminal.keyBar": ["escape"] }, { failPuts: 1 });
    await signIn(failing);
    await expect(saveTerminalKeyConfig(["up"])).rejects.toThrow("offline");
    expect(loadTerminalKeyConfig()).toEqual(["escape"]);

    await resetTerminalKeyConfig();
    expect(failing.data["terminal.keyBar"]).toEqual(DEFAULT_TERMINAL_KEY_IDS);
  });
});

describe("overlapping account writes", () => {
  // A store whose writes settle when the test decides.
  function controlledStore(initial: Record<string, unknown>, defaults: Record<string, unknown> = {}) {
    const data = { ...initial };
    const pending: Array<{ set: Record<string, unknown>; resolve: () => void; reject: (error: Error) => void }> = [];
    return {
      data,
      pending,
      async getView(): Promise<AccountPreferenceView> {
        return { defaults: { ...defaults }, overrides: { ...data } };
      },
      putOverrides(set: Record<string, unknown>) {
        return new Promise<void>((resolve, reject) => {
          pending.push({
            set,
            resolve: () => {
              Object.assign(data, set);
              resolve();
            },
            reject,
          });
        });
      },
      async deleteOverrides() {},
    };
  }

  async function signInControlled(store: ReturnType<typeof controlledStore>) {
    registerAccountPreferenceStore(store);
    await flushMacrotask();
  }

  it("keeps a newer successful write when an older one fails", async () => {
    const store = controlledStore({ "terminal.keyBar": ["escape"] });
    await signInControlled(store);
    const a = saveTerminalKeyConfig(["tab"]);
    const b = saveTerminalKeyConfig(["up"]);
    store.pending[0].reject(new Error("offline"));
    await expect(a).rejects.toThrow("offline");
    expect(loadTerminalKeyConfig()).toEqual(["up"]);
    store.pending[1].resolve();
    await b;
    expect(loadTerminalKeyConfig()).toEqual(["up"]);
  });

  it("rolls a failed latest write back to the newest confirmed value", async () => {
    const store = controlledStore({ "terminal.keyBar": ["escape"] });
    await signInControlled(store);
    const a = saveTerminalKeyConfig(["tab"]);
    const b = saveTerminalKeyConfig(["up"]);
    store.pending[0].resolve();
    await a;
    store.pending[1].reject(new Error("offline"));
    await expect(b).rejects.toThrow("offline");
    expect(loadTerminalKeyConfig()).toEqual(["tab"]);
  });

  it("shows an older write that succeeds after the latest one failed", async () => {
    const store = controlledStore({ "terminal.keyBar": ["escape"] });
    await signInControlled(store);
    const a = saveTerminalKeyConfig(["tab"]);
    const b = saveTerminalKeyConfig(["up"]);
    store.pending[1].reject(new Error("offline"));
    await expect(b).rejects.toThrow("offline");
    expect(loadTerminalKeyConfig()).toEqual(["escape"]);
    store.pending[0].resolve();
    await a;
    expect(loadTerminalKeyConfig()).toEqual(["tab"]);
  });

  it("resets to the server default when one is set", async () => {
    const store = controlledStore({ "terminal.keyBar": ["escape"] }, { "terminal.keyBar": ["tab", "digit-1"] });
    await signInControlled(store);
    const reset = resetTerminalKeyConfig();
    store.pending[0].resolve();
    await reset;
    expect(store.data["terminal.keyBar"]).toEqual(["tab", "digit-1"]);
    expect(loadTerminalKeyConfig()).toEqual(["tab", "digit-1"]);
  });
});

describe("quick commands preference", () => {
  const commands: QuickCommand[] = [
    { label: "Status", text: "git status", appendEnter: true },
    { label: "两行", text: "cd /tmp\nls", appendEnter: false },
  ];

  it("round-trips through the account and reaches another device", async () => {
    const store = memoryStore();
    await signIn(store);
    await saveQuickCommands(commands);
    expect(store.data["terminal.quickCommands"]).toEqual(commands);

    registerAccountPreferenceStore(null);
    expect(getQuickCommands()).toEqual([]);
    await signIn(memoryStore({ ...store.data }));
    expect(getQuickCommands()).toEqual(commands);
  });

  it("imports commands saved on the device before signing in", async () => {
    await saveQuickCommands(commands);
    const store = memoryStore();
    await signIn(store);
    expect(store.data["terminal.quickCommands"]).toEqual(commands);
    expect(getQuickCommands()).toEqual(commands);
  });

  it("validates commands with the server's limits", async () => {
    expect(quickCommandError({ label: "", text: "x", appendEnter: true })).not.toBeNull();
    expect(quickCommandError({ label: "a".repeat(33), text: "x", appendEnter: true })).not.toBeNull();
    expect(quickCommandError({ label: "标".repeat(32), text: "x", appendEnter: true })).toBeNull();
    expect(quickCommandError({ label: "a\nb", text: "x", appendEnter: true })).not.toBeNull();
    expect(quickCommandError({ label: "a", text: "", appendEnter: true })).not.toBeNull();
    expect(quickCommandError({ label: "a", text: "x\0", appendEnter: true })).not.toBeNull();
    expect(quickCommandError({ label: "a", text: "x".repeat(4097), appendEnter: true })).not.toBeNull();
    expect(quickCommandError({ label: "a", text: "x".repeat(4096), appendEnter: true })).toBeNull();
    const many = Array.from({ length: 51 }, (_, i) => ({ label: `c${i}`, text: "echo", appendEnter: true }));
    expect(quickCommandListError(many)).not.toBeNull();
    expect(quickCommandListError(many.slice(0, 50))).toBeNull();
    await expect(saveQuickCommands(many)).rejects.toThrow();
    expect(getQuickCommands()).toEqual([]);
  });

  it("skips invalid stored entries", () => {
    expect(parseQuickCommands("x")).toBeNull();
    expect(
      parseQuickCommands([
        { label: "ok", text: "ls", appendEnter: true },
        { label: "", text: "ls", appendEnter: true },
        { label: "no flag", text: "ls" },
        null,
      ]),
    ).toEqual([{ label: "ok", text: "ls", appendEnter: true }]);
  });
});

describe("muted sessions preference", () => {
  const A = "a".repeat(32);
  const B = "b".repeat(32);
  const C = "c".repeat(32);
  const D = "01JCZ8Q4V7M3N5P6R8S9T0VWXY";
  const DEVICE_KEY = "nexterm.mutedSessions.v1";

  const mutedList = (ids: string[], at = 10): MergedList => ({ items: ids.map((id) => ({ id, at })) });
  const liveMutedIds = (raw: unknown): string[] => liveItems((raw as MergedList | undefined) ?? { items: [] }).map((item) => item.id);

  // A store whose merged-set key merges entry by entry, matching internal/account.mergeOwnEdit.
  function mergedMemoryStore(initial: Record<string, unknown> = {}, options: { failPuts?: number; deviceOnly?: boolean } = {}) {
    const store = memoryStore(initial, options);
    const basePut = store.putOverrides.bind(store);
    store.putOverrides = async (set: Record<string, unknown>) => {
      const next = { ...set };
      if (MUTED_SESSIONS_PREFERENCE_KEY in next) {
        const existing = (store.data[MUTED_SESSIONS_PREFERENCE_KEY] as MergedList | undefined) ?? { items: [] };
        next[MUTED_SESSIONS_PREFERENCE_KEY] = mergeLists(existing, next[MUTED_SESSIONS_PREFERENCE_KEY] as MergedList);
      }
      await basePut(next);
    };
    return store;
  }

  // The app starts again: the account view of the previous run is gone, only this device's storage is left.
  async function restartDeviceOnly() {
    const kept = { ...localStorage };
    registerAccountPreferenceStore(null);
    localStorage.clear();
    for (const [name, value] of Object.entries(kept)) localStorage.setItem(name, value);
    await signIn(mergedMemoryStore({}, { deviceOnly: true }));
  }

  it("keeps showing the account's mutes while the account view cannot load yet", async () => {
    const store = mergedMemoryStore({ [MUTED_SESSIONS_PREFERENCE_KEY]: mutedList([A, D]) });
    await signIn(store);
    expect(isSessionMuted(D)).toBe(true);

    await restartDeviceOnly();
    expect(isSessionMuted(A)).toBe(true);
    expect(isSessionMuted(D)).toBe(true);

    // The account view loads: nothing was changed on this device, so nothing is written.
    await signIn(store);
    expect(store.puts).toEqual([]);
    expect(isSessionMuted(D)).toBe(true);
  });

  it("forgets the account's mutes when the account signs out", async () => {
    await signIn(mergedMemoryStore({ [MUTED_SESSIONS_PREFERENCE_KEY]: mutedList([A]) }));
    expect(isSessionMuted(A)).toBe(true);
    registerAccountPreferenceStore(null);
    expect(isSessionMuted(A)).toBe(false);
    await signIn(mergedMemoryStore({}, { deviceOnly: true }));
    expect(isSessionMuted(A)).toBe(false);
  });

  it("replays offline mute and unmute via CRDT merge without undoing other devices", async () => {
    const store = mergedMemoryStore({ [MUTED_SESSIONS_PREFERENCE_KEY]: mutedList([A, B], 10) });
    await signIn(store);
    await restartDeviceOnly();

    await setSessionMuted(D, true);
    await setSessionMuted(B, false);
    expect(store.puts).toEqual([]);
    expect(isSessionMuted(D)).toBe(true);
    expect(isSessionMuted(B)).toBe(false);

    // Meanwhile another device unmuted A and muted C.
    store.data[MUTED_SESSIONS_PREFERENCE_KEY] = {
      items: [
        { id: A, at: 50, removed: true },
        { id: B, at: 10 },
        { id: C, at: 50 },
      ],
    };
    await signIn(store);

    expect(liveMutedIds(store.data[MUTED_SESSIONS_PREFERENCE_KEY])).toEqual([D, C].sort());
    expect(localStorage.getItem(DEVICE_KEY)).toBeNull();
    expect(isSessionMuted(A)).toBe(false);
    expect(isSessionMuted(B)).toBe(false);
    expect(isSessionMuted(C)).toBe(true);
    expect(isSessionMuted(D)).toBe(true);

    // The next start shows the reconciled list.
    await restartDeviceOnly();
    expect(isSessionMuted(C)).toBe(true);
    expect(isSessionMuted(D)).toBe(true);
  });

  it("migrates legacy terminal.mutedSessions entries on first load when mutedSessionSet is empty", async () => {
    const store = mergedMemoryStore({ [LEGACY_MUTED_SESSIONS_PREFERENCE_KEY]: [A, D] });
    await signIn(store);
    expect(isSessionMuted(A)).toBe(true);
    expect(isSessionMuted(D)).toBe(true);
    expect(liveMutedIds(store.data[MUTED_SESSIONS_PREFERENCE_KEY])).toEqual([D, A].sort());
  });

  it("syncs local mute changes across browser tabs via storage events when signed out", async () => {
    expect(isSessionMuted(A)).toBe(false);
    localStorage.setItem(DEVICE_KEY, JSON.stringify(mutedList([A])));
    window.dispatchEvent(new StorageEvent("storage", { key: DEVICE_KEY }));
    expect(isSessionMuted(A)).toBe(true);
  });

  it("applies a mute to the account's current list, not to the one loaded earlier", async () => {
    const store = mergedMemoryStore({ [MUTED_SESSIONS_PREFERENCE_KEY]: mutedList([A]) });
    await signIn(store);
    store.data[MUTED_SESSIONS_PREFERENCE_KEY] = mutedList([A, B]);

    await setSessionMuted(C, true);
    expect(liveMutedIds(store.data[MUTED_SESSIONS_PREFERENCE_KEY])).toEqual([A, B, C].sort());
    expect(isSessionMuted(B)).toBe(true);
  });

  it("keeps a mute shown when an account refresh read before the write lands while it is in flight", async () => {
    const store = mergedMemoryStore({ [MUTED_SESSIONS_PREFERENCE_KEY]: mutedList([A]) });
    await signIn(store);
    let release: () => void = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    const put = store.putOverrides.bind(store);
    store.putOverrides = async (set) => {
      await held;
      await put(set);
    };

    const muting = setSessionMuted(D, true);
    await flushMacrotask();
    expect(isSessionMuted(D)).toBe(true);

    // A sync round registers a fresh store object (useWebAutoSync, useDesktopAutoSync); its view is read before the
    // write reached the account.
    const refresh = mergedMemoryStore({ [MUTED_SESSIONS_PREFERENCE_KEY]: mutedList([A]) });
    await signIn(refresh);
    release();
    await muting;
    await flushMacrotask();

    expect(liveMutedIds(store.data[MUTED_SESSIONS_PREFERENCE_KEY])).toEqual([D, A].sort());
    expect(isSessionMuted(D)).toBe(true);
  });

  it("keeps a mute shown when a refresh read before the write lands only after the write settled", async () => {
    const store = mergedMemoryStore({ [MUTED_SESSIONS_PREFERENCE_KEY]: mutedList([A]) });
    await signIn(store);
    const refresh = mergedMemoryStore({ [MUTED_SESSIONS_PREFERENCE_KEY]: mutedList([A]) });
    let deliver: () => void = () => {};
    const stale = refresh.getView();
    refresh.getView = () => new Promise((resolve) => (deliver = () => resolve(stale)));
    registerAccountPreferenceStore(refresh);
    await flushMacrotask();

    // The write goes to the store the round registered; the round's view was read before it.
    refresh.getView = store.getView.bind(store);
    refresh.putOverrides = store.putOverrides.bind(store);
    await setSessionMuted(D, true);
    expect(liveMutedIds(store.data[MUTED_SESSIONS_PREFERENCE_KEY])).toEqual([D, A].sort());
    deliver();
    await flushMacrotask();

    expect(isSessionMuted(D)).toBe(true);
  });

  it("shows the refreshed account list again when the write in flight fails", async () => {
    const store = mergedMemoryStore({ [MUTED_SESSIONS_PREFERENCE_KEY]: mutedList([A]) });
    await signIn(store);
    let fail: () => void = () => {};
    store.putOverrides = () => new Promise<void>((_, reject) => (fail = () => reject(new Error("offline"))));

    const muting = setSessionMuted(D, true);
    await flushMacrotask();
    await signIn(mergedMemoryStore({ [MUTED_SESSIONS_PREFERENCE_KEY]: mutedList([A, B]) }));
    expect(isSessionMuted(D)).toBe(true);
    fail();
    await expect(muting).rejects.toThrow("offline");

    expect(isSessionMuted(D)).toBe(false);
    expect(isSessionMuted(B)).toBe(true);
  });
});
