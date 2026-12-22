// How a transcript reaches a terminal. It goes through the pane's own paste path, so read-only, guest-control and
// server-side write checks apply exactly as to a paste; these helpers decide what may be sent and in which form.

import { quickCommandBytes } from "../terminal/terminalPaste";
import type { VoiceStyle } from "./voiceApi";

// Whole escape sequences, in 7-bit (ESC-introduced) and 8-bit (C1) form: control strings (OSC, DCS, SOS, PM, APC) up
// to their terminator or the end of the text, CSI with its parameters, and two-character escapes.
const ESCAPE_SEQUENCES =
  /(?:\x1b[\]PX^_]|[\u0090\u0098\u009d\u009e\u009f])[\s\S]*?(?:\x07|\x1b\\|\u009c|$)|(?:\x1b\[|\u009b)[\x30-\x3f]*[\x20-\x2f]*[\x40-\x7e]?|\x1b[\x20-\x2f]*[\x30-\x7e]?/g;
// Remaining C0 and C1 controls and DEL, except tab and line breaks, which are handled separately.
const CONTROL = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/g;
// Invisible format characters that can hide or reorder text (bidi controls, zero-width spaces, tag characters), as
// on the backend. A zero-width joiner stays for emoji.
const FORMAT = /(?!\u200d)\p{Cf}/gu;
const LINE_BREAKS = /\r\n|[\r\n\u2028\u2029\u0085]/g;

/**
 * Makes a transcript safe to type into a terminal. Escape sequences and control bytes are removed; line breaks are
 * kept only when the program turned on bracketed paste, where they arrive inside one paste instead of acting as Enter.
 */
export function sanitizeTerminalText(text: string, keepLineBreaks: boolean): string {
  let out = text
    .replace(ESCAPE_SEQUENCES, "")
    .replace(LINE_BREAKS, "\n")
    .replace(/\t/g, " ")
    .replace(CONTROL, "")
    .replace(FORMAT, "");
  if (keepLineBreaks) {
    out = out
      .split("\n")
      .map((line) => line.replace(/ {2,}/g, " ").trimEnd())
      .join("\n")
      .replace(/\n{3,}/g, "\n\n");
  } else {
    out = out.replace(/\n+/g, " ").replace(/ {2,}/g, " ");
  }
  return out.trim();
}

export interface TerminalInsertPlan {
  /** Text handed to the pane's paste path, which wraps it in bracketed paste when enabled. */
  text: string;
  /** Whether Enter follows. */
  submit: boolean;
}

/**
 * What to send for a transcript. Enter follows only when the user turned on "press Enter after inserting", and never
 * for a generated shell command, which always waits for the user to read it.
 */
export function planTerminalInsert(
  transcript: string,
  options: { bracketedPaste: boolean; enterAfter: boolean; style: VoiceStyle },
): TerminalInsertPlan | null {
  const keepLineBreaks = options.bracketedPaste && options.style !== "command";
  const text = sanitizeTerminalText(transcript, keepLineBreaks);
  if (!text) return null;
  return { text, submit: options.enterAfter && options.style !== "command" };
}

/** The bytes the pane's paste path (TerminalHandle.paste) sends for a plan. */
export function terminalInsertBytes(plan: TerminalInsertPlan, bracketedPaste: boolean): string {
  return quickCommandBytes(plan.text, plan.submit, bracketedPaste);
}

export type TerminalVoiceBlock = "detached" | "copy-mode" | "broadcast" | "takeover";

/** Why a transcript cannot be typed into this terminal now, or null when it can. */
export function terminalVoiceBlock(state: {
  attached: boolean;
  copyMode: boolean;
  broadcast: boolean;
  takeover: boolean;
}): TerminalVoiceBlock | null {
  if (!state.attached) return "detached";
  if (state.takeover) return "takeover";
  if (state.copyMode) return "copy-mode";
  // A broadcast would type the transcript into every target terminal at once; voice input refuses instead.
  if (state.broadcast) return "broadcast";
  return null;
}
