import { describe, expect, it } from "vitest";
import { KEYBINDING_ACTIONS } from "../../../app/keybindings";
import { SYNCED_PREFERENCE_KEYS } from "../../../app/syncedPreferenceKeys";
import type { E2EEWorkspaceEntry } from "../../../ipc/generated/types";
import { dataKindLabel, dataKindLost, deletionBlocked, groupOf, isWholeList, itemName, startsStrict, viewOf } from "../../../features/e2ee/serverData";

const entry = (kind: string, fate: string, more: Partial<E2EEWorkspaceEntry> = {}): E2EEWorkspaceEntry =>
  ({ kind, fate, undecided: false, items: 1, bytes: 0, transferred: 0, exported: 0, givenUp: 0, accountKept: 0, open: 0, unavailable: 0, locked: 0, ...more });
const inventory = (entries: E2EEWorkspaceEntry[], open = 0) => ({ digest: "d", entries, deletable: 1, lost: 0, accountKept: 0, open });

describe("readable server data", () => {
  it("treats a fate it does not know as unknown data that blocks the deletion", () => {
    expect(groupOf(entry("hosts", "shred"))).toBe("unknown");
    const found = inventory([entry("future_table", "unknown"), entry("hosts", "transfer", { transferred: 1 })]);
    expect(deletionBlocked(found, viewOf(found))).toContain("Update NexTerm");
    expect(dataKindLabel("future_table")).toBe("future_table");
  });

  it("does not count a kept kind without a text as agreed", () => {
    expect(groupOf(entry("audit_log", "keep"))).toBe("kept");
    expect(groupOf(entry("ai_checkpoints", "keep", { undecided: true }))).toBe("undecided");
    expect(groupOf(entry("future_kind", "keep"))).toBe("undecided");
    // The account does not need files that may belong to somebody else.
    expect(groupOf(entry("unassigned_files", "keep"))).toBe("undecided");
    for (const kind of ["ai_run_settings", "connection_records", "known_hosts_copy", "unassigned_files"]) expect(dataKindLabel(kind)).not.toBe(kind);
  });

  it("goes by the fate the server names, of an older and of this version", () => {
    for (const kind of ["ai_action_records", "ai_action_results", "ai_checkpoints", "ai_waiting_runs", "unfinished_uploads", "unfinished_transfers", "inventory_watches",
      "old_recordings", "ai_permissions", "ai_switches", "ai_privacy_settings", "voice_device_settings", "ai_memory_settings", "old_settings", "replaced_host_keys"]) {
      expect(groupOf(entry(kind, "keep", { undecided: true }))).toBe("undecided");
      expect(groupOf(entry(kind, "lost"))).toBe("lost");
      expect(dataKindLabel(kind)).not.toBe(kind);
    }
    for (const kind of ["ai_evidence_keys", "ai_evidence_checksums", "sync_positions", "deletion_records", "server_restrictions"]) {
      expect(groupOf(entry(kind, "keep"))).toBe("kept");
      expect(dataKindLabel(kind)).not.toBe(kind);
    }
    for (const kind of ["ai_checkpoints", "ai_waiting_runs"]) expect(dataKindLost(kind)).toContain("cannot go on");
    expect(dataKindLost("ai_permissions")).toContain("apps do not change");
    expect(startsStrict(entry("ai_permissions", "lost"))).toBe(true);
    expect(startsStrict(entry("ai_permissions", "keep", { undecided: true }))).toBe(false);
    expect(startsStrict(entry("ai_switches", "lost"))).toBe(false);
  });

  it("separates what can be copied, saved, or only given up", () => {
    const found = inventory([
      entry("credentials", "transfer", { items: 5, transferred: 1, open: 4, unavailable: 1, locked: 1 }),
      entry("recordings", "export", { items: 3, open: 3 }),
      entry("web_layout", "lost"),
    ], 7);
    expect(viewOf(found)).toMatchObject({ toCopy: 3, toSave: 3, stuck: 1, locked: 1 });
    expect(deletionBlocked(found, viewOf(found))).toContain("7");
    const done = inventory([entry("web_layout", "lost")]);
    expect(deletionBlocked(done, viewOf(done))).toBe("");
  });
});

describe("the names of settings", () => {
  it("knows every synced setting", () => {
    const named = [...SYNCED_PREFERENCE_KEYS, ...KEYBINDING_ACTIONS.map(({ id }) => `keybinding.${id}`)]
      .map((key) => itemName({ kind: "preferences", id: key, hash: "h", name: `prefs.user.${key}` }));
    expect(named.filter((name) => name.includes("another version"))).toEqual([]);
    expect(itemName({ kind: "preferences", id: "x", hash: "h", name: "prefs.user.future.key" })).toContain("future.key");
  });

  it.each([["terminal.quickCommands", "Quick commands"], ["workspace.layoutTemplates", "Layout templates"], ["explorer.connectTemplates", "Connection templates"]])("names an entry of %s, and tells a list that cannot be read from one held back", (key, label) => {
    const item = { kind: "preferences", id: `prefs.user.u.${key}`, hash: "h", name: `prefs.user.${key}` };
    expect(itemName({ ...item, name: `${item.name}: Restart: web` })).toBe(`${label}: Restart: web`);
    expect(isWholeList({ ...item, name: `${item.name}: Restart: web` })).toBe(false);
    expect(isWholeList({ ...item, unavailable: "damaged" })).toBe(true);
    expect(isWholeList({ ...item, unavailable: "safeguard" })).toBe(false);
  });
});
