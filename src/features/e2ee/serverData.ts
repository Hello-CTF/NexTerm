import type { E2EEWorkspaceEntry, E2EEWorkspaceInventory, E2EEWorkspaceItem, E2EEWorkspaceItemRef } from "../../ipc/generated/types";
import { t } from "../../i18n";

/** What becomes of one kind of readable server data, as the window groups it. */
export type DataGroup = "transfer" | "export" | "lost" | "undecided" | "kept" | "unknown";

interface KindText {
  label: string;
  /** What it contains, where the name does not say it. */
  what?: string;
}

// The kinds of workspaceKinds in internal/sync/e2ee_workspace_kinds.go.
const KINDS: Record<string, KindText> = {
  hosts: { label: t("Hosts") },
  groups: { label: t("Groups") },
  credentials: { label: t("Credentials") },
  snippets: { label: t("Snippets") },
  forwards: { label: t("Port forwarding") },
  recognition_rules: { label: t("Status rules") },
  known_hosts: { label: t("Known hosts") },
  ai_profiles: { label: t("AI model profiles") },
  voice_profiles: { label: t("Voice input profiles") },
  ai_skills: { label: t("AI skills") },
  ai_memory: { label: t("AI memory") },
  scheduled_jobs: { label: t("Scheduled tasks") },
  preferences: { label: t("Preferences") },

  conversations: { label: t("AI conversations") },
  recordings: { label: t("Session records") },
  command_history: { label: t("Command history") },
  batch_history: { label: t("Batch run history") },
  target_lists: { label: t("Saved target sets") },
  kept_files: { label: t("Files kept on the server") },

  web_layout: { label: t("Window layout of the browser") },
  ai_watches: { label: t("AI watches"), what: t("Hosts and conditions that the AI assistant kept an eye on") },
  ai_runs: { label: t("AI run records"), what: t("Course and events of earlier AI runs") },

  ai_permissions: { label: t("AI permissions"), what: t("What the assistant may do. Rules can name hosts, commands and paths.") },
  ai_switches: { label: t("AI switches"), what: t("Which AI options are on or off") },
  ai_privacy_settings: { label: t("AI privacy settings"), what: t("Options of the privacy filter") },
  voice_device_settings: { label: t("Voice input device settings"), what: t("Options of a device") },
  ai_memory_settings: { label: t("AI memory settings"), what: t("Whether the memory is on or off") },
  ai_action_records: { label: t("Records of AI actions"), what: t("The complete commands and arguments of approved AI actions") },
  ai_action_results: { label: t("Results of AI actions"), what: t("What AI actions returned, for example output of commands") },
  ai_checkpoints: { label: t("Interrupted AI runs"), what: t("Parts of the conversation, kept to continue the run") },
  ai_waiting_runs: { label: t("AI runs that wait for approval"), what: t("Parts of the conversation up to the question") },
  ai_evidence_keys: { label: t("Signing keys of run evidence"), what: t("A key that signs evidence records") },
  ai_evidence_checksums: { label: t("Checksums of run evidence"), what: t("Checksums of evidence records") },
  old_recordings: { label: t("Recordings of an old version"), what: t("File paths of recordings") },
  old_settings: { label: t("Settings of an old version"), what: t("Settings that this version no longer uses") },
  sync_positions: { label: t("Sync positions"), what: t("How far sync was and what it included. Entries about known hosts contain host names.") },
  deletion_records: { label: t("Deletion markers"), what: t("Ids and times of deleted items") },
  inventory_watches: { label: t("Watched inventories"), what: t("Paths of inventory files and names of folders") },
  unfinished_uploads: { label: t("Unfinished uploads"), what: t("Files on their way. The server removes them after about 2 hours.") },
  unfinished_transfers: { label: t("Unfinished transfers"), what: t("Paths on hosts and parts of files") },

  account: { label: t("Account and sign-in"), what: t("Account name, sign-ins and two-factor settings") },
  devices: { label: t("Devices"), what: t("Your devices and the managed devices of the account") },
  device_monitoring: { label: t("Device monitoring"), what: t("Measurements and alerts of managed devices") },
  audit_log: { label: t("Audit log"), what: t("Who did what and when") },
  shared_recordings: { label: t("Shared session records"), what: t("Encrypted. Only the links you shared can open them.") },
  access_links: { label: t("Revoked access"), what: t("MCP tokens and preview links that no longer work") },
  encrypted_sync: { label: t("Encrypted sync data"), what: t("Encrypted. The server cannot read the content.") },
};

/** An unknown kind keeps its raw name, so that it can be reported. */
export function dataKindLabel(kind: string): string {
  return Object.hasOwn(KINDS, kind) ? KINDS[kind].label : kind;
}

export function dataKindWhat(kind: string): string {
  return (Object.hasOwn(KINDS, kind) && KINDS[kind].what) || "";
}

/** A fate this version does not know is unknown data, never something it may delete. */
export function groupOf(entry: E2EEWorkspaceEntry): DataGroup {
  switch (entry.fate) {
    case "transfer":
    case "export":
    case "lost":
      return entry.fate;
    case "keep":
      // A kind without a text is new here, so the window cannot claim that anybody agreed to keep it.
      return entry.undecided || !Object.hasOwn(KINDS, entry.kind) ? "undecided" : "kept";
    default:
      return "unknown";
  }
}

export interface DataView {
  groups: Record<DataGroup, E2EEWorkspaceEntry[]>;
  /** Items a transfer can still copy, and items an export can still save. */
  toCopy: number;
  toSave: number;
  /** Open items that can only be given up, and how many of them the operator of the server could still make readable. */
  stuck: number;
  locked: number;
}

export function viewOf(inventory: E2EEWorkspaceInventory): DataView {
  const groups: DataView["groups"] = { transfer: [], export: [], lost: [], undecided: [], kept: [], unknown: [] };
  for (const entry of inventory.entries) groups[groupOf(entry)].push(entry);
  const left = (entries: readonly E2EEWorkspaceEntry[]) => entries.reduce((sum, entry) => sum + Math.max(0, entry.open - entry.unavailable), 0);
  return {
    groups,
    toCopy: left(groups.transfer),
    toSave: left(groups.export),
    stuck: [...groups.transfer, ...groups.export].reduce((sum, entry) => sum + entry.unavailable, 0),
    locked: groups.transfer.reduce((sum, entry) => sum + entry.locked, 0),
  };
}

/** Why the deletion cannot be confirmed yet, or "". The server checks the same again. */
export function deletionBlocked(inventory: E2EEWorkspaceInventory, view: DataView): string {
  if (view.groups.unknown.length > 0) return t("This version of NexTerm does not know some of the data. Update NexTerm first.");
  if (inventory.open > 0) return t("Decide about every item first. Records without a decision: {n}", { n: inventory.open });
  return "";
}

/** What names one decision: an item that changed since is another one. */
export const itemKey = (item: E2EEWorkspaceItemRef) => `${item.kind}\u0000${item.id}\u0000${item.hash}`;
export const itemRef = ({ kind, id, hash }: E2EEWorkspaceItemRef): E2EEWorkspaceItemRef => ({ kind, id, hash });

/** The number the overview counts: an item can stand for a whole kind, such as the command history. */
export const recordsOf = (items: readonly E2EEWorkspaceItem[]) => items.reduce((sum, item) => sum + Math.max(1, item.records), 0);

const UNAVAILABLE: Record<string, string> = {
  secret: t("The server cannot decrypt its secret, so it cannot be copied."),
  locked: t("The credential vault of the server is locked. Only whoever runs the server can unlock it; after that this item can be copied."),
  damaged: t("What the server stored is damaged and cannot be read."),
  unsupported: t("The encrypted account has no form for this item."),
};

export function unavailableText(reason: string): string {
  return Object.hasOwn(UNAVAILABLE, reason) ? UNAVAILABLE[reason] : t("This item cannot be copied or saved.");
}
