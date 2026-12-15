import { describe, expect, it } from "vitest";
import { conversationVoiceContext } from "../../../features/voice/ComposerVoice";
import { terminalRecentLines } from "../../../features/terminal/terminalRecentLines";

describe("conversation context", () => {
  it("keeps the last user and assistant turns, newest last, labelled and shortened", () => {
    const items = [
      { role: "user", text: "first question" },
      { role: "reasoning", text: "hidden" },
      { role: "assistant", text: "answer one\nsecond line" },
      { role: "tool" },
      { role: "user", text: "x".repeat(30) },
    ];
    expect(conversationVoiceContext(items, 2, 25)).toBe(`Assistant: answer one\nAssistant: second line\nUser: ${"x".repeat(25)}…`);
    expect(conversationVoiceContext([])).toBe("");
  });
});

describe("terminal recent lines", () => {
  it("reads rows up to the cursor and joins wrapped rows", () => {
    const rows = [
      { text: "old", isWrapped: false },
      { text: "$ echo a-very-lo", isWrapped: false },
      { text: "ng-word", isWrapped: true },
      { text: "a-very-long-word", isWrapped: false },
      { text: "$ ", isWrapped: false },
      { text: "below the cursor", isWrapped: false },
    ];
    const term = {
      buffer: {
        active: {
          baseY: 2,
          cursorY: 2,
          getLine: (y: number) => (rows[y] ? { isWrapped: rows[y].isWrapped, translateToString: () => rows[y].text } : undefined),
        },
      },
    };
    expect(terminalRecentLines(term as never, 4)).toEqual(["$ echo a-very-long-word", "a-very-long-word", "$ "]);
  });
});
