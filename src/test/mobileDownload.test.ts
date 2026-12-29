/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const h = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return { listeners: new Set<(payload: unknown) => void>(), events: new Map<string, (payload: unknown) => void>(), saveDialog: vi.fn(), ready: vi.fn(), settle: vi.fn(), release: vi.fn(), pending: vi.fn(), discard: vi.fn(), share: vi.fn(), status: vi.fn(), authorize: vi.fn(), download: vi.fn(), packDownload: vi.fn(), toast: vi.fn() };
});

vi.mock("../ipc/wails", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../ipc/wails")>()),
  saveWailsFile: h.saveDialog,
  listenWailsEvent: async (event: string, handler: (payload: unknown) => void) => {
    h.events.set(event, handler);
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
    localFileApi: { ...actual.localFileApi, authorizeFolder: h.authorize, saveReady: h.ready, settleSave: h.settle, releaseSave: h.release, pendingSaves: h.pending, discardPicked: h.discard, share: h.share },
    terminalApi: { ...actual.terminalApi, recordingStatus: h.status },
  };
});

import { useUi } from "../app/store";
import { announceMobileSave, finishSave, pickDownloadTarget, pickSavePath } from "../ui/dialogs";
import { downloadMime, canShareNative, shareMobileTarget, takeDownloadShare } from "../ui/mobileDownload";
import { installMobileFiles } from "../features/files/mobileRecovery";
import { discardStaged } from "../ui/dialogs";
import { cancelTransferTask, enqueueDownload, enqueueDownloadBatch, resetTransferQueue, useTransferStore } from "../features/files/transferStore";

const DIR = "/storage/emulated/0/Android/data/com.example.nexterm/files/Download";
const ANDROID = "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36";
const IPHONE = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)";
const LINUX = "Mozilla/5.0 (X11; Linux x86_64)";

const URI = "content://media/external/downloads/7";
const bridge = { publishDownload: vi.fn(), deleteDownload: vi.fn(() => Promise.resolve(true)), shareFile: vi.fn() };

function emitPublished(requestId: unknown, uri: string): void {
  for (const listener of [...h.listeners]) listener({ requestId, uri });
}

// Answers every publish request like the Java side: accepted at once, the event later.
function answerWith(uri: string) {
  return (requestId: string) => {
    setTimeout(() => emitPublished(requestId, uri), 0);
    return Promise.resolve(true);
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
  h.ready.mockImplementation(async (path: string) => {
    const [, folder = "", name] = /^nexterm-mobile-download:(dl-[^/]+\/)?(?:.*[\\/])?([^\\/]+)$/.exec(path)!;
    return { path: `${DIR}/${folder}${name}` };
  });
  h.settle.mockResolvedValue(null);
  h.release.mockImplementation(async (path: string) => ({ path }));
  h.discard.mockResolvedValue(null);
  h.share.mockResolvedValue(true);
  bridge.publishDownload.mockReset();
  bridge.publishDownload.mockImplementation(answerWith(URI));
  bridge.shareFile.mockResolvedValue(true);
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
    await expect(pickSavePath("audit.csv")).resolves.toMatch(/^nexterm-mobile-download:dl-[0-9a-z]{8,64}\/audit\.csv$/);
    await expect(pickDownloadTarget("audit.csv")).resolves.toMatch(/^nexterm-mobile-download:dl-[0-9a-z]{8,64}\/audit\.csv$/);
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
    ["refuses the request", () => bridge.publishDownload.mockResolvedValue(false)],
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
    bridge.publishDownload.mockResolvedValue(true);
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
    bridge.publishDownload.mockResolvedValue(true);
    const saving = finishSave("nexterm-mobile-download:a.bin", "a.bin");
    await vi.waitFor(() => expect(bridge.publishDownload).toHaveBeenCalled());
    window.dispatchEvent(new Event("pagehide"));
    await expect(saving).resolves.toBe("App downloads folder/a.bin");
    expect(bridge.deleteDownload).not.toHaveBeenCalled();
    expect(h.listeners.size).toBe(0);
  });

  it("keeps iOS in the Files app and records a share entry", async () => {
    useDevice(IPHONE);
    await expect(finishSave("nexterm-mobile-download:a.txt", "a.txt")).resolves.toBe("App downloads folder/a.txt");
    expect(bridge.publishDownload).not.toHaveBeenCalled();
    expect(takeDownloadShare("nexterm-mobile-download:a.txt")).toEqual({
      source: `${DIR}/a.txt`,
      mime: "text/plain",
      published: false,
    });
  });

  it("announces where an export went and shares it on Android and iOS", async () => {
    useDevice(ANDROID);
    await announceMobileSave("nexterm-mobile-download:assets.nxbm", "assets.nxbm");
    const [kind, text, action] = h.toast.mock.calls[0];
    expect([kind, text, action.label]).toEqual(["success", "Saved to Downloads/NexTerm", "Share"]);
    action.onSelect();
    expect(bridge.shareFile).toHaveBeenCalledWith("content://media/external/downloads/7", "application/octet-stream");

    h.toast.mockClear();
    useDevice(IPHONE);
    await announceMobileSave("nexterm-mobile-download:debug.zip", "debug.zip");
    const [iosKind, iosText, iosAction] = h.toast.mock.calls[0];
    expect([iosKind, iosText, iosAction.label]).toEqual(["success", "Saved to App downloads folder/debug.zip", "Share"]);
    iosAction.onSelect();
    await vi.waitFor(() => expect(h.share).toHaveBeenCalledWith(`${DIR}/debug.zip`));
  });

  it("opens the native share sheet directly via shareMobileTarget on Android and iOS", async () => {
    useDevice(ANDROID);
    expect(canShareNative()).toBe(true);
    await expect(shareMobileTarget("nexterm-mobile-download:diag.zip", "diag.zip")).resolves.toBe("Downloads/NexTerm");
    expect(bridge.shareFile).toHaveBeenCalledWith(URI, "application/zip");

    useDevice(IPHONE);
    delete (window as unknown as { wails?: unknown }).wails;
    expect(canShareNative()).toBe(true);
    await expect(shareMobileTarget("nexterm-mobile-download:diag.zip", "diag.zip")).resolves.toBe("App downloads folder/diag.zip");
    expect(h.share).toHaveBeenCalledWith(`${DIR}/diag.zip`);

    h.share.mockResolvedValueOnce(false);
    await expect(shareMobileTarget("nexterm-mobile-download:diag.zip", "diag.zip")).resolves.toBeNull();
    expect(h.toast).toHaveBeenLastCalledWith("error", expect.stringContaining("Cannot share"));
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
    bridge.shareFile.mockResolvedValue(false);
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

  it("shows a download as saving until it is published, keeps another host's same-named file apart and ignores a cancel", async () => {
    useDevice(ANDROID);
    bridge.publishDownload.mockResolvedValue(true);
    enqueueDownload("s1", { remotePath: "/one/same.txt", localPath: (await pickDownloadTarget("same.txt"))! });
    enqueueDownload("s2", { remotePath: "/two/same.txt", localPath: (await pickDownloadTarget("same.txt"))! });
    await vi.waitFor(() => expect(useTransferStore.getState().tasks[0]).toMatchObject({ status: "running", saving: true }));
    cancelTransferTask(useTransferStore.getState().tasks[0].id);
    expect(useTransferStore.getState().tasks[0].cancelling).not.toBe(true);
    await vi.waitFor(() => expect(bridge.publishDownload).toHaveBeenCalledTimes(2));
    const [first, second] = bridge.publishDownload.mock.calls;
    expect(first[1]).not.toBe(second[1]);
    expect([first[2], second[2]]).toEqual(["same.txt", "same.txt"]);
    emitPublished(bridge.publishDownload.mock.calls[0][0], URI);
    emitPublished(bridge.publishDownload.mock.calls[1][0], URI);
    await settled();
    expect(h.download).toHaveBeenCalledTimes(2);
    expect(useTransferStore.getState().tasks.some((task) => task.saving)).toBe(false);
  });

  it("offers Share on iOS through local_file_share", async () => {
    useDevice(IPHONE);
    enqueueDownload("s1", { remotePath: "/srv/a.pdf", localPath: "nexterm-mobile-download:a.pdf" });
    await settled();
    const [kind, text, action] = h.toast.mock.calls[0];
    expect([kind, text, action.label]).toEqual(["success", "Downloaded to App downloads folder/a.pdf", "Share"]);
    action.onSelect();
    await vi.waitFor(() => expect(h.share).toHaveBeenCalledWith(`${DIR}/a.pdf`));
  });
});

it("maps extensions to MIME types and leaves unknown ones generic", () => {
  expect(["a.TXT", "b.tar.gz", "c.log", "noext", "x.constructor"].map(downloadMime)).toEqual([
    "text/plain", "application/gzip", "application/octet-stream", "application/octet-stream", "application/octet-stream",
  ]);
});

describe("the record of a save", () => {
  it("goes once the file is published or this Android cannot publish, and stays after a failed copy", async () => {
    useDevice(ANDROID);
    const path = `${DIR}/a.txt`;
    await finishSave("nexterm-mobile-download:a.txt", "a.txt");
    expect(h.settle.mock.calls).toEqual([[path, true]]);

    h.settle.mockClear();
    await announceMobileSave("nexterm-mobile-download:a.txt", "a.txt", { keepPrivate: true });
    bridge.publishDownload.mockResolvedValueOnce(false);
    await finishSave("nexterm-mobile-download:a.txt", "a.txt");
    expect(h.settle.mock.calls).toEqual([[path, false]]);
    expect(h.release.mock.calls).toEqual([[path]]);
    h.release.mockResolvedValueOnce({ path: `${DIR}/a (1).txt` });
    bridge.publishDownload.mockResolvedValueOnce(false);
    await expect(finishSave("nexterm-mobile-download:dl-12345678/a.txt", "a.txt")).resolves.toBe("App downloads folder/a (1).txt");

    h.settle.mockClear();
    bridge.publishDownload.mockImplementationOnce(answerWith(""));
    await finishSave("nexterm-mobile-download:a.txt", "a.txt");
    expect(h.settle).not.toHaveBeenCalled();
  });

  it("names the free name iOS chose", async () => {
    useDevice(IPHONE);
    h.ready.mockResolvedValue({ path: "/var/mobile/Documents/a (1).txt" });
    await expect(finishSave("nexterm-mobile-download:dl-12345678/a.txt", "a.txt")).resolves.toBe("App downloads folder/a (1).txt");
  });
});

describe("the start of the Android app", () => {
  const save = (name: string, state: string, tabId?: string) => ({ path: `${DIR}/dl-1/${name}`, name, state, tabId, run: "r" });

  it("publishes complete files, drops cut-off ones and waits for one still being written", async () => {
    useDevice(ANDROID);
    vi.useFakeTimers();
    try {
      h.pending.mockResolvedValueOnce({ saves: [save("done.txt", "ready"), save("part.txt", "interrupted"), save("cancelled.txt", "failed"), save("busy.txt", "active")] });
      installMobileFiles();
      await vi.advanceTimersByTimeAsync(100);
      expect(bridge.publishDownload.mock.calls.map((call) => call[2])).toEqual(["done.txt"]);
      expect(h.settle.mock.calls).toEqual(["done.txt", "part.txt", "cancelled.txt"].map((name) => [`${DIR}/dl-1/${name}`, true]));
      expect(h.toast.mock.calls.map(([kind, text]) => [kind, text])).toEqual([
        ["success", "Finished saving done.txt to Downloads/NexTerm"],
        ["error", "The download of part.txt was interrupted when the app closed or reloaded; download it again"],
      ]);

      // A download this page began meanwhile is not touched.
      h.pending.mockResolvedValueOnce({ saves: [save("busy.txt", "ready"), save("own.txt", "ready")] });
      await vi.advanceTimersByTimeAsync(6000);
      expect(bridge.publishDownload.mock.calls.map((call) => call[2])).toEqual(["done.txt", "busy.txt"]);
      expect(h.pending).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("publishes a recording of the page before once it has ended", async () => {
    useDevice(ANDROID);
    h.pending.mockResolvedValueOnce({ saves: [save("web.log", "recording", "k1")] });
    h.status.mockResolvedValueOnce({ tabId: "k1", state: "running", bytes: 1, generation: 3 });
    installMobileFiles();
    await vi.waitFor(() => expect(h.status).toHaveBeenCalled());
    expect(bridge.publishDownload).not.toHaveBeenCalled();
    useUi.getState().setRecordingStatus({ tabId: "k1", state: "stopped", bytes: 1, generation: 3 });
    await vi.waitFor(() => expect(h.toast).toHaveBeenCalledWith("success", "Saved to Downloads/NexTerm", expect.anything()));
    expect(bridge.publishDownload).toHaveBeenCalledTimes(1);
  });

  it("names the picked files that could not be read and a large one being copied", () => {
    useDevice(ANDROID);
    h.pending.mockResolvedValue({ saves: [] });
    installMobileFiles();
    h.events.get("common:pickFailed")!({ names: ["a.key", "b.txt"] });
    h.events.get("common:pickPreparing")!({ name: "c.iso", size: 64 * 1024 * 1024 });
    expect(h.toast.mock.calls[0]).toEqual(["error", "Could not read, so left out: a.key, b.txt"]);
    expect(h.toast.mock.calls[1]).toEqual(["info", expect.stringContaining("c.iso")]);
  });

  it("does nothing on iOS", () => {
    useDevice(IPHONE);
    installMobileFiles();
    expect(h.pending).not.toHaveBeenCalled();
  });
});

it("deletes only copies of the Android document picker", async () => {
  const copy = "/data/user/0/com.example.nexterm/cache/wails-picker/p123/id_rsa";
  await discardStaged(copy);
  await discardStaged("/home/me/.ssh/id_rsa");
  await discardStaged("nexterm-mobile-download:a.txt");
  expect(h.discard.mock.calls).toEqual([[copy]]);
});
