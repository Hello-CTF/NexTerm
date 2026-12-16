/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { desktopAccountPulled, registerAccountPreferenceStore, type AccountPreferenceView } from "../app/preferences";
import { createSyncedPreference } from "../app/syncedPreference";
import { flushMacrotask } from "./features/reactTestUtils";

function accountStore(overrides: Record<string, unknown>, pulled?: boolean) {
  const data = { ...overrides };
  const store = {
    data,
    puts: [] as Record<string, unknown>[],
    async getView(): Promise<AccountPreferenceView> {
      return { defaults: {}, overrides: { ...data }, pulled };
    },
    async putOverrides(set: Record<string, unknown>) {
      store.puts.push(set);
      Object.assign(data, set);
    },
    async deleteOverrides(keys: string[]) {
      for (const key of keys) delete data[key];
    },
  };
  return store;
}

async function load(store: ReturnType<typeof accountStore>) {
  registerAccountPreferenceStore(store);
  await flushMacrotask();
  await flushMacrotask();
}

const preference = createSyncedPreference<number>({
  key: "terminal.durableHistoryMiB",
  localKey: "test.synced.import",
  parse: (value) => (typeof value === "number" ? value : null),
  fallback: () => 8,
});

beforeEach(() => {
  registerAccountPreferenceStore(null);
  localStorage.clear();
});

afterEach(() => {
  registerAccountPreferenceStore(null);
  localStorage.clear();
});

describe("importing a device value into the account", () => {
  it("keeps a default-valued device copy until the desktop has pulled", async () => {
    localStorage.setItem("test.synced.import", "8");
    await load(accountStore({}, false));
    expect(localStorage.getItem("test.synced.import")).toBe("8");
  });

  it("waits until the desktop has pulled the account, then lets a value from another device win", async () => {
    localStorage.setItem("test.synced.import", "32");
    const store = accountStore({}, false);
    await load(store);
    expect(store.puts).toEqual([]);
    expect(preference.get()).toBe(32);

    // The first pull brings the value another device saved: nothing is imported over it.
    store.data["terminal.durableHistoryMiB"] = 64;
    await load(accountStore({ ...store.data }, true));
    expect(preference.get()).toBe(64);
  });

  it("imports once the account has pulled and holds no value", async () => {
    localStorage.setItem("test.synced.import", "32");
    await load(accountStore({}, false));
    const pulled = accountStore({}, true);
    await load(pulled);
    expect(pulled.puts).toEqual([{ "terminal.durableHistoryMiB": 32 }]);
    expect(localStorage.getItem("test.synced.import")).toBeNull();
  });

  it("never imports a device value equal to the builtin default and drops it so the server default applies", async () => {
    localStorage.setItem("test.synced.import", "8");
    const store = accountStore({});
    store.getView = async () => ({ defaults: { "terminal.durableHistoryMiB": 24 }, overrides: { ...store.data } });
    await load(store);
    expect(store.puts).toEqual([]);
    expect(localStorage.getItem("test.synced.import")).toBeNull();
    expect(preference.get()).toBe(24);
    // A choice from another device arriving later is shown.
    await load(accountStore({ "terminal.durableHistoryMiB": 16 }));
    expect(preference.get()).toBe(16);
  });

  it("treats a desktop account as pulled once its cursor moved or a round succeeded", () => {
    expect(desktopAccountPulled({ seq: 0, head: "", lastSuccessAt: "0001-01-01T00:00:00Z" })).toBe(false);
    expect(desktopAccountPulled({ seq: 3 })).toBe(true);
    expect(desktopAccountPulled({ seq: 0, head: "abc" })).toBe(true);
    expect(desktopAccountPulled({ seq: 0, lastSuccessAt: "2026-12-16T10:00:00Z" })).toBe(true);
  });
});
