/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Terminal } from "@xterm/xterm";
import { attachTouchSelection, TOUCH_SELECT_MS, wordRangeAt, type TouchSelectionAnchor, type TouchSelectionHandle } from "../../features/terminal/touchSelection";

const COLS = 20;
const ROWS = 6;
const CELL = { w: 10, h: 20 };
const BOX = { left: 0, top: 0, width: COLS * CELL.w, height: ROWS * CELL.h };

let term: Terminal;
let container: HTMLDivElement;
let host: HTMLDivElement;
let enabled = true;
let selection: TouchSelectionHandle;
let anchors: (TouchSelectionAnchor | null)[];
let sent: string[];
let onPress: (x: number, y: number) => boolean;

const write = (data: string) => new Promise<void>((resolve) => term.write(data, resolve));
const center = (col: number, row: number) => ({ x: col * CELL.w + 5, y: row * CELL.h + 10 });
const screen = () => host.querySelector<HTMLElement>(".xterm-screen")!;
const handles = () => [...container.querySelectorAll<HTMLElement>(".nx-touch-handle")];
const lastAnchor = () => anchors.at(-1) ?? null;

function touch(type: string, points: { x: number; y: number }[], changed = points, target: Element = screen()): Event {
  const event = new Event(type, { bubbles: true, cancelable: true });
  const list = (items: { x: number; y: number }[]) => {
    const touches = items.map(({ x, y }) => ({ clientX: x, clientY: y, pageX: x, pageY: y, identifier: 0, target }));
    return Object.assign(touches, { item: (index: number) => touches[index] ?? null });
  };
  Object.assign(event, { touches: list(points), changedTouches: list(changed), targetTouches: list(points) });
  target.dispatchEvent(event);
  return event;
}

function hold(at: { x: number; y: number }): void {
  touch("touchstart", [at]);
  vi.advanceTimersByTime(TOUCH_SELECT_MS);
}

const lift = (at: { x: number; y: number }) => touch("touchend", [], [at]);

function pointer(type: string, target: Element, at: { x: number; y: number }): void {
  const event = new MouseEvent(type, { bubbles: true, cancelable: true, clientX: at.x, clientY: at.y });
  Object.defineProperty(event, "pointerId", { value: 1 });
  target.dispatchEvent(event);
}

beforeEach(async () => {
  container = document.createElement("div");
  host = document.createElement("div");
  container.append(host);
  document.body.append(container);
  term = new Terminal({ cols: COLS, rows: ROWS, scrollback: 100, allowProposedApi: true });
  term.open(host);
  sent = [];
  term.onData((data) => sent.push(data));
  term.onBinary((data) => sent.push(data));
  anchors = [];
  onPress = () => false;
  enabled = true;
  selection = attachTouchSelection(term, host, {
    container,
    enabled: () => enabled,
    onPress: (x, y) => onPress(x, y),
    onAnchor: (anchor) => anchors.push(anchor),
    screenBox: () => BOX,
  });
});

afterEach(() => {
  vi.useRealTimers();
  selection.dispose();
  term.dispose();
  container.remove();
});

describe("wordRangeAt", () => {
  const separators = " ()[]{}',\"`";

  it("takes the word, follows a wrapped line and stops at separators", async () => {
    await write("ab (/var/log/a-very-long-name.txt) z");
    const buffer = term.buffer.active;
    expect(wordRangeAt(buffer, COLS, { x: 10, y: 0 }, separators)).toEqual({ start: { x: 4, y: 0 }, end: { x: 13, y: 1 } });
    expect(wordRangeAt(buffer, COLS, { x: 2, y: 1 }, separators)).toEqual({ start: { x: 4, y: 0 }, end: { x: 13, y: 1 } });
  });

  it("covers both halves of wide characters, pressed on either", async () => {
    await write("a 日本 b");
    const expected = { start: { x: 2, y: 0 }, end: { x: 6, y: 0 } };
    expect(wordRangeAt(term.buffer.active, COLS, { x: 2, y: 0 }, separators)).toEqual(expected);
    expect(wordRangeAt(term.buffer.active, COLS, { x: 5, y: 0 }, separators)).toEqual(expected);
  });

  it("finds nothing on blank cells", async () => {
    await write("ab  cd");
    expect(wordRangeAt(term.buffer.active, COLS, { x: 2, y: 0 }, separators)).toBeNull();
    expect(wordRangeAt(term.buffer.active, COLS, { x: 15, y: 0 }, separators)).toBeNull();
  });
});

describe("touch selection", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "requestAnimationFrame", "cancelAnimationFrame"] });
  });

  async function show(data: string): Promise<void> {
    vi.useRealTimers();
    await write(data);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "requestAnimationFrame", "cancelAnimationFrame"] });
  }

  it("selects the word under a long press and shows two handles and the actions", async () => {
    await show("alpha beta gamma");
    hold(center(7, 0));
    expect(term.getSelection()).toBe("beta");
    lift(center(7, 0));
    expect(handles().map((handle) => handle.hidden)).toEqual([false, false]);
    expect(lastAnchor()).toMatchObject({ kind: "selection", top: 0, bottom: CELL.h });
  });

  it("does nothing for a tap or for a finger that moves first", async () => {
    await show("alpha beta");
    touch("touchstart", [center(1, 0)]);
    vi.advanceTimersByTime(TOUCH_SELECT_MS - 1);
    lift(center(1, 0));
    vi.advanceTimersByTime(TOUCH_SELECT_MS);
    // Scrolling listens on the same element after the selection.
    const scrolled = vi.fn();
    host.addEventListener("touchmove", scrolled, true);
    touch("touchstart", [center(1, 0)]);
    touch("touchmove", [center(1, 2)]);
    vi.advanceTimersByTime(TOUCH_SELECT_MS);
    expect(scrolled).toHaveBeenCalledTimes(1);
    expect(term.hasSelection()).toBe(false);
  });

  it("extends word-anchored with the same finger in both directions and keeps the move from scrolling", async () => {
    await show("alpha beta gamma");
    const scrolled = vi.fn();
    host.addEventListener("touchmove", scrolled, true);
    hold(center(7, 0));
    const move = touch("touchmove", [center(12, 0)]);
    expect(term.getSelection()).toBe("beta ga");
    touch("touchmove", [center(3, 0)]);
    expect(term.getSelection()).toBe("ha beta");
    expect(move.defaultPrevented).toBe(true);
    expect(scrolled).not.toHaveBeenCalled();
  });

  it("extends from either handle, and past the other end", async () => {
    await show("alpha beta gamma");
    hold(center(7, 0));
    lift(center(7, 0));
    const [start, end] = handles();
    // The finger rests on the handle below the row; the offset to the text is kept.
    pointer("pointerdown", end, { x: 100, y: 40 });
    expect(lastAnchor()).toBeNull();
    pointer("pointermove", end, { x: 120, y: 40 });
    expect(term.getSelection()).toBe("beta g");
    pointer("pointerup", end, { x: 120, y: 40 });
    expect(lastAnchor()?.kind).toBe("selection");
    pointer("pointerdown", start, { x: 60, y: 0 });
    pointer("pointermove", start, { x: 0, y: 0 });
    expect(term.getSelection()).toBe("alpha beta g");
    pointer("pointermove", start, { x: 150, y: 0 });
    expect(term.getSelection()).toBe("amma");
    pointer("pointerup", start, { x: 150, y: 0 });
  });

  it("scrolls at the top edge and extends into the scrollback", async () => {
    await show(Array.from({ length: 30 }, (_, i) => `row${i}`).join("\r\n"));
    // xterm scrolls through its viewport element, which has no height in jsdom.
    const core = term as unknown as { _core: { _bufferService: { scrollLines: (amount: number) => void } } };
    vi.spyOn(term, "scrollLines").mockImplementation((amount) => core._core._bufferService.scrollLines(amount));
    hold(center(1, 3));
    expect(term.getSelection()).toBe("row27");
    touch("touchmove", [{ x: 5, y: 2 }]);
    vi.advanceTimersByTime(600);
    expect(term.buffer.active.viewportY).toBeLessThan(term.buffer.active.baseY);
    const text = term.getSelection();
    expect(text.startsWith(`row${term.buffer.active.viewportY}`)).toBe(true);
    expect(text.endsWith("row27")).toBe(true);
    lift({ x: 5, y: 2 });
    const settled = term.buffer.active.viewportY;
    vi.advanceTimersByTime(600);
    expect(term.buffer.active.viewportY).toBe(settled);
  });

  it("offers actions without a selection on blank space, and a tap closes them", async () => {
    await show("alpha");
    const at = center(15, 3);
    hold(at);
    lift(at);
    expect(term.hasSelection()).toBe(false);
    expect(lastAnchor()).toMatchObject({ kind: "empty", x: at.x });
    pointer("pointerdown", screen(), at);
    expect(lastAnchor()).toBeNull();
    expect(selection.handleTap()).toBe(true);
    expect(selection.handleTap()).toBe(false);
  });

  it("ends the selection with a tap and hides everything", async () => {
    await show("alpha");
    hold(center(1, 0));
    lift(center(1, 0));
    expect(selection.handleTap()).toBe(true);
    expect(term.hasSelection()).toBe(false);
    expect(handles().every((handle) => handle.hidden)).toBe(true);
    expect(lastAnchor()).toBeNull();
  });

  it("leaves a press on a link to the link menu", async () => {
    await show("alpha");
    onPress = () => true;
    hold(center(1, 0));
    expect(term.hasSelection()).toBe(false);
    expect(anchors.filter(Boolean)).toHaveLength(0);
  });

  it("reports nothing to a program that tracks the mouse", async () => {
    await show("\x1b[?1003h\x1b[?1006halpha beta");
    hold(center(7, 0));
    touch("touchmove", [center(2, 0)]);
    lift(center(2, 0));
    expect(term.getSelection()).toBe("pha beta");
    expect(sent).toEqual([]);
  });

  it("swallows the webview's own context menu during a press", async () => {
    await show("alpha");
    const opened = vi.fn();
    container.addEventListener("contextmenu", opened);
    hold(center(1, 0));
    screen().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
    expect(opened).not.toHaveBeenCalled();
    lift(center(1, 0));
    screen().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
    expect(opened).toHaveBeenCalledTimes(1);
  });

  it("goes away when a program switches to the alternate screen", async () => {
    await show("alpha");
    hold(center(1, 0));
    lift(center(1, 0));
    await show("\x1b[?1049h");
    expect(handles().every((handle) => handle.hidden)).toBe(true);
  });

  it("leaves a long press and its contextmenu to the system while disabled, as on a desktop with a touch screen", () => {
    vi.useFakeTimers();
    enabled = false;
    const opened = vi.fn();
    container.addEventListener("contextmenu", opened);
    hold(center(1, 0));
    screen().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
    expect(opened).toHaveBeenCalledTimes(1);
    lift(center(1, 0));
    expect(term.hasSelection()).toBe(false);
  });
});
