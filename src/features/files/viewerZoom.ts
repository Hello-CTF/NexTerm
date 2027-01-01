import { useEffect, useRef, useState, type RefObject } from "react";

export const IMAGE_ZOOMS = [0.1, 0.25, 0.5, 0.75, 1, 1.5, 2, 3, 4, 8] as const;
export const IMAGE_MIN_ZOOM = IMAGE_ZOOMS[0];
export const IMAGE_MAX_ZOOM = IMAGE_ZOOMS[IMAGE_ZOOMS.length - 1];

export const PDF_ZOOMS = [0.25, 0.5, 0.75, 1, 1.25, 1.5, 2, 3, 4] as const;
export const PDF_MIN_ZOOM = PDF_ZOOMS[0];
export const PDF_MAX_ZOOM = PDF_ZOOMS[PDF_ZOOMS.length - 1];
export const PDF_MAX_FIT_WIDTH = 2;

export interface ZoomAnchor {
  /** Offset in CSS pixels from the scroll container's left edge. */
  x: number;
  /** Offset in CSS pixels from the scroll container's top edge. */
  y: number;
}

export function clampZoom(value: number, min: number, max: number): number {
  if (!Number.isFinite(value)) return 1;
  return Math.min(max, Math.max(min, value));
}

export function stepZoom(current: number, dir: 1 | -1, stops: readonly number[]): number {
  const eps = 1e-3;
  if (dir > 0) {
    return stops.find((z) => z > current + eps) ?? stops[stops.length - 1] ?? current;
  }
  for (let i = stops.length - 1; i >= 0; i -= 1) {
    if (stops[i]! < current - eps) return stops[i]!;
  }
  return stops[0] ?? current;
}

/**
 * Computes the effective scale of an image shown in "fit" mode (object-contain, never upscaling past 100%).
 */
export function computeFitScale(
  containerWidth: number,
  containerHeight: number,
  contentWidth: number,
  contentHeight: number,
  padding = 24,
): number {
  if (contentWidth <= 0 || contentHeight <= 0) return 1;
  const availW = containerWidth - padding;
  const availH = containerHeight - padding;
  if (availW <= 0 || availH <= 0) return 1;
  return Math.min(availW / contentWidth, availH / contentHeight, 1);
}

/**
 * Computes the scale that fits a PDF page to the available viewport width.
 */
export function computeFitWidthScale(
  containerWidth: number,
  pageWidth: number,
  padding = 24,
  min = PDF_MIN_ZOOM,
  max = PDF_MAX_FIT_WIDTH,
): number {
  const availW = containerWidth - padding;
  if (pageWidth <= 0 || availW <= 0) return 1;
  return clampZoom(availW / pageWidth, min, max);
}

/**
 * Computes the new scroll offset that keeps the content point under `viewportOffset` stationary after a zoom change.
 */
export function anchoredScroll(scrollPos: number, viewportOffset: number, oldScale: number, newScale: number): number {
  if (oldScale <= 0 || newScale <= 0) return Math.max(0, scrollPos);
  const contentPos = scrollPos + viewportOffset;
  return Math.max(0, contentPos * (newScale / oldScale) - viewportOffset);
}

/**
 * Converts a wheel event's deltaY (both mouse wheel and trackpad pinch-zoom) into a smooth multiplicative zoom factor.
 */
export function wheelZoomFactor(deltaY: number, deltaMode = 0): number {
  let normalized = deltaY;
  if (deltaMode === 1) normalized *= 16;
  else if (deltaMode === 2) normalized *= 100;
  const clamped = Math.max(-120, Math.min(120, normalized));
  return Math.exp(-clamped * 0.004);
}

export type ZoomGestureSource = "wheel" | "pinch";

export interface UseZoomGesturesOptions {
  containerRef: RefObject<HTMLDivElement | null>;
  /** Re-binds listeners once the scrollable element is mounted (e.g. after async PDF load). */
  active?: boolean;
  getScale: () => number;
  minScale: number;
  maxScale: number;
  onZoom: (nextScale: number, anchor?: ZoomAnchor, source?: ZoomGestureSource) => void;
  /**
   * Optional live preview callback for 2-finger touch pinch (used by PDF so pdf.js does not re-rasterize on every
   * frame). When provided, `onZoom` is called once on touchend; otherwise `onZoom` is called continuously.
   */
  onLivePinch?: (state: { ratio: number; anchor: ZoomAnchor } | null) => void;
  onStep: (dir: 1 | -1) => void;
  onResetFit: () => void;
  onActualSize: () => void;
  /** Allows click-and-drag panning when zoomed content overflows the viewport. */
  enableDragPan?: boolean;
}

function touchDistance(a: Touch, b: Touch): number {
  return Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY);
}

function touchMidpoint(a: Touch, b: Touch, rect: DOMRect): ZoomAnchor {
  return {
    x: (a.clientX + b.clientX) / 2 - rect.left,
    y: (a.clientY + b.clientY) / 2 - rect.top,
  };
}

/**
 * Attaches cross-platform zoom & pan gestures to a scrollable preview container:
 * - Ctrl/Cmd + wheel & macOS trackpad pinch (anchored at cursor)
 * - Two-finger touch pinch on mobile/tablet (anchored at midpoint)
 * - Click-and-drag panning when zoomed (optional)
 * - Keyboard shortcuts (+, =, -, 0, 1) when the viewer container has focus
 */
export function useZoomGestures(options: UseZoomGesturesOptions): { dragging: boolean } {
  const optsRef = useRef(options);
  optsRef.current = options;
  const [dragging, setDragging] = useState(false);

  const active = options.active ?? true;

  useEffect(() => {
    if (!active) return;
    const el = options.containerRef.current;
    if (!el) return;

    const onWheel = (event: WheelEvent) => {
      if (!event.ctrlKey && !event.metaKey) return;
      event.preventDefault();
      const opts = optsRef.current;
      const current = opts.getScale();
      const next = clampZoom(current * wheelZoomFactor(event.deltaY, event.deltaMode), opts.minScale, opts.maxScale);
      if (Math.abs(next - current) < 1e-4) return;
      const rect = el.getBoundingClientRect();
      opts.onZoom(next, { x: event.clientX - rect.left, y: event.clientY - rect.top }, "wheel");
    };

    let pinch: { startDist: number; startScale: number; lastRatio: number; lastAnchor: ZoomAnchor } | null = null;

    const onTouchStart = (event: TouchEvent) => {
      if (event.touches.length !== 2) {
        if (pinch && optsRef.current.onLivePinch) {
          optsRef.current.onLivePinch(null);
        }
        pinch = null;
        return;
      }
      const dist = touchDistance(event.touches[0]!, event.touches[1]!);
      if (dist <= 0) return;
      const rect = el.getBoundingClientRect();
      pinch = {
        startDist: dist,
        startScale: optsRef.current.getScale(),
        lastRatio: 1,
        lastAnchor: touchMidpoint(event.touches[0]!, event.touches[1]!, rect),
      };
    };

    const onTouchMove = (event: TouchEvent) => {
      if (!pinch || event.touches.length !== 2) return;
      event.preventDefault();
      const opts = optsRef.current;
      const dist = touchDistance(event.touches[0]!, event.touches[1]!);
      if (dist <= 0) return;
      const rawRatio = dist / pinch.startDist;
      const target = clampZoom(pinch.startScale * rawRatio, opts.minScale, opts.maxScale);
      const clampedRatio = pinch.startScale > 0 ? target / pinch.startScale : 1;
      const rect = el.getBoundingClientRect();
      const anchor = touchMidpoint(event.touches[0]!, event.touches[1]!, rect);
      pinch.lastRatio = clampedRatio;
      pinch.lastAnchor = anchor;
      if (opts.onLivePinch) {
        opts.onLivePinch({ ratio: clampedRatio, anchor });
      } else {
        opts.onZoom(target, anchor, "pinch");
      }
    };

    const finishPinch = () => {
      if (!pinch) return;
      const activePinch = pinch;
      pinch = null;
      const opts = optsRef.current;
      if (opts.onLivePinch) {
        opts.onLivePinch(null);
        const target = clampZoom(activePinch.startScale * activePinch.lastRatio, opts.minScale, opts.maxScale);
        if (Math.abs(target - activePinch.startScale) >= 1e-3) {
          opts.onZoom(target, activePinch.lastAnchor, "pinch");
        }
      }
    };

    const onTouchEnd = (event: TouchEvent) => {
      if (event.touches.length < 2) finishPinch();
    };

    let dragState: { startX: number; startY: number; scrollLeft: number; scrollTop: number } | null = null;

    const onMouseMove = (event: MouseEvent) => {
      if (!dragState) return;
      el.scrollLeft = dragState.scrollLeft - (event.clientX - dragState.startX);
      el.scrollTop = dragState.scrollTop - (event.clientY - dragState.startY);
    };

    const stopDrag = () => {
      if (!dragState) return;
      dragState = null;
      setDragging(false);
      window.removeEventListener("mousemove", onMouseMove);
      window.removeEventListener("mouseup", stopDrag);
      window.removeEventListener("blur", stopDrag);
    };

    const onMouseDown = (event: MouseEvent) => {
      if (!optsRef.current.enableDragPan || event.button !== 0) return;
      const target = event.target as HTMLElement | null;
      if (target?.closest("button, a, input, textarea, select")) return;
      const canPan = el.scrollWidth > el.clientWidth + 1 || el.scrollHeight > el.clientHeight + 1;
      if (!canPan) return;
      event.preventDefault();
      dragState = {
        startX: event.clientX,
        startY: event.clientY,
        scrollLeft: el.scrollLeft,
        scrollTop: el.scrollTop,
      };
      setDragging(true);
      window.addEventListener("mousemove", onMouseMove);
      window.addEventListener("mouseup", stopDrag);
      window.addEventListener("blur", stopDrag);
    };

    const onKeyDown = (event: KeyboardEvent) => {
      const target = event.target as HTMLElement | null;
      if (target && (target.tagName === "INPUT" || target.tagName === "TEXTAREA" || target.isContentEditable)) return;
      if (event.altKey) return;
      const opts = optsRef.current;
      if (event.key === "+" || event.key === "=") {
        event.preventDefault();
        opts.onStep(1);
      } else if (event.key === "-" || event.key === "_") {
        event.preventDefault();
        opts.onStep(-1);
      } else if (event.key === "0") {
        event.preventDefault();
        opts.onResetFit();
      } else if (event.key === "1") {
        event.preventDefault();
        opts.onActualSize();
      }
    };

    el.addEventListener("wheel", onWheel, { passive: false });
    el.addEventListener("touchstart", onTouchStart, { passive: true });
    el.addEventListener("touchmove", onTouchMove, { passive: false });
    el.addEventListener("touchend", onTouchEnd, { passive: true });
    el.addEventListener("touchcancel", finishPinch, { passive: true });
    el.addEventListener("mousedown", onMouseDown);
    el.addEventListener("keydown", onKeyDown);

    return () => {
      stopDrag();
      el.removeEventListener("wheel", onWheel);
      el.removeEventListener("touchstart", onTouchStart);
      el.removeEventListener("touchmove", onTouchMove);
      el.removeEventListener("touchend", onTouchEnd);
      el.removeEventListener("touchcancel", finishPinch);
      el.removeEventListener("mousedown", onMouseDown);
      el.removeEventListener("keydown", onKeyDown);
    };
  }, [options.containerRef, active]);

  return { dragging };
}
