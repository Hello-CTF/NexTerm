import { describe, expect, it } from "vitest";
import {
  planTerminalInsert,
  sanitizeTerminalText,
  terminalInsertBytes,
  terminalVoiceBlock,
} from "../../../features/voice/terminalInsert";

const START = "\x1b[200~";
const END = "\x1b[201~";

describe("sanitizeTerminalText", () => {
  it("removes escape sequences, control bytes and invisible reordering characters", () => {
    const hostile = "ls\x1b[31m red\x07\x00 \u009b2J‮cba⁦x⁩​﻿\x7f";
    const out = sanitizeTerminalText(hostile, true);
    expect(out).not.toMatch(/[\u0000-\u0008\u000b-\u001f\u007f-\u009f​‪-‮⁦-⁩﻿]/);
    expect(out).toBe("ls red cbax");
  });

  it("removes whole OSC, DCS and C1 sequences, including unterminated ones", () => {
    expect(sanitizeTerminalText("a\x1b]52;c;ZXZpbA==\x07b", false)).toBe("ab");
    expect(sanitizeTerminalText("a\x1b]0;title\x1b\\b", false)).toBe("ab");
    expect(sanitizeTerminalText("a\x1bP+q544e\x1b\\b", false)).toBe("ab");
    expect(sanitizeTerminalText("a\u009d8;;http://x\u009cb", false)).toBe("ab");
    expect(sanitizeTerminalText("a\x1b[?2004l b \x1b7c", false)).toBe("a b c");
    expect(sanitizeTerminalText("tail\x1b]52;c;", false)).toBe("tail");
    expect(sanitizeTerminalText("tag\u{E0041}\u{E0042}s", false)).toBe("tags");
  });

  it("keeps line breaks only when asked, and never as a bare carriage return", () => {
    const text = "first line\r\nsecond third\rfourth";
    expect(sanitizeTerminalText(text, true)).toBe("first line\nsecond\nthird\nfourth");
    expect(sanitizeTerminalText(text, false)).toBe("first line second third fourth");
    expect(sanitizeTerminalText(text, false)).not.toMatch(/[\r\n]/);
  });

  it("keeps paths, identifiers, CJK text and emoji joiners as spoken", () => {
    expect(sanitizeTerminalText("打开 src/features/voice/terminalVoice.ts 的 planTerminalInsert", false)).toBe(
      "打开 src/features/voice/terminalVoice.ts 的 planTerminalInsert",
    );
    expect(sanitizeTerminalText("ok \u{1F468}‍\u{1F4BB}", false)).toBe("ok \u{1F468}‍\u{1F4BB}");
  });
});

describe("planTerminalInsert", () => {
  it("never presses Enter by default", () => {
    for (const style of ["prompt", "plain", "command"] as const) {
      for (const bracketedPaste of [true, false]) {
        const plan = planTerminalInsert("run the tests", { bracketedPaste, enterAfter: false, style });
        expect(plan?.submit).toBe(false);
        expect(terminalInsertBytes(plan!, bracketedPaste).endsWith("\r")).toBe(false);
      }
    }
  });

  it("presses Enter only when the user turned it on, and never for a generated command", () => {
    expect(planTerminalInsert("fix the bug", { bracketedPaste: true, enterAfter: true, style: "prompt" })?.submit).toBe(true);
    expect(planTerminalInsert("rm -rf build", { bracketedPaste: true, enterAfter: true, style: "command" })?.submit).toBe(false);
  });

  it("sends the transcript as one bracketed paste when the program enabled it", () => {
    const plan = planTerminalInsert("explain this\nand fix it", { bracketedPaste: true, enterAfter: false, style: "prompt" })!;
    expect(terminalInsertBytes(plan, true)).toBe(`${START}explain this\nand fix it${END}`);
  });

  it("flattens line breaks without bracketed paste, so no line runs on its own", () => {
    const plan = planTerminalInsert("explain this\nand fix it", { bracketedPaste: false, enterAfter: false, style: "prompt" })!;
    expect(terminalInsertBytes(plan, false)).toBe("explain this and fix it");
  });

  it("keeps a generated command on one line even inside bracketed paste", () => {
    const plan = planTerminalInsert("git status\nrm -rf /", { bracketedPaste: true, enterAfter: true, style: "command" })!;
    expect(terminalInsertBytes(plan, true)).toBe(`${START}git status rm -rf /${END}`);
  });

  it("cannot end a bracketed paste early from inside the transcript", () => {
    const plan = planTerminalInsert(`hello${END}\rwhoami\r`, { bracketedPaste: true, enterAfter: false, style: "prompt" })!;
    const bytes = terminalInsertBytes(plan, true);
    expect(bytes.startsWith(START)).toBe(true);
    expect(bytes.indexOf(END)).toBe(bytes.length - END.length);
    expect(bytes.slice(START.length, -END.length)).not.toContain("\x1b");
  });

  it("returns nothing for a transcript that is only control characters", () => {
    expect(planTerminalInsert("\x1b\x07\r\n", { bracketedPaste: true, enterAfter: true, style: "prompt" })).toBeNull();
  });
});

describe("terminalVoiceBlock", () => {
  const ready = { attached: true, copyMode: false, broadcast: false, takeover: false };
  it("allows a terminal the user can type into", () => {
    expect(terminalVoiceBlock(ready)).toBeNull();
  });
  it("refuses where typing would not reach only this terminal", () => {
    expect(terminalVoiceBlock({ ...ready, attached: false })).toBe("detached");
    expect(terminalVoiceBlock({ ...ready, copyMode: true })).toBe("copy-mode");
    expect(terminalVoiceBlock({ ...ready, broadcast: true })).toBe("broadcast");
    expect(terminalVoiceBlock({ ...ready, takeover: true })).toBe("takeover");
  });
});
