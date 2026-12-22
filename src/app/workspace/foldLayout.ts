import type { Rect, SplitDir, SplitNode } from "../splitTree";
import { SPLIT_MIN_COLS_PX, SPLIT_MIN_ROWS_PX } from "../../features/terminal/workspaceLayout";
import type { FoldPosture } from "../foldPosture";

const EDGE = 1e-9;
export const UNIT_RECT: Rect = { x: 0, y: 0, width: 1, height: 1 };

/** The hinge as a band across the workspace, in fractions of it. */
export interface HingeBand {
  /** The split direction whose divider runs along the hinge: "row" for a vertical hinge. */
  dir: SplitDir;
  start: number;
  end: number;
  occluding: boolean;
  /** The smallest share of the workspace a side may get when a divider moves onto the hinge. */
  minShare: number;
}

export interface SplitHandleLayout {
  id: string;
  dir: SplitDir;
  ratio: number;
  /** The split node's own area, in fractions of the workspace. */
  rect: Rect;
}

export interface HingeGutter {
  id: string;
  dir: SplitDir;
  rect: Rect;
}

export interface SplitTreeLayout {
  rects: Map<string, Rect>;
  /** Splits the user can resize, outermost first. */
  handles: SplitHandleLayout[];
  /** Splits whose divider lies on the hinge. */
  gutters: HingeGutter[];
}

// hingeBand maps a posture onto the workspace box (both in CSS px of the page), so a docked sidebar or a header is
// accounted for by where the box starts. Null when the hinge does not cross the box.
export function hingeBand(
  posture: FoldPosture | null,
  box: { left: number; top: number; width: number; height: number },
): HingeBand | null {
  if (!posture) return null;
  const vertical = posture.orientation === "vertical";
  const origin = vertical ? box.left : box.top;
  const size = vertical ? box.width : box.height;
  if (!(size > 0)) return null;
  const start = (posture.start - origin) / size;
  const end = (posture.end - origin) / size;
  if (end <= EDGE || start >= 1 - EDGE) return null;
  return {
    dir: vertical ? "row" : "col",
    start: Math.max(0, start),
    end: Math.min(1, end),
    occluding: posture.occluding,
    minShare: (vertical ? SPLIT_MIN_COLS_PX : SPLIT_MIN_ROWS_PX) / size,
  };
}

function span(rect: Rect, dir: SplitDir): { from: number; to: number } {
  return dir === "row" ? { from: rect.x, to: rect.x + rect.width } : { from: rect.y, to: rect.y + rect.height };
}

function slice(rect: Rect, dir: SplitDir, from: number, to: number): Rect {
  return dir === "row" ? { ...rect, x: from, width: to - from } : { ...rect, y: from, height: to - from };
}

/** The larger part of `rect` beside a hinge that hides content; `rect` itself when nothing of it is hidden. */
export function areaBesideHinge(rect: Rect, hinge: HingeBand | null): Rect {
  if (!hinge?.occluding) return rect;
  const { from, to } = span(rect, hinge.dir);
  if (hinge.end <= from + EDGE || hinge.start >= to - EDGE) return rect;
  return hinge.start - from >= to - hinge.end
    ? slice(rect, hinge.dir, from, hinge.start)
    : slice(rect, hinge.dir, hinge.end, to);
}

/**
 * Places the panes of a split tree. The outermost split running along the hinge puts its divider there when both sides
 * keep a usable size; panes that would still lie under an occluding hinge move beside it. The tree, and with it the
 * saved ratios, is never changed, so the layout is back as soon as the hinge is gone.
 */
export function layoutSplitTree(tree: SplitNode, hinge: HingeBand | null): SplitTreeLayout {
  const layout: SplitTreeLayout = { rects: new Map(), handles: [], gutters: [] };
  const walk = (node: SplitNode, area: Rect) => {
    if (node.type === "leaf") {
      layout.rects.set(node.paneId, areaBesideHinge(area, hinge));
      return;
    }
    const { dir } = node;
    if (hinge && hinge.dir === dir) {
      const { from, to } = span(area, dir);
      if (Math.min(hinge.start - from, to - hinge.end) >= hinge.minShare) {
        layout.gutters.push({ id: node.id, dir, rect: slice(area, dir, hinge.start, hinge.end) });
        walk(node.a, slice(area, dir, from, hinge.start));
        walk(node.b, slice(area, dir, hinge.end, to));
        return;
      }
    }
    const rect = hinge?.dir === dir ? areaBesideHinge(area, hinge) : area;
    layout.handles.push({ id: node.id, dir, ratio: node.ratio, rect });
    if (dir === "row") {
      const width = rect.width * node.ratio;
      walk(node.a, { ...rect, width });
      walk(node.b, { ...rect, x: rect.x + width, width: rect.width - width });
    } else {
      const height = rect.height * node.ratio;
      walk(node.a, { ...rect, height });
      walk(node.b, { ...rect, y: rect.y + height, height: rect.height - height });
    }
  };
  walk(tree, UNIT_RECT);
  return layout;
}
