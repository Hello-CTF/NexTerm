import { useSyncExternalStore } from "react";
import { isMac, modHint } from "./platform";
import { WEB } from "../ipc/env";
import { getAccountDefaults, getAccountOverrides, getAccountPreferenceStore, patchAccountOverrideCache, subscribeAccountOverrides } from "./preferences";
import { t } from "../i18n";
import type { SyncedPreferenceKey } from "./syncedPreferenceKeys";

export type KeybindingActionId =
  | "commandPalette"
  | "quickConnect"
  | "newTerminal"
  | "nextWorkspace"
  | "previousWorkspace"
  | "nextTab"
  | "previousTab"
  | "focusPaneLeft"
  | "focusPaneRight"
  | "focusPaneUp"
  | "focusPaneDown"
  | "toggleSidebar"
  | "toggleAiSidebar"
  | "closeTab"
  | "splitRight"
  | "splitDown"
  | "closePane"
  | "switchTab"
  | "restoreClosedTab"
  | "terminalSearch"
  | "terminalLinks"
  | "terminalCopyMode"
  | "terminalQuickSelect"
  | "sessionSidebar"
  | "previousPrompt"
  | "nextPrompt"
  | "copyLastOutput"
  | "generateCommand"
  | "askAiSelection"
  | "reclaimTakeover"
  | "openSettings"
  | "focusAiInput"
  | "voiceInput"
  | "lockVault"
  | "lockApp"
  | "terminalFontIncrease"
  | "terminalFontDecrease"
  | "terminalFontReset"
  | "toggleZoomPane"
  | "equalizeSplits"
  | "showShortcuts";

export interface KeybindingAction {
  id: KeybindingActionId;
  label: string;
  /** null leaves the action unbound until the user assigns a chord. */
  defaultBinding: string | null;
  /** An extra chord that also triggers the action on macOS desktop while the default binding is in effect. */
  macDefaultBinding?: string;
  /** The default on macOS (desktop and web) in place of defaultBinding. */
  macBinding?: string;
  /**
   * The default wherever Mod includes Ctrl (every build but macOS desktop), in place of defaultBinding: there a bare
   * Ctrl chord is a terminal control key (Ctrl+W deletes a word, Ctrl+B is the tmux prefix), so the app takes a
   * Ctrl+Shift or Ctrl+Alt chord the terminal does not use.
   */
  ctrlBinding?: string;
  /** Extra desktop chords that also trigger the action while the default binding is in effect. */
  desktopExtraBindings?: string[];
}

// The Ctrl-keyboard defaults (ctrlBinding) are Ctrl+Shift chords on the desktop, the Windows Terminal and GNOME
// Terminal convention. Browsers keep Ctrl+T/W/N, Ctrl+Shift+T/W/N, Ctrl+1-9, Ctrl+Shift+J and Ctrl+=/-/0 for
// themselves, so the web build takes Ctrl+Alt there. A second action on the same key adds Alt (Ctrl+Shift+T opens a
// tab, Ctrl+Shift+Alt+T restores one).
export const KEYBINDING_ACTIONS: KeybindingAction[] = [
  { id: "commandPalette", label: t("Jump palette"), defaultBinding: "Mod+Shift+p" },
  { id: "quickConnect", label: t("Quick connect"), defaultBinding: "Mod+Shift+k" },
  { id: "newTerminal", label: t("New terminal tab"), defaultBinding: "Mod+t", ctrlBinding: WEB ? "Ctrl+Alt+n" : "Mod+Shift+t" },
  { id: "nextWorkspace", label: t("Next workspace"), defaultBinding: WEB ? "Ctrl+Alt+ArrowRight" : "Mod+Alt+ArrowRight" },
  { id: "previousWorkspace", label: t("Previous workspace"), defaultBinding: WEB ? "Ctrl+Alt+ArrowLeft" : "Mod+Alt+ArrowLeft" },
  { id: "nextTab", label: t("Next tab"), defaultBinding: WEB ? "Ctrl+Alt+]" : "Ctrl+Tab", macDefaultBinding: "Mod+Shift+]" },
  { id: "previousTab", label: t("Previous tab"), defaultBinding: WEB ? "Ctrl+Alt+[" : "Ctrl+Shift+Tab", macDefaultBinding: "Mod+Shift+[" },
  { id: "focusPaneLeft", label: t("Focus pane on the left"), defaultBinding: WEB ? "Ctrl+Shift+Alt+ArrowLeft" : "Mod+Shift+Alt+ArrowLeft" },
  { id: "focusPaneRight", label: t("Focus pane on the right"), defaultBinding: WEB ? "Ctrl+Shift+Alt+ArrowRight" : "Mod+Shift+Alt+ArrowRight" },
  { id: "focusPaneUp", label: t("Focus pane above"), defaultBinding: WEB ? "Ctrl+Alt+ArrowUp" : "Mod+Alt+ArrowUp" },
  { id: "focusPaneDown", label: t("Focus pane below"), defaultBinding: WEB ? "Ctrl+Alt+ArrowDown" : "Mod+Alt+ArrowDown" },
  { id: "toggleSidebar", label: t("Collapse / expand left sidebar"), defaultBinding: "Mod+b", ctrlBinding: WEB ? "Ctrl+Shift+b" : "Mod+Shift+b" },
  { id: "toggleAiSidebar", label: t("Collapse / expand AI sidebar"), defaultBinding: "Mod+j", ctrlBinding: WEB ? "Ctrl+Alt+j" : "Mod+Shift+j" },
  { id: "closeTab", label: t("Close current tab"), defaultBinding: "Mod+w", ctrlBinding: WEB ? "Ctrl+Alt+w" : "Mod+Shift+w" },
  // Ctrl+\ is SIGQUIT, so the Ctrl keyboards split down with Ctrl+Shift+D (iTerm2 splits down with Cmd+Shift+D).
  { id: "splitDown", label: t("Split down"), defaultBinding: "Mod+\\", ctrlBinding: WEB ? "Ctrl+Shift+d" : "Mod+Shift+d" },
  { id: "splitRight", label: t("Split right"), defaultBinding: "Mod+Shift+\\" },
  { id: "closePane", label: t("Close current pane (keep tabs)"), defaultBinding: "Mod+Shift+w", ctrlBinding: WEB ? "Ctrl+Shift+Alt+w" : "Mod+Shift+Alt+w" },
  // Ctrl+3…8 are control characters (as are Ctrl+Shift+2 and Ctrl+Shift+6); Ctrl+Alt+1…9 is Windows Terminal's chord.
  { id: "switchTab", label: t("Go to tab 1-9"), defaultBinding: "Mod+1-9", ctrlBinding: WEB ? "Ctrl+Alt+1-9" : "Mod+Alt+1-9" },
  { id: "restoreClosedTab", label: t("Reopen closed tab"), defaultBinding: "Mod+Shift+t", ctrlBinding: WEB ? "Ctrl+Shift+Alt+t" : "Mod+Shift+Alt+t" },
  // Ctrl+F is readline's forward-char, so off macOS the search takes Ctrl+Shift+F and leaves Ctrl+F to the shell.
  { id: "terminalSearch", label: t("Search in terminal"), defaultBinding: "Ctrl+Shift+f", macBinding: "Primary+f" },
  { id: "terminalLinks", label: t("Terminal links panel"), defaultBinding: "Mod+Shift+u" },
  // WezTerm's copy mode chord; Ctrl+Shift+X sends nothing to the program in the terminal.
  { id: "terminalCopyMode", label: t("Terminal copy mode"), defaultBinding: "Mod+Shift+x" },
  { id: "terminalQuickSelect", label: t("Terminal quick select (copy or insert paths, links and hashes on screen)"), defaultBinding: "Mod+Shift+y" },
  { id: "sessionSidebar", label: t("Collapse / expand session sidebar"), defaultBinding: "Mod+Shift+b", ctrlBinding: WEB ? "Ctrl+Shift+Alt+b" : "Mod+Shift+Alt+b" },
  { id: "previousPrompt", label: t("Jump to previous command"), defaultBinding: "Mod+Shift+ArrowUp" },
  { id: "nextPrompt", label: t("Jump to next command"), defaultBinding: "Mod+Shift+ArrowDown" },
  { id: "copyLastOutput", label: t("Select and copy output of last command"), defaultBinding: "Mod+Shift+o" },
  // Ctrl+I is Tab in a terminal, and browsers keep Ctrl+Shift+I for developer tools, so only macOS uses Cmd+I.
  { id: "generateCommand", label: t("Generate command with AI"), defaultBinding: "Ctrl+Shift+g", macBinding: "Primary+i" },
  // Pairs with the AI input's Mod+Shift+A.
  { id: "askAiSelection", label: t("Ask AI about selection"), defaultBinding: "Mod+Shift+Alt+a" },
  // A bare Escape also closes dialogs and menus and is a terminal key (vim, readline), so the default is a chord.
  { id: "reclaimTakeover", label: t("Take back control during AI take-over"), defaultBinding: "Mod+Shift+e" },
  { id: "openSettings", label: t("Open Settings"), defaultBinding: "Mod+," },
  { id: "focusAiInput", label: t("Focus AI input"), defaultBinding: "Mod+Shift+a" },
  // Primary, not Mod: only the platform's own modifier. xterm sends nothing distinct for the chord and browsers keep no
  // default for it. features/voice/voiceRouter handles the press, its release and Escape.
  { id: "voiceInput", label: t("Voice input (hold to talk, or press to start and stop)"), defaultBinding: "Primary+Shift+Space" },
  { id: "lockVault", label: t("Lock credential vault"), defaultBinding: "Mod+Shift+l" },
  // Mod+Shift+L already locks the vault, so locking the whole app has no default chord.
  { id: "lockApp", label: t("Lock NexTerm"), defaultBinding: null },
  // Ctrl+- is readline's undo (^_) and browsers keep Ctrl+= / Ctrl+- / Ctrl+0 for page zoom, so the Ctrl keyboards
  // add Alt. Mod+Shift+= is Ctrl/Cmd+Plus on most layouts and sends nothing to the terminal; the web build adds none.
  {
    id: "terminalFontIncrease",
    label: t("Increase terminal font size"),
    defaultBinding: "Mod+=",
    ctrlBinding: WEB ? "Ctrl+Alt+=" : "Mod+Alt+=",
    desktopExtraBindings: ["Mod+Shift+="],
  },
  { id: "terminalFontDecrease", label: t("Decrease terminal font size"), defaultBinding: "Mod+-", ctrlBinding: WEB ? "Ctrl+Alt+-" : "Mod+Alt+-" },
  { id: "terminalFontReset", label: t("Reset terminal font size"), defaultBinding: "Mod+0", ctrlBinding: WEB ? "Ctrl+Alt+0" : "Mod+Alt+0" },
  { id: "toggleZoomPane", label: t("Maximize / restore current pane"), defaultBinding: "Mod+Shift+Enter" },
  { id: "equalizeSplits", label: t("Equalize all panes"), defaultBinding: "Mod+Alt+=", ctrlBinding: WEB ? "Ctrl+Shift+Alt+=" : "Mod+Shift+Alt+=" },
  // Not withheld from a focused terminal: Ctrl+/ is readline's undo, so the terminal keeps any chord it encodes and
  // the cheat sheet opens only where the chord reaches the app (elsewhere, or as Cmd+/ on macOS).
  { id: "showShortcuts", label: t("Keyboard shortcuts"), defaultBinding: "Mod+/" },
];

const APP_ACTION_ORDER: KeybindingActionId[] = [
  "commandPalette",
  "quickConnect",
  "newTerminal",
  "nextWorkspace",
  "previousWorkspace",
  "nextTab",
  "previousTab",
  "focusPaneLeft",
  "focusPaneRight",
  "focusPaneUp",
  "focusPaneDown",
  "toggleSidebar",
  "toggleAiSidebar",
  "closeTab",
  "splitRight",
  "splitDown",
  "closePane",
  "switchTab",
  "restoreClosedTab",
  "openSettings",
  "focusAiInput",
  "voiceInput",
  "lockVault",
  "lockApp",
  "terminalFontIncrease",
  "terminalFontDecrease",
  "terminalFontReset",
  "toggleZoomPane",
  "equalizeSplits",
];

// Actions that repeat while held: moving between tabs, workspaces and panes, and stepping the terminal font size.
// Every other app shortcut runs once per press, so holding it cannot open, close or split repeatedly.
const REPEATABLE_ACTIONS: ReadonlySet<KeybindingActionId> = new Set<KeybindingActionId>([
  "nextTab",
  "previousTab",
  "nextWorkspace",
  "previousWorkspace",
  "focusPaneLeft",
  "focusPaneRight",
  "focusPaneUp",
  "focusPaneDown",
  "terminalFontIncrease",
  "terminalFontDecrease",
]);

export function keybindingRepeats(id: KeybindingActionId): boolean {
  return REPEATABLE_ACTIONS.has(id);
}

/** The built-in default binding of an action on the current (or given) platform. */
export function defaultBindingFor(action: KeybindingAction, mac = isMac(), web = WEB): string | null {
  if (mac && action.macBinding) return action.macBinding;
  if (action.ctrlBinding !== undefined && !modIsMetaOnly(mac, web)) return action.ctrlBinding;
  return action.defaultBinding;
}

export interface KeyEventLike {
  key: string;
  code?: string;
  ctrlKey: boolean;
  metaKey: boolean;
  shiftKey: boolean;
  altKey: boolean;
  getModifierState?: (key: string) => boolean;
}

export interface ParsedBinding {
  mod: boolean;
  primary: boolean;
  ctrl: boolean;
  meta: boolean;
  shift: boolean;
  alt: boolean;
  key: string;
}

const MODIFIER_ORDER = ["Mod", "Primary", "Ctrl", "Meta", "Shift", "Alt"] as const;

const NAMED_KEYS = new Set([
  "Enter",
  "Escape",
  "Tab",
  "Space",
  "Backspace",
  "Delete",
  "Home",
  "End",
  "PageUp",
  "PageDown",
  "ArrowUp",
  "ArrowDown",
  "ArrowLeft",
  "ArrowRight",
]);

const DISPLAY_KEYS: Record<string, string> = {
  Escape: "Esc",
  "1-9": "1…9",
};

function displayKey(key: string): string {
  if (DISPLAY_KEYS[key]) return DISPLAY_KEYS[key];
  if (/^[a-z]$/.test(key)) return key.toUpperCase();
  return key;
}

function isSingleBindableChar(key: string): boolean {
  return key.length === 1 && key.charCodeAt(0) >= 0x21 && key.charCodeAt(0) <= 0x7e && key !== "+";
}

function normalizeKey(raw: string): string | null {
  if (raw === "1-9") return raw;
  if (NAMED_KEYS.has(raw)) return raw;
  if (/^F([1-9]|1[0-9]|2[0-4])$/.test(raw)) return raw;
  if (isSingleBindableChar(raw)) return raw.toLowerCase();
  return null;
}

function logicalEventKey(event: KeyEventLike): string | null {
  const code = event.code ?? "";
  const codeLetter = /^Key([A-Z])$/.exec(code);
  if (codeLetter) return codeLetter[1].toLowerCase();
  const codeDigit = /^Digit([0-9])$/.exec(code);
  if (codeDigit) return codeDigit[1];
  if (code === "BracketLeft") return "[";
  if (code === "BracketRight") return "]";
  // Shift turns the key into "|" on most layouts; the physical key keeps Mod+Shift+\ bindable.
  if (code === "Backslash") return "\\";
  // The physical keys keep Mod+= and Mod+- bindable on layouts that put other characters there.
  if (code === "Equal") return "=";
  if (code === "Minus") return "-";
  // The keypad plus types "+", which cannot be bound; it stands for "=", the unshifted plus key (Mod+= zooms in).
  if (code === "NumpadAdd") return "=";
  if (/^F([1-9]|1[0-9]|2[0-4])$/.test(code)) return code;
  // An input method can report another key name for the space bar.
  if (event.key === " " || code === "Space") return "Space";
  if (NAMED_KEYS.has(event.key)) return event.key;
  if (/^F([1-9]|1[0-9]|2[0-4])$/.test(event.key)) return event.key;
  if (isSingleBindableChar(event.key)) return event.key.toLowerCase();
  return null;
}

export function parseBinding(input: string): ParsedBinding | null {
  if (typeof input !== "string" || !input) return null;
  const parts = input.split("+");
  const rawKey = parts[parts.length - 1];
  const key = normalizeKey(rawKey);
  if (key === null) return null;
  const parsed: ParsedBinding = {
    mod: false,
    primary: false,
    ctrl: false,
    meta: false,
    shift: false,
    alt: false,
    key,
  };
  const seen = new Set<string>();
  for (const part of parts.slice(0, -1)) {
    if (!(MODIFIER_ORDER as readonly string[]).includes(part)) return null;
    if (seen.has(part)) return null;
    seen.add(part);
    if (part === "Mod") parsed.mod = true;
    else if (part === "Primary") parsed.primary = true;
    else if (part === "Ctrl") parsed.ctrl = true;
    else if (part === "Meta") parsed.meta = true;
    else if (part === "Shift") parsed.shift = true;
    else if (part === "Alt") parsed.alt = true;
  }
  const modLikes = [parsed.mod, parsed.primary, parsed.ctrl, parsed.meta].filter(Boolean).length;
  if (modLikes > 1) return null;
  if (modLikes === 0 && !parsed.shift && !parsed.alt) {
    const bareAllowed = NAMED_KEYS.has(key) || /^F([1-9]|1[0-9]|2[0-4])$/.test(key);
    if (!bareAllowed) return null;
  }
  return parsed;
}

export function normalizeBinding(input: string): string | null {
  const parsed = parseBinding(input);
  if (!parsed) return null;
  const parts: string[] = [];
  if (parsed.mod) parts.push("Mod");
  if (parsed.primary) parts.push("Primary");
  if (parsed.ctrl) parts.push("Ctrl");
  if (parsed.meta) parts.push("Meta");
  if (parsed.shift) parts.push("Shift");
  if (parsed.alt) parts.push("Alt");
  parts.push(parsed.key);
  return parts.join("+");
}

export function formatBinding(binding: string | null): string {
  if (binding === null) return t("Unbound");
  const parsed = parseBinding(binding);
  if (!parsed) return binding;
  const parts: string[] = [];
  if (parsed.mod || parsed.primary) parts.push(modHint());
  if (parsed.ctrl) parts.push("Ctrl");
  if (parsed.meta) parts.push("Meta");
  if (parsed.shift) parts.push("Shift");
  if (parsed.alt) parts.push("Alt");
  parts.push(displayKey(parsed.key));
  return parts.join("+");
}

function ariaKey(key: string): string {
  if (key === "Escape") return "Escape";
  if (/^[a-z]$/.test(key)) return key.toUpperCase();
  return key;
}

export function formatBindingAria(binding: string | null): string | null {
  if (!binding) return null;
  const parsed = parseBinding(binding);
  if (!parsed) return null;
  const parts: string[] = [];
  if (parsed.mod || parsed.primary) parts.push(isMac() ? "Meta" : "Control");
  if (parsed.ctrl) parts.push("Control");
  if (parsed.meta) parts.push("Meta");
  if (parsed.shift) parts.push("Shift");
  if (parsed.alt) parts.push("Alt");
  parts.push(ariaKey(parsed.key));
  return parts.join("+");
}

/**
 * Whether Mod means Cmd alone. On macOS desktop Ctrl stays with the terminal (tmux prefix, readline), so Mod is Cmd;
 * the web build keeps the Ctrl fallback because the browser reserves many Cmd chords.
 */
export function modIsMetaOnly(mac = isMac(), web = WEB): boolean {
  return mac && !web;
}

export function matchBinding(event: KeyEventLike, binding: string): boolean {
  const parsed = parseBinding(binding);
  if (!parsed) return false;
  if (event.shiftKey !== parsed.shift) return false;
  if (event.altKey !== parsed.alt) return false;
  if (parsed.mod) {
    if (modIsMetaOnly() ? !event.metaKey : !event.ctrlKey && !event.metaKey) return false;
  } else if (parsed.primary) {
    const primaryDown = isMac() ? event.metaKey : event.ctrlKey;
    const otherDown = isMac() ? event.ctrlKey : event.metaKey;
    if (!primaryDown || otherDown) return false;
  } else if (parsed.ctrl) {
    if (!event.ctrlKey) return false;
  } else if (parsed.meta) {
    if (!event.metaKey) return false;
  } else if (event.ctrlKey || event.metaKey) {
    return false;
  }
  const logical = logicalEventKey(event);
  if (logical === null) return false;
  if (parsed.key === "1-9") return /^[1-9]$/.test(logical);
  return logical === parsed.key;
}

export type CaptureResult =
  | { kind: "modifier" }
  | { kind: "invalid"; reason: string }
  | { kind: "binding"; binding: string };

export function captureBinding(event: KeyEventLike): CaptureResult {
  if (["Control", "Shift", "Alt", "Meta"].includes(event.key)) return { kind: "modifier" };
  const key = logicalEventKey(event);
  if (key === null) return { kind: "invalid", reason: t("Unrecognized key {key}", { key: event.key }) };
  // On macOS desktop a captured Ctrl stays a literal Ctrl, since Mod there matches Cmd only.
  const metaOnly = modIsMetaOnly();
  const mod = metaOnly ? event.metaKey : event.ctrlKey || event.metaKey;
  const ctrl = metaOnly && event.ctrlKey && !event.metaKey;
  const named = NAMED_KEYS.has(key) || /^F([1-9]|1[0-9]|2[0-4])$/.test(key);
  if (!mod && !ctrl && !event.shiftKey && !event.altKey && !named) {
    return { kind: "invalid", reason: t("A single key needs at least one modifier (Ctrl / Shift / Alt)") };
  }
  const parts: string[] = [];
  if (mod) parts.push("Mod");
  else if (ctrl) parts.push("Ctrl");
  if (event.shiftKey) parts.push("Shift");
  if (event.altKey) parts.push("Alt");
  parts.push(key);
  return { kind: "binding", binding: parts.join("+") };
}

export function captureBindingForAction(
  event: KeyEventLike,
  id: KeybindingActionId,
): CaptureResult {
  const result = captureBinding(event);
  if (result.kind !== "binding" || id !== "switchTab") return result;
  const parsed = parseBinding(result.binding);
  if (!parsed || !/^[0-9]$/.test(parsed.key)) {
    return { kind: "invalid", reason: t("Tab switching only supports number keys (the modifier stays the same; 1-9 all apply)") };
  }
  const parts = result.binding.split("+");
  parts[parts.length - 1] = "1-9";
  return { kind: "binding", binding: parts.join("+") };
}

const STORAGE_KEY = "nexterm.keybindings.v1";

type Overrides = Partial<Record<KeybindingActionId, string | null>>;
export type KeybindingSnapshot = Readonly<Record<KeybindingActionId, string | null>>;

const ACTION_IDS = new Set<string>(KEYBINDING_ACTIONS.map((a) => a.id));
const ACTIONS_BY_ID = new Map(KEYBINDING_ACTIONS.map((a) => [a.id, a]));

function builtinDefault(id: KeybindingActionId): string | null | undefined {
  const action = ACTIONS_BY_ID.get(id);
  return action ? defaultBindingFor(action) : undefined;
}

// keybindingPrefKey is the wire flat key for account-level keybinding overrides (whitelist in internal/account/preferences.go).
function keybindingPrefKey(id: KeybindingActionId): SyncedPreferenceKey {
  return `keybinding.${id}`;
}

function parseOverrides(raw: unknown): Overrides {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return {};
  const out: Overrides = {};
  for (const [id, value] of Object.entries(raw as Record<string, unknown>)) {
    if (!ACTION_IDS.has(id)) continue;
    if (value === null) {
      out[id as KeybindingActionId] = null;
      continue;
    }
    if (typeof value !== "string") continue;
    const normalized = normalizeBinding(value);
    if (normalized !== null) out[id as KeybindingActionId] = normalized;
  }
  return out;
}

// loadLocalOverrides reads only the device-local layer; the account layer is provided separately by the wire flat overrides from preferences.
function loadLocalOverrides(): Overrides {
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    return parseOverrides(raw ? JSON.parse(raw) : null);
  } catch {
    return {};
  }
}

// parseAccountLayer parses a keybinding layer from wire flat records (server defaults and account overrides share the same shape, e.g. keybinding.newTerminal = "Mod+Shift+t").
function parseAccountLayer(flat: Record<string, unknown>): Overrides {
  const out: Overrides = {};
  for (const action of KEYBINDING_ACTIONS) {
    const key = keybindingPrefKey(action.id);
    if (!(key in flat)) continue;
    const value = flat[key];
    if (value === null) {
      out[action.id] = null;
      continue;
    }
    if (typeof value !== "string") continue;
    const normalized = normalizeBinding(value);
    if (normalized !== null) out[action.id] = normalized;
  }
  return out;
}

// After server defaults / account overrides load or clear, preferences notifies back here: only the snapshot is rebuilt; the device-local layer and written-back account keys are untouched.
export function applyAccountKeybindingLayers(defaults: Record<string, unknown>, overrides: Record<string, unknown>): void {
  defaultsLayer = parseAccountLayer(defaults);
  accountLayer = parseAccountLayer(overrides);
  emit();
}

function buildSnapshot(overrides: Overrides): KeybindingSnapshot {
  const out = {} as Record<KeybindingActionId, string | null>;
  for (const action of KEYBINDING_ACTIONS) {
    out[action.id] = action.id in overrides ? (overrides[action.id] ?? null) : defaultBindingFor(action);
  }
  return out;
}

// The device-local layer (localStorage), the server global default layer (/admin/preferences) and the account override layer (wire flat keys) are kept separate;
// the snapshot merges as builtin default < server default < device local < account override.
let localOverrides: Overrides = loadLocalOverrides();
let defaultsLayer: Overrides = {};
let accountLayer: Overrides = {};
let snapshot: KeybindingSnapshot = buildSnapshot({ ...defaultsLayer, ...localOverrides, ...accountLayer });
// Platform defaults (macBinding) depend on isMac(), which the backend can still settle after this module loads.
let snapshotMac = isMac();
const listeners = new Set<() => void>();

function persistLocal(): void {
  try {
    if (Object.keys(localOverrides).length === 0) localStorage.removeItem(STORAGE_KEY);
    else localStorage.setItem(STORAGE_KEY, JSON.stringify(localOverrides));
  } catch {
  }
}

function emit(): void {
  snapshot = buildSnapshot({ ...defaultsLayer, ...localOverrides, ...accountLayer });
  snapshotMac = isMac();
  for (const listener of listeners) listener();
}

function currentSnapshot(): KeybindingSnapshot {
  if (snapshotMac !== isMac()) {
    snapshot = buildSnapshot({ ...defaultsLayer, ...localOverrides, ...accountLayer });
    snapshotMac = isMac();
  }
  return snapshot;
}

export function getKeybindings(): KeybindingSnapshot {
  return currentSnapshot();
}

export function getKeybinding(id: KeybindingActionId): string | null {
  return currentSnapshot()[id];
}

export function setKeybinding(id: KeybindingActionId, binding: string | null): void {
  const normalized = binding === null ? null : normalizeBinding(binding);
  if (binding !== null && normalized === null) return;
  const store = getAccountPreferenceStore();
  const key = keybindingPrefKey(id);
  // Matching the effective default (server default takes precedence over builtin default) means back to default: clear the device-local value and the account override.
  if (normalized === (id in defaultsLayer ? defaultsLayer[id] : builtinDefault(id))) {
    delete localOverrides[id];
    delete accountLayer[id];
    persistLocal();
    patchAccountOverrideCache({}, [key]);
    if (store) void store.deleteOverrides([key]).catch(() => undefined);
  } else {
    localOverrides[id] = normalized;
    accountLayer[id] = normalized;
    persistLocal();
    patchAccountOverrideCache({ [key]: normalized }, []);
    if (store) void store.putOverrides({ [key]: normalized }).catch(() => undefined);
  }
  emit();
}

export function resetKeybinding(id: KeybindingActionId): void {
  if (!(id in localOverrides) && !(id in accountLayer)) return;
  delete localOverrides[id];
  delete accountLayer[id];
  persistLocal();
  const key = keybindingPrefKey(id);
  patchAccountOverrideCache({}, [key]);
  const store = getAccountPreferenceStore();
  if (store) void store.deleteOverrides([key]).catch(() => undefined);
  emit();
}

export function resetAllKeybindings(): void {
  const accountKeys = KEYBINDING_ACTIONS.map((a) => keybindingPrefKey(a.id)).filter(
    (key) => key in getAccountOverrides(),
  );
  if (Object.keys(localOverrides).length === 0 && accountKeys.length === 0) return;
  localOverrides = {};
  accountLayer = {};
  persistLocal();
  patchAccountOverrideCache({}, accountKeys);
  const store = getAccountPreferenceStore();
  if (store && accountKeys.length > 0) void store.deleteOverrides(accountKeys).catch(() => undefined);
  emit();
}

export function loadKeybindings(): void {
  localOverrides = loadLocalOverrides();
  emit();
}

export function subscribeKeybindings(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useKeybindings(): KeybindingSnapshot {
  return useSyncExternalStore(subscribeKeybindings, getKeybindings);
}

/**
 * The chords that trigger `action` besides `binding`: the macOS desktop tab chords and the desktop extras, all only
 * while the default binding is in effect.
 */
export function defaultExtraBindings(action: KeybindingAction, binding: string | null, mac = isMac(), web = WEB): string[] {
  if (web || binding === null || binding !== defaultBindingFor(action, mac, web)) return [];
  return [...(mac && action.macDefaultBinding ? [action.macDefaultBinding] : []), ...(action.desktopExtraBindings ?? [])];
}

function matchActionBinding(event: KeyEventLike, id: KeybindingActionId): boolean {
  const binding = currentSnapshot()[id];
  if (binding !== null && matchBinding(event, binding)) return true;
  const action = ACTIONS_BY_ID.get(id);
  return action ? defaultExtraBindings(action, binding).some((extra) => matchBinding(event, extra)) : false;
}

export function matchKeybinding(event: KeyEventLike, id: KeybindingActionId): boolean {
  return matchActionBinding(event, id);
}

export interface AppKeybindingHit {
  action: KeybindingActionId;
  digit: number | null;
}

// AltGr reports Ctrl+Alt on Windows; an AltGr chord types a character and is never an app shortcut.
// The US-layout characters of the physical keys app chords use, unshifted and shifted.
const CODE_CHARACTERS: Record<string, [string, string]> = {
  Digit1: ["1", "!"], Digit2: ["2", "@"], Digit3: ["3", "#"], Digit4: ["4", "$"], Digit5: ["5", "%"],
  Digit6: ["6", "^"], Digit7: ["7", "&"], Digit8: ["8", "*"], Digit9: ["9", "("], Digit0: ["0", ")"],
  Minus: ["-", "_"], Equal: ["=", "+"], BracketLeft: ["[", "{"], BracketRight: ["]", "}"], Backslash: ["\\", "|"],
  Semicolon: [";", ":"], Quote: ["'", "\""], Comma: [",", "<"], Period: [".", ">"], Slash: ["/", "?"], Backquote: ["`", "~"],
};
// ASCII characters layouts type with AltGr on the digit and symbol keys (German AltGr+7 is {, French AltGr+0 is @).
const ALTGR_SYMBOLS = new Set(["{", "}", "[", "]", "\\", "|", "@", "~", "#", "^", "`"]);

/**
 * Whether the key typed a third-level (AltGr) character. Windows reports AltGr as Ctrl+Alt, and WebView2 / Chromium
 * do not always set the AltGraph state when it is pressed as left Ctrl + left Alt, so a Ctrl+Alt chord whose key is an
 * AltGr character (a brace or bracket on a digit key, a non-ASCII symbol, a non-ASCII letter on a letter key) counts
 * too. A layout's own unshifted characters (French & é on the digit row) and US Ctrl+Alt+7 stay shortcuts.
 */
function isAltGraph(event: KeyEventLike): boolean {
  if (event.getModifierState?.("AltGraph") === true) return true;
  if (!event.ctrlKey || !event.altKey || event.metaKey || event.key.length !== 1) return false;
  const code = event.code ?? "";
  const key = event.key;
  if (/^Key[A-Z]$/.test(code)) return !/^[A-Za-z]$/.test(key);
  const chars = CODE_CHARACTERS[code];
  if (!chars || key === chars[0] || (event.shiftKey && key === chars[1])) return false;
  if (ALTGR_SYMBOLS.has(key)) return true;
  return key.charCodeAt(0) > 0x7e && !/\p{L}/u.test(key);
}

// A chord someone chose (an account or device override, or a server default) wins over a built-in default that
// happens to share it, so a saved binding keeps working when a later release gives another action that default.
function appActionsByPrecedence(): KeybindingActionId[] {
  const chosen = (id: KeybindingActionId) => id in defaultsLayer || id in localOverrides || id in accountLayer;
  return [...APP_ACTION_ORDER.filter(chosen), ...APP_ACTION_ORDER.filter((id) => !chosen(id))];
}

export function matchAppKeybinding(event: KeyEventLike): AppKeybindingHit | null {
  if (isAltGraph(event)) return null;
  for (const id of appActionsByPrecedence()) {
    if (!matchActionBinding(event, id)) continue;
    const binding = currentSnapshot()[id];
    const parsed = binding === null ? null : parseBinding(binding);
    let digit: number | null = null;
    if (parsed && (parsed.key === "1-9" || /^[1-9]$/.test(parsed.key))) {
      const logical = logicalEventKey(event);
      if (logical !== null && /^[1-9]$/.test(logical) && (parsed.key === "1-9" || logical === parsed.key)) {
        digit = Number(logical);
      }
    }
    return { action: id, digit };
  }
  return null;
}

/**
 * Actions whose chords a focused terminal never receives: the app-level shortcuts, plus terminal search, which the
 * terminal pane intercepts before xterm. Listed in match precedence order.
 */
const TERMINAL_PANE_ACTIONS: readonly KeybindingActionId[] = [
  "terminalSearch",
  "terminalLinks",
  "terminalCopyMode",
  "terminalQuickSelect",
  "sessionSidebar",
  "previousPrompt",
  "nextPrompt",
  "copyLastOutput",
  "generateCommand",
  "askAiSelection",
];

export const TERMINAL_WITHHELD_ACTIONS: readonly KeybindingActionId[] = [...APP_ACTION_ORDER, ...TERMINAL_PANE_ACTIONS];

/** TERMINAL_WITHHELD_ACTIONS in the order a chord shared by two of them is matched at runtime. */
export function terminalWithheldActionsByPrecedence(): KeybindingActionId[] {
  return [...appActionsByPrecedence(), ...TERMINAL_PANE_ACTIONS];
}

/** matchAppKeybinding widened to every chord a focused terminal withholds from the program running in it. */
export function matchTerminalWithheldKeybinding(event: KeyEventLike): AppKeybindingHit | null {
  const hit = matchAppKeybinding(event);
  if (hit) return hit;
  if (isAltGraph(event)) return null;
  const action = TERMINAL_PANE_ACTIONS.find((id) => matchActionBinding(event, id));
  return action ? { action, digit: null } : null;
}

export interface KeybindingConflict {
  actions: [KeybindingAction, KeybindingAction];
  bindings: [string, string];
}

function modifiersOverlap(a: ParsedBinding, b: ParsedBinding, mac: boolean): boolean {
  if (a.shift !== b.shift) return false;
  if (a.alt !== b.alt) return false;
  const kinds = (p: ParsedBinding): string => {
    if (p.mod) return "mod";
    if (p.primary) return "primary";
    if (p.ctrl) return "ctrl";
    if (p.meta) return "meta";
    return "none";
  };
  const ka = kinds(a);
  const kb = kinds(b);
  if (ka === kb) return true;
  const pair = new Set([ka, kb]);
  if (pair.has("none")) return false;
  // On macOS desktop Mod is Cmd only, so it shares chords with Meta and Primary but not with Ctrl.
  if (pair.has("mod")) return !(modIsMetaOnly(mac) && pair.has("ctrl"));
  if (pair.has("primary") && pair.has("ctrl")) return !mac;
  if (pair.has("primary") && pair.has("meta")) return mac;
  if (pair.has("ctrl") && pair.has("meta")) return true;
  return false;
}

function keysOverlap(a: string, b: string): boolean {
  if (a === b) return true;
  if (a === "1-9") return /^[1-9]$/.test(b);
  if (b === "1-9") return /^[1-9]$/.test(a);
  return false;
}

export function bindingsConflict(bindingA: string, bindingB: string, mac: boolean): boolean {
  const a = parseBinding(bindingA);
  const b = parseBinding(bindingB);
  if (!a || !b) return false;
  return modifiersOverlap(a, b, mac) && keysOverlap(a.key, b.key);
}

export function bindingConflicts(
  bindings: KeybindingSnapshot = currentSnapshot(),
  mac = isMac(),
): KeybindingConflict[] {
  const parsed = KEYBINDING_ACTIONS.flatMap((action) => {
    const binding = bindings[action.id];
    const candidates = [binding, ...defaultExtraBindings(action, binding, mac)];
    return candidates
      .filter((candidate): candidate is string => Boolean(candidate))
      .map((candidate) => ({ action, binding: candidate }));
  });
  const conflicts: KeybindingConflict[] = [];
  for (let i = 0; i < parsed.length; i++) {
    for (let j = i + 1; j < parsed.length; j++) {
      if (parsed[i].action.id === parsed[j].action.id) continue;
      if (!bindingsConflict(parsed[i].binding, parsed[j].binding, mac)) continue;
      conflicts.push({
        actions: [parsed[i].action, parsed[j].action],
        bindings: [parsed[i].binding, parsed[j].binding],
      });
    }
  }
  return conflicts;
}

// After account overrides load/clear, the keybinding snapshot is rebuilt automatically (linked to the preferences account override events).
subscribeAccountOverrides(() => {
  applyAccountKeybindingLayers(getAccountDefaults(), getAccountOverrides());
});
