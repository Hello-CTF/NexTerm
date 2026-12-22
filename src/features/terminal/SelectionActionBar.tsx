import { useLayoutEffect, useRef, useState, type MouseEvent as ReactMouseEvent } from "react";
import { IconCheck, IconCopy, IconInsert, IconMore, IconSparkles } from "../../ui/icons";
import "./selectionActionBar.css";
import { t } from "../../i18n";

const COARSE_POINTER_QUERY = "(pointer: coarse)";
const VIEWPORT_MARGIN_PX = 8;
const GAP_PX = 12;
// Room for the selection handles, which stand above the first row and hang below the last one.
const HANDLE_GAP_PX = 30;

// Platform detection deliberately does not import platform.ts: several terminal tests partially mock platform without exporting isCoarsePointer.
export function isCoarsePointerDevice(): boolean {
  return (
    typeof window !== "undefined" &&
    typeof window.matchMedia === "function" &&
    window.matchMedia(COARSE_POINTER_QUERY).matches
  );
}

export interface SelectionActionBarProps {
  /** The middle of what the actions apply to; the bar stands above top, or below bottom when there is no room. */
  x: number;
  y: number;
  bottom?: number;
  /** Selection handles are shown, so the bar keeps clear of them. */
  handles?: boolean;
  /** Absent without a selection (a long press on empty space). */
  onCopy?: () => void;
  onPaste: () => void;
  onSelectAll?: () => void;
  onAskAi?: () => void;
  /** Opens the full terminal menu at the given point. */
  onMore?: (x: number, y: number) => void;
}

// Pressing a button keeps the focus, and with it the soft keyboard, where it is.
const keepFocus = (event: { preventDefault: () => void }) => event.preventDefault();

export function SelectionActionBar({ x, y, bottom = y, handles = false, onCopy, onPaste, onSelectAll, onAskAi, onMore }: SelectionActionBarProps) {
  const ref = useRef<HTMLDivElement>(null);
  const [size, setSize] = useState({ width: 0, height: 0 });
  // The width follows the language and the actions offered.
  const actions = [onCopy, onSelectAll, onAskAi, onMore].map(Boolean).join();
  useLayoutEffect(() => {
    const element = ref.current;
    if (!element) return;
    const { offsetWidth: width, offsetHeight: height } = element;
    setSize((last) => (last.width === width && last.height === height ? last : { width, height }));
  }, [actions]);
  const half = (size.width || 224) / 2;
  const height = size.height || 40;
  const minLeft = half + VIEWPORT_MARGIN_PX;
  const maxLeft = Math.max(minLeft, window.innerWidth - half - VIEWPORT_MARGIN_PX);
  const left = Math.min(Math.max(x, minLeft), maxLeft);
  const gap = handles ? HANDLE_GAP_PX : GAP_PX;
  const viewportHeight = window.visualViewport?.height ?? window.innerHeight;
  let top = y - gap - height;
  if (top < VIEWPORT_MARGIN_PX) {
    top = bottom + gap;
    // A selection as tall as the screen leaves room on neither side: the bar lies over its middle.
    if (top + height > viewportHeight - VIEWPORT_MARGIN_PX) top = Math.max(VIEWPORT_MARGIN_PX, (viewportHeight - height) / 2);
  }
  const stopContextMenu = (event: ReactMouseEvent) => event.stopPropagation();
  return (
    <div
      ref={ref}
      role="toolbar"
      aria-label={t("Selection actions")}
      className="nx-selection-bar"
      style={{ left, top, transform: "translateX(-50%)" }}
      onContextMenu={stopContextMenu}
      onPointerDown={keepFocus}
      onMouseDown={keepFocus}
    >
      {onCopy && (
        <button type="button" onClick={onCopy}>
          <IconCopy size={13} />
          {t("Copy")}
        </button>
      )}
      <button type="button" onClick={onPaste}>
        <IconInsert size={13} />
        {t("Paste")}
      </button>
      {onSelectAll && (
        <button type="button" onClick={onSelectAll}>
          <IconCheck size={13} />
          {t("Select all")}
        </button>
      )}
      {onAskAi && (
        <button type="button" onClick={onAskAi}>
          <IconSparkles size={13} />
          {t("Ask AI")}
        </button>
      )}
      {onMore && (
        <button
          type="button"
          aria-label={t("More")}
          aria-haspopup="menu"
          onClick={(event) => {
            const rect = event.currentTarget.getBoundingClientRect();
            onMore(rect.left, rect.bottom);
          }}
        >
          <IconMore size={15} />
        </button>
      )}
    </div>
  );
}
