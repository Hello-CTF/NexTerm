/** @vitest-environment jsdom */

import { beforeEach, describe, expect, it, vi } from "vitest";
import type { AccountPreferenceStore } from "../../app/preferences";

type Item = { id: string; at: number; removed?: boolean; value?: unknown };
type List = { items: Item[] };

const HIDDEN_KEY = "nexterm.hiddenAssets.v1";
const TEMPLATES_KEY = "nexterm.connectTemplates.v1";

// The account side merges a written list into the stored one, as internal/account does.
async function accountStore(overrides: Record<string, List>) {
  const { mergeLists } = await import("../../app/mergedList");
  const store: AccountPreferenceStore = {
    getView: () => Promise.resolve({ defaults: {}, overrides: structuredClone(overrides) }),
    putOverrides: (set) => {
      for (const [key, value] of Object.entries(set)) {
        overrides[key] = mergeLists((overrides[key] ?? { items: [] }) as never, value as never) as List;
      }
      return Promise.resolve();
    },
    deleteOverrides: () => Promise.resolve(),
  };
  return store;
}

const live = (list: List | undefined) => list?.items.filter((item) => !item.removed).map((item) => item.id);
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

beforeEach(() => {
  localStorage.clear();
  vi.resetModules();
});

describe("hidden hosts in the account", () => {
  it("adds what this device had hidden to the account and keeps the account's own", async () => {
    localStorage.setItem(HIDDEN_KEY, JSON.stringify(["here", "both"]));
    const { useAssetVisibility } = await import("../../features/explorer/assetVisibility");
    expect(useAssetVisibility.getState().hiddenIds).toEqual(["both", "here"]);
    const overrides: Record<string, List> = { "explorer.hiddenAssets": { items: [{ id: "both", at: 5 }, { id: "there", at: 5 }] } };
    const { registerAccountPreferenceStore } = await import("../../app/preferences");
    registerAccountPreferenceStore(await accountStore(overrides));
    await settle();
    await settle();
    expect(live(overrides["explorer.hiddenAssets"])).toEqual(["both", "here", "there"]);
    expect(useAssetVisibility.getState().hiddenIds).toEqual(["both", "here", "there"]);
    expect(localStorage.getItem(HIDDEN_KEY)).toBeNull();
  });

  it("keeps a host hidden elsewhere since the last refresh when this device unhides another", async () => {
    const overrides: Record<string, List> = { "explorer.hiddenAssets": { items: [{ id: "one", at: 5 }] } };
    const { useAssetVisibility } = await import("../../features/explorer/assetVisibility");
    const { registerAccountPreferenceStore } = await import("../../app/preferences");
    registerAccountPreferenceStore(await accountStore(overrides));
    await settle();
    overrides["explorer.hiddenAssets"]!.items.push({ id: "two", at: 6 });
    useAssetVisibility.getState().unhide("one");
    expect(useAssetVisibility.getState().hiddenIds).toEqual([]);
    await settle();
    expect(live(overrides["explorer.hiddenAssets"])).toEqual(["two"]);
  });
});

describe("connection templates in the account", () => {
  it("imports the device's templates once", async () => {
    localStorage.setItem(TEMPLATES_KEY, JSON.stringify([{ id: "t1", name: "Office", kind: "ssh", port: 2222 }]));
    const overrides: Record<string, List> = {};
    const { useConnectTemplates } = await import("../../features/explorer/connectTemplates");
    const { registerAccountPreferenceStore } = await import("../../app/preferences");
    registerAccountPreferenceStore(await accountStore(overrides));
    await settle();
    await settle();
    expect(live(overrides["explorer.connectTemplates"])).toEqual(["t1"]);
    expect(localStorage.getItem(TEMPLATES_KEY)).toBeNull();
    expect(useConnectTemplates.getState().templates).toMatchObject([{ id: "t1", name: "Office", port: 2222 }]);
    useConnectTemplates.getState().remove("t1");
    await settle();
    expect(live(overrides["explorer.connectTemplates"])).toEqual([]);
  });
});
