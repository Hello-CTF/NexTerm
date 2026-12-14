import type { SshImportItemAction } from "../../ipc/commands";
import type {
  SshImportDiagnosticDto,
  SshImportHostDto,
  SshImportKeyDto,
  SshImportPreviewDto,
} from "../../ipc/types";

// The preview logic of the SSH import dialog: which choices each planned item allows, filtering and bulk selection
// over a few hundred hosts, and the list of what an import left out and why.

export type ImportItemKind = "host" | "key";
export type ImportActions = Record<string, SshImportItemAction>;
export type HostBucket = "add" | "conflict" | "duplicate" | "blocked";
export type HostFilter = "all" | HostBucket;

export const HOST_BUCKETS: HostBucket[] = ["add", "conflict", "duplicate", "blocked"];

export function hostBucket(action: string): HostBucket {
  switch (action) {
    case "add":
      return "add";
    case "conflict-alias":
    case "conflict-endpoint":
      return "conflict";
    case "skip-duplicate":
      return "duplicate";
    default:
      return "blocked";
  }
}

// The choices the backend accepts for a planned item. A host whose address already exists under another name can be
// imported next to it; a key cannot, because two keys with one fingerprint are the same key.
export function allowedActions(kind: ImportItemKind, action: string): SshImportItemAction[] {
  if (action === "add") return ["import", "skip"];
  if (action === "conflict-alias") return ["skip", "overwrite"];
  if (action === "conflict-endpoint" && kind === "host") return ["skip", "import"];
  return ["skip"];
}

export function defaultAction(action: string): SshImportItemAction {
  return action === "add" ? "import" : "skip";
}

export function defaultActions(items: { id: string; action: string }[]): ImportActions {
  const actions: ImportActions = {};
  for (const item of items) actions[item.id] = defaultAction(item.action);
  return actions;
}

export function hostMatchesQuery(host: SshImportHostDto, query: string): boolean {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  if (words.length === 0) return true;
  const text = [host.alias, host.hostname, host.username, host.group ?? "", host.proxyJump, ...(host.warnings ?? [])]
    .join("\n")
    .toLowerCase();
  return words.every((word) => text.includes(word));
}

export function filterHosts(hosts: SshImportHostDto[], query: string, filter: HostFilter): SshImportHostDto[] {
  return hosts.filter(
    (host) => (filter === "all" || hostBucket(host.action) === filter) && hostMatchesQuery(host, query),
  );
}

export function bucketCounts(hosts: SshImportHostDto[]): Record<HostBucket, number> {
  const counts: Record<HostBucket, number> = { add: 0, conflict: 0, duplicate: 0, blocked: 0 };
  for (const host of hosts) counts[hostBucket(host.action)] += 1;
  return counts;
}

// Sets one choice on every listed item that allows it and leaves the others as they are, so "select all" over a
// filtered list never turns a duplicate or a blocked host into an import.
export function applyBulkAction(
  actions: ImportActions,
  kind: ImportItemKind,
  items: { id: string; action: string }[],
  target: SshImportItemAction,
  only?: (action: string) => boolean,
): ImportActions {
  const next = { ...actions };
  for (const item of items) {
    if (only && !only(item.action)) continue;
    if (allowedActions(kind, item.action).includes(target)) next[item.id] = target;
  }
  return next;
}

export type SelectionSummary = { hosts: number; keys: number; overwrites: number };

export function selectionSummary(
  preview: SshImportPreviewDto,
  hostActions: ImportActions,
  keyActions: ImportActions,
): SelectionSummary {
  const summary: SelectionSummary = { hosts: 0, keys: 0, overwrites: 0 };
  for (const host of preview.hosts) {
    const action = hostActions[host.id] ?? "skip";
    if (action === "skip") continue;
    summary.hosts += 1;
    if (action === "overwrite") summary.overwrites += 1;
  }
  for (const key of preview.keys) {
    const action = keyActions[key.id] ?? "skip";
    if (action === "skip") continue;
    summary.keys += 1;
    if (action === "overwrite") summary.overwrites += 1;
  }
  return summary;
}

export type NotImportedReason = "unselected" | "duplicate" | "conflict-alias" | "conflict-endpoint" | "blocked-jump";

export type NotImportedItem = {
  kind: ImportItemKind;
  id: string;
  name: string;
  detail: string;
  reason: NotImportedReason;
  warnings: string[];
};

function notImportedReason(action: string): NotImportedReason {
  switch (action) {
    case "add":
      return "unselected";
    case "skip-duplicate":
      return "duplicate";
    case "conflict-alias":
      return "conflict-alias";
    case "conflict-endpoint":
      return "conflict-endpoint";
    default:
      return "blocked-jump";
  }
}

export function keyName(key: SshImportKeyDto): string {
  return key.aliases?.[0] ?? key.fingerprint;
}

export function hostEndpoint(host: SshImportHostDto): string {
  return `${host.username ? `${host.username}@` : ""}${host.hostname}:${host.port}`;
}

// Everything in the preview that the given choices leave out, with the reason: the apply result only carries a
// count, and a skipped item has to stay visible.
export function notImportedItems(
  preview: SshImportPreviewDto,
  hostActions: ImportActions,
  keyActions: ImportActions,
): NotImportedItem[] {
  const items: NotImportedItem[] = [];
  for (const host of preview.hosts) {
    if ((hostActions[host.id] ?? "skip") !== "skip") continue;
    items.push({
      kind: "host",
      id: host.id,
      name: host.alias,
      detail: hostEndpoint(host),
      reason: notImportedReason(host.action),
      warnings: host.warnings ?? [],
    });
  }
  for (const key of preview.keys) {
    if ((keyActions[key.id] ?? "skip") !== "skip") continue;
    items.push({
      kind: "key",
      id: key.id,
      name: keyName(key),
      detail: key.fingerprint,
      reason: notImportedReason(key.action),
      warnings: key.warnings ?? [],
    });
  }
  return items;
}

export type DiagnosticGroup = { code: string; items: SshImportDiagnosticDto[] };

// Diagnostics of one kind together, in the order each kind first appears.
export function groupDiagnostics(diagnostics: SshImportDiagnosticDto[]): DiagnosticGroup[] {
  const groups: DiagnosticGroup[] = [];
  const byCode = new Map<string, DiagnosticGroup>();
  for (const diagnostic of diagnostics) {
    let group = byCode.get(diagnostic.code);
    if (!group) {
      group = { code: diagnostic.code, items: [] };
      byCode.set(diagnostic.code, group);
      groups.push(group);
    }
    group.items.push(diagnostic);
  }
  return groups;
}

// The passphrases to send with an apply that copies keys into the vault: only for encrypted keys that are being
// imported, and only when one was typed.
export function keyPassphrasesFor(
  preview: SshImportPreviewDto,
  keyActions: ImportActions,
  passphrases: Record<string, string>,
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const key of preview.keys) {
    const value = passphrases[key.id] ?? "";
    if (key.encrypted === true && value !== "" && (keyActions[key.id] ?? "skip") !== "skip") out[key.id] = value;
  }
  return out;
}
