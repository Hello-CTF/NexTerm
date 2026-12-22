import { useSyncExternalStore } from "react";
import { DESKTOP } from "../ipc/env";
import { listenWailsEvent } from "../ipc/wails";
import "./foldPosture.css";

// The hinge of a foldable while it separates the screen into two areas. A flat screen without a gap has no posture:
// it is used as one screen. Positions are CSS px from the page's left edge (vertical hinge) or top (horizontal hinge).
export interface FoldPosture {
  orientation: "vertical" | "horizontal";
  // The hinge hides what lies under it.
  occluding: boolean;
  start: number;
  end: number;
}

// The native host (the Android app, and the iOS app on an iPhone Duo) sends {separating, orientation, occluding, start, end}, or {separating: false}, as this event.
export const NATIVE_FOLD_EVENT = "common:fold";

let current: FoldPosture | null = null;
// Once the native host reported anything, the browser's own viewport segments are not consulted.
let nativeReported = false;
const listeners = new Set<() => void>();

// parseFoldPosture reads a payload (an object or its JSON text): null when nothing separates the screen, undefined
// when it is unusable.
export function parseFoldPosture(payload: unknown): FoldPosture | null | undefined {
  let value = payload;
  if (typeof value === "string") {
    try {
      value = JSON.parse(value) as unknown;
    } catch {
      return undefined;
    }
  }
  if (!value || typeof value !== "object") return undefined;
  const { separating, orientation, occluding, start, end } = value as Record<string, unknown>;
  if (separating === false) return null;
  if (separating !== true || (orientation !== "vertical" && orientation !== "horizontal")) return undefined;
  if (typeof start !== "number" || typeof end !== "number") return undefined;
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) return undefined;
  return { orientation, occluding: occluding === true, start, end };
}

interface SegmentRect {
  left: number;
  right: number;
  top: number;
  bottom: number;
}

// postureFromSegments reads the Viewport Segments API: two areas side by side have a vertical hinge between them, two
// stacked areas a horizontal one.
export function postureFromSegments(segments: ArrayLike<SegmentRect> | null | undefined): FoldPosture | null {
  if (!segments || segments.length !== 2) return null;
  const [first, second] = [segments[0], segments[1]];
  const vertical = second.left >= first.right;
  if (!vertical && second.top < first.bottom) return null;
  const start = vertical ? first.right : first.bottom;
  const end = vertical ? second.left : second.top;
  if (!Number.isFinite(start) || !Number.isFinite(end)) return null;
  return { orientation: vertical ? "vertical" : "horizontal", occluding: end > start, start, end };
}

function samePosture(left: FoldPosture | null, right: FoldPosture | null): boolean {
  if (!left || !right) return left === right;
  return (
    left.orientation === right.orientation &&
    left.occluding === right.occluding &&
    left.start === right.start &&
    left.end === right.end
  );
}

// publish puts the hinge on the root element for foldPosture.css: html[data-nx-fold="vertical|horizontal"],
// html[data-nx-fold-side="start|end"] (the larger area, start when equal), --nx-fold-pad (the space the other area and
// the hinge take) and --nx-fold-after (the size of the area right of or below the hinge).
function publish(): void {
  const root = document.documentElement;
  const extent = current?.orientation === "vertical" ? window.innerWidth : window.innerHeight;
  // A window that lies on one side of the hinge has nothing to keep clear.
  if (!current || current.end <= 0 || current.start >= extent) {
    delete root.dataset.nxFold;
    delete root.dataset.nxFoldSide;
    root.style.removeProperty("--nx-fold-pad");
    root.style.removeProperty("--nx-fold-after");
    return;
  }
  const before = Math.max(0, current.start);
  const after = Math.max(0, extent - current.end);
  root.dataset.nxFold = current.orientation;
  root.dataset.nxFoldSide = before >= after ? "start" : "end";
  root.style.setProperty("--nx-fold-pad", `${before >= after ? extent - before : extent - after}px`);
  root.style.setProperty("--nx-fold-after", `${after}px`);
}

function setPosture(next: FoldPosture | null): void {
  if (samePosture(current, next)) return;
  current = next;
  publish();
  for (const listener of [...listeners]) listener();
}

// applyNativeFold takes a report of the native host; one it cannot read keeps the posture as it is.
export function applyNativeFold(payload: unknown): void {
  const next = parseFoldPosture(payload);
  if (next === undefined) return;
  nativeReported = true;
  setPosture(next);
}

type SegmentedWindow = Window & {
  viewport?: { segments?: ArrayLike<SegmentRect> | null };
  visualViewport?: (VisualViewport & { segments?: ArrayLike<SegmentRect> | null }) | null;
};

function readSegments(): void {
  if (nativeReported) return;
  const page = window as SegmentedWindow;
  setPosture(postureFromSegments(page.viewport?.segments ?? page.visualViewport?.segments));
}

export function foldPosture(): FoldPosture | null {
  return current;
}

export function subscribeFoldPosture(listener: () => void): () => void {
  listeners.add(listener);
  return () => void listeners.delete(listener);
}

export function useFoldPosture(): FoldPosture | null {
  return useSyncExternalStore(subscribeFoldPosture, foldPosture);
}

async function listenNative(): Promise<() => void> {
  let settled = false;
  const stop = await listenWailsEvent<unknown>(NATIVE_FOLD_EVENT, (payload) => {
    settled = true;
    applyNativeFold(payload);
  });
  // The host may have reported before this page listened: the Android bridge keeps its last report, the iOS app
  // (build/ios/main.m) leaves it in a variable.
  const page = window as { wails?: { foldPosture?: () => Promise<string> }; __nextermFold?: unknown };
  const bridge = page.wails;
  if (typeof bridge?.foldPosture === "function") {
    // The answer is older than any event that arrived meanwhile, and useless once stopped.
    void bridge.foldPosture().then((payload) => {
      if (!settled) applyNativeFold(payload);
    }, () => undefined);
  } else if (!settled) {
    applyNativeFold(page.__nextermFold);
  }
  return () => {
    settled = true;
    stop();
  };
}

// installFoldPosture follows the hinge on phones and tablets; the returned function stops it and forgets the posture.
export function installFoldPosture(): () => void {
  const onResize = () => {
    readSegments();
    publish();
  };
  // Side-by-side areas (a vertical hinge), then stacked areas (a horizontal hinge).
  const queries =
    typeof window.matchMedia === "function"
      ? ["(horizontal-viewport-segments: 2)", "(vertical-viewport-segments: 2)"].map((query) => window.matchMedia(query))
      : [];
  const devicePosture = (navigator as { devicePosture?: Partial<EventTarget> }).devicePosture;
  const sources = [...queries, ...(devicePosture ? [devicePosture] : [])];
  for (const source of sources) source.addEventListener?.("change", readSegments);
  window.addEventListener("resize", onResize);
  readSegments();
  const native = DESKTOP ? listenNative().catch(() => undefined) : null;
  return () => {
    for (const source of sources) source.removeEventListener?.("change", readSegments);
    window.removeEventListener("resize", onResize);
    void native?.then((stop) => stop?.());
    nativeReported = false;
    setPosture(null);
  };
}
