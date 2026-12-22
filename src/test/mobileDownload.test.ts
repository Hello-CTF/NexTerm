/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const h = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return { listeners: new Set<(payload: unknown) => void>(), saveDialog: vi.fn(), authorize: vi.fn(), download: vi.fn(), packDownload: vi.fn(), toast: vi.fn() };
});

vi.mock("../ipc/wails", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../ipc/wails")>()),
  saveWailsFile: h.saveDialog,
  listenWailsEvent: async (event: string, handler: (payload: unknown) => void) => {
    if (event !== "common:downloadPublished") return () => undefined;
    h.listeners.add(handler);
    return () => h.listeners.delete(handler);
  },
}));
vi.mock("../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../ipc/events")>()),
  listenEvent: async () => () => undefined,
}));
vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return {
    ...actual,
    fsApi: { ...actual.fsApi, download: h.download, packDownload: h.packDownload },
    localFileApi: { ...actual.localFileApi, authorizeFolder: h.authorize },
  };
});

import { useUi } from "../app/store";
import { announceMobileSave, finishSave, pickDownloadTarget, pickSavePath } from "../ui/dialogs";
import { downloadMime, takeDownloadShare } from "../ui/mobileDownload";
import { cancelTransferTask, enqueueDownload, enqueueDownloadBatch, resetTransferQueue, useTransferStore } from "../features/files/transferStore";

const DIR = "/storage/emulated/0/Android/data/com.example.nexterm/files/Download";
const ANDROID = "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36";
const IPHONE = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)";
const LINUX = "Mozilla/5.0 (X11; Linux x86_64)";

const URI = "content://media/external/downloads/7";
const bridge = { publishDownload: vi.fn(), deleteDownload: vi.fn(() => true), shareFile: vi.fn() };

function emitPublished(requestId: unknown, uri: string): void {
  for (const listener of [...h.listeners]) listener({ requestId, uri });
}

// Answers every publish request like the Java side: accepted at once, the event later.
function answerWith(uri: string) {
  return (requestId: string) => {
    setTimeout(() => emitPublished(requestId, uri), 0);
    return true;
  };
}

function useDevice(userAgent: string): void {
  vi.spyOn(navigator, "userAgent", "get").mockReturnValue(userAgent);
}

beforeEach(() => {
  vi.clearAllMocks();
  h.authorize.mockResolvedValue({ token: "t", root: DIR });
  h.download.mockResolvedValue(1);
  h.packDownload.mockResolvedValue(1);
  h.listeners.clear();
  bridge.publishDownload.mockReset();
  bridge.publishDownload.mockImplementation(answerWith(URI));
  bridge.shareFile.mockReturnValue(true);
  (window as unknown as { wails?: unknown }).wails = bridge;
  useUi.setState({ pushToast: h.toast });
});

afterEach(() => {
  resetTransferQueue();
  delete (window as unknown as { wails?: unknown }).wails;
  vi.restoreAllMocks();
});

describe("save targets", () => {
  it.each([ANDROID, IPHONE])("never opens the unsupported save dialog on a mobile shell (%s)", async (userAgent) => {
    useDevice(userAgent);
    await expect(pickSavePath("audit.csv")).resolves.toBe("nexterm-mobile-download:audit.csv");
    await expect(pickDownloadTarget("audit.csv")).resolves.toBe("nexterm-mobile-download:audit.csv");
    expect(h.saveDialog).not.toHaveBeenCalled();
  });

  it("keeps the save dialog and the picked path on desktop", async () => {
    useDevice(LINUX);
    h.saveDialog.mockResolvedValue("/home/me/audit.csv");
    await expect(pickSavePath("audit.csv")).resolves.toBe("/home/me/audit.csv");
    await expect(finishSave("/home/me/audit.csv", "audit.csv")).resolves.toBe("/home/me/audit.csv");
    await announceMobileSave("/home/me/audit.csv", "audit.csv");
    expect(h.toast).not.toHaveBeenCalled();
    expect(bridge.publishDownload).not.toHaveBeenCalled();
  });
});

describe("finishing a mobile save", () => {
  it("publishes on Android with the path the backend wrote", async () => {
    useDevice(ANDROID);
    const target = "nexterm-mobile-download:sub/dir\\audit.csv";
    await expect(finishSave(target, "audit.csv")).resolves.toBe("Downloads/NexTerm");
    expect(bridge.publishDownload).toHaveBeenCalledWith(expect.any(String), `${DIR}/audit.csv`, "audit.csv", "text/csv");
    expect(bridge.deleteDownload).toHaveBeenCalledWith(`${DIR}/audit.csv`);
    expect(h.listeners.size).toBe(0);
    expect(takeDownloadShare(target)).toMatchObject({ source: "content://media/external/downloads/7", published: true });
  });

  it.each([
    ["reports a failed copy", () => bridge.publishDownload.mockImplementation(answerWith(""))],
    ["refuses the request", () => bridge.publishDownload.mockReturnValue(false)],
    ["throws", () => bridge.publishDownload.mockImplementation(() => { throw new Error("bridge"); })],
    ["is missing", () => { (window as unknown as { wails?: unknown }).wails = {}; }],
  ])("does not claim Downloads/NexTerm when publishing %s", async (_name, arrange) => {
    useDevice(ANDROID);
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    arrange();
    const target = "nexterm-mobile-download:a.bin";
    await expect(finishSave(target, "a.bin")).resolves.toBe("App downloads folder/a.bin");
    expect(takeDownloadShare(target)).toMatchObject({ source: `${DIR}/a.bin`, published: false });
    expect(bridge.deleteDownload).not.toHaveBeenCalled();
    expect(h.listeners.size).toBe(0);
  });

  it("waits for its own answer, however long the copy takes", async () => {
    useDevice(ANDROID);
    bridge.publishDownload.mockReturnValue(true);
    vi.useFakeTimers();
    try {
      const settled = vi.fn();
      const saving = finishSave("nexterm-mobile-download:big.iso", "big.iso").then(settled);
      await vi.waitFor(() => expect(bridge.publishDownload).toHaveBeenCalled());
      emitPublished("another-request", URI);
      await vi.advanceTimersByTimeAsync(3_600_000);
      expect(settled).not.toHaveBeenCalled();
      emitPublished(bridge.publishDownload.mock.calls[0][0], URI);
      await saving;
      expect(settled).toHaveBeenCalledWith("Downloads/NexTerm");
    } finally {
      vi.useRealTimers();
    }
  });

  it("settles without deleting anything when the page goes away", async () => {
    useDevice(ANDROID);
    bridge.publishDownload.mockReturnValue(true);
    const saving = finishSave("nexterm-mobile-download:a.bin", "a.bin");
    await vi.waitFor(() => expect(bridge.publishDownload).toHaveBeenCalled());
    window.dispatchEvent(new Event("pagehide"));
    await expect(saving).resolves.toBe("App downloads folder/a.bin");
    expect(bridge.deleteDownload).not.toHaveBeenCalled();
    expect(h.listeners.size).toBe(0);
  });

  it("leaves iOS to the Files app", async () => {
    useDevice(IPHONE);
    await expect(finishSave("nexterm-mobile-download:a.txt", "a.txt")).resolves.toBe("App downloads folder/a.txt");
    expect(bridge.publishDownload).not.toHaveBeenCalled();
    expect(takeDownloadShare("nexterm-mobile-download:a.txt")).toBeUndefined();
  });

  it("announces where an export went and shares it", async () => {
    useDevice(ANDROID);
    await announceMobileSave("nexterm-mobile-download:assets.nxbm", "assets.nxbm");
    const [kind, text, action] = h.toast.mock.calls[0];
    expect([kind, text, action.label]).toEqual(["success", "Saved to Downloads/NexTerm", "Share"]);
    action.onSelect();
    expect(bridge.shareFile).toHaveBeenCalledWith("content://media/external/downloads/7", "application/octet-stream");
  });
});

describe("downloads", () => {
  const settled = () => vi.waitFor(() => expect(useTransferStore.getState().tasks.every((task) => task.status === "done")).toBe(true));

  it("names the folder and offers Share for one download", async () => {
    useDevice(ANDROID);
    enqueueDownload("s1", { remotePath: "/srv/a.pdf", localPath: "nexterm-mobile-download:a.pdf" });
    await settled();
    const [kind, text, action] = h.toast.mock.calls[0];
    expect([kind, text]).toEqual(["success", "Downloaded to Downloads/NexTerm"]);
    bridge.shareFile.mockReturnValue(false);
    action.onSelect();
    expect(bridge.shareFile).toHaveBeenCalledWith("content://media/external/downloads/7", "application/pdf");
    await vi.waitFor(() => expect(h.toast).toHaveBeenLastCalledWith("error", expect.stringContaining("Cannot share")));
  });

  it("names the folder for a batch only when every file was published", async () => {
    useDevice(ANDROID);
    const items = ["a.txt", "b.txt"].map((name) => ({ remotePath: `/srv/${name}`, localPath: `nexterm-mobile-download:${name}` }));
    enqueueDownloadBatch("s1", items, []);
    await settled();
    expect(h.toast.mock.calls.at(-1)?.[1]).toContain("Downloads/NexTerm");

    resetTransferQueue();
    h.toast.mockClear();
    bridge.publishDownload.mockImplementationOnce(answerWith(""));
    enqueueDownloadBatch("s1", items, []);
    await settled();
    expect(h.toast.mock.calls.at(-1)?.[1]).not.toContain("Downloads/NexTerm");
  });

  it("shows a download as saving until it is published, holds back another host's same-named file and ignores a cancel", async () => {
    useDevice(ANDROID);
    bridge.publishDownload.mockReturnValue(true);
    const target = "nexterm-mobile-download:same.txt";
    enqueueDownload("s1", { remotePath: "/one/same.txt", localPath: target });
    enqueueDownload("s2", { remotePath: "/two/same.txt", localPath: target });
    await vi.waitFor(() => expect(useTransferStore.getState().tasks[0]).toMatchObject({ status: "running", saving: true }));
    cancelTransferTask(useTransferStore.getState().tasks[0].id);
    expect(useTransferStore.getState().tasks[0].cancelling).not.toBe(true);
    expect(h.download).toHaveBeenCalledTimes(1);
    await vi.waitFor(() => expect(bridge.publishDownload).toHaveBeenCalledTimes(1));
    emitPublished(bridge.publishDownload.mock.calls[0][0], URI);
    await vi.waitFor(() => expect(bridge.publishDownload).toHaveBeenCalledTimes(2));
    emitPublished(bridge.publishDownload.mock.calls[1][0], URI);
    await settled();
    expect(h.download).toHaveBeenCalledTimes(2);
    expect(useTransferStore.getState().tasks.some((task) => task.saving)).toBe(false);
  });

  it("adds no action on iOS", async () => {
    useDevice(IPHONE);
    enqueueDownload("s1", { remotePath: "/srv/a.pdf", localPath: "nexterm-mobile-download:a.pdf" });
    await settled();
    expect(h.toast.mock.calls).toEqual([["success", "Downloaded to App downloads folder/a.pdf"]]);
  });
});

it("maps extensions to MIME types and leaves unknown ones generic", () => {
  expect(["a.TXT", "b.tar.gz", "c.log", "noext", "x.constructor"].map(downloadMime)).toEqual([
    "text/plain", "application/gzip", "application/octet-stream", "application/octet-stream", "application/octet-stream",
  ]);
});
