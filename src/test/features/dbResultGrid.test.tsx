/** @vitest-environment jsdom */

import { act, createElement, useEffect, useRef, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { stubCoarsePointer } from "../lib/coarsePointer";
import { click, flush, mount, type MountedView } from "./reactTestUtils";
import type { QueryResult } from "../../ipc/commands";
import { ResultGrid } from "../../features/db/ResultGrid";
import { csvField, csvValue } from "../../ui/csv";

const ROW = 33;
const VIEW = 330;
let mounted: MountedView | undefined;

beforeEach(() => {
  // jsdom has no layout: the box that scrolls is 330px high, a row 33px.
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(VIEW);
  vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockReturnValue(800);
  vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(VIEW);
  vi.spyOn(Element.prototype, "clientWidth", "get").mockReturnValue(800);
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(() => new DOMRect(0, 0, 800, ROW));
});
afterEach(() => {
  document.getSelection()?.removeAllRanges();
  mounted?.unmount();
  mounted = undefined;
  vi.unstubAllGlobals();
});

function result(count: number, columns = ["id", "id", "note"]): QueryResult {
  return {
    columns,
    rows: Array.from({ length: count }, (_, index) => columns.map((_, column) => (column === 2 ? null : `r${index}c${column}`))),
    rowsAffected: 0,
    durationMs: 1,
    truncated: false,
    error: null,
  };
}

function Host({ data }: { data: QueryResult }) {
  // As in the SQL panel, the box is there before the first result.
  const ref = useRef<HTMLDivElement>(null);
  const [ready, setReady] = useState(false);
  useEffect(() => setReady(true), []);
  return createElement("div", { ref, id: "box" }, ready && createElement(ResultGrid, { result: data, scrollRef: ref }));
}

const show = (data: QueryResult) => { mounted = mount(createElement(Host, { data })); };
const rows = () => [...document.querySelectorAll<HTMLElement>("tr[data-index]")].map((row) => Number(row.dataset.index));
const gaps = () => [...document.querySelectorAll<HTMLElement>(".nx-db-gap")].reduce((sum, cell) => sum + parseFloat(cell.style.height), 0);

async function scrollTo(top: number): Promise<void> {
  const box = document.getElementById("box")!;
  await act(async () => {
    box.scrollTop = top;
    box.dispatchEvent(new Event("scroll"));
  });
  await flush();
}

describe("ResultGrid", () => {
  it("draws only the rows in view and keeps the height of all", async () => {
    show(result(5000));
    await flush();
    expect(rows()[0]).toBe(0);
    expect(rows().length).toBeLessThan(80);
    expect(gaps() + rows().length * ROW).toBe(5000 * ROW);
    await scrollTo(2500 * ROW);
    expect(rows()).toContain(2500);
    expect(rows()).not.toContain(0);
    expect(gaps() + rows().length * ROW).toBe(5000 * ROW);
  });

  it("tells screen readers the whole size and the place of each row", async () => {
    show(result(5000));
    await scrollTo(2500 * ROW);
    expect(document.querySelector("table")!.getAttribute("aria-rowcount")).toBe("5001");
    expect(document.querySelector('tr[data-index="2500"]')!.getAttribute("aria-rowindex")).toBe("2502");
  });

  it("shows a small result completely", () => {
    show(result(100));
    expect(rows()).toHaveLength(100);
    expect(document.querySelector(".nx-db-gap")).toBeNull();
  });

  it("shows two columns with the same name without colliding keys", () => {
    const error = vi.spyOn(console, "error").mockImplementation(() => undefined);
    show(result(2));
    expect([...document.querySelectorAll("th")].map((cell) => cell.textContent)).toEqual(["id", "id", "note"]);
    expect(error).not.toHaveBeenCalled();
  });

  it("sizes the columns by the longest value of all rows, also of those out of view", () => {
    const data = result(5000, ["name", "city"]);
    data.rows[4321] = ["a value far below the view", "東京都千代田区丸の内"];
    show(data);
    const sizers = [...document.querySelectorAll<HTMLElement>(".nx-db-sizer")].map((element) => element.dataset.text);
    expect(sizers).toEqual(["a value far below the view", "東京都千代田区丸の内"]);
  });

  it("keeps the selected rows in the page while they scroll out of view", async () => {
    show(result(5000));
    await flush();
    const cell = (index: number) => document.querySelector(`tr[data-index="${index}"] td`)!.firstChild!;
    const select = async (from: Node, to: Node) => {
      await act(async () => {
        document.getSelection()!.setBaseAndExtent(from, 0, to, 1);
        document.dispatchEvent(new Event("selectionchange"));
      });
    };
    await select(cell(3), cell(6));
    await scrollTo(1000 * ROW);
    expect(rows().slice(0, 4)).toEqual([3, 4, 5, 6]);
    expect(gaps() + rows().length * ROW).toBe(5000 * ROW);
    await select(cell(3), cell(1000));
    expect(rows().filter((index) => index >= 3 && index <= 1000)).toHaveLength(998);
    await act(async () => {
      document.getSelection()!.removeAllRanges();
      document.dispatchEvent(new Event("selectionchange"));
    });
    expect(rows()).not.toContain(3);
  });

  it("opens one shortened cell at a time under a finger", () => {
    stubCoarsePointer();
    show(result(3));
    const cell = (text: string) => document.querySelector(`td[title="${text}"]`)!;
    click(cell("r0c0"));
    expect(cell("r0c0").classList.contains("truncate")).toBe(false);
    click(cell("r1c1"));
    expect(cell("r0c0").classList.contains("truncate")).toBe(true);
    expect(cell("r1c1").classList.contains("truncate")).toBe(false);
  });
});

describe("CSV fields", () => {
  it("quotes by RFC 4180", () => {
    expect(csvField("id")).toBe("id");
    expect(csvField('a "b", c')).toBe('"a ""b"", c"');
    expect(csvField("two\nlines")).toBe('"two\nlines"');
    expect(csvValue("")).toBe('""');
  });

  it("disarms formulas but leaves signed numbers of a table alone", () => {
    expect(csvField("=1+1")).toBe("'=1+1");
    expect(csvValue("@SUM(A1)")).toBe('"\'@SUM(A1)"');
    expect(csvField("-2+3")).toBe("'-2+3");
    expect(csvValue("-2+3")).toBe('"\'-2+3"');
    expect(csvValue("-9223372036854775808")).toBe('"-9223372036854775808"');
    expect(csvValue("+1.5e-3")).toBe('"+1.5e-3"');
  });
});
