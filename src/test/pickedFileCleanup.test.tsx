/** @vitest-environment jsdom */
import { createElement } from "react";
import { act } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { mountWithClient } from "./features/reactTestUtils";

const h = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return { files: vi.fn(), key: vi.fn(), discard: vi.fn(async () => null), upload: vi.fn(), choose: vi.fn() };
});

vi.mock("../ipc/wails", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../ipc/wails")>()),
  openWailsFiles: h.files,
  openWailsFile: h.key,
}));
vi.mock("../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../ipc/events")>()),
  listenEvent: async () => () => undefined,
}));
vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return { ...actual, fsApi: { ...actual.fsApi, upload: h.upload }, localFileApi: { ...actual.localFileApi, discardPicked: h.discard } };
});

import { registerDialogHandlers } from "../ui/dialogs";
import { useUi } from "../app/store";
import { useInlineKeyPicker } from "../features/credentials/keyStaging";
import { pickMultiFileUpload } from "../features/files/transferActions";
import { cancelTransferTask, canRestartTransfer, clearFinishedTransfers, resetTransferQueue, useTransferStore } from "../features/files/transferStore";
import { installTrzszPickers, releaseTrzszPicks, uninstallTrzszPickers, type TrzszFileDeps } from "../features/terminal/trzsz/trzszFiles";

const COPIES = ["/data/user/0/app/cache/wails-picker/p1/a.txt", "/data/user/0/app/cache/wails-picker/p2/b.txt"];
const discarded = () => [...new Set((h.discard.mock.calls as unknown as string[][]).map(([path]) => path))].sort();

beforeEach(() => {
  resetTransferQueue();
  vi.clearAllMocks();
  h.files.mockResolvedValue(COPIES);
  useUi.setState({ pushToast: vi.fn() });
});

describe("copies of picked files", () => {
  it("are deleted after the upload, and after a failed one once it is cleared", async () => {
    h.upload.mockResolvedValueOnce(1).mockRejectedValueOnce(new Error("disk full"));
    await pickMultiFileUpload({ sessionId: "s1", dir: "/srv", knownSiblings: [] });
    await vi.waitFor(() => expect(useTransferStore.getState().tasks.map((task) => task.status)).toEqual(["done", "failed"]));
    // The failed upload can still be restarted from its copy.
    expect(discarded()).toEqual([COPIES[0]]);
    clearFinishedTransfers("global");
    await vi.waitFor(() => expect(discarded()).toEqual(COPIES));
  });

  it("stay for a restart when a waiting upload is cancelled", async () => {
    const many = Array.from({ length: 12 }, (_, i) => `/data/user/0/app/cache/wails-picker/p${i + 10}/f${i}.txt`);
    h.files.mockResolvedValue(many);
    let finish = () => {};
    const uploading = new Promise<number>((resolve) => { finish = () => resolve(1); });
    h.upload.mockReturnValue(uploading);
    await pickMultiFileUpload({ sessionId: "s1", dir: "/srv", knownSiblings: [] });
    const waiting = useTransferStore.getState().tasks.find((task) => task.status === "queued")!;
    cancelTransferTask(waiting.id);
    const cancelled = () => useTransferStore.getState().tasks.find((task) => task.id === waiting.id);
    expect(cancelled()!.status).toBe("cancelled");
    expect(canRestartTransfer(cancelled()!)).toBe(true);
    expect(discarded()).toEqual([]);
    clearFinishedTransfers("global");
    await vi.waitFor(() => expect(discarded()).toEqual([waiting.localPath]));
    finish();
    await vi.waitFor(() => expect(useTransferStore.getState().tasks.every((task) => task.status === "done")).toBe(true));
    // The copies are deleted a moment after the call, which must not reach into the next test.
    h.discard.mockClear();
    clearFinishedTransfers("global");
    await vi.waitFor(() => expect(discarded()).toHaveLength(many.length - 1));
  });

  it("are deleted when the user cancels at a name conflict", async () => {
    registerDialogHandlers({ choose: async () => null } as never);
    const sibling = { name: "b.txt", path: "/srv/b.txt", kind: "file", size: 1 };
    await pickMultiFileUpload({ sessionId: "s1", dir: "/srv", knownSiblings: [sibling as never] });
    expect(h.upload).not.toHaveBeenCalled();
    expect(discarded()).toEqual(COPIES);
  });

  it("are deleted when the dialog that read a private key closes", async () => {
    h.key.mockResolvedValue(COPIES[0]);
    let picker: ReturnType<typeof useInlineKeyPicker> | undefined;
    const Probe = () => {
      picker = useInlineKeyPicker();
      return null;
    };
    const view = mountWithClient(createElement(Probe));
    await act(async () => void (await picker!.pick()));
    expect(h.discard).not.toHaveBeenCalled();
    view.unmount();
    await vi.waitFor(() => expect(discarded()).toEqual([COPIES[0]]));
  });

  it("are released once the trzsz upload is over", async () => {
    const win: { showOpenFilePicker?: (options?: unknown) => Promise<unknown> } = {};
    const release = vi.fn();
    installTrzszPickers(win, {
      desktop: true, ask: async () => true, context: () => ({ host: null }), openFiles: h.files, readRange: async () => ({ size: 1, contentBase64: "" }), releaseFiles: release,
    } as unknown as TrzszFileDeps);
    await win.showOpenFilePicker!({ id: "trzsz_upload" });
    expect(release).not.toHaveBeenCalled();
    releaseTrzszPicks();
    releaseTrzszPicks();
    expect(release.mock.calls).toEqual([[COPIES]]);
    uninstallTrzszPickers();
  });
});
