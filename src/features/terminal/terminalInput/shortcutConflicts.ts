import {
  KEYBINDING_ACTIONS,
  defaultExtraBindings,
  terminalWithheldActionsByPrecedence,
  modIsMetaOnly,
  parseBinding,
  type KeybindingAction,
  type KeybindingSnapshot,
} from "../../../app/keybindings";
import { ESC, KEY_BYTES, ctrlByte } from "./keyEncoding";
import { t } from "../../../i18n";

export interface TerminalShortcutConflict {
  action: KeybindingAction;
  /** The chord as the terminal would see it, e.g. "Ctrl+Shift+W" or "Ctrl+1…9". */
  chord: string;
  keys: TerminalChord;
  /** What xterm would otherwise have sent to the program, or null when it sends nothing for the chord. */
  bytes: string | null;
  /** What shells and common TUIs use those bytes for, when well known. */
  meaning: string | null;
}

const CONTROL_MEANINGS: Record<string, string> = {
  "\x01": t("Start of line; screen prefix"),
  "\x02": t("Move back one character; tmux prefix"),
  "\x03": t("Interrupt SIGINT"),
  "\x04": t("EOF / exit"),
  "\x05": t("End of line"),
  "\x06": t("Forward one character"),
  "\x07": t("Cancel"),
  "\x08": t("Backspace"),
  "\t": t("Completion"),
  "\n": t("Line break"),
  "\x0b": t("Delete to end of line"),
  "\x0c": t("Clear screen"),
  "\r": t("Enter"),
  "\x0e": t("Next history entry"),
  "\x0f": t("Run and fetch the next history entry"),
  "\x10": t("Previous history entry"),
  "\x11": t("Resume output (XON)"),
  "\x12": t("Reverse history search"),
  "\x13": t("Pause output (XOFF)"),
  "\x14": t("Swap characters"),
  "\x15": t("Delete to start of line"),
  "\x16": t("Send the next key literally"),
  "\x17": t("Delete previous word"),
  "\x18": t("Emacs prefix"),
  "\x19": t("Paste deleted text"),
  "\x1a": t("Suspend (SIGTSTP)"),
  "\x1b": "Esc",
  "\x1c": t("Quit and dump (SIGQUIT)"),
  "\x1d": t("telnet escape"),
  "\x7f": t("Backspace"),
};

const US_SHIFTED: Record<string, string> = {
  "1": "!", "2": "@", "3": "#", "4": "$", "5": "%", "6": "^", "7": "&", "8": "*", "9": "(", "0": ")",
  "-": "_", "=": "+", "[": "{", "]": "}", "\\": "|", ";": ":", "'": "\"", ",": "<", ".": ">", "/": "?", "`": "~",
};

const ARROW_FINAL: Record<string, string> = { ArrowUp: "A", ArrowDown: "B", ArrowRight: "C", ArrowLeft: "D" };

const DISPLAY: Record<string, string> = {
  ArrowUp: "↑",
  ArrowDown: "↓",
  ArrowLeft: "←",
  ArrowRight: "→",
  Escape: "Esc",
  "1-9": "1…9",
};

export interface TerminalChord {
  ctrl: boolean;
  shift: boolean;
  alt: boolean;
  key: string;
}

/**
 * The bytes xterm's default encoder produces for a chord. Kept to the chords app shortcuts can be bound to;
 * anything else reports null ("sends nothing") rather than a guess. On macOS, Option+character types a
 * third-level character instead of a Meta sequence.
 */
export function xtermChordBytes(chord: TerminalChord, mac: boolean): string | null {
  const { ctrl, shift, alt, key } = chord;
  const arrow = ARROW_FINAL[key];
  if (arrow) {
    const modifier = 1 + (shift ? 1 : 0) + (alt ? 2 : 0) + (ctrl ? 4 : 0);
    return modifier === 1 ? `${ESC}[${arrow}` : `${ESC}[1;${modifier}${arrow}`;
  }
  if (key === "Tab") return shift ? `${ESC}[Z` : KEY_BYTES.Tab;
  // xterm's default encoder sends CR for Enter whatever Ctrl and Shift say.
  if (key === "Enter") return alt ? `${ESC}${KEY_BYTES.Enter}` : KEY_BYTES.Enter;
  if (key === "Escape" || key === "Enter" || key === "Backspace") {
    if (ctrl || shift) return null;
    const base = KEY_BYTES[key];
    return alt ? `${ESC}${base}` : base;
  }
  if (key.length !== 1) return null;
  if (alt && mac) return null;
  if (alt) {
    if (key >= "a" && key <= "z") {
      const base = ctrl ? ctrlByte(key) : shift ? key.toUpperCase() : key;
      return `${ESC}${base}`;
    }
    // xterm sends the US-layout shifted character after ESC (Alt+Shift+= is ESC +).
    if (!shift) return `${ESC}${key}`;
    const shifted = US_SHIFTED[key];
    return shifted ? `${ESC}${shifted}` : null;
  }
  if (ctrl) {
    // xterm sends ^_, ^@ and ^^ for the shifted keys that type _, @ and ^ on a US layout.
    if (shift) return key === "-" ? "\x1f" : key === "2" ? "\x00" : key === "6" ? "\x1e" : null;
    if (key === "2" || key === "@") return null;
    return ctrlByte(key);
  }
  return shift ? key.toUpperCase() : key;
}

function chordLabel(chord: TerminalChord): string {
  const parts: string[] = [];
  if (chord.ctrl) parts.push("Ctrl");
  if (chord.shift) parts.push("Shift");
  if (chord.alt) parts.push("Alt");
  parts.push(DISPLAY[chord.key] ?? (/^[a-z]$/.test(chord.key) ? chord.key.toUpperCase() : chord.key));
  return parts.join("+");
}

function terminalChord(binding: string, mac: boolean, web: boolean): TerminalChord | null {
  const parsed = parseBinding(binding);
  if (!parsed) return null;
  // Cmd (macOS) and Meta/Super chords produce no terminal input. Mod also matches Ctrl, which does, except on
  // macOS desktop where Mod is Cmd only.
  const ctrl = (parsed.mod && !modIsMetaOnly(mac, web)) || parsed.ctrl || (parsed.primary && !mac);
  if (!ctrl && (parsed.meta || parsed.primary || parsed.mod)) return null;
  return { ctrl, shift: parsed.shift, alt: parsed.alt, key: parsed.key };
}

function describeDigitRange(chord: TerminalChord): Pick<TerminalShortcutConflict, "bytes" | "meaning"> {
  if (chord.ctrl && !chord.shift && !chord.alt) {
    return { bytes: null, meaning: t("Ctrl+3...7 used to send ^[...^_ (Ctrl+4 = SIGQUIT), and Ctrl+8 used to send Backspace") };
  }
  return { bytes: null, meaning: null };
}

/**
 * Lists the chords the terminal withholds from programs because an app shortcut owns them, under the given keymap.
 * When two actions share a chord the first in match order owns it, as at runtime.
 */
export function terminalShortcutConflicts(
  bindings: KeybindingSnapshot,
  mac: boolean,
  web: boolean,
): TerminalShortcutConflict[] {
  const seen = new Set<string>();
  const out: TerminalShortcutConflict[] = [];
  for (const id of terminalWithheldActionsByPrecedence()) {
    const action = KEYBINDING_ACTIONS.find((candidate) => candidate.id === id);
    const binding = bindings[id];
    if (!action || binding === null) continue;
    const candidates = [binding, ...defaultExtraBindings(action, binding, mac, web)];
    for (const candidate of candidates) {
      const chord = terminalChord(candidate, mac, web);
      if (!chord) continue;
      const label = chordLabel(chord);
      if (seen.has(label)) continue;
      seen.add(label);
      if (chord.key === "1-9") {
        out.push({ action, chord: label, keys: chord, ...describeDigitRange(chord) });
        continue;
      }
      const bytes = xtermChordBytes(chord, mac);
      out.push({ action, chord: label, keys: chord, bytes, meaning: bytes === null ? null : (CONTROL_MEANINGS[bytes] ?? null) });
    }
  }
  return out;
}
