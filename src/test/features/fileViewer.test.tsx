/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { mount, waitForRendered as waitFor, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  read: vi.fn(),
  readRange: vi.fn(),
  openPdf: vi.fn(),
  showPdfText: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../ipc/commands", () => ({
  fsApi: { read: mocks.read, readRange: mocks.readRange },
  dbApi: {},
  sessionApi: {},
  vaultApi: {},
  terminalApi: {},
}));
vi.mock("../../features/files/pdfDocument", () => ({ openPdf: mocks.openPdf, showPdfText: mocks.showPdfText }));

import { FileViewer } from "../../features/files/FileViewer";
import { useUi } from "../../app/store";
import { beginFileEditorRename, finishFileEditorRename } from "../../features/files/editorGuards";

function encoded(bytes: number[]): { path: string; size: number; contentBase64: string } {
  return { path: "/p", size: bytes.length, contentBase64: btoa(String.fromCharCode(...bytes)) };
}

let mounted: MountedView | undefined;
let created: string[];
let revoked: string[];
const originalCreate = URL.createObjectURL;
const originalRevoke = URL.revokeObjectURL;

function view(path: string, onClose?: () => void): MountedView {
  return mount(createElement(FileViewer, { sessionId: "s", path, onClose }));
}

beforeEach(() => {
  created = [];
  revoked = [];
  URL.createObjectURL = vi.fn(() => {
    const url = `blob:test/${created.length}`;
    created.push(url);
    return url;
  });
  URL.revokeObjectURL = vi.fn((url: string) => void revoked.push(url));
  useUi.setState({ pushToast: mocks.toast });
  mocks.readRange.mockImplementation(() => Promise.resolve({ ...encoded([1]), size: 3 }));
  mocks.read.mockResolvedValue(encoded([1, 2, 3]));
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  URL.createObjectURL = originalCreate;
  URL.revokeObjectURL = originalRevoke;
});

describe("FileViewer", () => {
  it("shows an image from the bytes read off the host", async () => {
    mounted = view("/srv/logo.png");
    await waitFor(() => expect(mounted!.container.querySelector("img")).not.toBeNull());
    expect(mounted.container.querySelector("img")!.getAttribute("src")).toBe("blob:test/0");
    expect(mocks.read).toHaveBeenCalledWith("s", "/srv/logo.png", 3 + 1024);
  });

  it("does not read a file above the preview limit", async () => {
    mocks.readRange.mockResolvedValue({ ...encoded([1]), size: 64 * 1024 * 1024 });
    mounted = view("/srv/huge.png");
    await waitFor(() => expect(mounted!.container.textContent).toContain("preview limit"));
    expect(mocks.read).not.toHaveBeenCalled();
  });

  it("keeps the shown image when a reload finds the same bytes, and replaces it when they change", async () => {
    mounted = view("/srv/logo.png");
    await waitFor(() => expect(mounted!.container.querySelector("img")).not.toBeNull());
    const reload = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="Reload"]')!;
    act(() => reload.click());
    await waitFor(() => expect(mocks.read).toHaveBeenCalledTimes(2));
    expect(created).toHaveLength(1);

    mocks.read.mockResolvedValue(encoded([9, 9, 9]));
    act(() => reload.click());
    await waitFor(() => expect(created).toHaveLength(2));
    expect(revoked).toContain("blob:test/0");
    expect(mounted.container.querySelector("img")!.getAttribute("src")).toBe("blob:test/1");
  });

  it("keeps showing the file when a reload meets a pending rename", async () => {
    const onClose = vi.fn();
    mounted = view("/srv/logo.png", onClose);
    await waitFor(() => expect(mounted!.container.querySelector("img")).not.toBeNull());
    const token = beginFileEditorRename("s", "/srv/logo.png", "/srv/logo2.png", "file");
    expect(typeof token).toBe("number");
    try {
      act(() => mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="Reload"]')!.click());
      expect(onClose).not.toHaveBeenCalled();
      expect(mounted.container.querySelector("img")).not.toBeNull();
      expect(mocks.read).toHaveBeenCalledTimes(1);
    } finally {
      finishFileEditorRename(token as number, false);
    }
  });

  it("closes when the first load meets a pending rename", async () => {
    const onClose = vi.fn();
    const token = beginFileEditorRename("s", "/srv/logo.png", "/srv/logo2.png", "file");
    try {
      mounted = view("/srv/logo.png", onClose);
      expect(onClose).toHaveBeenCalled();
      expect(mocks.read).not.toHaveBeenCalled();
    } finally {
      finishFileEditorRename(token as number, false);
    }
  });

  it("tells the user when the webview cannot play a media format", async () => {
    mounted = view("/srv/clip.webm");
    await waitFor(() => expect(mounted!.container.querySelector("video")).not.toBeNull());
    act(() => {
      mounted!.container.querySelector("video")!.dispatchEvent(new Event("error"));
    });
    expect(mounted.container.textContent).toContain("This format cannot be played here");
  });

  it("lists the pages of a PDF", async () => {
    const page = {
      getViewport: () => ({ width: 100, height: 140 }),
      render: () => ({ promise: Promise.resolve(), cancel: () => undefined }),
    };
    const destroy = vi.fn();
    const hideText = vi.fn();
    mocks.showPdfText.mockReturnValue(hideText);
    mocks.openPdf.mockReturnValue({
      promise: Promise.resolve({ numPages: 2, getPage: () => Promise.resolve(page) }),
      destroy,
    });
    mounted = view("/srv/doc.pdf");
    await waitFor(() => expect(mounted!.container.querySelector('[data-testid="pdf-pages"]')?.textContent).toBe("2 pages"));
    expect(mounted.container.querySelectorAll('[data-testid="pdf-page"]')).toHaveLength(2);
    const pages = [...mounted.container.querySelectorAll('[data-testid="pdf-page"]')];
    await waitFor(() => expect(mocks.showPdfText.mock.calls.map((call) => call[1])).toEqual(pages));
    mounted.unmount();
    mounted = undefined;
    expect(destroy).toHaveBeenCalled();
    expect(hideText).toHaveBeenCalledTimes(2);
  });

  it("reports a PDF that cannot be parsed", async () => {
    mocks.openPdf.mockImplementation(() => ({ promise: Promise.reject(new Error("Invalid PDF structure")), destroy: vi.fn() }));
    mounted = view("/srv/broken.pdf");
    await waitFor(() => expect(mounted!.container.textContent).toContain("Invalid PDF structure"));
  });

  it("zooms images from their actual fit scale and responds to Ctrl+wheel, double-click, and keyboard", async () => {
    mounted = view("/srv/large.png");
    await waitFor(() => expect(mounted!.container.querySelector("img")).not.toBeNull());
    const img = mounted.container.querySelector("img")!;
    const scroller = mounted.container.querySelector<HTMLDivElement>('div[tabindex="0"]')!;
    Object.defineProperty(scroller, "clientWidth", { configurable: true, value: 524 });
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 524 });
    Object.defineProperty(img, "naturalWidth", { configurable: true, value: 2000 });
    Object.defineProperty(img, "naturalHeight", { configurable: true, value: 1000 });
    act(() => {
      img.dispatchEvent(new Event("load"));
      window.dispatchEvent(new Event("resize"));
    });
    expect(mounted.container.querySelector('[data-testid="image-zoom"]')?.textContent).toBe("Fit");

    // Stepping up from 25% fit scale moves to 50%, not 150%.
    const zoomIn = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="Zoom in"]')!;
    act(() => zoomIn.click());
    expect(mounted.container.querySelector('[data-testid="image-zoom"]')?.textContent).toBe("50%");

    // Ctrl+wheel zooms smoothly.
    act(() => {
      scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -100, ctrlKey: true, cancelable: true }));
    });
    const afterWheel = Number.parseInt(mounted.container.querySelector('[data-testid="image-zoom"]')?.textContent ?? "0", 10);
    expect(afterWheel).toBeGreaterThan(50);

    // Keyboard '0' resets to Fit; double-click toggles to 1:1 (100%); keyboard '-' zooms out.
    act(() => {
      scroller.dispatchEvent(new KeyboardEvent("keydown", { key: "0", bubbles: true }));
    });
    expect(mounted.container.querySelector('[data-testid="image-zoom"]')?.textContent).toBe("Fit");

    act(() => {
      scroller.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    });
    expect(mounted.container.querySelector('[data-testid="image-zoom"]')?.textContent).toBe("100%");

    act(() => {
      scroller.dispatchEvent(new KeyboardEvent("keydown", { key: "-", bubbles: true }));
    });
    expect(mounted.container.querySelector('[data-testid="image-zoom"]')?.textContent).toBe("75%");

    // Zoomed wrapper uses safe margin:auto centering (never flex items-center/justify-center) so top/left edges are
    // never clipped to negative scroll coordinates, and drag-to-pan updates both scroll axes.
    const wrapper = img.parentElement!;
    expect(wrapper.className).toContain("w-max");
    expect(wrapper.className).not.toContain("justify-center");
    expect(wrapper.className).not.toContain("items-center");
    expect(img.className).toContain("m-auto");

    Object.defineProperty(scroller, "scrollWidth", { configurable: true, value: 1524 });
    Object.defineProperty(scroller, "scrollHeight", { configurable: true, value: 774 });
    scroller.scrollLeft = 200;
    scroller.scrollTop = 100;
    act(() => {
      scroller.dispatchEvent(new MouseEvent("mousedown", { button: 0, clientX: 300, clientY: 200, bubbles: true, cancelable: true }));
      window.dispatchEvent(new MouseEvent("mousemove", { clientX: 240, clientY: 160, bubbles: true }));
      window.dispatchEvent(new MouseEvent("mouseup", { bubbles: true }));
    });
    expect(scroller.scrollLeft).toBe(260);
    expect(scroller.scrollTop).toBe(140);
  });

  it("supports PDF zoom controls, Fit/100% toggle, and Ctrl+wheel zoom", async () => {
    vi.useFakeTimers();
    try {
      const page = {
        getViewport: ({ scale }: { scale: number }) => ({ width: 600 * scale, height: 800 * scale }),
        render: () => ({ promise: Promise.resolve(), cancel: () => undefined }),
      };
      mocks.showPdfText.mockReturnValue(() => undefined);
      mocks.openPdf.mockReturnValue({
        promise: Promise.resolve({ numPages: 1, getPage: () => Promise.resolve(page) }),
        destroy: vi.fn(),
      });
      mounted = view("/srv/report.pdf");
      await act(async () => {
        await Promise.resolve();
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(mounted.container.querySelector('[data-testid="pdf-zoom"]')?.textContent).toBe("100%");

      const zoomIn = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="Zoom in"]')!;
      await act(async () => {
        zoomIn.click();
        await Promise.resolve();
      });
      expect(mounted.container.querySelector('[data-testid="pdf-zoom"]')?.textContent).toBe("125%");

      const scroller = mounted.container.querySelector<HTMLDivElement>('div[tabindex="0"]')!;
      act(() => {
        scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -100, ctrlKey: true, cancelable: true }));
      });
      const livePct = Number.parseInt(mounted.container.querySelector('[data-testid="pdf-zoom"]')?.textContent ?? "0", 10);
      expect(livePct).toBeGreaterThan(125);

      await act(async () => {
        vi.advanceTimersByTime(150);
        await Promise.resolve();
      });
      const committedPct = Number.parseInt(mounted.container.querySelector('[data-testid="pdf-zoom"]')?.textContent ?? "0", 10);
      expect(committedPct).toBe(livePct);

      const fitBtn = [...mounted.container.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Fit"))!;
      await act(async () => {
        fitBtn.click();
        await Promise.resolve();
      });
      expect(fitBtn.getAttribute("aria-pressed")).toBe("true");
    } finally {
      vi.useRealTimers();
    }
  });
});
