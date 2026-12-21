import { useSyncExternalStore } from "react";

// A tab drag carries the tab id under this type. The source is also kept in this module: a drag that
// started in another window has the type but no source here, so it is ignored (same-window drags only).
export const TAB_DRAG_MIME = "application/x-nexterm-tab";

export interface TabDragSource {
  tabId: string;
  paneId: string;
  /** Tabs in the source pane when the drag started; a pane never gives up its only tab to its own edge. */
  paneTabCount: number;
}

// The drag must not outlive its gesture: a stale source keeps its tab greyed out, and for pane tabs keeps the
// drop targets over every pane (blocking terminal mouse input) and would accept another window's drag. Besides
// the source's own dragend, the drag ends on any dragend or drop reaching the window (bubble phase, after the
// app's handlers ran), on window blur, and on the first mouse or pointer event: none fire during a native drag,
// so one arriving means the drag is over, for example after its source was removed or moved mid-drag and
// the webview never delivered its dragend. Escape cancels the drag: native drags usually swallow keys and end
// with dragend themselves; this covers webviews that deliver the key, so a later drop is ignored.
const WINDOW_ENDS = ["dragend", "drop", "blur"] as const;
const POINTER_ENDS = ["pointerdown", "mousedown", "mousemove"] as const;

export interface DragSession<T> {
  begin(next: T): void;
  end(): void;
  current(): T | null;
  subscribe(listener: () => void): () => void;
}

/** A same-window drag whose state ends with the gesture, however the webview reports its end. */
export function createDragSession<T>(): DragSession<T> {
  let source: T | null = null;
  let fallbackTimer: ReturnType<typeof setTimeout> | null = null;
  const listeners = new Set<() => void>();

  const emit = () => {
    for (const listener of listeners) listener();
  };
  const end = () => {
    detach();
    if (source === null) return;
    source = null;
    emit();
  };
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.key === "Escape") end();
  };
  const onEnd = () => end();

  function detach(): void {
    if (fallbackTimer !== null) clearTimeout(fallbackTimer);
    fallbackTimer = null;
    if (typeof window === "undefined") return;
    window.removeEventListener("keydown", onKeyDown, true);
    for (const type of WINDOW_ENDS) window.removeEventListener(type, onEnd);
    for (const type of POINTER_ENDS) window.removeEventListener(type, onEnd, true);
  }

  const current = () => source;
  const subscribe = (listener: () => void) => {
    listeners.add(listener);
    return () => {
      listeners.delete(listener);
    };
  };

  return {
    begin(next: T) {
      detach();
      source = next;
      if (typeof window !== "undefined") {
        window.addEventListener("keydown", onKeyDown, true);
        for (const type of WINDOW_ENDS) window.addEventListener(type, onEnd);
        // Armed a tick later so pointer events of the gesture that started the drag do not end it.
        fallbackTimer = setTimeout(() => {
          fallbackTimer = null;
          if (source === null) return;
          for (const type of POINTER_ENDS) window.addEventListener(type, onEnd, true);
        }, 0);
      }
      emit();
    },
    end,
    current,
    subscribe,
  };
}

export function useDragSession<T>(session: DragSession<T>): T | null {
  return useSyncExternalStore(session.subscribe, session.current, () => null);
}

const tabDrag = createDragSession<TabDragSource>();

export function beginTabDrag(next: TabDragSource): void {
  tabDrag.begin(next);
}

export function endTabDrag(): void {
  tabDrag.end();
}

export function currentTabDrag(): TabDragSource | null {
  return tabDrag.current();
}

/** The active same-window tab drag carried by `transfer`, if any. */
export function tabDragFrom(transfer: DataTransfer | null): TabDragSource | null {
  const source = tabDrag.current();
  if (!source || !transfer) return null;
  return Array.from(transfer.types ?? []).includes(TAB_DRAG_MIME) ? source : null;
}

export function useTabDrag(): TabDragSource | null {
  return useDragSession(tabDrag);
}
