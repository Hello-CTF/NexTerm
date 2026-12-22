// Text selection with a finger. xterm selects with the mouse only and cancels the touches on its screen, so a touch
// shell had no way to select, and with it no copy. A long press selects the word under the finger and shows a handle
// at each end; moving on with the same finger, or dragging a handle, extends the selection and scrolls at the edges.
//
// The selection is made through xterm's selection API, never with synthetic mouse events: a program that tracks the
// mouse gets no report, and the alternate screen works the same way. The handles live outside xterm's screen element,
// whose touches xterm cancels.

import type { IBuffer, IBufferCell, IDisposable, IMarker, Terminal } from "@xterm/xterm";
import { snapColumn } from "./copyMode";
import { TOUCH_SCROLL_SLOP_PX } from "./touchScroll";
import "./touchSelection.css";

export const TOUCH_SELECT_MS = 500;
const HANDLE_PX = 44;
const EDGE_SCROLL_PX = 12;
const EDGE_SCROLL_MS = 60;
const MAX_WORD_CELLS = 4096;

export interface CellPoint {
  x: number;
  y: number;
}

export interface ScreenBox {
  left: number;
  top: number;
  width: number;
  height: number;
}

/** What the actions belong to, in viewport pixels: the selection's box, or the pressed point when it is empty. */
export interface TouchSelectionAnchor {
  kind: "selection" | "empty";
  x: number;
  top: number;
  bottom: number;
}

export interface TouchSelectionOptions {
  /** The positioned element the handles are added to; it must contain the terminal but not be its screen. */
  container: HTMLElement;
  /** False while presses belong to something else (keyboard copy mode, a desktop's own long press). */
  enabled?: () => boolean;
  /** Called when the press becomes a long press; true leaves it to the caller (a link opens its own menu). */
  onPress?: (x: number, y: number) => boolean;
  /** Where the actions go; null hides them, also while a handle is dragged. */
  onAnchor: (anchor: TouchSelectionAnchor | null) => void;
  /** The finger settled on a selection. */
  onSettled?: () => void;
  screenBox?: () => ScreenBox | null;
}

export interface TouchSelectionHandle {
  /** A selection made by touch is on screen or being made. */
  active(): boolean;
  /** The finger is still changing the selection. */
  dragging(): boolean;
  /** Ends the selection or closes the empty-space actions; true when a tap did that and nothing else. */
  handleTap(): boolean;
  /** Clears the selection made by touch and closes the actions. */
  dismiss(): void;
  /** Shows the handles for the terminal's current selection (after Select all). */
  adopt(): void;
  dispose(): void;
}

function cellChars(buffer: IBuffer, x: number, y: number, scratch: IBufferCell): string {
  return buffer.getLine(y)?.getCell(x, scratch)?.getChars() ?? "";
}

/** The word at a cell as [start, end), across wrapped rows, split like a double-click; null on blank space. */
export function wordRangeAt(
  buffer: IBuffer,
  cols: number,
  at: CellPoint,
  separators: string,
): { start: CellPoint; end: CellPoint } | null {
  const scratch = buffer.getNullCell();
  const inWord = (p: CellPoint) => {
    const chars = cellChars(buffer, snapColumn(buffer, p.x, p.y), p.y, scratch);
    return chars !== "" && !/^\s+$/.test(chars) && !separators.includes(chars);
  };
  const origin = { x: snapColumn(buffer, at.x, at.y), y: at.y };
  const pressed = cellChars(buffer, origin.x, origin.y, scratch);
  if (pressed === "" || /^\s+$/.test(pressed)) return null;
  const width = Math.max(1, buffer.getLine(origin.y)?.getCell(origin.x, scratch)?.getWidth() ?? 1);
  let start = origin;
  let end: CellPoint = { x: origin.x + width, y: origin.y };
  if (!inWord(origin)) return { start, end };
  for (let i = 0; i < MAX_WORD_CELLS; i++) {
    const wraps = start.x === 0;
    if (wraps && (start.y === 0 || buffer.getLine(start.y)?.isWrapped !== true)) break;
    const previous = wraps ? { x: cols - 1, y: start.y - 1 } : { x: start.x - 1, y: start.y };
    if (!inWord(previous)) break;
    start = { x: snapColumn(buffer, previous.x, previous.y), y: previous.y };
  }
  for (let i = 0; i < MAX_WORD_CELLS; i++) {
    const wraps = end.x >= cols;
    if (wraps && buffer.getLine(end.y + 1)?.isWrapped !== true) break;
    const next = wraps ? { x: 0, y: end.y + 1 } : end;
    if (!inWord(next)) break;
    end = { x: next.x + 1, y: next.y };
  }
  return { start, end };
}

export function attachTouchSelection(term: Terminal, host: HTMLElement, options: TouchSelectionOptions): TouchSelectionHandle {
  type Phase = "idle" | "pending" | "extending" | "held";
  let phase: Phase = "idle";
  let timer: ReturnType<typeof setTimeout> | null = null;
  let press = { x: 0, y: 0 };
  let moved = false;
  let shown = false;
  let emptyAt: { x: number; y: number } | null = null;
  let tapDismissed = false;
  let touching = false;
  let frame: number | null = null;
  // The part of the selection the finger does not move: the pressed word, or the end opposite the dragged handle. Its
  // row is a marker, since output can trim the scrollback while the finger is down.
  let fixed: { from: number; to: number; rows: number; marker: IMarker | undefined; y: number } | null = null;
  let handleDrag: { pointerId: number; dx: number; dy: number } | null = null;
  let finger: { x: number; y: number } | null = null;
  let edgeTimer: ReturnType<typeof setInterval> | null = null;

  const screenBox = () => {
    if (options.screenBox) return options.screenBox();
    const rect = term.element?.querySelector(".xterm-screen")?.getBoundingClientRect();
    return rect && rect.width > 0 && rect.height > 0 ? rect : null;
  };

  const makeHandle = (end: "start" | "end") => {
    const element = document.createElement("div");
    element.className = "nx-touch-handle";
    element.dataset.end = end;
    element.setAttribute("aria-hidden", "true");
    element.hidden = true;
    options.container.append(element);
    return element;
  };
  const startHandle = makeHandle("start");
  const endHandle = makeHandle("end");

  const cellAt = (x: number, y: number, box: ScreenBox): CellPoint => {
    const clamp = (value: number, max: number) => Math.min(max, Math.max(0, value));
    return {
      x: clamp(Math.floor(((x - box.left) * term.cols) / box.width), term.cols - 1),
      y: clamp(Math.floor(((y - box.top) * term.rows) / box.height), term.rows - 1) + term.buffer.active.viewportY,
    };
  };

  const select = (from: number, to: number) => {
    const cols = term.cols;
    const last = term.buffer.active.length * cols;
    const start = Math.max(0, Math.min(from, last - 1));
    const length = Math.max(1, Math.min(to, last) - start);
    term.select(start % cols, Math.floor(start / cols), length);
  };

  const pin = (start: CellPoint, end: CellPoint) => {
    fixed?.marker?.dispose();
    const buffer = term.buffer.active;
    fixed = {
      from: start.x,
      to: end.x,
      rows: end.y - start.y,
      marker: term.registerMarker(start.y - (buffer.baseY + buffer.cursorY)),
      y: start.y,
    };
  };

  const extendTo = (x: number, y: number) => {
    const box = screenBox();
    if (!box || !fixed) return;
    const buffer = term.buffer.active;
    const cols = term.cols;
    const row = fixed.marker ? Math.max(0, fixed.marker.line) : fixed.y;
    const from = row * cols + fixed.from;
    const to = (row + fixed.rows) * cols + fixed.to;
    const cell = cellAt(x, y, box);
    const col = snapColumn(buffer, cell.x, cell.y);
    const at = cell.y * cols + col;
    if (at >= from) {
      const width = Math.max(1, buffer.getLine(cell.y)?.getCell(col)?.getWidth() ?? 1);
      select(from, Math.max(to, at + width));
    } else {
      select(at, to);
    }
  };

  const stopEdgeScroll = () => {
    if (edgeTimer !== null) clearInterval(edgeTimer);
    edgeTimer = null;
  };

  const edgeStep = () => {
    const box = screenBox();
    if (!box || !finger) return 0;
    const above = box.top + EDGE_SCROLL_PX - finger.y;
    const below = finger.y - (box.top + box.height - EDGE_SCROLL_PX);
    const past = Math.max(above, below);
    if (past <= 0) return 0;
    return (above > below ? -1 : 1) * Math.min(4, 1 + Math.floor(past / 24));
  };

  const followFinger = (x: number, y: number) => {
    finger = { x, y };
    extendTo(x, y);
    if (edgeStep() === 0) {
      stopEdgeScroll();
    } else if (edgeTimer === null) {
      edgeTimer = setInterval(() => {
        const step = edgeStep();
        if (step === 0 || !finger) return;
        term.scrollLines(step);
        extendTo(finger.x, finger.y);
      }, EDGE_SCROLL_MS);
    }
  };

  const dragging = () => (phase === "extending" && moved) || handleDrag !== null;

  const settle = () => {
    stopEdgeScroll();
    finger = null;
    fixed?.marker?.dispose();
    fixed = null;
    if (shown) options.onSettled?.();
    render();
  };

  // Places the handles and the actions from the live selection. The start handle stands above its row and the end
  // handle hangs below its own, so a one-character selection keeps both apart; a handle without room there flips.
  const render = () => {
    frame = null;
    const box = screenBox();
    const range = shown ? term.getSelectionPosition() : undefined;
    if (!box || !range) {
      startHandle.hidden = endHandle.hidden = true;
      if (box && emptyAt) options.onAnchor({ kind: "empty", x: emptyAt.x, top: emptyAt.y, bottom: emptyAt.y });
      else options.onAnchor(null);
      return;
    }
    const outer = options.container.getBoundingClientRect();
    const cellWidth = box.width / term.cols;
    const cellHeight = box.height / term.rows;
    const viewportY = term.buffer.active.viewportY;
    const place = (element: HTMLElement, point: CellPoint, above: boolean) => {
      const row = point.y - viewportY;
      element.hidden = row < 0 || row >= term.rows;
      if (element.hidden) return null;
      const x = box.left + point.x * cellWidth;
      const rowTop = box.top + row * cellHeight;
      const maxLeft = Math.max(outer.left, outer.left + outer.width - HANDLE_PX);
      const left = Math.min(maxLeft, Math.max(outer.left, x - HANDLE_PX / 2));
      const flipped = above ? rowTop - HANDLE_PX < outer.top : rowTop + cellHeight + HANDLE_PX > outer.top + outer.height;
      const up = above !== flipped;
      const top = up ? rowTop - HANDLE_PX : rowTop + cellHeight;
      element.dataset.up = up ? "true" : "false";
      element.style.setProperty("--nx-handle-x", `${x - left}px`);
      return { element, left, top, up };
    };
    const start = place(startHandle, range.start, true);
    const end = place(endHandle, range.end, false);
    if (start && end && start.up === end.up && Math.abs(start.top - end.top) < HANDLE_PX && end.left < start.left + HANDLE_PX) {
      // Both on the same side: move them apart around their middle, inside the container.
      const middle = Math.min(outer.left + outer.width - HANDLE_PX, Math.max(outer.left + HANDLE_PX, (start.left + end.left + HANDLE_PX) / 2));
      start.left = middle - HANDLE_PX;
      end.left = middle;
    }
    for (const spot of [start, end]) {
      if (!spot) continue;
      spot.element.style.left = `${spot.left - outer.left}px`;
      spot.element.style.top = `${spot.top - outer.top}px`;
    }
    if (dragging()) {
      options.onAnchor(null);
      return;
    }
    const firstRow = range.start.y - viewportY;
    const lastRow = range.end.y - viewportY;
    const rowY = (row: number) => box.top + Math.min(term.rows, Math.max(0, row)) * cellHeight;
    const singleRow = range.start.y === range.end.y;
    options.onAnchor({
      kind: "selection",
      x: singleRow ? box.left + ((range.start.x + range.end.x) / 2) * cellWidth : box.left + box.width / 2,
      top: rowY(firstRow),
      bottom: rowY(lastRow + 1),
    });
  };
  const schedule = () => {
    if (frame === null && (shown || emptyAt)) frame = requestAnimationFrame(render);
  };

  const hide = () => {
    shown = false;
    emptyAt = null;
    stopEdgeScroll();
    if (frame !== null) cancelAnimationFrame(frame);
    render();
  };

  const cancelPress = () => {
    if (timer !== null) clearTimeout(timer);
    timer = null;
    if (phase === "pending") phase = "idle";
  };

  const onLongPress = () => {
    timer = null;
    if (options.enabled?.() === false) {
      phase = "idle";
      return;
    }
    if (options.onPress?.(press.x, press.y)) {
      phase = "idle";
      return;
    }
    const box = screenBox();
    if (!box) {
      phase = "idle";
      return;
    }
    const at = cellAt(press.x, press.y, box);
    const word = wordRangeAt(term.buffer.active, term.cols, at, term.options.wordSeparator ?? "");
    moved = false;
    if (!word) {
      phase = "held";
      term.clearSelection();
      shown = false;
      emptyAt = { ...press };
      render();
      return;
    }
    phase = "extending";
    emptyAt = null;
    shown = true;
    pin(word.start, word.end);
    select(word.start.y * term.cols + word.start.x, word.end.y * term.cols + word.end.x);
    render();
  };

  const onTouchStart = (event: TouchEvent) => {
    touching = true;
    cancelPress();
    if (event.touches.length !== 1) {
      if (phase === "extending") settleTouch();
      return;
    }
    phase = "idle";
    const target = event.target;
    if (!(target instanceof Element) || !target.closest(".xterm-screen")) return;
    const touch = event.touches[0];
    press = { x: touch.clientX, y: touch.clientY };
    phase = "pending";
    timer = setTimeout(onLongPress, TOUCH_SELECT_MS);
  };
  const onTouchMove = (event: TouchEvent) => {
    if (phase === "idle") return;
    const touch = event.touches[0];
    if (!touch) return;
    const past = Math.hypot(touch.clientX - press.x, touch.clientY - press.y) > TOUCH_SCROLL_SLOP_PX;
    if (phase === "pending") {
      if (past || event.touches.length > 1) cancelPress();
      return;
    }
    // The press has become a selection: neither the scrolling nor a drawer swipe gets the rest of it.
    event.preventDefault();
    event.stopImmediatePropagation();
    if (phase !== "extending" || (!moved && !past)) return;
    moved = true;
    followFinger(touch.clientX, touch.clientY);
    schedule();
  };
  const settleTouch = () => {
    phase = "idle";
    settle();
  };
  const onTouchEnd = (event: TouchEvent) => {
    if (event.touches.length > 0) return;
    touching = false;
    cancelPress();
    if (phase === "extending") settleTouch();
    phase = "idle";
  };
  // A webview that raises its own contextmenu for the long press must not open the terminal menu as well.
  const onContextMenu = (event: Event) => {
    if (!touching || options.enabled?.() === false) return;
    event.preventDefault();
    event.stopImmediatePropagation();
  };

  const onHandleDown = (element: HTMLElement) => (event: PointerEvent) => {
    event.preventDefault();
    event.stopPropagation();
    const range = term.getSelectionPosition();
    const box = screenBox();
    if (!range || !box) return;
    const isStart = element === startHandle;
    const grabbed = isStart ? range.start : range.end;
    const other = isStart ? range.end : range.start;
    const cellWidth = box.width / term.cols;
    const cellHeight = box.height / term.rows;
    // The finger covers the handle, not the text: keep the distance between them for the whole drag, measured to the
    // middle of the cell just inside the selection.
    handleDrag = {
      pointerId: event.pointerId,
      dx: box.left + (grabbed.x + (isStart ? 0.5 : -0.5)) * cellWidth - event.clientX,
      dy: box.top + (grabbed.y - term.buffer.active.viewportY + 0.5) * cellHeight - event.clientY,
    };
    pin(other, other);
    try {
      element.setPointerCapture(event.pointerId);
    } catch {
      // The pointer is already gone; its pointerup or pointercancel ends the drag.
    }
    options.onAnchor(null);
  };
  const onHandleMove = (event: PointerEvent) => {
    if (!handleDrag || event.pointerId !== handleDrag.pointerId) return;
    event.preventDefault();
    followFinger(event.clientX + handleDrag.dx, event.clientY + handleDrag.dy);
    schedule();
  };
  const onHandleUp = (event: PointerEvent) => {
    if (!handleDrag || event.pointerId !== handleDrag.pointerId) return;
    handleDrag = null;
    settle();
  };
  const swallow = (event: Event) => {
    event.stopPropagation();
    if (event.cancelable) event.preventDefault();
  };
  const handleListeners = [startHandle, endHandle].map((element) => {
    const down = onHandleDown(element);
    element.addEventListener("pointerdown", down);
    element.addEventListener("pointermove", onHandleMove);
    element.addEventListener("pointerup", onHandleUp);
    element.addEventListener("pointercancel", onHandleUp);
    element.addEventListener("touchstart", swallow, { passive: false });
    element.addEventListener("touchmove", swallow, { passive: false });
    return element;
  });

  const onWindowPointerDown = (event: PointerEvent) => {
    tapDismissed = false;
    if (!emptyAt || (event.target instanceof Element && event.target.closest(".nx-selection-bar"))) return;
    emptyAt = null;
    tapDismissed = true;
    render();
  };

  host.addEventListener("touchstart", onTouchStart, { capture: true, passive: true });
  host.addEventListener("touchmove", onTouchMove, { capture: true, passive: false });
  host.addEventListener("touchend", onTouchEnd, { capture: true, passive: true });
  host.addEventListener("touchcancel", onTouchEnd, { capture: true, passive: true });
  host.addEventListener("contextmenu", onContextMenu, true);
  window.addEventListener("pointerdown", onWindowPointerDown, true);
  window.addEventListener("resize", schedule);
  window.visualViewport?.addEventListener("resize", schedule);
  const subscriptions: IDisposable[] = [
    term.onScroll(schedule),
    term.onSelectionChange(() => {
      if (shown && !term.hasSelection()) hide();
      else schedule();
    }),
    term.buffer.onBufferChange(hide),
    // Partial terminal doubles in tests may lack onResize.
    ...(typeof term.onResize === "function" ? [term.onResize(schedule)] : []),
  ];

  return {
    active: () => shown,
    dragging,
    handleTap: () => {
      if (shown) {
        term.clearSelection();
        hide();
        return true;
      }
      const dismissed = tapDismissed;
      tapDismissed = false;
      return dismissed;
    },
    dismiss: () => {
      if (shown) term.clearSelection();
      hide();
    },
    adopt: () => {
      emptyAt = null;
      shown = term.hasSelection();
      render();
    },
    dispose: () => {
      cancelPress();
      stopEdgeScroll();
      if (frame !== null) cancelAnimationFrame(frame);
      fixed?.marker?.dispose();
      for (const subscription of subscriptions) subscription.dispose();
      host.removeEventListener("touchstart", onTouchStart, true);
      host.removeEventListener("touchmove", onTouchMove, true);
      host.removeEventListener("touchend", onTouchEnd, true);
      host.removeEventListener("touchcancel", onTouchEnd, true);
      host.removeEventListener("contextmenu", onContextMenu, true);
      window.removeEventListener("pointerdown", onWindowPointerDown, true);
      window.removeEventListener("resize", schedule);
      window.visualViewport?.removeEventListener("resize", schedule);
      for (const element of handleListeners) element.remove();
    },
  };
}
