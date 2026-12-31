import { useSyncExternalStore } from "react";
import { createSyncedPreference } from "../../app/syncedPreference";
import { KEY_BYTES, ctrlByte, encodeWithModifiers, type KeyModifiers } from "./terminalInput/keyEncoding";
import { t } from "../../i18n";

export { SHIFT_ENTER_SEQUENCE, isShiftEnter, terminalKeyOverride } from "./terminalInput/keyEncoding";

export interface TerminalKeySpec {
  id: string;
  label: string;
  title: string;
  data: string;
}

export type TerminalKeyModifiers = KeyModifiers;

const ctrl = (char: string): string => ctrlByte(char) ?? char;

export const TERMINAL_KEY_CATALOG: TerminalKeySpec[] = [
  { id: "escape", label: "Esc", title: "Escape", data: KEY_BYTES.Escape },
  { id: "tab", label: "Tab", title: t("Tab character"), data: KEY_BYTES.Tab },
  { id: "up", label: "↑", title: t("Up arrow"), data: KEY_BYTES.ArrowUp },
  { id: "down", label: "↓", title: t("Down arrow"), data: KEY_BYTES.ArrowDown },
  { id: "right", label: "→", title: t("Right arrow"), data: KEY_BYTES.ArrowRight },
  { id: "left", label: "←", title: t("Left arrow"), data: KEY_BYTES.ArrowLeft },
  { id: "home", label: "Home", title: t("Start of line"), data: KEY_BYTES.Home },
  { id: "end", label: "End", title: t("End of line"), data: KEY_BYTES.End },
  { id: "pageup", label: "PgUp", title: t("Page up"), data: KEY_BYTES.PageUp },
  { id: "pagedown", label: "PgDn", title: t("Page down"), data: KEY_BYTES.PageDown },
  { id: "ctrl-c", label: "^C", title: t("Ctrl+C (interrupt)"), data: ctrl("c") },
  { id: "ctrl-d", label: "^D", title: t("Ctrl+D (end of input)"), data: ctrl("d") },
  { id: "ctrl-z", label: "^Z", title: t("Ctrl+Z (suspend)"), data: ctrl("z") },
  { id: "c", label: "C", title: t("The letter C; Ctrl+C when Ctrl is active"), data: "c" },
  { id: "d", label: "D", title: t("The letter D; Ctrl+D when Ctrl is active"), data: "d" },
  { id: "z", label: "Z", title: t("The letter Z; Ctrl+Z when Ctrl is active"), data: "z" },
  { id: "ctrl-a", label: "^A", title: t("Ctrl+A (move to line start)"), data: ctrl("a") },
  { id: "ctrl-e", label: "^E", title: t("Ctrl+E (move to line end)"), data: ctrl("e") },
  { id: "ctrl-k", label: "^K", title: t("Ctrl+K (delete to line end)"), data: ctrl("k") },
  { id: "ctrl-l", label: "^L", title: t("Ctrl+L (clear screen)"), data: ctrl("l") },
  { id: "ctrl-r", label: "^R", title: t("Ctrl+R (history search)"), data: ctrl("r") },
  { id: "ctrl-u", label: "^U", title: t("Ctrl+U (delete to line start)"), data: ctrl("u") },
  { id: "ctrl-w", label: "^W", title: t("Ctrl+W (delete previous word)"), data: ctrl("w") },
  // Answer keys for prompts and numbered menus of any program; they send plain characters, no per-program rules.
  { id: "digit-1", label: "1", title: t("Number 1 (select item 1)"), data: "1" },
  { id: "digit-2", label: "2", title: t("Number 2 (select item 2)"), data: "2" },
  { id: "digit-3", label: "3", title: t("Number 3 (select item 3)"), data: "3" },
  { id: "y", label: "y", title: t("The letter y (confirm)"), data: "y" },
  { id: "n", label: "n", title: t("The letter n (decline)"), data: "n" },
  { id: "enter", label: "⏎", title: t("Enter"), data: KEY_BYTES.Enter },
];

export const DEFAULT_TERMINAL_KEY_IDS: string[] = [
  "ctrl-c",
  "tab",
  "escape",
  "up",
  "down",
  "left",
  "right",
  "ctrl-d",
  "ctrl-z",
  "ctrl-l",
  "ctrl-r",
  "home",
  "end",
  "pageup",
  "pagedown",
];

// The key bar layout is the account preference terminal.keyBar; the device key below holds it without an
// account and is imported into the account once (see createSyncedPreference).
export const TERMINAL_KEY_BAR_PREFERENCE_KEY = "terminal.keyBar";
const STORAGE_KEY = "nexterm.terminalKeys.v1";

// parseTerminalKeyIds keeps the known catalog ids of a stored layout in order, without duplicates. Ids saved by a
// newer client that this one does not know are skipped.
export function parseTerminalKeyIds(value: unknown): string[] | null {
  if (!Array.isArray(value)) return null;
  const known = new Set(TERMINAL_KEY_CATALOG.map((key) => key.id));
  const ids: string[] = [];
  const seen = new Set<string>();
  for (const id of value) {
    if (typeof id !== "string" || seen.has(id) || !known.has(id)) continue;
    seen.add(id);
    ids.push(id);
  }
  return ids;
}

const terminalKeyBar = createSyncedPreference<string[]>({
  key: TERMINAL_KEY_BAR_PREFERENCE_KEY,
  localKey: STORAGE_KEY,
  parse: parseTerminalKeyIds,
  fallback: () => [...DEFAULT_TERMINAL_KEY_IDS],
});

export function resolveTerminalKeys(ids: string[]): TerminalKeySpec[] {
  const byId = new Map(TERMINAL_KEY_CATALOG.map((key) => [key.id, key]));
  const keys: TerminalKeySpec[] = [];
  for (const id of ids) {
    const key = byId.get(id);
    if (key) keys.push(key);
  }
  return keys;
}

export function loadTerminalKeyConfig(): string[] {
  return terminalKeyBar.get();
}

/** Saves the layout to the account (or the device without one); rejects when the account write fails. */
export function saveTerminalKeyConfig(ids: string[]): Promise<void> {
  return terminalKeyBar.set(ids);
}

export function resetTerminalKeyConfig(): Promise<void> {
  return terminalKeyBar.reset();
}

export function useTerminalKeyConfig(): string[] {
  return useSyncExternalStore(terminalKeyBar.subscribe, terminalKeyBar.get);
}

export function formatKeySequence(data: string): string {
  let out = "";
  for (const ch of data) {
    const code = ch.codePointAt(0) ?? 0;
    if (ch === "\x1b") out += "^[";
    else if (ch === "\t") out += "Tab";
    else if (ch === "\r") out += "^M";
    else if (ch === "\n") out += "^J";
    else if (code === 0x7f) out += "^?";
    else if (code < 0x20) out += `^${String.fromCharCode(code + 64)}`;
    else out += ch;
  }
  return out;
}

// terminalKeySequence encodes a key-bar key with the latched Ctrl/Alt modifiers through the shared encoder.
export function terminalKeySequence(key: TerminalKeySpec, modifiers: TerminalKeyModifiers): string {
  return encodeWithModifiers(key.data, modifiers);
}
