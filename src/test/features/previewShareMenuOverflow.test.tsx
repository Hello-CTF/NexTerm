/** @vitest-environment jsdom */
// PreviewShareMenu inside the terminal toolbar: the overflow menu opens the panel through openRequest, the standalone
// button is hidden on narrow panes, and the active-preview state is reported so the host can keep sharing visible.
import { act, createElement, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { flush } from "./reactTestUtils";
import { PreviewShareMenu } from "../../features/sharing/PreviewShareMenu";
import { setCsrfToken } from "../../ipc/authApi";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return { fetch: vi.fn() };
});

const TAB_ID = "tab-7";

function respond(payload: unknown) {
  return { ok: true, status: 200, text: async () => JSON.stringify(payload) };
}

let root: Root | null = null;
let container: HTMLDivElement | null = null;

async function render(props: Partial<ComponentProps<typeof PreviewShareMenu>>) {
  if (!container) {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  }
  await act(async () => {
    root!.render(createElement(PreviewShareMenu, { tabId: TAB_ID, sessionName: "prod", ...props }));
  });
  await flush();
}

beforeEach(() => {
  vi.clearAllMocks();
  setCsrfToken("csrf-1", "tag-1");
  vi.stubGlobal("fetch", mocks.fetch);
});

afterEach(async () => {
  await act(async () => root?.unmount());
  container?.remove();
  root = null;
  container = null;
  vi.unstubAllGlobals();
});

describe("PreviewShareMenu toolbar integration", () => {
  it("opens the panel when openRequest increases and ignores the initial value", async () => {
    mocks.fetch.mockImplementation(async () => respond({ links: [] }));
    await render({ openRequest: 3 });
    expect(container!.textContent).not.toContain("Create link");
    await render({ openRequest: 4 });
    expect(container!.textContent).toContain("Create link");
  });

  it("keeps the standalone button on desktop only and opens the panel as a dialog from the overflow menu", async () => {
    mocks.fetch.mockImplementation(async () => respond({ links: [] }));
    await render({ openRequest: 0 });
    const button = container!.querySelector("button[title='Create preview link']")!;
    expect(button.className).toContain("@max-[560px]:hidden");
    expect(button.getAttribute("aria-expanded")).toBe("false");
    await render({ openRequest: 1 });
    expect(container!.querySelector('[role="dialog"]')).not.toBeNull();
    expect(button.getAttribute("aria-expanded")).toBe("true");
  });

  it("reports whether an active preview exists", async () => {
    const onActiveChange = vi.fn();
    mocks.fetch.mockImplementation(async () =>
      respond({
        links: [{ id: "lnk-1", session_id: TAB_ID, created_at: 1, expires_at: Date.now() + 3_600_000 }],
      }),
    );
    await render({ onActiveChange });
    expect(onActiveChange).toHaveBeenLastCalledWith(true);
  });

  it("reports no active preview when the list is empty and does not load the list without a listener", async () => {
    const onActiveChange = vi.fn();
    mocks.fetch.mockImplementation(async () => respond({ links: [] }));
    await render({ onActiveChange });
    expect(onActiveChange).toHaveBeenLastCalledWith(false);
    mocks.fetch.mockClear();
    await act(async () => root?.unmount());
    container?.remove();
    root = null;
    container = null;
    await render({});
    expect(mocks.fetch).not.toHaveBeenCalled();
  });

  describe("panel placement", () => {
    // Rects in viewport coordinates by element; the panel lands where its inline left/top put it, offset by its
    // containing block (the pane where a container query applies layout containment).
    function layOut(rects: { pane: [number, number, number, number]; toolbar: [number, number, number, number]; trigger?: [number, number, number, number] }, origin = { x: 0, y: 0 }) {
      const toRect = ([left, top, width, height]: [number, number, number, number]) =>
        ({ left, top, width, height, right: left + width, bottom: top + height, x: left, y: top, toJSON: () => ({}) }) as DOMRect;
      vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
        if (this.classList.contains("nx-pane")) return toRect(rects.pane);
        if (this.classList.contains("nx-toolbar")) return toRect(rects.toolbar);
        if (this.getAttribute("title") === "Create preview link") return toRect(rects.trigger ?? [0, 0, 0, 0]);
        if (this.getAttribute("role") === "dialog") {
          const style = (this as HTMLElement).style;
          return toRect([origin.x + (Number.parseFloat(style.left) || 0), origin.y + (Number.parseFloat(style.top) || 0), 320, 200]);
        }
        return toRect([0, 0, 0, 0]);
      });
      vi.stubGlobal("innerWidth", 420);
      vi.stubGlobal("innerHeight", 860);
    }

    async function renderInPane(props: Partial<ComponentProps<typeof PreviewShareMenu>>) {
      container = document.createElement("div");
      container.className = "nx-pane";
      const toolbar = document.createElement("div");
      toolbar.className = "nx-toolbar";
      container.appendChild(toolbar);
      document.body.appendChild(container);
      root = createRoot(toolbar);
      await act(async () => {
        root!.render(createElement(PreviewShareMenu, { tabId: TAB_ID, sessionName: "prod", ...props }));
      });
      await flush();
    }

    afterEach(() => vi.restoreAllMocks());

    it("spans a narrow pane under the toolbar when the button is hidden, wherever its containing block is", async () => {
      mocks.fetch.mockImplementation(async () => respond({ links: [] }));
      layOut({ pane: [0, 40, 420, 800], toolbar: [0, 40, 420, 38] }, { x: 0, y: 40 });
      await renderInPane({ openRequest: 0 });
      await act(async () => {
        root!.render(createElement(PreviewShareMenu, { tabId: TAB_ID, sessionName: "prod", openRequest: 1 }));
      });
      await flush();
      const panel = container!.querySelector<HTMLElement>('[role="dialog"]')!;
      expect(panel.className).toContain("fixed");
      const landed = panel.getBoundingClientRect();
      expect(landed.left).toBe(12);
      expect(landed.top).toBe(40 + 38 + 4);
      expect(panel.style.width).toBe("396px");
      expect(Number.parseFloat(panel.style.maxHeight)).toBe(448);
    });

    it("opens under the button on a wide pane and shifts left only to stay inside it", async () => {
      mocks.fetch.mockImplementation(async () => respond({ links: [] }));
      layOut({ pane: [0, 0, 1400, 860], toolbar: [0, 0, 1400, 38], trigger: [1300, 6, 80, 26] });
      vi.stubGlobal("innerWidth", 1400);
      await renderInPane({});
      await act(async () => container!.querySelector<HTMLButtonElement>("button[title='Create preview link']")!.click());
      await flush();
      const panel = container!.querySelector<HTMLElement>('[role="dialog"]')!;
      expect(panel.style.left).toBe(`${1400 - 12 - 320}px`);
      expect(panel.style.top).toBe(`${6 + 26 + 4}px`);
      expect(panel.style.width).toBe("320px");
    });
  });
});
