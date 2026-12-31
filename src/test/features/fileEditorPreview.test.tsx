/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { EditorView } from "@codemirror/view";
import { mount, waitFor, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  read: vi.fn(),
  readRange: vi.fn(),
  write: vi.fn(),
  ask: vi.fn(),
  askChoice: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../ipc/commands", () => ({
  fsApi: { read: mocks.read, readRange: mocks.readRange, write: mocks.write },
  dbApi: {},
  sessionApi: {},
  vaultApi: {},
  terminalApi: {},
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask, askChoice: mocks.askChoice }));

import { FileEditor } from "../../features/files/FileEditor";
import { useUi } from "../../app/store";

function encoded(text: string) {
  const bytes = new TextEncoder().encode(text);
  return { path: "/f", size: bytes.length, contentBase64: btoa(String.fromCharCode(...bytes)) };
}

let mounted: MountedView | undefined;

async function mountEditor(path: string, text: string): Promise<void> {
  mocks.read.mockResolvedValue(encoded(text));
  mocks.readRange.mockResolvedValue({ size: text.length });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(createElement(QueryClientProvider, { client }, createElement(FileEditor, { sessionId: "s", path })));
  await waitFor(() => expect(mounted!.container.querySelector(".cm-editor")).not.toBeNull());
}

function previewButton(): HTMLButtonElement | null {
  return [...mounted!.container.querySelectorAll<HTMLButtonElement>("button[aria-pressed]")].find((b) =>
    b.textContent?.includes("Preview"),
  ) ?? null;
}

function editor(): EditorView {
  return EditorView.findFromDOM(mounted!.container.querySelector<HTMLElement>(".cm-editor")!)!;
}

beforeEach(() => {
  vi.clearAllMocks();
  Object.defineProperty(Range.prototype, "getClientRects", { configurable: true, value: () => [] });
  useUi.setState({ pushToast: mocks.toast, sessions: [] });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("FileEditor rendered preview", () => {
  it("renders unsaved Markdown edits and returns to the same editor", async () => {
    await mountEditor("/srv/README.md", "# Title\n");
    act(() => {
      editor().dispatch({ changes: { from: editor().state.doc.length, insert: "\nSecond paragraph" } });
    });
    act(() => previewButton()!.click());
    const preview = mounted!.container.querySelector('[data-testid="markdown-preview"]');
    expect(preview?.textContent).toContain("Title");
    expect(preview?.textContent).toContain("Second paragraph");
    expect(previewButton()!.getAttribute("aria-pressed")).toBe("true");

    act(() => previewButton()!.click());
    expect(mounted!.container.querySelector('[data-testid="markdown-preview"]')).toBeNull();
    expect(editor().state.doc.toString()).toContain("Second paragraph");
    expect(mounted!.container.textContent).toContain("Unsaved");
  });

  it("shows HTML in a frame without script, network or popup permissions", async () => {
    await mountEditor("/srv/index.html", "<!doctype html><h1>Hi</h1><script>alert(1)</script>");
    act(() => previewButton()!.click());
    const frame = mounted!.container.querySelector<HTMLIFrameElement>('[data-testid="html-preview"]')!;
    expect(frame.getAttribute("sandbox")).toBe("");
    expect(frame.getAttribute("srcdoc")).toContain("default-src 'none'");
    expect(frame.getAttribute("srcdoc")).toContain("<h1>Hi</h1>");
  });

  it("shows an SVG as an image built from the current source", async () => {
    const originalCreate = URL.createObjectURL;
    const originalRevoke = URL.revokeObjectURL;
    const blobs: Blob[] = [];
    URL.createObjectURL = vi.fn((blob: Blob) => {
      blobs.push(blob);
      return `blob:svg/${blobs.length}`;
    });
    URL.revokeObjectURL = vi.fn();
    try {
      await mountEditor("/srv/logo.svg", '<svg xmlns="http://www.w3.org/2000/svg"/>');
      act(() => previewButton()!.click());
      const image = mounted!.container.querySelector("img")!;
      expect(image.getAttribute("src")).toBe("blob:svg/1");
      expect(blobs[0]!.type).toBe("image/svg+xml");
      expect(mounted!.container.querySelector('[data-testid="image-zoom"]')?.textContent).toBe("Fit");
      act(() => {
        mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="Zoom in"]')!.click();
      });
      expect(mounted!.container.querySelector('[data-testid="image-zoom"]')?.textContent).toBe("150%");
      act(() => {
        image.dispatchEvent(new Event("error"));
      });
      expect(mounted!.container.textContent).toContain("The SVG cannot be rendered");
    } finally {
      mounted?.unmount();
      mounted = undefined;
      URL.createObjectURL = originalCreate;
      URL.revokeObjectURL = originalRevoke;
    }
  });

  it("offers no preview for ordinary source files", async () => {
    await mountEditor("/srv/main.go", "package main\n");
    expect(previewButton()).toBeNull();
  });
});
