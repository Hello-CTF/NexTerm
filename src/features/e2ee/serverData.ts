import type { E2EEWorkspaceEntry, E2EEWorkspaceFull, E2EEWorkspaceInventory, E2EEWorkspaceItem, E2EEWorkspaceItemRef, E2EEWorkspaceReference } from "../../ipc/generated/types";
import { KEYBINDING_ACTIONS } from "../../app/keybindings";
import { t } from "../../i18n";
import { formatTime } from "../../ui/format";
import { exactName, punycode } from "./exactText";
import { labeled } from "../../ui/listText";

/** What becomes of one kind of readable server data, as the window groups it. */
export type DataGroup = "transfer" | "export" | "lost" | "undecided" | "kept" | "unknown";

interface KindText {
  label: string;
  /** What it contains, where the name does not say it. */
  what?: string;
  /** What no longer works once it is deleted without a copy. */
  lost?: string;
}

const BACK_TO_DEFAULT = t("The server goes back to the default. The settings in your apps do not change.");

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

  ai_permissions: { label: t("AI permissions"), what: t("What the assistant may do. Rules can name hosts, commands and paths."), lost: BACK_TO_DEFAULT },
  ai_switches: { label: t("AI switches"), what: t("Which AI options are on or off"), lost: BACK_TO_DEFAULT },
  ai_run_settings: { label: t("AI run settings"), what: t("The last confirmed values, and marks that older ones were carried over") },
  connection_records: { label: t("Connection records"), what: t("Which hosts and clusters you have connected to with their present settings, as ids and checksums") },
  ai_privacy_settings: { label: t("AI privacy settings"), what: t("Options of the privacy filter"), lost: BACK_TO_DEFAULT },
  voice_device_settings: { label: t("Voice input device settings"), what: t("Options of a device"), lost: BACK_TO_DEFAULT },
  ai_memory_settings: { label: t("AI memory settings"), what: t("Whether the memory is on or off"), lost: BACK_TO_DEFAULT },
  ai_action_records: { label: t("Records of AI actions"), what: t("The complete commands and arguments of approved AI actions") },
  ai_action_results: { label: t("Results of AI actions"), what: t("What AI actions returned, for example output of commands") },
  ai_checkpoints: { label: t("Interrupted AI runs"), what: t("Parts of the conversation, kept to continue the run"), lost: t("These runs cannot go on.") },
  ai_waiting_runs: { label: t("AI runs that wait for approval"), what: t("Parts of the conversation up to the question"), lost: t("These runs cannot go on.") },
  ai_evidence_keys: { label: t("Signing keys of run evidence"), what: t("A key that signs evidence records") },
  ai_evidence_checksums: { label: t("Checksums of run evidence"), what: t("Checksums of evidence records") },
  old_recordings: { label: t("Recordings of an old version"), what: t("File paths of recordings"), lost: t("Only the paths are deleted, not the files.") },
  old_settings: { label: t("Settings of an old version"), what: t("Settings that this version no longer uses") },
  sync_positions: { label: t("Sync positions"), what: t("How far sync was and what it included. An older server also keeps names of known hosts here.") },
  replaced_host_keys: { label: t("Replaced host keys"), what: t("Host names, ports and key types of keys that another device replaced"), lost: t("The known hosts in your apps do not change.") },
  server_restrictions: { label: t("Strict start for AI settings"), what: t("Notes that AI permissions, data masking or AI memory start stricter on the server if you turn encryption off. They contain none of your settings.") },
  deletion_records: { label: t("Deletion markers"), what: t("Ids and times of deleted items") },
  inventory_watches: { label: t("Watched inventories"), what: t("Paths of inventory files and names of folders"), lost: t("The server no longer follows these files.") },
  known_hosts_copy: { label: t("Second copy of the known hosts"), what: t("The server normally removes it together with the known hosts. Here it holds something that this does not explain.") },
  unfinished_uploads: { label: t("Unfinished uploads"), what: t("Files on their way. The server removes them after about 2 hours."), lost: t("What was not finished has to be started again.") },
  unfinished_transfers: { label: t("Unfinished transfers"), what: t("Folders on hosts where an upload stopped"), lost: t("What was not finished has to be started again.") },

  unassigned_files: { label: t("Files without an account"), what: t("Files on the server that NexTerm cannot assign to any account. They can belong to somebody else. They do not stop the deletion.") },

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
  return Object.hasOwn(KINDS, kind) ? KINDS[kind].label : exactName(kind);
}

export function dataKindWhat(kind: string): string {
  return (Object.hasOwn(KINDS, kind) && KINDS[kind].what) || "";
}

export function dataKindLost(kind: string): string {
  return (Object.hasOwn(KINDS, kind) && KINDS[kind].lost) || "";
}

/** The server keeps these settings strict after their deletion if the user had made them stricter than the default. */
export const startsStrict = (entry: E2EEWorkspaceEntry) =>
  entry.fate === "lost" && ["ai_permissions", "ai_privacy_settings", "ai_memory_settings"].includes(entry.kind);

/** A fate this version does not know is unknown data, never something it may delete. */
export function groupOf(entry: E2EEWorkspaceEntry): DataGroup {
  switch (entry.fate) {
    case "transfer":
    case "export":
    case "lost":
      return entry.fate;
    case "keep":
      // A kind without a text is new here, so the window cannot claim that anybody agreed to keep it.
      // Nor does the account need files that may not be its own.
      return entry.undecided || entry.kind === "unassigned_files" || !Object.hasOwn(KINDS, entry.kind) ? "undecided" : "kept";
    default:
      return "unknown";
  }
}

export interface DataView {
  groups: Record<DataGroup, E2EEWorkspaceEntry[]>;
  /** Items a transfer can still copy, and items an export can still save. */
  toCopy: number;
  toSave: number;
  /** Records that are in a file already and can be saved once more. */
  saved: number;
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
    saved: groups.export.reduce((sum, entry) => sum + entry.exported, 0),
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

/** The id of an item that stands for its whole kind. */
const ALL = "all";

const SETTING_LABELS: Record<string, string> = {
  "user.voice_prefs": t("Voice input"),
  "ai.production_environments.user": t("Custom production environment names"),
  "ai.production_environments_shared.user": t("Custom production environment names"),
  "ai.max_turns.user": t("Maximum steps per answer"),
  "ai.record_evidence.user": t("Record run evidence"),
};

const PREFERENCE_LABELS: Record<string, string> = {
  "ai.maxTurns": t("Maximum steps per answer"),
  "ai.recordEvidence": t("Record run evidence"),
  "appearance.accent": t("Accent color"),
  "appearance.mobileTerminalFontSize": t("Terminal font size on phones"),
  "appearance.terminalContrast": t("Terminal contrast"),
  "appearance.terminalCustomSchemes": t("Custom schemes"),
  "appearance.terminalFontFamily": t("Terminal font"),
  "appearance.terminalFontSize": t("Terminal font size"),
  "appearance.terminalSchemeDark": t("Dark terminal scheme"),
  "appearance.terminalSchemeLight": t("Light terminal scheme"),
  "appearance.terminalTheme": t("Terminal and editor theme"),
  "appearance.themeMode": t("Interface theme"),
  "appearance.uiFontPreset": t("Interface font size"),
  "explorer.connectTemplates": t("Connection templates"),
  "explorer.hiddenAssets": t("Hidden hosts"),
  "input.selectionAutoCopy": t("Copy on select"),
  "notifications.ai": t("AI notifications"),
  "notifications.deviceAlerts": t("Device alerts"),
  "notifications.finished": t("Long command finished"),
  "notifications.needsMe": t("Needs attention"),
  "terminal.closeAction": t("When closing a tab with a running terminal"),
  "terminal.confirmMultilinePaste": t("Multiline paste confirmation"),
  "terminal.defaultMode": t("Default terminal mode"),
  "terminal.durableHistoryMiB": t("Persistent terminal history limit"),
  "terminal.gpuAcceleration": t("Terminal GPU acceleration"),
  "terminal.hostMonitor": t("Host monitor"),
  "terminal.keyBar": t("Key bar"),
  "terminal.keywordHighlights": t("Keyword highlighting"),
  "terminal.linkActivation": t("How links open"),
  "terminal.linkOpenMode": t("Where links open"),
  "terminal.mutedSessionSet": t("Muted sessions"),
  "terminal.mutedSessions": t("Muted sessions"),
  "terminal.portDiscovery": t("Port discovery"),
  "terminal.quickCommands": t("Quick commands"),
  "workspace.layoutTemplates": t("Layout templates"),
};
const PREFERENCE = "prefs.user.";
const KEYBINDING = "keybinding.";

function settingName(name: string): string {
  if (Object.hasOwn(SETTING_LABELS, name)) return SETTING_LABELS[name];
  const key = name.startsWith(PREFERENCE) ? name.slice(PREFERENCE.length) : name;
  if (Object.hasOwn(PREFERENCE_LABELS, key)) return PREFERENCE_LABELS[key];
  const action = key.startsWith(KEYBINDING) && KEYBINDING_ACTIONS.find(({ id }) => id === key.slice(KEYBINDING.length));
  return action ? t("Shortcut: {name}", { name: action.label }) : t("Setting of another version: {key}", { key: exactName(key) });
}

/** The name a user knows. The server names a setting by its key, and some items have no name at all. */
export function itemName(item: E2EEWorkspaceItemRef & { name: string; updatedAt?: number; serverUpdatedAt?: number }): string {
  const { name } = item;
  if (item.id === ALL) return dataKindLabel(item.kind);
  if (item.kind === "preferences" && ("fields" in item || "missing" in item || "list" in item)) {
    // A question about an entry of a list has only the name of the entry, read from its content. The id names the list.
    const [list, entry] = item.id.split("#", 2);
    return entry === undefined ? settingName(name) : labeled(settingName(PREFERENCE + list.replace(PREFERENCE, "").replace(/^[^.]*\./, "")), exactName(name));
  }
  if (item.kind === "preferences") {
    // An entry of a list has the name of its setting in front. The keys themselves contain no ": ".
    const at = name.indexOf(": ");
    return at < 0 ? settingName(name) : labeled(settingName(name.slice(0, at)), exactName(name.slice(at + 2)));
  }
  // The voice settings of an old version are one value next to the profiles.
  if (item.kind === "voice_profiles" && item.id.startsWith("user.voice.")) return t("Voice input");
  if (name.trim() !== "") {
    const looked = item.kind === "known_hosts" ? punycode(name) : "";
    return looked ? `${exactName(name)} (${looked})` : exactName(name);
  }
  const time = item.updatedAt || item.serverUpdatedAt || 0;
  return t("No title ({detail})", { detail: time > 0 ? formatTime(time) : exactName(item.id) });
}

const LISTS = new Set(["forwards", "ai_profiles", "ai_skills", "voice_profiles"]);
const LIST_SETTINGS = new Set(["explorer.connectTemplates", "explorer.hiddenAssets", "terminal.mutedSessionSet", "terminal.quickCommands", "workspace.layoutTemplates", "ai.production_environments.user", "ai.production_environments_shared.user"]);

/** A list the server cannot take apart is one item, so a choice about it reaches entries that nobody has seen. */
export function isWholeList(item: E2EEWorkspaceItemRef & { name: string; unavailable?: string }): boolean {
  if (item.unavailable === "safeguard") return false; // held back on purpose, not unreadable
  return (item.id === ALL && LISTS.has(item.kind)) || (item.kind === "preferences" && LIST_SETTINGS.has(item.name.replace(PREFERENCE, "")));
}

/** Lists that sync as a whole: an entry that is copied into one takes along the entries of this device when its list is the newer one. */
export const takesListAlong = (item: E2EEWorkspaceItemRef) => item.kind === "preferences" && /(?:^|\.)(?:terminal\.quickCommands|workspace\.layoutTemplates)(?:#|$)/.test(item.id);
export const LIST_ALONG = t("If the quick commands or layout templates on this device were changed later than those of the encrypted account, their entries go into the account too. If both then have another version under one name, both stay, and the one of this device gets a number, such as \"Deploy (2)\". Otherwise entries that only this device has are not copied, and they are replaced on this device when the sync of preferences is switched on. Entries that you removed earlier come back if they are still on the server, because these lists do not record what was removed.");

/** The list that has no room for an entry, by the key of the preference that holds it. */
export const fullListName = (item: E2EEWorkspaceFull): string => (item.kind === "preferences" ? settingName(item.list) : dataKindLabel(item.kind));

/** Another item that an item refers to, with what became of it. */
export function referenceText(reference: E2EEWorkspaceReference): string {
  const name = labeled(dataKindLabel(reference.kind), itemName({ ...reference, hash: "" }));
  if (reference.state === "open") return t("{name} (no decision yet)", { name });
  if (reference.state === "given_up") return t("{name} (given up)", { name });
  return t("{name} (no longer in the encrypted account)", { name });
}

/** What names one decision: an item that changed since is another one. */
export const itemKey = (item: E2EEWorkspaceItemRef) => `${item.kind}\u0000${item.id}\u0000${item.hash}`;
/** The same item with whatever content. */
export const itemPlace = (item: E2EEWorkspaceItemRef) => `${item.kind}\u0000${item.id}`;
export const itemRef = ({ kind, id, hash }: E2EEWorkspaceItemRef): E2EEWorkspaceItemRef => ({ kind, id, hash });

/** The number the overview counts: an item can stand for a whole kind, such as the command history. */
export const recordsOf = (items: readonly E2EEWorkspaceItem[]) => items.reduce((sum, item) => sum + Math.max(1, item.records), 0);

const UNAVAILABLE: Record<string, string> = {
  secret: t("The server cannot decrypt its secret, so it cannot be copied."),
  locked: t("The credential vault of the server is locked. Only whoever runs the server can unlock it; after that this item can be copied."),
  damaged: t("What the server stored is damaged and cannot be read."),
  safeguard: t("NexTerm does not take these settings over from the server, as a precaution: a manipulated server could have changed them. Set the ones you want yourself in the app, and then give up the copies on the server."),
  redacted: t("This memory entry contains a secret that the copy would hide. It can only be given up."),
  unsupported: t("The encrypted account has no form for this item."),
};

export function unavailableText(reason: string): string {
  return Object.hasOwn(UNAVAILABLE, reason) ? UNAVAILABLE[reason] : t("This item cannot be copied or saved.");
}
