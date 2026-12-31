/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { click, mount, type MountedView } from "./reactTestUtils";
import { TerminalKeysBar } from "../../features/terminal/TerminalKeysBar";
import { TERMINAL_KEY_CATALOG, terminalKeySequence } from "../../features/terminal/terminalKeys";
import { ctrlByte, encodeWithModifiers } from "../../features/terminal/terminalInput/keyEncoding";
import {
  STICKY_MODIFIER_DOUBLE_TAP_MS,
  applyStickyModifiersToTyped,
  clearStickyModifiers,
  getStickyModifiers,
} from "../../features/terminal/terminalInput/stickyModifiers";
import { act } from "react";

let mounted: MountedView | null = null;
let sent: string[] = [];

function renderBar(): MountedView {
  sent = [];
  mounted = mount(createElement(TerminalKeysBar, { onSend: (data: string) => sent.push(data), onFocus: () => {} }));
  return mounted;
}

function button(label: string, root: ParentNode = document): HTMLButtonElement {
  const found = [...root.querySelectorAll<HTMLButtonElement>("button")].find(
    (candidate) => candidate.getAttribute("aria-label") === label || candidate.textContent?.trim() === label,
  );
  if (!found) throw new Error(`button not found: ${label}`);
  return found;
}

beforeEach(() => {
  localStorage.clear();
  clearStickyModifiers();
});

afterEach(() => {
  mounted?.unmount();
  mounted = null;
  clearStickyModifiers();
  vi.useRealTimers();
});

describe("key bar sticky modifiers", () => {
  it("applies a latched Ctrl to the next character typed on the system keyboard, then releases it", () => {
    renderBar();
    click(button("Ctrl modifier"));
    expect(button("Ctrl modifier").getAttribute("aria-pressed")).toBe("true");
    let typed = "";
    act(() => {
      typed = applyStickyModifiersToTyped("c");
    });
    expect(typed).toBe("\x03");
    expect(button("Ctrl modifier").getAttribute("aria-pressed")).toBe("false");
    expect(applyStickyModifiersToTyped("c")).toBe("c");
  });

  it("applies Ctrl+Alt together", () => {
    renderBar();
    click(button("Ctrl modifier"));
    click(button("Alt modifier"));
    let typed = "";
    act(() => {
      typed = applyStickyModifiersToTyped("r");
    });
    expect(typed).toBe("\x1b\x12");
  });

  it.each([
    ["a multi-character IME commit", { ctrl: true }, "你好"],
    ["CJK under Alt", { alt: true }, "Medium"],
    ["an emoji", { alt: true }, "😀"],
    ["dictation", { ctrl: true }, "hello world"],
    ["a character without a Ctrl form", { ctrl: true }, "1"],
  ])("sends %s unchanged and releases the latch", (_name, latch, text) => {
    renderBar();
    if ("ctrl" in latch) click(button("Ctrl modifier"));
    if ("alt" in latch) click(button("Alt modifier"));
    let typed = "";
    act(() => {
      typed = applyStickyModifiersToTyped(text);
    });
    expect(typed).toBe(text);
    expect(getStickyModifiers()).toEqual({ ctrl: false, alt: false });
  });

  it("keeps the latch across escape sequences such as terminal reports", () => {
    renderBar();
    click(button("Ctrl modifier"));
    expect(applyStickyModifiersToTyped("\x1b[I")).toBe("\x1b[I");
    expect(getStickyModifiers()).toEqual({ ctrl: true, alt: false });
  });

  it("encodes bar keys with the same encoder as typed characters", () => {
    vi.useFakeTimers();
    localStorage.setItem("nexterm.terminalKeys.v1", JSON.stringify(["c", "d", "up"]));
    renderBar();
    click(button("Ctrl modifier"));
    click(button("C"));
    click(button("Alt modifier"));
    click(button("Up arrow"));
    click(button("Ctrl modifier"));
    // A second tap after the double-tap window releases the latch instead of locking it.
    vi.advanceTimersByTime(STICKY_MODIFIER_DOUBLE_TAP_MS + 1);
    click(button("Ctrl modifier"));
    click(button("D"));
    expect(sent).toEqual([encodeWithModifiers("c", { ctrl: true, alt: false }), "\x1b\x1b[A", "d"]);
    for (const key of TERMINAL_KEY_CATALOG) {
      expect(terminalKeySequence(key, { ctrl: true, alt: false })).toBe(ctrlByte(key.data) ?? key.data);
    }
  });

  it("drops a latch when the bar unmounts so it cannot alter later typing", () => {
    renderBar();
    click(button("Alt modifier"));
    mounted?.unmount();
    mounted = null;
    expect(applyStickyModifiersToTyped("x")).toBe("x");
  });

  it("clears the latch when the system keyboard button is used", () => {
    renderBar();
    click(button("Ctrl modifier"));
    click(button("Focus the terminal and open the system keyboard"));
    expect(getStickyModifiers()).toEqual({ ctrl: false, alt: false });
  });
});

describe("shared key encoding", () => {
  it.each([
    ["a", "\x01"],
    ["Z", "\x1a"],
    ["\\", "\x1c"],
    ["[", "\x1b"],
    ["]", "\x1d"],
    [" ", "\x00"],
    ["?", "\x7f"],
    ["/", "\x1f"],
    ["3", "\x1b"],
    ["8", "\x7f"],
  ])("Ctrl+%j is %j", (char, expected) => {
    expect(ctrlByte(char)).toBe(expected);
  });

  it("has no control form for other characters and multi-byte keys", () => {
    expect(ctrlByte("1")).toBeNull();
    expect(ctrlByte("é")).toBeNull();
    expect(ctrlByte("\x1b[A")).toBeNull();
    expect(encodeWithModifiers("\x1b[A", { ctrl: true, alt: false })).toBe("\x1b[A");
    expect(encodeWithModifiers("。", { ctrl: false, alt: true })).toBe("\x1b。");
  });
});
