import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  type RefObject,
} from "react";
import { clampSplitRatio, splitRatioAt, splitRatioForKey } from "../../features/terminal/workspaceLayout";
import { createFrameCoalescer, RESIZE_END_EVENT, type FrameCoalescer } from "../../ui/ResizeHandle";
import { useUi, zoomedPaneOf, type AppTab, type Pane, type Workspace } from "../store";
import { isTouchShell } from "../shell/shellMode";
import { workspaceLayoutTree } from "../paneLayout";
import { paneIdsInOrder, resolveActivePane, type Rect, type SplitNode } from "../splitTree";
import { areaBesideHinge, layoutSplitTree, UNIT_RECT, type HingeGutter, type SplitHandleLayout } from "./foldLayout";
import { useHingeBand } from "./useHingeBand";
import type { DropRegion } from "../tabDropZone";
import { TabDropLayer } from "./TabDropLayer";
import { paneShowsTabStrip } from "./paneChrome";
import { t } from "../../i18n";

// Divider thickness in pixels; each pane gives up half of it on every inner edge.
export const SPLIT_HANDLE_SIZE = 6;
const HALF = SPLIT_HANDLE_SIZE / 2;
const EDGE = 1e-9;

/** Every split node of the tree with the area it divides, outermost first. */
export function splitHandles(tree: SplitNode): SplitHandleLayout[] {
  return layoutSplitTree(tree, null).handles;
}

function percent(value: number): string {
  return `${value * 100}%`;
}

function edgeOffset(start: number, size: number): { before: number; after: number } {
  return { before: start > EDGE ? HALF : 0, after: start + size < 1 - EDGE ? HALF : 0 };
}

/** Absolute placement of a pane: its rectangle minus half a divider on each inner edge. */
export function paneStyle(rect: Rect): CSSProperties {
  const x = edgeOffset(rect.x, rect.width);
  const y = edgeOffset(rect.y, rect.height);
  return {
    left: `calc(${percent(rect.x)} + ${x.before}px)`,
    top: `calc(${percent(rect.y)} + ${y.before}px)`,
    width: `calc(${percent(rect.width)} - ${x.before + x.after}px)`,
    height: `calc(${percent(rect.height)} - ${y.before + y.after}px)`,
  };
}

/** The gap over the hinge: as wide as the hinge covers, and never narrower than a divider. */
function gutterStyle({ dir, rect }: HingeGutter): CSSProperties {
  if (dir === "row") {
    return {
      left: `calc(${percent(rect.x)} - ${HALF}px)`,
      top: percent(rect.y),
      width: `calc(${percent(rect.width)} + ${SPLIT_HANDLE_SIZE}px)`,
      height: percent(rect.height),
    };
  }
  return {
    left: percent(rect.x),
    top: `calc(${percent(rect.y)} - ${HALF}px)`,
    width: percent(rect.width),
    height: `calc(${percent(rect.height)} + ${SPLIT_HANDLE_SIZE}px)`,
  };
}

function handleStyle(handle: SplitHandleLayout): CSSProperties {
  const { rect, ratio } = handle;
  const ratioOf = clampSplitRatio(ratio);
  if (handle.dir === "row") {
    return {
      left: `calc(${percent(rect.x + rect.width * ratioOf)} - ${HALF}px)`,
      top: percent(rect.y),
      width: `${SPLIT_HANDLE_SIZE}px`,
      height: percent(rect.height),
    };
  }
  return {
    left: percent(rect.x),
    top: `calc(${percent(rect.y + rect.height * ratioOf)} - ${HALF}px)`,
    width: percent(rect.width),
    height: `${SPLIT_HANDLE_SIZE}px`,
  };
}

export interface PaneView {
  /** The pane is on screen (single-pane mode shows only the focused pane). */
  shown: boolean;
  /** The pane holds the workspace's focus. */
  focused: boolean;
}

interface SplitViewProps {
  workspace: Workspace;
  /** Show only the active pane, full size (mobile and compact layouts). Hidden panes stay mounted. */
  singlePane: boolean;
  /** The pane's chrome: tab strip and toolbar, plus whatever an empty pane shows. */
  renderPane: (pane: Pane, view: PaneView, stripRef: (element: HTMLElement | null) => void) => ReactNode;
  /** One tab's content; `visible` is true when it is the shown pane's selected tab. */
  renderTab: (pane: Pane, tab: AppTab, visible: boolean) => ReactNode;
  onActivatePane: (paneId: string) => void;
  onRatio: (splitId: string, ratio: number) => void;
  /** A dragged tab was dropped on a pane's content: an edge splits that pane, the centre moves the tab there. */
  onTabDrop?: (tabId: string, paneId: string, region: DropRegion) => void;
}

const FOCUSABLE =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [contenteditable="true"], [tabindex]:not([tabindex="-1"])';

function focusables(root: Element): HTMLElement[] {
  return [...root.querySelectorAll<HTMLElement>(FOCUSABLE)].filter((element) => !element.closest(".hidden"));
}

// outsideFocusable is the nearest focusable element before or after the split view in document order.
function outsideFocusable(box: HTMLElement, side: "before" | "after"): HTMLElement | null {
  const all = focusables(document.body).filter((element) => !box.contains(element));
  const position = (element: HTMLElement) => box.compareDocumentPosition(element);
  if (side === "after") return all.find((element) => position(element) & Node.DOCUMENT_POSITION_FOLLOWING) ?? null;
  return [...all].reverse().find((element) => position(element) & Node.DOCUMENT_POSITION_PRECEDING) ?? null;
}

// Tab strip height used until the real strip is measured (jsdom, first frame).
function defaultStripHeight(): number {
  return isTouchShell() ? 45 : 35;
}

/** Placement of a pane's tab content: the pane area below its tab strip. */
export function tabContentStyle(rect: Rect | null, stripHeight: number): CSSProperties {
  if (!rect) return { left: 0, top: `${stripHeight}px`, width: "100%", height: `calc(100% - ${stripHeight}px)` };
  const pane = paneStyle(rect);
  return { ...pane, top: `calc(${pane.top} + ${stripHeight}px)`, height: `calc(${pane.height} - ${stripHeight}px)` };
}

/**
 * Lays out a workspace's split tree. Pane chrome renders as keyed siblings placed absolutely from
 * the tree, and every tab's content renders in one workspace-level layer keyed by tab id and placed
 * over its pane's content area. Splitting, closing, resizing, switching to the single-pane view,
 * moving a tab to another pane or renaming a pane therefore never re-parents tab content: a
 * terminal keeps its DOM node and connection.
 */
export function SplitView({ workspace, singlePane, renderPane, renderTab, onActivatePane, onRatio, onTabDrop }: SplitViewProps) {
  const boxRef = useRef<HTMLDivElement>(null);
  const tree = workspaceLayoutTree(workspace);
  const hinge = useHingeBand(boxRef);
  const layout = tree ? layoutSplitTree(tree, hinge) : null;
  // A pane shown alone keeps the full area unless the hinge hides part of it.
  const soloRect = areaBesideHinge(UNIT_RECT, hinge);
  const activePaneId = tree ? resolveActivePane(tree, workspace.activePaneId) : workspace.activePaneId;
  // A zoomed pane fills the workspace like the single-pane view; the other panes stay mounted but hidden.
  const zoomedPaneId = useUi((state) => (singlePane ? null : zoomedPaneOf(workspace, state.zoomedPanes)));
  const solo = singlePane || zoomedPaneId !== null;
  // The single-pane view already shows one pane full size: a zoom made there, or held when the view narrows,
  // ends instead of appearing later when the window widens.
  const zoomRecorded = useUi((state) => workspace.id in state.zoomedPanes);
  const clearZoomPane = useUi((state) => state.clearZoomPane);
  useEffect(() => {
    if (singlePane && zoomRecorded) clearZoomPane(workspace.id);
  }, [singlePane, zoomRecorded, clearZoomPane, workspace.id]);
  const handles = layout && !solo ? layout.handles : [];
  const gutters = layout && !solo ? layout.gutters : [];
  const [strips, setStrips] = useState<Record<string, number>>({});
  const stripRefs = useRef(new Map<string, (element: HTMLElement | null) => void>());
  const stripElements = useRef(new Map<string, HTMLElement>());
  const observers = useRef(new Map<string, () => void>());
  const paneKey = workspace.panes.map((pane) => pane.id).join("\n");

  useEffect(() => {
    const active = observers.current;
    return () => {
      for (const stop of active.values()) stop();
      active.clear();
    };
  }, []);

  const stripRef = (paneId: string) => {
    let callback = stripRefs.current.get(paneId);
    if (!callback) {
      callback = (element) => {
        observers.current.get(paneId)?.();
        observers.current.delete(paneId);
        if (!element) {
          stripElements.current.delete(paneId);
          return;
        }
        stripElements.current.set(paneId, element);
        const measure = () => {
          const height = element.offsetHeight;
          if (height > 0) setStrips((current) => (current[paneId] === height ? current : { ...current, [paneId]: height }));
        };
        measure();
        if (typeof ResizeObserver === "undefined") return;
        const observer = new ResizeObserver(measure);
        observer.observe(element);
        observers.current.set(paneId, () => observer.disconnect());
      };
      stripRefs.current.set(paneId, callback);
    }
    return callback;
  };

  // Forget measurements and ref callbacks of panes that are gone.
  useEffect(() => {
    const ids = new Set(paneKey.split("\n"));
    for (const id of [...stripRefs.current.keys()]) if (!ids.has(id)) stripRefs.current.delete(id);
    setStrips((current) => {
      const stale = Object.keys(current).filter((id) => !ids.has(id));
      if (stale.length === 0) return current;
      const next = { ...current };
      for (const id of stale) delete next[id];
      return next;
    });
  }, [paneKey]);

  // A pane that just became visible (single-pane switch) had no height while hidden; measure it
  // before paint so its tab content does not sit one frame at the default offset.
  useLayoutEffect(() => {
    const element = stripElements.current.get(activePaneId);
    const height = element?.offsetHeight ?? 0;
    if (height > 0) setStrips((current) => (current[activePaneId] === height ? current : { ...current, [activePaneId]: height }));
  }, [activePaneId, solo]);

  const placement = workspace.panes.map((pane) => {
    const rect = layout?.rects.get(pane.id) ?? null;
    const shown = solo ? pane.id === activePaneId : rect !== null;
    return { pane, rect: solo ? (soloRect === UNIT_RECT ? null : soloRect) : rect, shown, focused: pane.id === activePaneId };
  });
  // Tab content in a stable order: moving a tab between panes changes only its placement.
  const tabs = placement
    .flatMap((entry) => {
      const selected = entry.pane.activeTabId ?? entry.pane.tabs[entry.pane.tabs.length - 1]?.id ?? null;
      return entry.pane.tabs.map((tab) => ({ ...entry, tab, selected: tab.id === selected }));
    })
    .sort((left, right) => (left.tab.id < right.tab.id ? -1 : left.tab.id > right.tab.id ? 1 : 0));
  const defaultStrip = defaultStripHeight();
  const stripHeight = (pane: Pane): number =>
    paneShowsTabStrip(workspace, pane) ? strips[pane.id] ?? defaultStrip : 0;
  const shownOrder = solo ? [activePaneId] : tree ? paneIdsInOrder(tree) : [];

  // Panes render chrome first and all tab content after it, keyed by tab id, so DOM order is not
  // reading order. Tab and Shift+Tab therefore walk the panes in on-screen order: each pane's strip,
  // then its selected tab panel, then the next pane. Keys a panel already handled (a terminal or an
  // editor indenting) are left alone.
  const onKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    if (event.key !== "Tab" || event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey) return;
    const box = boxRef.current;
    const target = event.target as HTMLElement;
    if (!box || target.closest(".xterm")) return;
    const order = shownOrder.flatMap((paneId) => {
      const chrome = box.querySelector<HTMLElement>(`[data-pane-id="${CSS.escape(paneId)}"]`);
      const content = box.querySelector<HTMLElement>(
        `[data-tab-content][data-content-pane="${CSS.escape(paneId)}"]:not(.hidden)`,
      );
      const panel = content?.querySelector<HTMLElement>("[role='tabpanel']") ?? null;
      const inPanel = panel ? focusables(panel) : [];
      return [...(chrome ? focusables(chrome) : []), ...(inPanel.length > 0 ? inPanel : panel ? [panel] : [])];
    });
    const index = order.indexOf(target);
    if (index < 0) return;
    const next = order[index + (event.shiftKey ? -1 : 1)] ?? outsideFocusable(box, event.shiftKey ? "before" : "after");
    if (!next) return;
    event.preventDefault();
    next.focus();
  };

  return (
    <div
      ref={boxRef}
      className="nx-split-view relative h-full min-h-0"
      data-zoomed-pane={zoomedPaneId ?? undefined}
      onKeyDown={onKeyDown}
    >
      {placement.map(({ pane, rect, shown, focused }) => (
        <div
          key={pane.id}
          data-pane-id={pane.id}
          className={shown ? "absolute flex min-h-0 min-w-0 flex-col" : "hidden"}
          style={shown ? (rect ? paneStyle(rect) : { inset: 0 }) : undefined}
        >
          {renderPane(pane, { shown, focused }, stripRef(pane.id))}
        </div>
      ))}
      {tabs.map(({ pane, tab, rect, shown, selected }) => {
        const visible = shown && selected;
        return (
          <div
            key={tab.id}
            data-tab-content={tab.id}
            data-content-pane={pane.id}
            className={visible ? "absolute flex min-h-0 min-w-0 flex-col" : "hidden"}
            style={visible ? tabContentStyle(rect, stripHeight(pane)) : undefined}
            onMouseDown={() => {
              if (pane.id !== activePaneId) onActivatePane(pane.id);
            }}
          >
            {renderTab(pane, tab, visible)}
          </div>
        );
      })}
      {handles.map((handle) => (
        <SplitHandle key={handle.id} handle={handle} boxRef={boxRef} onRatio={onRatio} />
      ))}
      {gutters.map((gutter) => (
        // Not a control: controls stay clear of a hinge, and moving this divider would change the saved ratio.
        <div
          key={gutter.id}
          aria-hidden="true"
          data-hinge-split={gutter.id}
          className={`nx-hinge-gutter ${gutter.dir === "row" ? "is-row" : "is-col"}`}
          style={{ position: "absolute", ...gutterStyle(gutter) }}
        />
      ))}
      {onTabDrop && (
        <TabDropLayer
          panes={placement
            .filter((entry) => entry.shown)
            .map((entry) => ({ paneId: entry.pane.id, style: tabContentStyle(entry.rect, stripHeight(entry.pane)) }))}
          edges={!singlePane}
          onTabDrop={onTabDrop}
        />
      )}
    </div>
  );
}

function SplitHandle({
  handle,
  boxRef,
  onRatio,
}: {
  handle: SplitHandleLayout;
  boxRef: RefObject<HTMLDivElement | null>;
  onRatio: (splitId: string, ratio: number) => void;
}) {
  const dragging = useRef(false);
  const [active, setActive] = useState(false);
  const currentRatio = clampSplitRatio(handle.ratio);
  const ratioRef = useRef(currentRatio);
  ratioRef.current = currentRatio;
  const latest = useRef({ handle, onRatio });
  latest.current = { handle, onRatio };
  const framesRef = useRef<FrameCoalescer<number> | null>(null);
  if (!framesRef.current) {
    framesRef.current = createFrameCoalescer<number>((next) => latest.current.onRatio(latest.current.handle.id, next));
  }

  useEffect(() => () => framesRef.current?.cancel(), []);

  const row = handle.dir === "row";
  const measure = (clientX: number, clientY: number) => {
    const box = boxRef.current?.getBoundingClientRect();
    if (!box) return ratioRef.current;
    const { rect } = latest.current.handle;
    // The split's own area in pixels; the pointer's share of it is the new ratio.
    return row
      ? splitRatioAt(clientX, { top: box.left + rect.x * box.width, height: rect.width * box.width }, ratioRef.current)
      : splitRatioAt(clientY, { top: box.top + rect.y * box.height, height: rect.height * box.height }, ratioRef.current);
  };
  const finish = (point?: { clientX: number; clientY: number }) => {
    if (!dragging.current) return;
    dragging.current = false;
    setActive(false);
    if (point === undefined) framesRef.current?.flush();
    else framesRef.current?.flush(measure(point.clientX, point.clientY));
    window.dispatchEvent(new Event(RESIZE_END_EVENT));
  };
  const share = Math.round(currentRatio * 100);
  const first = row ? t("Left column") : t("Top");

  return (
    <div
      role="separator"
      tabIndex={0}
      aria-orientation={row ? "vertical" : "horizontal"}
      aria-label={row ? t("Resize left and right panes") : t("Resize top and bottom panes")}
      aria-valuemin={15}
      aria-valuemax={85}
      aria-valuenow={share}
      aria-valuetext={`${first} ${share}%`}
      data-split-id={handle.id}
      className={`nx-split-handle ${row ? "is-row" : "is-col"} ${active ? "is-dragging" : ""}`}
      style={{ position: "absolute", ...handleStyle(handle) }}
      title={row
        ? t("Drag to resize the left and right ratio (double-click or Enter to reset, arrow keys to fine-tune)")
        : t("Drag to resize the top and bottom ratio (double-click or Enter to reset, arrow keys to fine-tune)")}
      onPointerDown={(event) => {
        if (event.button !== 0) return;
        event.preventDefault();
        event.currentTarget.setPointerCapture(event.pointerId);
        dragging.current = true;
        setActive(true);
      }}
      onPointerMove={(event) => {
        if (dragging.current) framesRef.current?.schedule(measure(event.clientX, event.clientY));
      }}
      onPointerUp={(event) => {
        finish({ clientX: event.clientX, clientY: event.clientY });
        if (event.currentTarget.hasPointerCapture(event.pointerId)) {
          event.currentTarget.releasePointerCapture(event.pointerId);
        }
      }}
      onPointerCancel={() => finish()}
      onLostPointerCapture={() => finish()}
      onDoubleClick={() => {
        framesRef.current?.cancel();
        latest.current.onRatio(handle.id, 0.5);
      }}
      onKeyDown={(event) => {
        const next = splitRatioForKey(ratioRef.current, event.key, event.shiftKey, handle.dir);
        if (next === null) return;
        event.preventDefault();
        latest.current.onRatio(handle.id, next);
      }}
    >
      <span className="nx-split-grip" />
    </div>
  );
}
