import { useCallback, useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { defaultRangeExtractor, useVirtualizer, type Range } from "@tanstack/react-virtual";
import type { QueryResult } from "../../ipc/commands";
import { useCoarsePointer } from "../../app/shell";

// Up to this many rows all are in the page; more rows are drawn as they scroll into view.
export const PLAIN_ROWS = 100;
// More characters than the widest column shows.
const SIZER_CHARS = 60;

type RowSpan = { from: number; to: number };

const cellText = (cell: unknown) => (cell === null ? "NULL" : String(cell));

// The text that needs the most room in each column. Wide characters (CJK) count about twice.
function widestTexts(result: QueryResult): string[] {
  return result.columns.map((_, column) => {
    let widest = "";
    let most = 0;
    for (const row of result.rows) {
      const text = cellText(row[column]);
      if (text.length * 2 <= most) continue;
      const start = text.slice(0, SIZER_CHARS);
      let units = 0;
      for (const char of start) units += char.charCodeAt(0) > 0x2e7f ? 1.7 : 1;
      if (units > most) {
        most = units;
        widest = start;
      }
    }
    return widest.replace(/\s+/g, " ");
  });
}

function rowOf(node: Node): number | null {
  const row = (node instanceof Element ? node : node.parentElement)?.closest<HTMLElement>("tr[data-index]");
  return row ? Number(row.dataset.index) : null;
}

// useSelectedRows gives the rows the text selection covers. They stay in the page, so that a selection made while
// scrolling is copied completely.
function useSelectedRows(body: RefObject<HTMLElement | null>, count: number, enabled: boolean): RowSpan | null {
  const [span, setSpan] = useState<RowSpan | null>(null);
  useEffect(() => {
    if (!enabled) return;
    const update = () => {
      const selection = document.getSelection();
      const range = selection && selection.rangeCount > 0 && !selection.isCollapsed ? selection.getRangeAt(0) : null;
      if (!range || !body.current || !range.intersectsNode(body.current)) {
        setSpan(null);
        return;
      }
      const inside = (node: Node) => (body.current?.contains(node) ? rowOf(node) : null);
      const from = inside(range.startContainer) ?? 0;
      const to = inside(range.endContainer) ?? count - 1;
      setSpan((old) => (old?.from === from && old.to === to ? old : { from, to }));
    };
    document.addEventListener("selectionchange", update);
    return () => document.removeEventListener("selectionchange", update);
  }, [body, count, enabled]);
  return enabled ? span : null;
}

/**
 * The rows of a query result. Rows outside the view are not in the page; aria-rowcount and aria-rowindex tell screen
 * readers the whole size. scrollRef is the box that scrolls the grid.
 */
export function ResultGrid({ result, scrollRef }: { result: QueryResult; scrollRef: RefObject<HTMLElement | null> }) {
  // A cell shows its beginning and the rest on hover; a finger opens it in place instead.
  const coarse = useCoarsePointer();
  const [openCell, setOpenCell] = useState<string | null>(null);
  const bodyRef = useRef<HTMLTableSectionElement>(null);
  const count = result.rows.length;
  const virtual = count > PLAIN_ROWS;
  const selected = useSelectedRows(bodyRef, count, virtual);
  const widest = useMemo(() => widestTexts(result), [result]);

  const rangeExtractor = useCallback((range: Range) => {
    const visible = defaultRangeExtractor(range);
    if (!selected) return visible;
    const rows = new Set(visible);
    for (let index = selected.from; index <= selected.to; index++) rows.add(index);
    return [...rows].sort((a, b) => a - b);
  }, [selected]);
  const virtualizer = useVirtualizer({
    count,
    enabled: virtual,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => 33,
    measureElement: (element) => element.getBoundingClientRect().height,
    overscan: 20,
    initialRect: { width: 800, height: 600 },
    rangeExtractor,
  });

  const row = (index: number) => (
    <tr key={index} data-index={index} aria-rowindex={index + 2} ref={virtual ? virtualizer.measureElement : undefined}>
      {result.rows[index].map((cell, column) => {
        const key = `${index}:${column}`;
        const open = coarse && openCell === key;
        return (
          <td
            key={column}
            className={`nx-mono max-w-0 ${open ? "whitespace-pre-wrap break-all" : "truncate"}`}
            title={cellText(cell)}
            onClick={coarse ? () => setOpenCell(open ? null : key) : undefined}
          >
            {cell === null ? <span className="text-neutral-500">NULL</span> : String(cell)}
          </td>
        );
      })}
    </tr>
  );
  const gap = (key: string, height: number) => (
    <tr key={key} aria-hidden="true">
      <td colSpan={result.columns.length} className="nx-db-gap" style={{ height }} />
    </tr>
  );

  const body = [];
  if (virtual) {
    let end = 0;
    for (const item of virtualizer.getVirtualItems()) {
      if (item.start > end) body.push(gap(`gap-${item.index}`, item.start - end));
      body.push(row(item.index));
      end = item.end;
    }
    const total = virtualizer.getTotalSize();
    if (total > end) body.push(gap("gap-end", total - end));
  } else {
    for (let index = 0; index < count; index++) body.push(row(index));
  }

  return (
    <table className="nx-table" aria-rowcount={count + 1}>
      <thead>
        <tr aria-rowindex={1}>
          {/* The name is no key: a join can return two columns called id. */}
          {result.columns.map((name, column) => (
            <th key={column}>
              {name}
              {/* The header alone sets the width of its column, for all rows and not only those in view. */}
              <span aria-hidden="true" className="nx-mono nx-db-sizer" data-text={widest[column]} />
            </th>
          ))}
        </tr>
      </thead>
      <tbody ref={bodyRef}>{body}</tbody>
    </table>
  );
}
