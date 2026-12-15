/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { click, flush, mount, setInputValue, type MountedView } from "./reactTestUtils";

const dialogs = vi.hoisted(() => ({ ask: vi.fn() }));

vi.mock("../../ui/dialogs", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ui/dialogs")>()),
  ask: dialogs.ask,
}));

import { TerminalKeysBar } from "../../features/terminal/TerminalKeysBar";
import { reloadTerminalInputMode, setTerminalInputMode, takeTapForComposer } from "../../features/terminal/terminalInputMode";
import { saveQuickCommands, quickCommandBytes } from "../../features/terminal/quickCommands";
import { TERMINAL_KEY_CATALOG, terminalKeySequence } from "../../features/terminal/terminalKeys";
import { clearStickyModifiers } from "../../features/terminal/terminalInput/stickyModifiers";
import { registerAccountPreferenceStore } from "../../app/preferences";
import { configureImeCommitEnter } from "../../ui/imeEnter";

let mounted: MountedView | null = null;
let keys: string[];
let lines: Array<[string, boolean]>;
let terminalFocus: number;

function renderBar(): MountedView {
  keys = [];
  lines = [];
  terminalFocus = 0;
  mounted = mount(
    createElement(TerminalKeysBar, {
      onSend: (data: string) => keys.push(data),
      onSendText: (text: string, submit: boolean) => lines.push([text, submit]),
      onFocus: () => {
        terminalFocus += 1;
      },
    }),
  );
  return mounted;
}

function button(label: string): HTMLButtonElement {
  const found = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
    (candidate) => candidate.getAttribute("aria-label") === label || candidate.textContent?.trim() === label,
  );
  if (!found) throw new Error(`button not found: ${label}`);
  return found;
}

function composer(): HTMLInputElement | null {
  return document.querySelector<HTMLInputElement>('input[aria-label="Buffered input content"]');
}

function pressEnter(input: HTMLInputElement, init: KeyboardEventInit & { keyCode?: number } = {}) {
  act(() => {
    input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true, ...init }));
  });
}

beforeEach(() => {
  localStorage.clear();
  registerAccountPreferenceStore(null);
  setTerminalInputMode("direct");
  clearStickyModifiers();
  dialogs.ask.mockReset().mockResolvedValue(true);
});

afterEach(() => {
  mounted?.unmount();
  mounted = null;
  setTerminalInputMode("direct");
  localStorage.clear();
});

describe("buffered input", () => {
  it("is off by default and toggles on with one tap, focusing the line field", () => {
    renderBar();
    expect(composer()).toBeNull();
    expect(button("Buffered input").getAttribute("aria-pressed")).toBe("false");

    click(button("Buffered input"));
    expect(button("Buffered input").getAttribute("aria-pressed")).toBe("true");
    expect(document.activeElement).toBe(composer());

    click(button("Buffered input"));
    expect(composer()).toBeNull();
    expect(terminalFocus).toBe(1);
  });

  it("sends the edited line with Enter and clears the field", () => {
    renderBar();
    click(button("Buffered input"));
    setInputValue(composer()!, "ls -la");
    pressEnter(composer()!);
    expect(lines).toEqual([["ls -la", true]]);
    expect(composer()!.value).toBe("");
    expect(keys).toEqual([]);
  });

  it("sends without Enter from its own button", () => {
    renderBar();
    click(button("Buffered input"));
    setInputValue(composer()!, "git commit -m ");
    click(button("Send without Enter"));
    expect(lines).toEqual([["git commit -m ", false]]);
  });

  it("takes dictated and autocorrected text as one line and ignores the Enter that commits an IME composition", () => {
    renderBar();
    click(button("Buffered input"));
    const field = composer()!;
    // Dictation inserts whole phrases and autocorrect replaces words; the field only sees value changes.
    setInputValue(field, "echo hello");
    setInputValue(field, "echo hello world from dictation");
    pressEnter(field, { isComposing: true });
    pressEnter(field, { keyCode: 229 });
    expect(lines).toEqual([]);
    pressEnter(field);
    expect(lines).toEqual([["echo hello world from dictation", true]]);
  });

  it("sends a bare Enter from an empty line", () => {
    renderBar();
    click(button("Buffered input"));
    click(button("Send and press Enter"));
    click(button("Send without Enter"));
    expect(lines).toEqual([["", true]]);
  });

  it("remembers the choice on this device", () => {
    renderBar();
    click(button("Buffered input"));
    mounted!.unmount();
    reloadTerminalInputMode();
    renderBar();
    expect(composer()).not.toBeNull();
    expect(localStorage.getItem("nexterm.terminalInputMode.v1")).toBe("buffered");
  });

  it("focuses the line field instead of the terminal from the keyboard button", () => {
    renderBar();
    click(button("Buffered input"));
    (document.activeElement as HTMLElement | null)?.blur();
    click(button("Focus the terminal and open the system keyboard"));
    expect(document.activeElement).toBe(composer());
    expect(terminalFocus).toBe(0);
  });
});

describe("a tap on the terminal in buffered mode", () => {
  function rendered(field: HTMLInputElement, visible: boolean) {
    // jsdom has no layout; a hidden field (display: none on wide windows) has no client rects.
    Object.defineProperty(field, "getClientRects", {
      configurable: true,
      value: () => (visible ? [{ width: 200, height: 36 }] : []),
    });
  }

  it("focuses the rendered line field", () => {
    renderBar();
    click(button("Buffered input"));
    const field = composer()!;
    rendered(field, true);
    field.blur();
    expect(takeTapForComposer(field)).toBe(true);
    expect(document.activeElement).toBe(field);
  });

  it("falls back to the terminal when the line field is not rendered", () => {
    renderBar();
    click(button("Buffered input"));
    const field = composer()!;
    rendered(field, false);
    field.blur();
    expect(takeTapForComposer(field)).toBe(false);
    expect(document.activeElement).not.toBe(field);
  });

  it("leaves the tap to the terminal in direct mode", () => {
    const field = document.createElement("input");
    document.body.append(field);
    rendered(field, true);
    expect(takeTapForComposer(field)).toBe(false);
    field.remove();
  });
});

describe("quick commands in the key bar", () => {
  async function openQuickCommands() {
    click(button("Quick commands"));
    await flush();
  }

  it("sends a command with and without Enter", async () => {
    await saveQuickCommands([
      { label: "状态", text: "git status", appendEnter: true },
      { label: "前缀", text: "sudo ", appendEnter: false },
    ]);
    renderBar();
    await openQuickCommands();
    click(button("Send quick command 状态"));
    await flush();
    await openQuickCommands();
    click(button("Send quick command 前缀"));
    await flush();
    expect(lines).toEqual([["git status", true], ["sudo ", false]]);
    expect(dialogs.ask).not.toHaveBeenCalled();
  });

  it("asks before sending a command with several lines and sends nothing when declined", async () => {
    await saveQuickCommands([{ label: "两步", text: "cd /tmp\nls", appendEnter: true }]);
    renderBar();
    dialogs.ask.mockResolvedValueOnce(false);
    await openQuickCommands();
    click(button("Send quick command 两步"));
    await flush();
    expect(dialogs.ask).toHaveBeenCalledTimes(1);
    expect(String(dialogs.ask.mock.calls[0][0])).toContain("contains 2 lines");
    expect(lines).toEqual([]);

    await openQuickCommands();
    click(button("Send quick command 两步"));
    await flush();
    expect(lines).toEqual([["cd /tmp\nls", true]]);
  });

  it("adds a command from the panel's manage view", async () => {
    renderBar();
    await openQuickCommands();
    click(button("Manage quick commands"));
    click(button("Add quick command"));
    const dialog = document.querySelector('[role="dialog"]')!;
    const [label] = dialog.querySelectorAll<HTMLInputElement>("input.nx-input");
    setInputValue(label, "日志");
    setInputValue(dialog.querySelector<HTMLTextAreaElement>("textarea")!, "tail -f app.log");
    click(button("Save"));
    await flush();
    click(button("Back to sending"));
    click(button("Send quick command 日志"));
    await flush();
    expect(lines).toEqual([["tail -f app.log", true]]);
  });

  it("encodes a command as a bracketed paste with Enter after the end marker", () => {
    expect(quickCommandBytes("make", true, true)).toBe("\x1b[200~make\x1b[201~\r");
    expect(quickCommandBytes("make", false, true)).toBe("\x1b[200~make\x1b[201~");
    expect(quickCommandBytes("make", true, false)).toBe("make\r");
  });

  it("sends plain bytes without the terminal's paste path", async () => {
    await saveQuickCommands([{ label: "退出", text: "exit", appendEnter: true }]);
    keys = [];
    mounted = mount(createElement(TerminalKeysBar, { onSend: (data: string) => keys.push(data), onFocus: () => {} }));
    await openQuickCommands();
    click(button("Send quick command 退出"));
    await flush();
    expect(keys).toEqual(["exit\r"]);
  });
});

describe("choice keys", () => {
  it.each([
    ["digit-1", "1"],
    ["digit-2", "2"],
    ["digit-3", "3"],
    ["y", "y"],
    ["n", "n"],
    ["enter", "\r"],
  ])("%s sends %j", (id, bytes) => {
    const key = TERMINAL_KEY_CATALOG.find((candidate) => candidate.id === id);
    expect(key).toBeDefined();
    expect(terminalKeySequence(key!, { ctrl: false, alt: false })).toBe(bytes);
  });

  it("sends the choice keys from the bar once enabled, with a latched Alt", () => {
    localStorage.setItem("nexterm.terminalKeys.v1", JSON.stringify(["digit-1", "y", "enter"]));
    renderBar();
    click(button("Number 1 (select item 1)"));
    click(button("The letter y (confirm)"));
    click(button("Alt modifier"));
    click(button("Enter"));
    expect(keys).toEqual(["1", "y", "\x1b\r"]);
  });
});

describe("buffered input with an input method", () => {
  function compose(field: HTMLInputElement, type: "compositionstart" | "compositionend") {
    act(() => {
      field.dispatchEvent(new CompositionEvent(type, { bubbles: true }));
    });
  }

  afterEach(() => {
    configureImeCommitEnter({ webkit: null, now: () => performance.now() });
    vi.useRealTimers();
  });

  it("ends a composition before a send button sends, then sends the final text and clears the field", async () => {
    renderBar();
    click(button("Buffered input"));
    const field = composer()!;
    compose(field, "compositionstart");
    setInputValue(field, "ls nihao");
    click(button("Send and press Enter"));
    // Nothing is sent and the field keeps the marked text while the input method still owns it.
    expect(lines).toEqual([]);
    expect(field.value).toBe("ls nihao");
    expect(document.activeElement).toBe(field);

    setInputValue(field, "ls 你好");
    compose(field, "compositionend");
    await flush();
    expect(lines).toEqual([["ls 你好", true]]);
    expect(field.value).toBe("");
  });

  it("still sends when the forced composition end never reports compositionend", () => {
    vi.useFakeTimers();
    renderBar();
    click(button("Buffered input"));
    const field = composer()!;
    compose(field, "compositionstart");
    setInputValue(field, "echo かな");
    click(button("Send without Enter"));
    expect(lines).toEqual([]);
    act(() => {
      vi.advanceTimersByTime(300);
    });
    expect(lines).toEqual([["echo かな", false]]);
    expect(field.value).toBe("");
  });

  it("ignores the Enter WebKit delivers right after compositionend, and the next Enter sends", () => {
    configureImeCommitEnter({ webkit: true, now: () => 0 });
    renderBar();
    click(button("Buffered input"));
    const field = composer()!;
    compose(field, "compositionstart");
    setInputValue(field, "cat 文档");
    compose(field, "compositionend");
    pressEnter(field, { keyCode: 13 } as KeyboardEventInit);
    expect(lines).toEqual([]);
    expect(field.value).toBe("cat 文档");
    pressEnter(field);
    expect(lines).toEqual([["cat 文档", true]]);
  });

  it("sends on an Enter right after compositionend where the engine reports the committing Enter as IME input", () => {
    configureImeCommitEnter({ webkit: false });
    renderBar();
    click(button("Buffered input"));
    const field = composer()!;
    compose(field, "compositionstart");
    setInputValue(field, "ls");
    compose(field, "compositionend");
    pressEnter(field);
    expect(lines).toEqual([["ls", true]]);
  });
});
