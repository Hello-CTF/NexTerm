/** @vitest-environment jsdom */

// XtermView with the real xterm.js: keys are dispatched on xterm's helper textarea and the assertions are on the
// bytes XtermView hands to the PTY (its onData prop).

import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { flushMacrotask } from "./reactTestUtils";

const harness = vi.hoisted(() => ({
  mac: false,
  windows: false,
  attach: vi.fn(),
  detach: vi.fn(),
  setVisible: vi.fn(),
  write: vi.fn(),
  emit: null as null | ((bytes: Uint8Array) => void),
  ask: vi.fn(),
}));

vi.mock("@xterm/addon-webgl", () => ({ WebglAddon: class {} }));
vi.mock("@xterm/addon-search", () => ({ SearchAddon: class { findNext() {} findPrevious() {} activate() {} dispose() {} } }));
vi.mock("../../app/platform", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../app/platform")>()),
  isMac: () => harness.mac,
  isWindows: () => harness.windows,
}));
vi.mock("../../features/terminal/terminalGeometry", () => ({
  measureTerminalGeometry: () => ({
    viewport: { widthPx: 800, heightPx: 480 },
    metrics: { widthPx: 10, heightPx: 20 },
    grid: { cols: 80, rows: 24 },
  }),
  resizeTerminalToGridPreservingSelection: () => {},
}));
vi.mock("../../features/terminal/gridRuntimeAdapter", () => ({
  productionGridRuntime: { resize: vi.fn(), flush: vi.fn() },
}));
vi.mock("../../ipc/commands", () => ({
  terminalApi: {
    attach: harness.attach,
    attachTab: vi.fn(),
    detach: harness.detach,
    setVisible: harness.setVisible,
    write: harness.write,
  },
  dockerApi: { execAttach: vi.fn() },
  sessionApi: { openLineTab: vi.fn() },
}));
vi.mock("../../ipc/events", () => ({
  channelIdOf: () => "channel-1",
  createBinaryChannel: (cb: (bytes: Uint8Array) => void) => {
    harness.emit = cb;
    return {};
  },
  disposeChannel: vi.fn(),
  onChannelReopen: () => vi.fn(),
  sendChannelInput: vi.fn(),
}));
vi.mock("../../ui/dialogs", () => ({ ask: harness.ask, promptText: vi.fn() }));
vi.mock("../../ipc/env", () => ({ clientId: () => "me", WEB: false }));

import { setTerminalConfirmMultilinePaste } from "../../app/preferences";
import { XtermView } from "../../features/terminal/XtermView";
import { resetAllKeybindings, setKeybinding } from "../../app/keybindings";
import {
  clearStickyModifiers,
  getStickyModifiers,
  toggleStickyModifier,
} from "../../features/terminal/terminalInput/stickyModifiers";

let root: Root | null = null;
let container: HTMLDivElement | null = null;
let sent: string[] = [];

type KeyInit = KeyboardEventInit & { keyCode?: number; charCode?: number };

async function show(): Promise<HTMLTextAreaElement> {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => {
    root?.render(createElement(XtermView, { sessionId: "session", tabId: "pending", onData: (data: string) => sent.push(data) }));
  });
  await act(async () => {
    await flushMacrotask();
  });
  const textarea = container.querySelector<HTMLTextAreaElement>("textarea.xterm-helper-textarea");
  if (!textarea) throw new Error("xterm helper textarea missing");
  textarea.focus();
  return textarea;
}

function key(target: HTMLElement, type: "keydown" | "keypress" | "keyup", init: KeyInit): KeyboardEvent {
  const event = new KeyboardEvent(type, { bubbles: true, cancelable: true, ...init });
  target.dispatchEvent(event);
  return event;
}

// A keystroke the way browsers deliver it: keydown, keypress (printable keys xterm leaves to keypress), keyup.
function stroke(target: HTMLElement, init: KeyInit): void {
  const down = key(target, "keydown", init);
  if (!down.defaultPrevented && init.key && init.key.length === 1 && !init.ctrlKey && !init.metaKey) {
    key(target, "keypress", { ...init, charCode: init.key.charCodeAt(0) });
  }
  key(target, "keyup", init);
}

function insert(textarea: HTMLTextAreaElement, data: string): void {
  textarea.value += data;
  textarea.setSelectionRange(textarea.value.length, textarea.value.length);
  textarea.dispatchEvent(new InputEvent("input", { inputType: "insertText", data, bubbles: true, composed: true }));
}

const SAFARI_UA =
  "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_5) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15";
const ANDROID_CHROME_UA =
  "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Mobile Safari/537.36";

function useUserAgent(userAgent: string): void {
  Object.defineProperty(window.navigator, "userAgent", { value: userAgent, configurable: true });
}

function commitComposition(textarea: HTMLTextAreaElement, text: string): void {
  textarea.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }));
  textarea.value = text;
  textarea.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: text }));
}

const settle = () =>
  act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 20));
  });

beforeEach(() => {
  sent = [];
  harness.mac = false;
  harness.windows = false;
  localStorage.clear();
  harness.attach.mockReset().mockResolvedValue({
    tabId: "tab-1",
    sessionId: "session",
    cols: 80,
    rows: 24,
    sizeOwner: "me",
    subscribers: 1,
    viewers: 1,
    exited: false,
    shell: "unknown",
  });
  harness.detach.mockReset().mockResolvedValue(undefined);
  harness.setVisible.mockReset().mockResolvedValue(undefined);
  harness.write.mockReset().mockResolvedValue(undefined);
  localStorage.clear();
  resetAllKeybindings();
  clearStickyModifiers();
  // Rendering is not under test, and jsdom's canvas has no 2D context for xterm's overview ruler.
  vi.stubGlobal("requestAnimationFrame", () => 0);
  vi.stubGlobal("cancelAnimationFrame", () => {});
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    disconnect() {}
  });
  (globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
});

afterEach(() => {
  Reflect.deleteProperty(window.navigator, "userAgent");
  if (root) act(() => root?.unmount());
  root = null;
  container?.remove();
  container = null;
  resetAllKeybindings();
  clearStickyModifiers();
  vi.unstubAllGlobals();
});

function pasteEvent(text: string): Event {
  const paste = new Event("paste", { bubbles: true, cancelable: true }) as Event & { clipboardData?: unknown };
  paste.clipboardData = { getData: (t: string) => (t === "text/plain" ? text : ""), files: [], items: [], types: ["text/plain"] };
  return paste;
}

describe("XtermView Ctrl+V on Windows", () => {
  it("also treats Ctrl+V on a non-Latin layout as a paste", async () => {
    harness.windows = true;
    const textarea = await show();
    const down = key(textarea, "keydown", { key: "м", code: "KeyV", keyCode: 86, ctrlKey: true });
    expect(down.defaultPrevented).toBe(false);
    expect(sent).toEqual([]);
  });

  it("waits for the multi-line confirmation, then sends one bracketed paste", async () => {
    harness.windows = true;
    setTerminalConfirmMultilinePaste("always");
    let confirm: (ok: boolean) => void = () => {};
    harness.ask.mockReturnValue(new Promise<boolean>((resolve) => { confirm = resolve; }));
    const textarea = await show();
    await act(async () => {
      harness.emit?.(new TextEncoder().encode("\x1b[?2004h"));
      await flushMacrotask();
    });
    key(textarea, "keydown", { key: "v", code: "KeyV", keyCode: 86, ctrlKey: true });
    textarea.dispatchEvent(pasteEvent("echo a\necho b"));
    await settle();
    expect(sent).toEqual([]);
    await act(async () => {
      confirm(true);
      await flushMacrotask();
    });
    expect(sent).toEqual(["\x1b[200~echo a\necho b\x1b[201~"]);
  });

  const ctrlV = { key: "v", code: "KeyV", keyCode: 86, ctrlKey: true };

  it("leaves Ctrl+V to the browser's default paste instead of sending ^V", async () => {
    harness.windows = true;
    const textarea = await show();
    const down = key(textarea, "keydown", ctrlV);
    const press = key(textarea, "keypress", { ...ctrlV, charCode: 22 });
    key(textarea, "keyup", ctrlV);
    expect(down.defaultPrevented).toBe(false);
    expect(press.defaultPrevented).toBe(false);
    expect(sent).toEqual([]);
  });

  it("sends ^V when the setting is off", async () => {
    harness.windows = true;
    localStorage.setItem("nexterm.terminal.ctrlVPaste.v1", "0");
    const textarea = await show();
    const down = key(textarea, "keydown", ctrlV);
    expect(down.defaultPrevented).toBe(true);
    expect(sent).toEqual(["\x16"]);
  });

  it("keeps ^V on Linux", async () => {
    const textarea = await show();
    key(textarea, "keydown", ctrlV);
    expect(sent).toEqual(["\x16"]);
  });

  it("forwards pasted text once through the paste event", async () => {
    harness.windows = true;
    const textarea = await show();
    const paste = new Event("paste", { bubbles: true, cancelable: true }) as Event & { clipboardData?: unknown };
    paste.clipboardData = { getData: (t: string) => (t === "text/plain" ? "hello" : ""), files: [], items: [], types: ["text/plain"] };
    textarea.dispatchEvent(paste);
    await settle();
    expect(sent).toEqual(["hello"]);
  });
});

describe("XtermView input pipeline bytes", () => {
  it("sends ESC+CR for Shift+Enter and a bare CR for Enter", async () => {
    const textarea = await show();
    stroke(textarea, { key: "Enter", code: "Enter", keyCode: 13, shiftKey: true });
    stroke(textarea, { key: "Enter", code: "Enter", keyCode: 13 });
    expect(sent).toEqual(["\x1b\r", "\r"]);
  });

  it("deletes the previous word on Ctrl+Backspace and one character on Backspace", async () => {
    const textarea = await show();
    stroke(textarea, { key: "Backspace", code: "Backspace", keyCode: 8, ctrlKey: true });
    stroke(textarea, { key: "Backspace", code: "Backspace", keyCode: 8 });
    expect(sent).toEqual(["\x17", "\x7f"]);
  });

  it("moves by word with Option+arrows and by line with Cmd+arrows on macOS", async () => {
    harness.mac = true;
    const textarea = await show();
    stroke(textarea, { key: "ArrowLeft", code: "ArrowLeft", keyCode: 37, altKey: true });
    stroke(textarea, { key: "ArrowRight", code: "ArrowRight", keyCode: 39, altKey: true });
    stroke(textarea, { key: "ArrowLeft", code: "ArrowLeft", keyCode: 37, metaKey: true });
    stroke(textarea, { key: "ArrowRight", code: "ArrowRight", keyCode: 39, metaKey: true });
    expect(sent).toEqual(["\x1bb", "\x1bf", "\x01", "\x05"]);
  });

  // macOS Option as Meta is covered by the resolveKey tests: under jsdom xterm does not detect macOS and encodes
  // Option chords itself, so a pipeline test there could not tell the two apart.
  it("sends ESC s for Alt+S on Windows when a Chinese input method reports the key as keyCode 229", async () => {
    harness.windows = true;
    const textarea = await show();
    stroke(textarea, { key: "Process", code: "KeyS", keyCode: 229, altKey: true });
    expect(sent).toEqual(["\x1bs"]);
  });

  it("keeps xterm's modified arrow encoding for Alt+arrows off macOS", async () => {
    const textarea = await show();
    stroke(textarea, { key: "ArrowLeft", code: "ArrowLeft", keyCode: 37, altKey: true });
    expect(sent).toEqual(["\x1b[1;3D"]);
  });

  it("does not submit when Enter commits a Chinese composition", async () => {
    const textarea = await show();
    textarea.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }));
    key(textarea, "keydown", { key: "Process", keyCode: 229, isComposing: true });
    textarea.value = "nihao";
    textarea.dispatchEvent(new CompositionEvent("compositionupdate", { bubbles: true, data: "nihao" }));
    // Firefox reports the committing Enter with its real keyCode while isComposing is still true.
    key(textarea, "keydown", { key: "Enter", code: "Enter", keyCode: 13, isComposing: true });
    textarea.value = "你好";
    textarea.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "你好" }));
    key(textarea, "keyup", { key: "Enter", code: "Enter", keyCode: 13 });
    await settle();
    expect(sent.join("")).toBe("你好");
  });

  it("swallows the Enter WebKit delivers after compositionend, but not a later Enter", async () => {
    useUserAgent(SAFARI_UA);
    const textarea = await show();
    commitComposition(textarea, "Chinese");
    stroke(textarea, { key: "Enter", code: "Enter", keyCode: 13 });
    await settle();
    expect(sent.join("")).toBe("Chinese");
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 80));
    });
    stroke(textarea, { key: "Enter", code: "Enter", keyCode: 13 });
    expect(sent.join("")).toBe("中文\r");
  });

  it("submits an Enter that follows compositionend on Chromium and Android keyboards", async () => {
    useUserAgent(ANDROID_CHROME_UA);
    const textarea = await show();
    textarea.value = "";
    insert(textarea, "l");
    insert(textarea, "s");
    commitComposition(textarea, "ls");
    stroke(textarea, { key: "Enter", code: "Enter", keyCode: 13 });
    await settle();
    expect(sent.join("").endsWith("\r")).toBe(true);
    expect(sent.filter((data) => data === "\r")).toHaveLength(1);
  });

  it("types an auto-repeated Shift letter once per repeat", async () => {
    const textarea = await show();
    key(textarea, "keydown", { key: "Shift", code: "ShiftLeft", keyCode: 16, shiftKey: true });
    for (let i = 0; i < 4; i++) {
      const repeat = i > 0;
      key(textarea, "keydown", { key: "H", code: "KeyH", keyCode: 72, shiftKey: true, repeat });
      key(textarea, "keypress", { key: "H", code: "KeyH", charCode: 72, shiftKey: true, repeat });
      insert(textarea, "H");
      // Linux and Windows also auto-repeat the held Shift itself between the letter repeats.
      key(textarea, "keydown", { key: "Shift", code: "ShiftLeft", keyCode: 16, shiftKey: true, repeat: true });
    }
    await settle();
    key(textarea, "keyup", { key: "H", code: "KeyH", keyCode: 72, shiftKey: true });
    key(textarea, "keyup", { key: "Shift", code: "ShiftLeft", keyCode: 16 });
    await settle();
    expect(sent).toEqual(["H", "H", "H", "H"]);
  });

  it("delivers Ctrl+W to the shell by default, withholds it and its repeats while a user binds it, and delivers it once unbound", async () => {
    const textarea = await show();
    const ctrlW = { key: "w", code: "KeyW", keyCode: 87, ctrlKey: true };
    // The default close-tab chord is Ctrl+Shift+W, which the terminal never sees; Ctrl+W deletes a word.
    stroke(textarea, ctrlW);
    stroke(textarea, { key: "W", code: "KeyW", keyCode: 87, ctrlKey: true, shiftKey: true });
    expect(sent).toEqual(["\x17"]);
    sent = [];

    setKeybinding("closeTab", "Mod+w");
    stroke(textarea, ctrlW);
    key(textarea, "keydown", { ...ctrlW, repeat: true });
    expect(sent).toEqual([]);

    setKeybinding("closeTab", null);
    stroke(textarea, ctrlW);
    expect(sent).toEqual(["\x17"]);
  });

  it("in an alternate-screen program, releases bare Ctrl bindings and keeps the Ctrl+Alt and Ctrl+Shift defaults", async () => {
    const textarea = await show();
    await act(async () => {
      harness.emit?.(new TextEncoder().encode("\x1b[?1049h"));
      await flushMacrotask();
    });
    let reachedWindow = 0;
    const onWindow = () => {
      reachedWindow++;
    };
    window.addEventListener("keydown", onWindow);
    try {
      // A binding saved on a bare Ctrl chord: vim reads ^W as its own key, so it goes to the program.
      setKeybinding("closeTab", "Mod+w");
      stroke(textarea, { key: "w", code: "KeyW", keyCode: 87, ctrlKey: true });
      expect(sent).toEqual(["\x17"]);
      sent = [];
      // Defaults xterm would send as Meta (ESC =, ESC ^W) stay app shortcuts and inject nothing.
      stroke(textarea, { key: "=", code: "Equal", keyCode: 187, ctrlKey: true, altKey: true });
      stroke(textarea, { key: "W", code: "KeyW", keyCode: 87, ctrlKey: true, shiftKey: true, altKey: true });
      stroke(textarea, { key: "T", code: "KeyT", keyCode: 84, ctrlKey: true, shiftKey: true, altKey: true });
      // A default xterm does not encode stays an app shortcut too.
      stroke(textarea, { key: "D", code: "KeyD", keyCode: 68, ctrlKey: true, shiftKey: true });
      expect(sent).toEqual([]);
      expect(reachedWindow).toBe(4);
    } finally {
      window.removeEventListener("keydown", onWindow);
    }
  });

  it("applies a key-bar Ctrl latch to the next typed character only", async () => {
    const textarea = await show();
    toggleStickyModifier("ctrl");
    stroke(textarea, { key: "c", code: "KeyC", keyCode: 67 });
    stroke(textarea, { key: "c", code: "KeyC", keyCode: 67 });
    expect(sent).toEqual(["\x03", "c"]);
    expect(getStickyModifiers()).toEqual({ ctrl: false, alt: false });

    toggleStickyModifier("alt");
    stroke(textarea, { key: "x", code: "KeyX", keyCode: 88 });
    expect(sent).toEqual(["\x03", "c", "\x1bx"]);

    // Committed IME text has no Ctrl form: it is sent as typed and releases the latch.
    toggleStickyModifier("ctrl");
    insert(textarea, "。");
    await settle();
    stroke(textarea, { key: "c", code: "KeyC", keyCode: 67 });
    expect(sent).toEqual(["\x03", "c", "\x1bx", "。", "c"]);
  });

  it("clips the IME helper so the candidate window cannot scroll the terminal sideways", async () => {
    await show();
    const host = container?.querySelector<HTMLElement>(".nx-xterm-host");
    expect(host && getComputedStyle(host).overflow).toBe("clip");
  });
});

describe("XtermView ordered input handle", () => {
  it("sends input for its attached tab through the channel input path and declines other tabs", async () => {
    const { sendChannelInput } = await import("../../ipc/events");
    let handle: { writeInput?: (tabId: string, data: string) => boolean } | null = null;
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
    await act(async () => {
      root?.render(createElement(XtermView, {
        sessionId: "session",
        tabId: "pending",
        onData: (data: string) => sent.push(data),
        onHandle: (next: typeof handle) => { handle = next; },
      }));
    });
    await act(async () => {
      await flushMacrotask();
    });
    vi.mocked(sendChannelInput).mockClear();
    expect(handle!.writeInput?.("other-tab", "x")).toBe(false);
    expect(handle!.writeInput?.("tab-1", "ls\r")).toBe(true);
    const calls = vi.mocked(sendChannelInput).mock.calls;
    expect(calls).toHaveLength(1);
    expect(calls[0][1]).toBe("tab-1");
    expect(new TextDecoder().decode(calls[0][2])).toBe("ls\r");
  });
});
