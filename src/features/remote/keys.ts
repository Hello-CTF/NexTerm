import type { ModifierKey } from "./remoteTypes";
import { t } from "../../i18n";

// Keys are named by KeyboardEvent.code. The VNC client maps them to X11 keysyms; the RDP client replays them as
// keyboard events so the IronRDP component turns them into scancodes with its own table.

const FIXED_KEYSYMS: Record<string, number> = {
  ControlLeft: 0xffe3,
  ControlRight: 0xffe4,
  ShiftLeft: 0xffe1,
  ShiftRight: 0xffe2,
  AltLeft: 0xffe9,
  AltRight: 0xffea,
  MetaLeft: 0xffeb,
  MetaRight: 0xffec,
  Escape: 0xff1b,
  Tab: 0xff09,
  Enter: 0xff0d,
  Backspace: 0xff08,
  Delete: 0xffff,
  Insert: 0xff63,
  Home: 0xff50,
  End: 0xff57,
  PageUp: 0xff55,
  PageDown: 0xff56,
  ArrowLeft: 0xff51,
  ArrowUp: 0xff52,
  ArrowRight: 0xff53,
  ArrowDown: 0xff54,
  PrintScreen: 0xff61,
  Space: 0x20,
  ContextMenu: 0xff67,
};

export function keysymOf(code: string): number | null {
  const fixed = FIXED_KEYSYMS[code];
  if (fixed !== undefined) return fixed;
  const fn = /^F([1-9]|1[0-2])$/.exec(code);
  if (fn) return 0xffbe + Number(fn[1]) - 1;
  const letter = /^Key([A-Z])$/.exec(code);
  if (letter) return letter[1].toLowerCase().charCodeAt(0);
  const digit = /^Digit([0-9])$/.exec(code);
  if (digit) return digit[1].charCodeAt(0);
  return null;
}

// The character a typed key produces, for the keys the bar sends as text.
export function keyLabel(code: string): string {
  if (code === "ControlLeft") return "Ctrl";
  if (code === "AltLeft") return "Alt";
  if (code === "ShiftLeft") return "Shift";
  if (code === "MetaLeft") return "Win";
  if (code === "Escape") return "Esc";
  if (code === "Delete") return "Del";
  if (code.startsWith("Key")) return code.slice(3);
  if (code.startsWith("Digit")) return code.slice(5);
  return code;
}

export const MODIFIER_LABEL: Record<ModifierKey, string> = {
  ControlLeft: "Ctrl",
  AltLeft: "Alt",
  ShiftLeft: "Shift",
  MetaLeft: "Win",
};

export interface KeyCombo {
  id: string;
  label: string;
  group: string;
  keys: readonly string[];
  hint?: string;
}

export const KEY_COMBOS: readonly KeyCombo[] = [
  { id: "cad", label: "Ctrl+Alt+Del", group: t("System"), keys: ["ControlLeft", "AltLeft", "Delete"], hint: t("Security options or sign-in") },
  { id: "taskmgr", label: "Ctrl+Shift+Esc", group: t("System"), keys: ["ControlLeft", "ShiftLeft", "Escape"], hint: t("Task Manager") },
  { id: "win", label: "Win", group: t("System"), keys: ["MetaLeft"], hint: t("Start menu") },
  { id: "winl", label: "Win+L", group: t("System"), keys: ["MetaLeft", "KeyL"], hint: t("Lock remote session") },
  { id: "winr", label: "Win+R", group: t("System"), keys: ["MetaLeft", "KeyR"], hint: t("Run") },
  { id: "wine", label: "Win+E", group: t("System"), keys: ["MetaLeft", "KeyE"], hint: t("File Explorer") },
  { id: "wind", label: "Win+D", group: t("Window"), keys: ["MetaLeft", "KeyD"], hint: t("Show desktop") },
  { id: "alttab", label: "Alt+Tab", group: t("Window"), keys: ["AltLeft", "Tab"], hint: t("Switch window") },
  { id: "altf4", label: "Alt+F4", group: t("Window"), keys: ["AltLeft", "F4"], hint: t("Close window") },
  { id: "altesc", label: "Alt+Esc", group: t("Window"), keys: ["AltLeft", "Escape"] },
  { id: "ctrlesc", label: "Ctrl+Esc", group: t("Window"), keys: ["ControlLeft", "Escape"], hint: t("Start menu") },
  { id: "prtsc", label: "PrintScreen", group: t("Other"), keys: ["PrintScreen"] },
];

export function filterCombos(query: string): KeyCombo[] {
  const needle = query.trim().toLowerCase();
  if (!needle) return [...KEY_COMBOS];
  return KEY_COMBOS.filter((combo) => `${combo.label} ${combo.hint ?? ""} ${combo.group}`.toLowerCase().includes(needle));
}
