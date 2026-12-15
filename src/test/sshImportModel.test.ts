import { describe, expect, it } from "vitest";
import type { SshImportHostDto, SshImportKeyDto, SshImportPreviewDto } from "../ipc/types";
import {
  allowedActions,
  applyBulkAction,
  bucketCounts,
  defaultActions,
  filterHosts,
  groupDiagnostics,
  notImportedItems,
  selectionSummary,
} from "../features/explorer/sshImportModel";

function host(id: string, action: SshImportHostDto["action"], extra: Partial<SshImportHostDto> = {}): SshImportHostDto {
  return {
    id,
    alias: id,
    hostname: `${id}.example.com`,
    port: 22,
    username: "root",
    identityFiles: [],
    keyName: "",
    keyFingerprint: "",
    proxyJump: "",
    authMethod: "",
    source: "ssh-config",
    action,
    warnings: [],
    ...extra,
  };
}

function key(id: string, action: SshImportKeyDto["action"]): SshImportKeyDto {
  return { id, aliases: [id], fingerprint: `SHA256:${id}`, keyType: "ssh-ed25519", path: `/k/${id}`, source: "ssh-config", action, warnings: [] };
}

const HOSTS = [
  host("web", "add", { group: "生产/网站" }),
  host("db", "add", { group: "生产/数据库", proxyJump: "bastion" }),
  host("old", "skip-duplicate"),
  host("nat", "conflict-alias"),
  host("copy", "conflict-endpoint"),
  host("loop", "blocked-jump", { warnings: ["跳板链经由 \"loop\" 形成循环"] }),
];
const PREVIEW: SshImportPreviewDto = {
  source: "ssh-config",
  path: "/c",
  hosts: HOSTS,
  keys: [key("k-new", "add"), key("k-dup", "skip-duplicate"), key("k-clash", "conflict-alias"), key("k-odd", "conflict-endpoint")],
  diagnostics: [],
  truncated: false,
};

describe("SSH import choices", () => {
  it("offers only the choices the backend accepts for each planned action", () => {
    expect(allowedActions("host", "add")).toEqual(["import", "skip"]);
    expect(allowedActions("host", "conflict-alias")).toEqual(["skip", "overwrite"]);
    expect(allowedActions("host", "conflict-endpoint")).toEqual(["skip", "import"]);
    expect(allowedActions("host", "skip-duplicate")).toEqual(["skip"]);
    expect(allowedActions("host", "blocked-jump")).toEqual(["skip"]);
    expect(allowedActions("key", "conflict-endpoint")).toEqual(["skip"]);
  });

  it("selects only new items by default", () => {
    expect(defaultActions(HOSTS)).toEqual({ web: "import", db: "import", old: "skip", nat: "skip", copy: "skip", loop: "skip" });
  });

  it("bulk actions never give an item a choice it does not allow", () => {
    const none = applyBulkAction(defaultActions(HOSTS), "host", HOSTS, "skip");
    expect(Object.values(none).every((action) => action === "skip")).toBe(true);
    const all = applyBulkAction(none, "host", HOSTS, "import", (action) => action === "add");
    expect(all).toEqual({ web: "import", db: "import", old: "skip", nat: "skip", copy: "skip", loop: "skip" });
    const overwritten = applyBulkAction(all, "host", HOSTS, "overwrite");
    expect(overwritten).toMatchObject({ nat: "overwrite", copy: "skip", old: "skip", loop: "skip", web: "import" });
    // Only the listed rows change.
    const partial = applyBulkAction(all, "host", [HOSTS[0]!], "skip");
    expect(partial).toMatchObject({ web: "skip", db: "import" });
  });
});

describe("SSH import filtering", () => {
  it("counts hosts per status", () => {
    expect(bucketCounts(HOSTS)).toEqual({ add: 2, conflict: 2, duplicate: 1, blocked: 1 });
  });

  it("matches every word against name, address, user, group, jump and warnings", () => {
    const ids = (query: string, filter: Parameters<typeof filterHosts>[2] = "all") =>
      filterHosts(HOSTS, query, filter).map((item) => item.id);
    expect(ids("")).toHaveLength(6);
    expect(ids("Production")).toEqual(["web", "db"]);
    expect(ids("生产 数据库")).toEqual(["db"]);
    expect(ids("BASTION")).toEqual(["db"]);
    expect(ids("循环")).toEqual(["loop"]);
    expect(ids("example.com", "conflict")).toEqual(["nat", "copy"]);
    expect(ids("nothing-matches")).toEqual([]);
  });
});

describe("SSH import summary", () => {
  it("counts what the current choices import and overwrite", () => {
    const hostActions = { ...defaultActions(HOSTS), nat: "overwrite" as const, copy: "import" as const };
    const keyActions = { ...defaultActions(PREVIEW.keys), "k-clash": "overwrite" as const };
    expect(selectionSummary(PREVIEW, hostActions, keyActions)).toEqual({ hosts: 4, keys: 2, overwrites: 2 });
  });

  it("names every item left out with its reason", () => {
    const hostActions = { ...defaultActions(HOSTS), web: "skip" as const };
    const items = notImportedItems(PREVIEW, hostActions, defaultActions(PREVIEW.keys));
    expect(items.map((item) => [item.kind, item.name, item.reason])).toEqual([
      ["host", "web", "unselected"],
      ["host", "old", "duplicate"],
      ["host", "nat", "conflict-alias"],
      ["host", "copy", "conflict-endpoint"],
      ["host", "loop", "blocked-jump"],
      ["key", "k-dup", "duplicate"],
      ["key", "k-clash", "conflict-alias"],
      ["key", "k-odd", "conflict-endpoint"],
    ]);
    expect(items[4]!.warnings).toEqual(["跳板链经由 \"loop\" 形成循环"]);
    expect(items[0]!.detail).toBe("root@web.example.com:22");
  });

  it("groups diagnostics by kind in first-seen order", () => {
    const groups = groupDiagnostics([
      { code: "match-skipped", source: "c:1", message: "a" },
      { code: "invalid-port", source: "c:2", message: "b" },
      { code: "match-skipped", source: "c:3", message: "c" },
    ]);
    expect(groups.map((group) => [group.code, group.items.length])).toEqual([["match-skipped", 2], ["invalid-port", 1]]);
  });
});
