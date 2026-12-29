import type { KeybindingActionId } from "./keybindings";

// The preference keys that follow the account, besides one "keybinding.<action>" per shortcut. The backend drops a key
// it does not declare (internal/account/preferences.go), so a new key goes there, here and into
// internal/account/testdata/synced_preference_keys.json, which the tests of both sides compare with.
export const SYNCED_PREFERENCE_KEYS = [
  "ai.maxTurns",
  "ai.recordEvidence",
  "appearance.accent",
  "appearance.mobileTerminalFontSize",
  "appearance.terminalContrast",
  "appearance.terminalCustomSchemes",
  "appearance.terminalFontFamily",
  "appearance.terminalFontSize",
  "appearance.terminalSchemeDark",
  "appearance.terminalSchemeLight",
  "appearance.terminalTheme",
  "appearance.themeMode",
  "appearance.uiFontPreset",
  "explorer.connectTemplates",
  "explorer.hiddenAssets",
  "input.selectionAutoCopy",
  "notifications.ai",
  "notifications.deviceAlerts",
  "notifications.finished",
  "notifications.needsMe",
  "terminal.closeAction",
  "terminal.confirmMultilinePaste",
  "terminal.defaultMode",
  "terminal.durableHistoryMiB",
  "terminal.hostMonitor",
  "terminal.keyBar",
  "terminal.keywordHighlights",
  "terminal.linkActivation",
  "terminal.linkOpenMode",
  "terminal.mutedSessionSet",
  "terminal.mutedSessions",
  "terminal.portDiscovery",
  "terminal.quickCommands",
  "workspace.layoutTemplates",
] as const;

export type SyncedPreferenceKey = (typeof SYNCED_PREFERENCE_KEYS)[number] | `keybinding.${KeybindingActionId}`;

export type SyncedPreferenceValues = Partial<Record<SyncedPreferenceKey, unknown>>;

// Lists that devices merge entry by entry (internal/mergeset). A round applies the account's copy whenever it differs
// from this side's, since either may hold entries the other lacks. The first and the last are kept by their own
// features and are no preference to write.
export const MERGED_PREFERENCE_KEYS = [
  "ai.productionEnvironments",
  "explorer.connectTemplates",
  "explorer.hiddenAssets",
  "forward.rules",
  "terminal.mutedSessionSet",
] as const;
