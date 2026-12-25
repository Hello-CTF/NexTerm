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
});
