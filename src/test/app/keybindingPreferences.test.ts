import { readFileSync } from "node:fs";
import { expect, it } from "vitest";
import { KEYBINDING_ACTIONS } from "../../app/keybindings";

// The backend refuses undeclared preference keys, so a shortcut missing there never syncs.
it("declares every shortcut action as an account preference in the backend", () => {
  const declared = new Set(
    [...readFileSync("internal/account/preferences.go", "utf8").matchAll(/"keybinding\.(\w+)":/g)].map((match) => match[1]),
  );
  expect(KEYBINDING_ACTIONS.map((action) => action.id).filter((id) => !declared.has(id))).toEqual([]);
});
