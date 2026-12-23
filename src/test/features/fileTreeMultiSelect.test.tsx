/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, flush, mount, waitForRendered, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  ask: vi.fn(),
  promptText: vi.fn(),
  askChoice: vi.fn(),
  pickLocalFile: vi.fn(),
  pickSavePath: vi.fn(),
  finishSave: vi.fn(),
  discardStaged: vi.fn(),
  list: vi.fn(),
  read: vi.fn(),
  rename: vi.fn(),
  chmod: vi.fn(),
  checksum: vi.fn(),
  mkdir: vi.fn(),
  remove: vi.fn(),
  upload: vi.fn(),
  download: vi.fn(),
  packDownload: vi.fn(),
  extract: vi.fn(),
  termWrite: vi.fn(),
  toast: vi.fn(),
  listenEvent: vi.fn(),
  enqueueDownload: vi.fn(),
  folderDownload: false,
  startFolderDownload: vi.fn(),
}));
vi.mock("../../features/files/folderDownload", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../features/files/folderDownload")>();
  return {
    ...actual,
    folderDownloadAvailable: () => mocks.folderDownload,
    startFolderDownload: mocks.startFolderDownload,
  };
});
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return {
    ...actual,
    ask: mocks.ask,
    askChoice: mocks.askChoice,
    promptText: mocks.promptText,
    pickLocalFile: mocks.pickLocalFile,
    pickSavePath: mocks.pickSavePath,
    pickDownloadTarget: mocks.pickSavePath,
    finishSave: mocks.finishSave,
    discardStaged: mocks.discardStaged,
  };
});
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    fsApi: {
      watch: () => new Promise<never>(() => undefined),
      unwatch: async () => ({}),
      list: mocks.list,
      read: mocks.read,
      rename: mocks.rename,
      chmod: mocks.chmod,
      checksum: mocks.checksum,
      mkdir: mocks.mkdir,
      delete: mocks.remove,
      upload: mocks.upload,
      download: mocks.download,
      packDownload: mocks.packDownload,
      extract: mocks.extract,
    },
    terminalApi: { write: mocks.termWrite },
    sessionApi: {},
  };
});
vi.mock("../../features/ai/runOwnership", () => ({
  aiTabBusyIds: new Set<string>(),
  aiTabRunControls: new Map<string, () => Promise<boolean>>(),
  confirmAiRunCancellation: vi.fn(),
  runningAiTabs: vi.fn(() => []),
  clearAiTabRuns: vi.fn(),
}));
vi.mock("../../ipc/events", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/events")>();
  return {
    ...actual,
    listenEvent: mocks.listenEvent,
    EVENTS: { fsProgress: "fs://progress" },
  };
});
vi.mock("../../features/files/transferStore", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../features/files/transferStore")>();
  return { ...actual, enqueueDownload: mocks.enqueueDownload };
});

import { useUi } from "../../app/store";
import type { FileEntryDto } from "../../ipc/types";
import { FileTree } from "../../features/files/FileTree";

const SID = "s1";

function entry(name: string, kind: string): FileEntryDto {
  return {
    name,
    path: `~/${name}`,
    kind,
    size: 10,
    mode: "644",
    owner: "u",
    group: "u",
    mtime: 1,
    symlinkTarget: null,
  };
}

const ENTRIES = [entry("a.txt", "file"), entry("b.txt", "file"), entry("c.txt", "file"), entry("sub", "dir")];

function stubPointer(coarse: boolean): void {
  vi.stubGlobal(
    "matchMedia",
    (query: string) =>
      ({
        matches: coarse && query.includes("pointer: coarse"),
        media: query,
        onchange: null,
        addEventListener: () => {},
        removeEventListener: () => {},
        addListener: () => {},
        removeListener: () => {},
        dispatchEvent: () => false,
      }) as MediaQueryList,
  );
}

function mountTree(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(FileTree, { sessionId: SID })));
}

function row(name: string): HTMLElement {
  const found = [...mounted!.container.querySelectorAll<HTMLElement>('[role="treeitem"]')].find((r) =>
    r.querySelector(".nx-row-name")?.textContent === name,
  );
  if (!found) throw new Error(`row not found: ${name}`);
  return found;
}

function selectedNames(): string[] {
  return [...mounted!.container.querySelectorAll<HTMLElement>('[role="treeitem"][aria-selected="true"]')].map(
    (r) => r.querySelector(".nx-row-name")?.textContent ?? "",
  );
}

function clickWith(el: Element, init: MouseEventInit): void {
  act(() => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, ...init }));
  });
}

function keyDown(target: Element, key: string, init: KeyboardEventInit = {}): void {
  act(() => {
    target.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init }));
  });
}

function contextMenu(el: Element): void {
  act(() => {
    el.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 }));
  });
}

function pointer(el: Element, type: string, x = 5, y = 5): void {
  const ev = new MouseEvent(type, { bubbles: true, cancelable: true, clientX: x, clientY: y });
  Object.defineProperty(ev, "pointerType", { value: "touch" });
  act(() => {
    el.dispatchEvent(ev);
  });
}

function menuLabels(): string[] {
  return [...document.querySelectorAll('[role="menuitem"]')].map((b) => b.textContent ?? "");
}

function menuItem(label: string): HTMLButtonElement {
  const b = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((x) =>
    x.textContent?.includes(label),
  );
  if (!b) throw new Error(`menu item not found: ${label}`);
  return b;
}

let mounted: MountedView | undefined;

async function mountReady(): Promise<void> {
  mounted = mountTree();
  await waitForRendered(() => expect(row("a.txt")).toBeTruthy());
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  stubPointer(false);
  mocks.ask.mockResolvedValue(true);
  mocks.list.mockImplementation((_s: string, p: string) =>
    Promise.resolve(p === "~" ? ENTRIES.map((e) => ({ ...e })) : []),
  );
  mocks.remove.mockResolvedValue(undefined);
  mocks.pickSavePath.mockImplementation((name: string) => Promise.resolve(`/tmp/${name}`));
  mocks.listenEvent.mockReturnValue(Promise.resolve(() => {}));
  mocks.folderDownload = false;
  mocks.startFolderDownload.mockResolvedValue({ status: "cancelled" });
  useUi.setState({
    pushToast: mocks.toast,
    leftOpen: true,
    leftWidth: 260,
    workspaces: [],
    activeWorkspaceId: null,
    sessions: [],
  });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("FileTree desktop multi-select", () => {
  it("has no toolbar download or delete buttons", async () => {
    await mountReady();
    const labels = [...mounted!.container.querySelectorAll(".nx-files-bar button")].map((b) => b.getAttribute("aria-label"));
    expect(labels.length).toBeGreaterThan(0);
    expect(labels).not.toContain("Download selected files");
    expect(labels).not.toContain("Delete selected items");
  });

  it("supports ctrl toggle, shift range and plain click reset", async () => {
    await mountReady();
    click(row("a.txt"));
    expect(selectedNames()).toEqual(["a.txt"]);
    clickWith(row("c.txt"), { ctrlKey: true });
    expect(selectedNames()).toEqual(["a.txt", "c.txt"]);
    clickWith(row("c.txt"), { ctrlKey: true });
    expect(selectedNames()).toEqual(["a.txt"]);
    click(row("a.txt"));
    clickWith(row("c.txt"), { shiftKey: true });
    expect(selectedNames()).toEqual(["a.txt", "b.txt", "c.txt"]);
    clickWith(row("a.txt"), { metaKey: true });
    expect(selectedNames()).toEqual(["b.txt", "c.txt"]);
    click(row("sub"));
    expect(selectedNames()).toEqual(["sub"]);
    expect(mocks.list).toHaveBeenCalledWith(SID, "~/sub", expect.any(AbortSignal));
  });

  it("does not expand a directory on modifier clicks", async () => {
    await mountReady();
    click(row("a.txt"));
    clickWith(row("sub"), { ctrlKey: true });
    expect(selectedNames()).toEqual(["sub", "a.txt"]);
    expect(mocks.list).not.toHaveBeenCalledWith(SID, "~/sub", expect.any(AbortSignal));
  });

  it("selects everything with Ctrl+A and clears with Escape", async () => {
    await mountReady();
    click(row("a.txt"));
    keyDown(row("a.txt"), "a", { ctrlKey: true });
    expect(selectedNames()).toHaveLength(4);
    expect(mounted!.container.textContent).toContain("4 selected");
    keyDown(row("a.txt"), "Escape");
    expect(selectedNames()).toEqual([]);
  });

  it("shows a batch menu on a multi-selected row and selects only the row otherwise", async () => {
    await mountReady();
    click(row("a.txt"));
    clickWith(row("b.txt"), { ctrlKey: true });
    contextMenu(row("b.txt"));
    expect(menuLabels().join("|")).toContain("Download 2 files");
    expect(menuLabels().join("|")).toContain("Delete 2 items...");
    expect(menuLabels().join("|")).toContain("Deselect");
    expect(menuItem("Download 2 files").disabled).toBe(false);

    click(menuItem("Deselect"));
    expect(selectedNames()).toEqual([]);
    click(row("a.txt"));
    clickWith(row("sub"), { ctrlKey: true });
    contextMenu(row("sub"));
    expect(menuItem("Download 2 files").disabled).toBe(true);
    expect(menuItem("Download 2 files").textContent).toContain("Download directories as a package separately");
    // Browser mode has no writable local folder, so folder downloads stay on tar.gz and per-file saves.
    expect(menuLabels().join("|")).not.toContain("Download to folder…");

    contextMenu(row("c.txt"));
    expect(selectedNames()).toEqual(["c.txt"]);
    expect(menuLabels().join("|")).toContain("Download current file");
  });

  it("deletes the batch after one confirmation and summarises partial failure", async () => {
    mocks.remove.mockImplementation((_s: string, p: string) =>
      p === "~/b.txt" ? Promise.reject(new Error("permission denied")) : Promise.resolve(undefined),
    );
    await mountReady();
    click(row("sub"));
    clickWith(row("c.txt"), { shiftKey: true });
    keyDown(row("a.txt"), "Delete");
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.ask.mock.calls[0][0]).toContain("Delete the 4 selected items");
    expect(mocks.ask.mock.calls[0][0]).toContain("deleted recursively");
    expect(mocks.remove.mock.calls.map((c) => [c[1], c[2]])).toEqual([
      ["~/sub", true],
      ["~/a.txt", false],
      ["~/b.txt", false],
      ["~/c.txt", false],
    ]);
    const toast = mocks.toast.mock.calls.find((c) => c[0] === "error");
    expect(toast?.[1]).toContain("Deleted 3 items");
    expect(toast?.[1]).toContain("b.txt");
    expect(toast?.[1]).toContain("permission denied");
    expect(selectedNames()).toEqual(["b.txt"]);
  });

  it("forgets selected rows that are gone after a refresh", async () => {
    await mountReady();
    click(row("a.txt"));
    clickWith(row("b.txt"), { ctrlKey: true });
    expect(selectedNames()).toEqual(["a.txt", "b.txt"]);
    mocks.list.mockImplementation((_s: string, p: string) =>
      Promise.resolve(p === "~" ? ENTRIES.filter((e) => e.name !== "a.txt").map((e) => ({ ...e })) : []),
    );
    click(mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="Refresh file list"]')!);
    await waitForRendered(() => expect(mounted!.container.textContent).not.toContain("a.txt"));
    expect(selectedNames()).toEqual(["b.txt"]);
  });

  it("does not delete when the confirmation is declined", async () => {
    mocks.ask.mockResolvedValue(false);
    await mountReady();
    click(row("a.txt"));
    clickWith(row("b.txt"), { shiftKey: true });
    keyDown(row("a.txt"), "Delete");
    await flush();
    expect(mocks.remove).not.toHaveBeenCalled();
    expect(selectedNames()).toEqual(["a.txt", "b.txt"]);
  });

  it("downloads each selected file in order and reports one summary", async () => {
    await mountReady();
    click(row("a.txt"));
    clickWith(row("c.txt"), { shiftKey: true });
    contextMenu(row("b.txt"));
    click(menuItem("Download 3 files"));
    await flush();
    expect(mocks.enqueueDownload.mock.calls.map((c) => c[1].remotePath)).toEqual([
      "~/a.txt",
      "~/b.txt",
      "~/c.txt",
    ]);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Queued 3 download tasks");
  });
});

describe("FileTree touch multi-select", () => {
  it("enters multi-select on long press, toggles rows with checkboxes and exits on cancel", async () => {
    stubPointer(true);
    await mountReady();
    vi.useFakeTimers();
    pointer(row("a.txt"), "pointerdown");
    act(() => {
      vi.advanceTimersByTime(500);
    });
    pointer(row("a.txt"), "pointerup");
    vi.useRealTimers();
    expect(mounted!.container.textContent).toContain("1 selected");
    expect(row("a.txt").querySelector('input[type="checkbox"]')).not.toBeNull();
    click(row("a.txt")); // swallowed: the click that ends the long press
    expect(selectedNames()).toEqual(["a.txt"]);
    click(row("b.txt"));
    expect(selectedNames()).toEqual(["a.txt", "b.txt"]);
    expect(mounted!.container.textContent).toContain("2 selected");
    click(row("sub"));
    expect(mocks.list).not.toHaveBeenCalledWith(SID, "~/sub", expect.any(AbortSignal));
    expect(selectedNames()).toEqual(["sub", "a.txt", "b.txt"]);

    const bar = mounted!.container.querySelector('[aria-label="Multi-select actions"]')!;
    const barBtn = (t: string) =>
      [...bar.querySelectorAll("button")].find((b) => b.textContent?.trim() === t) as HTMLButtonElement;
    expect(barBtn("Download").disabled).toBe(true);
    click(barBtn("Select all"));
    expect(selectedNames()).toHaveLength(4);
    click(barBtn("Cancel"));
    expect(selectedNames()).toEqual([]);
    expect(mounted!.container.querySelector('[aria-label="Multi-select actions"]')).toBeNull();
  });

  it("cancels the long press when the finger moves and ignores contextmenu", async () => {
    stubPointer(true);
    await mountReady();
    vi.useFakeTimers();
    pointer(row("a.txt"), "pointerdown", 5, 5);
    pointer(row("a.txt"), "pointermove", 5, 30);
    act(() => {
      vi.advanceTimersByTime(800);
    });
    vi.useRealTimers();
    expect(mounted!.container.querySelector('[aria-label="Multi-select actions"]')).toBeNull();
    contextMenu(row("a.txt"));
    expect(document.querySelector('[role="menuitem"]')).toBeNull();
  });

  it("deletes the checked rows from the selection bar", async () => {
    stubPointer(true);
    await mountReady();
    vi.useFakeTimers();
    pointer(row("a.txt"), "pointerdown");
    act(() => {
      vi.advanceTimersByTime(500);
    });
    vi.useRealTimers();
    click(row("a.txt"));
    click(row("b.txt"));
    const bar = mounted!.container.querySelector('[aria-label="Multi-select actions"]')!;
    click([...bar.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Delete")!);
    await flush();
    expect(mocks.ask.mock.calls[0][0]).toContain("Delete the 2 selected items");
    expect(mocks.remove).toHaveBeenCalledTimes(2);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Deleted 2 items");
  });
});

describe("FileTree row gestures", () => {
  function clickTimes(el: Element, detail: number): void {
    act(() => {
      el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail }));
    });
  }

  it("double-clicking a folder enters it without collapsing it first", async () => {
    await mountReady();
    clickTimes(row("sub"), 1);
    expect(row("sub").getAttribute("aria-expanded")).toBe("true");
    clickTimes(row("sub"), 2);
    expect(row("sub").getAttribute("aria-expanded")).toBe("true");
    act(() => {
      row("sub").dispatchEvent(new MouseEvent("dblclick", { bubbles: true, cancelable: true }));
    });
    await waitForRendered(() => expect(mounted!.container.querySelector('[role="treeitem"][title="~/sub"]')).toBeNull());
  });

  it("offers a download from the notice about a file that cannot be edited", async () => {
    mocks.list.mockImplementation((_s: string, p: string) =>
      Promise.resolve(p === "~" ? [entry("photo.bin", "file")] : []),
    );
    mounted = mountTree();
    await waitForRendered(() => expect(row("photo.bin")).toBeTruthy());
    act(() => {
      row("photo.bin").dispatchEvent(new MouseEvent("dblclick", { bubbles: true, cancelable: true }));
    });
    const call = mocks.toast.mock.calls.find((c) => String(c[1]).includes("cannot be opened in the app"));
    expect(call?.[2]?.label).toBe("Download");
    call?.[2]?.onSelect();
    await waitForRendered(() =>
      expect(mocks.enqueueDownload).toHaveBeenCalledWith(SID, { remotePath: "~/photo.bin", localPath: "/tmp/photo.bin" }),
    );
  });

  it("opens a previewable image in a file tab instead of refusing it", async () => {
    mocks.list.mockImplementation((_s: string, p: string) =>
      Promise.resolve(p === "~" ? [entry("photo.png", "file")] : []),
    );
    mounted = mountTree();
    await waitForRendered(() => expect(row("photo.png")).toBeTruthy());
    act(() => {
      row("photo.png").dispatchEvent(new MouseEvent("dblclick", { bubbles: true, cancelable: true }));
    });
    const tabs = useUi.getState().workspaces.flatMap((w) => w.panes.flatMap((p) => p.tabs));
    expect(tabs.some((tab) => tab.kind === "files" && tab.path === "~/photo.png")).toBe(true);
    expect(mocks.toast.mock.calls.some((c) => /cannot be opened in the app|Cannot open in the app/.test(String(c[1])))).toBe(false);
  });

  it("offers a download instead of a viewer for an image above the preview limit", async () => {
    mocks.list.mockImplementation((_s: string, p: string) =>
      Promise.resolve(p === "~" ? [{ ...entry("huge.png", "file"), size: 64 * 1024 * 1024 }] : []),
    );
    mounted = mountTree();
    await waitForRendered(() => expect(row("huge.png")).toBeTruthy());
    act(() => {
      row("huge.png").dispatchEvent(new MouseEvent("dblclick", { bubbles: true, cancelable: true }));
    });
    const call = mocks.toast.mock.calls.find((c) => String(c[1]).includes("preview limit"));
    expect(call?.[2]?.label).toBe("Download");
    const tabs = useUi.getState().workspaces.flatMap((w) => w.panes.flatMap((p) => p.tabs));
    expect(tabs.some((tab) => tab.path === "~/huge.png")).toBe(false);
  });

  it("keeps single and batch delete unavailable once the session is gone", async () => {
    mocks.list.mockImplementation((_s: string, p: string) =>
      p === "~"
        ? Promise.resolve(ENTRIES.map((e) => ({ ...e })))
        : Promise.reject({ code: "not_found", message: "The session does not exist", detail: { resource: "session" } }),
    );
    await mountReady();
    click(row("sub"));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("The connection is no longer valid"));
    contextMenu(row("a.txt"));
    const remove = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
      (item) => item.textContent?.startsWith("Delete"),
    );
    expect(remove?.disabled).toBe(true);
    keyDown(row("a.txt"), "Delete");
    await flush();
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.remove).not.toHaveBeenCalled();
  });
});

describe("FileTree desktop batch download", () => {
  it("asks for one folder for the whole selection instead of a save dialog per file", async () => {
    mocks.folderDownload = true;
    await mountReady();
    click(row("a.txt"));
    clickWith(row("sub"), { ctrlKey: true });
    contextMenu(row("sub"));
    expect(menuLabels().join("|")).not.toContain("Download 2 files");
    click(menuItem("Download to folder…"));
    await flush();
    expect(mocks.startFolderDownload).toHaveBeenCalledTimes(1);
    expect(mocks.startFolderDownload.mock.calls[0][1].map((e: FileEntryDto) => e.path).sort()).toEqual(["~/a.txt", "~/sub"]);
    expect(mocks.pickSavePath).not.toHaveBeenCalled();
    expect(mocks.enqueueDownload).not.toHaveBeenCalled();
  });
});
