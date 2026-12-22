/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { flush, mount, type MountedView } from "../features/reactTestUtils";
import { installCompiledCSS } from "../lib/cssom";

const native = vi.hoisted(() => ({ handlers: new Map<string, (payload: unknown) => void>() }));

vi.mock("../../ipc/env", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/env")>()),
  DESKTOP: true,
  WEB: false,
}));
vi.mock("../../ipc/wails", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/wails")>()),
  listenWailsEvent: vi.fn((event: string, handler: (payload: unknown) => void) => {
    native.handlers.set(event, handler);
    return Promise.resolve(() => void native.handlers.delete(event));
  }),
}));

import {
  applyNativeFold,
  foldPosture,
  installFoldPosture,
  NATIVE_FOLD_EVENT,
  parseFoldPosture,
  postureFromSegments,
  type FoldPosture,
} from "../../app/foldPosture";
import { hingeBand, layoutSplitTree } from "../../app/workspace/foldLayout";
import { SplitView, splitHandles } from "../../app/workspace/SplitView";
import { paneRects, type SplitNode } from "../../app/splitTree";
import type { Workspace } from "../../app/store";

const leaf = (paneId: string): SplitNode => ({ type: "leaf", id: `leaf-${paneId}`, paneId });
const split = (dir: "row" | "col", ratio: number, a: SplitNode, b: SplitNode, id = "root"): SplitNode => ({
  type: "split", id, dir, ratio, a, b,
});
const book = (start: number, end = start): FoldPosture => ({
  orientation: "vertical", occluding: end > start, start, end,
});
const tabletop = (start: number, end = start): FoldPosture => ({ ...book(start, end), orientation: "horizontal" });
const wire = (posture: FoldPosture) => ({ separating: true, ...posture });

let uninstall: (() => void) | null = null;
let view: MountedView | null = null;
const root = document.documentElement;

beforeEach(() => {
  Object.defineProperty(window, "innerWidth", { configurable: true, value: 840 });
  Object.defineProperty(window, "innerHeight", { configurable: true, value: 720 });
});

afterEach(() => {
  view?.unmount();
  view = null;
  uninstall?.();
  uninstall = null;
  delete (window as { wails?: unknown }).wails;
  delete (window as { viewport?: unknown }).viewport;
  native.handlers.clear();
});

describe("fold posture payloads", () => {
  it("reads an object or JSON text", () => {
    expect(parseFoldPosture(wire(book(420)))).toEqual(book(420));
    expect(parseFoldPosture(JSON.stringify(wire(tabletop(350, 370))))).toEqual(tabletop(350, 370));
    expect(parseFoldPosture({ separating: false })).toBeNull();
  });

  it("rejects what it cannot place", () => {
    for (const payload of [
      null,
      "",
      "not json",
      {},
      { separating: true },
      { ...wire(book(420)), orientation: "diagonal" },
      { ...wire(book(420)), start: "420" },
      { ...wire(book(420)), end: 10 },
      { ...wire(book(420)), start: Number.NaN },
    ]) expect(parseFoldPosture(payload)).toBeUndefined();
  });

  it("reads side-by-side segments as a vertical hinge and stacked ones as a horizontal hinge", () => {
    const area = (left: number, top: number, right: number, bottom: number) => ({ left, top, right, bottom });
    expect(postureFromSegments([area(0, 0, 400, 720), area(440, 0, 840, 720)])).toEqual(book(400, 440));
    expect(postureFromSegments([area(0, 0, 840, 360), area(0, 360, 840, 720)])).toEqual(tabletop(360));
    expect(postureFromSegments([area(0, 0, 840, 720)])).toBeNull();
    expect(postureFromSegments(undefined)).toBeNull();
  });
});

describe("fold posture sources", () => {
  it("publishes the hinge and clears it on a flat screen", async () => {
    uninstall = installFoldPosture();
    await flush();
    expect(root.dataset.nxFold).toBeUndefined();
    native.handlers.get(NATIVE_FOLD_EVENT)?.(wire(book(400, 420)));
    expect(root.dataset.nxFold).toBe("vertical");
    expect(root.dataset.nxFoldSide).toBe("end");
    expect(root.style.getPropertyValue("--nx-fold-pad")).toBe("420px");
    native.handlers.get(NATIVE_FOLD_EVENT)?.("unreadable");
    expect(foldPosture()).toEqual(book(400, 420));
    native.handlers.get(NATIVE_FOLD_EVENT)?.({ separating: false });
    expect(foldPosture()).toBeNull();
    expect(root.dataset.nxFold).toBeUndefined();
    expect(root.style.getPropertyValue("--nx-fold-pad")).toBe("");
  });

  it("picks up a report sent before the page listened", async () => {
    (window as { wails?: unknown }).wails = { foldPosture: () => Promise.resolve(JSON.stringify(wire(tabletop(360)))) };
    uninstall = installFoldPosture();
    await flush();
    expect(foldPosture()).toEqual(tabletop(360));
    expect(root.dataset.nxFoldSide).toBe("start");
  });

  it("picks up the report the iOS app left before the page listened", async () => {
    vi.stubGlobal("__nextermFold", { separating: true, orientation: "vertical", occluding: false, start: 455.5, end: 495.5 });
    const stop = installFoldPosture();
    await flush();
    expect(foldPosture()).toEqual({ orientation: "vertical", occluding: false, start: 455.5, end: 495.5 });
    stop();
    vi.unstubAllGlobals();
  });

  it("keeps a newer event over a late answer, and drops an answer after it was stopped", async () => {
    let answer!: (json: string) => void;
    (window as { wails?: unknown }).wails = { foldPosture: () => new Promise<string>((resolve) => { answer = resolve; }) };
    uninstall = installFoldPosture();
    await flush();
    native.handlers.get(NATIVE_FOLD_EVENT)?.(wire(book(400, 420)));
    answer(JSON.stringify(wire(tabletop(360))));
    await flush();
    expect(foldPosture()).toEqual(book(400, 420));

    uninstall();
    uninstall = installFoldPosture();
    await flush();
    uninstall();
    await flush();
    answer(JSON.stringify(wire(tabletop(360))));
    await flush();
    expect(foldPosture()).toBeNull();
  });

  it("uses viewport segments only until the native host reports", async () => {
    (window as { viewport?: unknown }).viewport = {
      segments: [{ left: 0, top: 0, right: 420, bottom: 720 }, { left: 420, top: 0, right: 840, bottom: 720 }],
    };
    uninstall = installFoldPosture();
    expect(foldPosture()).toEqual(book(420));
    await flush();
    applyNativeFold({ separating: false });
    window.dispatchEvent(new Event("resize"));
    expect(foldPosture()).toBeNull();
  });
});

describe("hinge layout", () => {
  const box = { left: 0, top: 0, width: 840, height: 720 };
  const pair = split("row", 0.3, leaf("a"), leaf("b"));

  it("matches the plain layout without a hinge", () => {
    const tree = split("row", 0.3, leaf("a"), split("col", 0.6, leaf("b"), leaf("c"), "inner"));
    const layout = layoutSplitTree(tree, null);
    expect([...layout.rects]).toEqual(paneRects(tree).map((entry) => [entry.paneId, entry.rect]));
    expect(layout.handles).toEqual(splitHandles(tree));
    expect(layout.gutters).toEqual([]);
  });

  it("accounts for a docked sidebar before the workspace", () => {
    const band = hingeBand(book(420), { ...box, left: 240, width: 600 })!;
    expect(band.start).toBeCloseTo(0.3);
    const layout = layoutSplitTree(pair, band);
    expect(layout.rects.get("a")!.width).toBeCloseTo(0.3);
    expect(layout.gutters.map((gutter) => gutter.id)).toEqual(["root"]);
  });

  it("leaves the hinge itself free when it hides content", () => {
    const layout = layoutSplitTree(pair, hingeBand(book(400, 440), box));
    const [a, b] = [layout.rects.get("a")!, layout.rects.get("b")!];
    expect((a.x + a.width) * 840).toBeCloseTo(400);
    expect(b.x * 840).toBeCloseTo(440);
    expect((b.x + b.width) * 840).toBeCloseTo(840);
    expect(layout.handles).toEqual([]);
  });

  it("aligns a top/bottom split to a horizontal hinge and leaves side-by-side panes alone", () => {
    const band = hingeBand(tabletop(360), box);
    expect(layoutSplitTree(split("col", 0.7, leaf("a"), leaf("b")), band).rects.get("a")!.height).toBeCloseTo(0.5);
    expect(layoutSplitTree(pair, band)).toEqual(layoutSplitTree(pair, null));
  });

  it("keeps the saved ratio when a side would be too small", () => {
    const band = hingeBand(book(420), { ...box, left: 300, width: 540 });
    expect(layoutSplitTree(pair, band)).toEqual(layoutSplitTree(pair, null));
  });

  it("moves panes out from under an occluding hinge that no divider can cover", () => {
    const stacked = split("col", 0.5, leaf("a"), leaf("b"));
    const layout = layoutSplitTree(stacked, hingeBand(book(400, 420), box));
    for (const id of ["a", "b"]) expect(layout.rects.get(id)!.x * 840).toBeCloseTo(420);
    expect(layoutSplitTree(stacked, hingeBand(book(420), box))).toEqual(layoutSplitTree(stacked, null));
  });

  it("ignores a hinge outside the workspace", () => {
    expect(hingeBand(book(200), { ...box, left: 240, width: 600 })).toBeNull();
    expect(hingeBand(book(420), { ...box, width: 0 })).toBeNull();
    expect(hingeBand(null, box)).toBeNull();
  });
});

describe("SplitView on a foldable", () => {
  const onRatio = vi.fn();

  function render(paneIds: string[], layoutTree?: SplitNode): HTMLElement {
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 840, 720));
    const workspace: Workspace = {
      id: "ws", kind: "session", title: "prod", assetKind: "ssh", closable: true, activePaneId: "a", layoutTree,
      panes: paneIds.map((id) => ({ id, tabs: [], activeTabId: "" })),
    };
    view = mount(createElement(SplitView, {
      workspace, singlePane: false, onRatio, onActivatePane: vi.fn(),
      renderPane: (pane) => createElement("div", null, pane.id),
      renderTab: () => null,
    }));
    return view.container;
  }
  const pane = (id: string) => view!.container.querySelector<HTMLElement>(`[data-pane-id="${id}"]`)!;

  afterEach(() => {
    act(() => applyNativeFold({ separating: false }));
    vi.restoreAllMocks();
    onRatio.mockReset();
  });

  it("puts the divider on the hinge and restores the saved ratio when flat", () => {
    const container = render(["a", "b"], split("row", 0.25, leaf("a"), leaf("b")));
    const flat = container.innerHTML;
    expect(pane("a").style.width).toContain("25%");
    act(() => applyNativeFold(wire(book(420))));
    expect(pane("a").style.width).toContain("50%");
    expect(container.querySelector('[data-hinge-split="root"]')).not.toBeNull();
    expect(container.querySelector('[role="separator"]')).toBeNull();
    act(() => applyNativeFold({ separating: false }));
    expect(container.innerHTML).toBe(flat);
    expect(onRatio).not.toHaveBeenCalled();
  });

  it("keeps a single pane full width unless the hinge hides part of it", () => {
    render(["a"]);
    act(() => applyNativeFold(wire(book(420))));
    const width = () => pane("a").style.width;
    const full = width();
    act(() => applyNativeFold({ separating: false }));
    expect(width()).toBe(full);
    act(() => applyNativeFold(wire(book(420, 462))));
    expect(width()).toContain("50%");
  });
});

describe("fold styles", () => {
  it("overrides the overlay padding of the app stylesheet", async () => {
    const sheets = [await installCompiledCSS("src/styles.css"), await installCompiledCSS("src/app/foldPosture.css")];
    const overlay = document.createElement("div");
    overlay.className = "nx-overlay";
    document.body.append(overlay);
    const vars = { "--nx-overlay-gap": "24px", "--nx-safe-right": "0px", "--nx-fold-pad": "440px" };
    for (const [name, value] of Object.entries(vars)) overlay.style.setProperty(name, value);
    const padding = () => getComputedStyle(overlay).paddingRight;
    expect(padding()).toBe("24px");
    root.dataset.nxFold = "vertical";
    root.dataset.nxFoldSide = "start";
    expect(padding()).toBe("464px");
    delete root.dataset.nxFold;
    delete root.dataset.nxFoldSide;
    expect(padding()).toBe("24px");
    overlay.remove();
    for (const sheet of sheets) sheet.remove();
  });
});
