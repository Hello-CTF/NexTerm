import { describe, expect, it } from "vitest";
import declared from "../../internal/account/testdata/synced_preference_keys.json";
import { KEYBINDING_ACTIONS } from "../app/keybindings";
import { MERGED_PREFERENCE_KEYS, SYNCED_PREFERENCE_KEYS } from "../app/syncedPreferenceKeys";

describe("synced preference keys", () => {
  it("are the ones the backend declares, with every shortcut", () => {
    const used = [...new Set<string>([...SYNCED_PREFERENCE_KEYS, ...MERGED_PREFERENCE_KEYS]), ...KEYBINDING_ACTIONS.map((action) => `keybinding.${action.id}`)];
    expect(used.sort()).toEqual(declared.synced);
    expect([...MERGED_PREFERENCE_KEYS]).toEqual(declared.merged);
  });
});
