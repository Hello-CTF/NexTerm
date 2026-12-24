/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { click, deferred, flush, mount, waitFor, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  upload: vi.fn(),
  download: vi.fn(),
  write: vi.fn(),
  cancel: vi.fn(),
  discardTransfer: vi.fn(),
  stageFile: vi.fn(),
  finishSave: vi.fn(),
  discardStaged: vi.fn(),
  pickLocalFile: vi.fn(),
  pickSavePath: vi.fn(),
  isStagedPath: vi.fn(),
  listenEvent: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../ipc/commands", async () => {
  const { createFakeApi } = await import("../helpers/createFakeApi");
  return createFakeApi({
    fsApi: {
      upload: mocks.upload,
      download: mocks.download,
      write: mocks.write,
      cancel: mocks.cancel,
      discardTransfer: mocks.discardTransfer,
    },
  });
});

vi.mock("../../features/files/chunkedUpload", () => ({
  fileChunkSource: (file: File) => ({ size: file.size }),
  uploadChunked: mocks.write,
}));

vi.mock("../../ipc/events", () => ({
  EVENTS: { fsProgress: "fs://progress" },
  listenEvent: mocks.listenEvent,
}));

vi.mock("../../ui/dialogs", () => ({
  finishSave: mocks.finishSave,
  discardStaged: mocks.discardStaged,
  pickLocalFile: mocks.pickLocalFile,
  pickSavePath: mocks.pickSavePath,
  describeTarget: (path: string, name: string) => path || name,
}));

vi.mock("../../ipc/webFiles", () => ({
  isStagedPath: mocks.isStagedPath,
  stageFile: mocks.stageFile,
}));

import { useUi } from "../../app/store";
import type { SessionInfo } from "../../ipc/commands";
import { TransferPanel } from "../../features/files/TransferPanel";
import {
  clearFinishedTransfers as clearFinishedTransfersAction,
  enqueueDownload as enqueueDownloadAction,
  enqueueUploads as enqueueUploadsAction,
  cancelTransferTask,
  cancelTransfers,
  restartTransferTask,
  resetTransferQueue as resetTransferQueueAction,
  useTransferStore,
} from "../../features/files/transferStore";

function actSync<T>(callback: () => T): T {
  let result!: T;
  act(() => {
    result = callback();
  });
  return result;
}

function enqueueUploads(...args: Parameters<typeof enqueueUploadsAction>): string {
  return actSync(() => enqueueUploadsAction(...args));
}

function enqueueDownload(...args: Parameters<typeof enqueueDownloadAction>): string {
  return actSync(() => enqueueDownloadAction(...args));
}

function resetTransferQueue(): void {
  actSync(() => resetTransferQueueAction());
}

function clearFinishedTransfers(...args: Parameters<typeof clearFinishedTransfersAction>): void {
  actSync(() => clearFinishedTransfersAction(...args));
}

let progressHandler: ((event: { taskId: string; transferred: number; total: number; done: boolean; error?: string }) => void) | undefined;
let mounted: MountedView | undefined;

function session(index: number): SessionInfo {
  return {
    id: `s${index}`,
    assetId: `asset-${index}`,
    name: `host-${index}`,
    kind: "ssh",
    status: "connected",
    tabs: [],
    createdAt: 0,
  };
}

// Transfers that end only with the test: a slot stays taken until its transfer settles.
const held: (() => void)[] = [];
function heldTransfer(): Promise<number> {
  const pending = deferred<number>();
  held.push(() => pending.resolve(1));
  return pending.promise;
}

function emitProgress(taskId: string, transferred: number, total: number, done = false): void {
  act(() => {
    progressHandler?.({ taskId, transferred, total, done, ...(done ? { error: "stopped" } : {}) });
  });
}

function clickResume(): void {
  click(button(mounted!.container, "Resume this transfer"));
}

function mountPanel(): void {
  mounted = mount(createElement(TransferPanel, { sessionId: "s1" }));
}

function button(container: HTMLElement, title: string): HTMLButtonElement {
  const result = [...container.querySelectorAll("button")].find((candidate) => candidate.title === title);
  if (!result) throw new Error(`button not found: ${title}`);
  return result as HTMLButtonElement;
}

function hasButton(container: HTMLElement, title: string): boolean {
  return [...container.querySelectorAll("button")].some((candidate) => candidate.title === title);
}

beforeEach(() => {
  resetTransferQueue();
  vi.resetAllMocks();
  mounted = undefined;
  mocks.finishSave.mockImplementation(async (path: string) => path);
  mocks.discardStaged.mockResolvedValue(undefined);
  mocks.pickLocalFile.mockResolvedValue("/staged/new-source");
  mocks.pickSavePath.mockImplementation(async (name: string) => `/staged/new-${name}`);
  mocks.isStagedPath.mockReturnValue(true);
  mocks.write.mockResolvedValue(undefined);
  mocks.cancel.mockResolvedValue(true);
  mocks.discardTransfer.mockResolvedValue(null);
  mocks.listenEvent.mockImplementation(
    async (_topic: string, handler: (event: { taskId: string; transferred: number; total: number; done: boolean }) => void) => {
      progressHandler = handler;
      return () => {};
    },
  );
  useUi.setState({
    sessions: Array.from({ length: 6 }, (_, index) => session(index + 1)),
    workspaces: [],
    pushToast: mocks.toast,
  });
  useTransferStore.setState({ tasks: [] });
});

afterEach(async () => {
  mounted?.unmount();
  mounted = undefined;
  vi.useRealTimers();
  resetTransferQueue();
  for (const release of held.splice(0)) release();
  await flush();
});

describe("transfer task scheduling and progress", () => {
  it("runs several transfers of one host and leaves room for another host", async () => {
    const pending = Array.from({ length: 6 }, () => deferred<number>());
    for (const item of pending) mocks.upload.mockReturnValueOnce(item.promise);
    const items = Array.from({ length: 5 }, (_, index) => ({ localPath: `/local/a${index}`, remotePath: `/remote/a${index}` }));
    enqueueUploads("s1", items);
    enqueueUploads("s2", [{ localPath: "/local/b", remotePath: "/remote/b" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(4));
    const statuses = () => useTransferStore.getState().tasks.map((task) => task.status);
    expect(statuses()).toEqual(["running", "running", "running", "queued", "queued", "running"]);

    const tasks = useTransferStore.getState().tasks;
    emitProgress(tasks[0].id, 25, 100);
    emitProgress(tasks[5].id, 60, 200);
    expect(useTransferStore.getState().tasks.map((task) => task.transferred)).toEqual([25, 0, 0, 0, 0, 60]);

    pending[0].resolve(100);
    await waitFor(() => expect(statuses()[3]).toBe("running"));
    for (const item of pending) item.resolve(100);
    await waitFor(() => expect(statuses().every((status) => status === "done")).toBe(true));
  });

  it("never runs two transfers of one remote file at a time", async () => {
    const first = deferred<number>();
    mocks.upload.mockReturnValueOnce(first.promise).mockResolvedValueOnce(1);
    enqueueUploads("s1", [{ localPath: "/local/old", remotePath: "/remote/same" }]);
    enqueueUploads("s1", [{ localPath: "/local/new", remotePath: "/remote/same" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    expect(useTransferStore.getState().tasks[1].status).toBe("queued");
    first.resolve(1);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(2));
  });

  it("shows the total of a batch with its speed and the time left", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    mocks.upload.mockImplementation(heldTransfer);
    mountPanel();
    enqueueUploads("s1", [
      { localPath: "/local/a", remotePath: "/remote/a", size: 4096 },
      { localPath: "/local/b", remotePath: "/remote/b", size: 4096 },
    ]);
    const [task] = useTransferStore.getState().tasks;
    emitProgress(task.id, 0, 4096);
    vi.setSystemTime(Date.now() + 1000);
    emitProgress(task.id, 1024, 4096);
    const totals = mounted!.container.querySelector('[data-testid="transfer-totals"]')?.textContent;
    expect(totals).toContain("0 of 2 files");
    expect(totals).toContain("1.0 KiB of 8.0 KiB");
    expect(totals).toContain("0:07 left");
  });

  it("retries every failed transfer of the host at once and leaves the others alone", async () => {
    mocks.upload.mockRejectedValueOnce(new Error("lost")).mockRejectedValueOnce(new Error("lost")).mockResolvedValue(1);
    mocks.download.mockRejectedValueOnce(new Error("lost"));
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/local/a", remotePath: "/remote/a" }, { localPath: "/local/b", remotePath: "/remote/b" }]);
    enqueueDownload("s2", { remotePath: "/remote/c", localPath: "/staged/c" });
    await waitFor(() => expect(useTransferStore.getState().tasks.map((task) => task.status)).toEqual(["failed", "failed", "failed"]));
    const retry = [...mounted!.container.querySelectorAll("button")].find((item) => item.textContent === "Retry failed");
    click(retry!);
    await waitFor(() => expect(useTransferStore.getState().tasks.map((task) => task.status)).toEqual(["done", "done", "failed"]));
  });

  it("cancels everything that waits or runs with one button", async () => {
    mocks.upload.mockImplementation(heldTransfer);
    mountPanel();
    enqueueUploads("s1", Array.from({ length: 6 }, (_, index) => ({ localPath: `/local/${index}`, remotePath: `/remote/${index}` })));
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(3));
    click([...mounted!.container.querySelectorAll("button")].find((item) => item.textContent === "Cancel all")!);
    const tasks = useTransferStore.getState().tasks;
    expect(tasks.filter((task) => task.status === "cancelled")).toHaveLength(3);
    expect(mocks.cancel).toHaveBeenCalledTimes(3);
    await flush();
    expect(mocks.upload).toHaveBeenCalledTimes(3);
  });

  it("shows running and failed transfers first when a queue is too long to list", () => {
    mocks.upload.mockImplementation(heldTransfer);
    mountPanel();
    enqueueUploads("s1", Array.from({ length: 500 }, (_, index) => ({ localPath: `/local/${index}`, remotePath: `/remote/${index}` })));
    const last = useTransferStore.getState().tasks[499].id;
    act(() => useTransferStore.setState((state) => ({ tasks: state.tasks.map((task) => (task.id === last ? { ...task, status: "failed" as const } : task)) })));
    expect(mounted!.container.querySelectorAll("[data-task-key]")).toHaveLength(200);
    expect(mounted!.container.querySelector(`[data-task-key="${last}"]`)).not.toBeNull();
    expect(mounted!.container.textContent).toContain("300 more are not shown");
  });

  it("caps global running transfers at four and admits queued work as slots settle", async () => {
    const pending = Array.from({ length: 6 }, () => deferred<number>());
    for (const item of pending) mocks.upload.mockReturnValueOnce(item.promise);
    for (let index = 0; index < 6; index += 1) {
      enqueueUploads(`s${index + 1}`, [
        { localPath: `/local/${index}`, remotePath: `/remote/${index}` },
      ]);
    }
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(4));
    expect(useTransferStore.getState().tasks.map((task) => task.status)).toEqual([
      "running",
      "running",
      "running",
      "running",
      "queued",
      "queued",
    ]);

    pending[0].resolve(100);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(5));
    pending[1].resolve(100);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(6));
    for (const item of pending.slice(2)) item.resolve(100);
    await waitFor(() =>
      expect(useTransferStore.getState().tasks.every((task) => task.status === "done")).toBe(true),
    );
  });

  it("cancels a running task by id without releasing its host slot before the IPC settles", async () => {
    const running = [deferred<number>(), deferred<number>(), deferred<number>()];
    for (const item of running) mocks.upload.mockReturnValueOnce(item.promise);
    mocks.upload.mockResolvedValue(100);
    mountPanel();
    enqueueUploads("s1", Array.from({ length: 4 }, (_, index) => ({ localPath: `/local/a${index}`, remotePath: `/remote/a${index}` })));
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(3));
    const task = useTransferStore.getState().tasks[0];

    click(button(mounted!.container, "Cancel this transfer task"));
    await waitFor(() => expect(mocks.cancel).toHaveBeenCalledWith(task.id, task.attemptId));
    expect(useTransferStore.getState().tasks[0].cancelling).toBe(true);
    expect(mocks.upload).toHaveBeenCalledTimes(3);

    running[0].reject({ code: "cancelled", message: "The file transfer was canceled" });
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("cancelled"));
    await waitFor(() => expect(useTransferStore.getState().tasks[3].status).toBe("done"));
    for (const item of running) item.resolve(100);
    await waitFor(() => expect(useTransferStore.getState().tasks.some((item) => item.status === "running")).toBe(false));
  });

  it("does not accept a false cancel result or disguise a later real failure", async () => {
    const pending = deferred<number>();
    mocks.upload.mockReturnValueOnce(pending.promise);
    mocks.cancel.mockResolvedValueOnce(false);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/local/false-cancel", remotePath: "/remote/false-cancel" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));

    click(button(mounted!.container, "Cancel this transfer task"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].error).toContain("had no effect"));
    expect(useTransferStore.getState().tasks[0].status).toBe("running");
    expect(useTransferStore.getState().tasks[0].cancelling).toBe(false);
    pending.reject(new Error("real failure"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    expect(useTransferStore.getState().tasks[0].error).toBe("real failure");
    // The reason is rendered as text in the row that wraps on touch screens, not only as a tooltip.
    await waitFor(() => expect(mounted!.container.querySelector(".nx-xfer-error")?.textContent).toBe("real failure"));
  });

  it("shows a persistent result when an accepted cancellation does not settle", async () => {
    const pending = deferred<number>();
    mocks.upload.mockReturnValueOnce(pending.promise);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/local/stuck-cancel", remotePath: "/remote/stuck-cancel" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    vi.useFakeTimers();
    click(button(mounted!.container, "Cancel this transfer task"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(useTransferStore.getState().tasks[0].cancelAccepted).toBe(true);
    act(() => {
      vi.advanceTimersByTime(10_000);
    });
    expect(useTransferStore.getState().tasks[0].status).toBe("running");
    expect(useTransferStore.getState().tasks[0].cancelling).toBe(false);
    expect(useTransferStore.getState().tasks[0].error).toContain("the transfer has not stopped");
    expect(mounted!.container.textContent).toContain("the transfer has not stopped");
    vi.useRealTimers();
    pending.reject({ code: "cancelled", message: "The file transfer was canceled" });
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("cancelled"));
  });

  it("waits for cancel acceptance when the transfer cancelled response arrives first", async () => {
    const transfer = deferred<number>();
    const cancel = deferred<boolean>();
    mocks.upload.mockReturnValueOnce(transfer.promise);
    mocks.cancel.mockReturnValueOnce(cancel.promise);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/local/reordered", remotePath: "/remote/reordered" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    click(button(mounted!.container, "Cancel this transfer task"));

    transfer.reject({ code: "cancelled", message: "The file transfer was canceled" });
    await flush();
    expect(useTransferStore.getState().tasks[0].status).toBe("running");
    cancel.resolve(true);
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("cancelled"));
  });

  it("settles an unconfirmed cancellation after 10 seconds, releases the slot, and ignores late acceptance", async () => {
    const firstTransfer = deferred<number>();
    const secondTransfer = deferred<number>();
    const cancel = deferred<boolean>();
    mocks.upload.mockReturnValueOnce(firstTransfer.promise).mockReturnValueOnce(secondTransfer.promise);
    mocks.cancel.mockReturnValueOnce(cancel.promise);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/local/hung-cancel", remotePath: "/remote/hung-cancel" }]);
    enqueueUploads("s1", [{ localPath: "/local/next", remotePath: "/remote/hung-cancel" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    vi.useFakeTimers();
    click(button(mounted!.container, "Cancel this transfer task"));
    firstTransfer.reject({ code: "cancelled", message: "The file transfer was canceled" });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(useTransferStore.getState().tasks[0].status).toBe("running");

    act(() => {
      vi.advanceTimersByTime(10_000);
    });
    vi.useRealTimers();
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    expect(useTransferStore.getState().tasks[0].error).toContain("is unconfirmed");
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(2));

    cancel.resolve(true);
    await flush();
    expect(useTransferStore.getState().tasks[0].status).toBe("failed");
    expect(useTransferStore.getState().tasks[0].error).toContain("is unconfirmed");
    expect(useTransferStore.getState().tasks[1].status).toBe("running");
    secondTransfer.resolve(100);
    await waitFor(() => expect(useTransferStore.getState().tasks[1].status).toBe("done"));
  });

  for (const lateOutcome of ["resolve_true", "resolve_false", "reject"] as const) {
    it(`keeps the first unconfirmed outcome when ${lateOutcome} arrives after timeout but before the transfer ends`, async () => {
      const firstTransfer = deferred<number>();
      const secondTransfer = deferred<number>();
      const cancel = deferred<boolean>();
      mocks.upload.mockReturnValueOnce(firstTransfer.promise).mockReturnValueOnce(secondTransfer.promise);
      mocks.cancel.mockReturnValueOnce(cancel.promise);
      mountPanel();
      enqueueUploads("s1", [{ localPath: "/local/timeout-first", remotePath: "/remote/timeout-first" }]);
      enqueueUploads("s1", [{ localPath: "/local/after-timeout", remotePath: "/remote/timeout-first" }]);
      await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
      vi.useFakeTimers();
      click(button(mounted!.container, "Cancel this transfer task"));
      act(() => {
        vi.advanceTimersByTime(10_000);
      });
      const timeoutError = useTransferStore.getState().tasks[0].error;
      expect(timeoutError).toContain("has not been confirmed by the backend");
      expect(useTransferStore.getState().tasks[0].status).toBe("running");
      expect(mocks.upload).toHaveBeenCalledTimes(1);

      if (lateOutcome === "reject") {
        cancel.reject(new Error("late rejection"));
      } else {
        cancel.resolve(lateOutcome === "resolve_true");
      }
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(useTransferStore.getState().tasks[0].error).toBe(timeoutError);
      expect(useTransferStore.getState().tasks[0].cancelAccepted).not.toBe(true);
      expect(mocks.upload).toHaveBeenCalledTimes(1);

      vi.useRealTimers();
      firstTransfer.reject({ code: "cancelled", message: "The file transfer was canceled" });
      await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
      expect(useTransferStore.getState().tasks[0].error).toContain("is unconfirmed");
      await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(2));
      secondTransfer.resolve(100);
      await waitFor(() => expect(useTransferStore.getState().tasks[1].status).toBe("done"));
    });
  }

  it("reset wakes a pending cancellation wait and isolates the next task from late acceptance", async () => {
    const firstTransfer = deferred<number>();
    const secondTransfer = deferred<number>();
    const cancel = deferred<boolean>();
    mocks.upload.mockReturnValueOnce(firstTransfer.promise).mockReturnValueOnce(secondTransfer.promise);
    mocks.cancel.mockReturnValueOnce(cancel.promise);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/local/reset-cancel", remotePath: "/remote/reset-cancel" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    click(button(mounted!.container, "Cancel this transfer task"));
    firstTransfer.reject({ code: "cancelled", message: "The file transfer was canceled" });
    await flush();
    expect(useTransferStore.getState().tasks[0].status).toBe("running");

    resetTransferQueue();
    enqueueUploads("s1", [{ localPath: "/local/after-reset", remotePath: "/remote/after-reset" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(2));
    cancel.resolve(true);
    await flush();
    expect(useTransferStore.getState().tasks).toHaveLength(1);
    expect(useTransferStore.getState().tasks[0].remotePath).toBe("/remote/after-reset");
    expect(useTransferStore.getState().tasks[0].status).toBe("running");
    expect(useTransferStore.getState().tasks[0].error).toBeUndefined();
    secondTransfer.resolve(100);
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));
  });

  it("does not let a late cancel rejection replace a real transfer failure", async () => {
    const transfer = deferred<number>();
    const cancel = deferred<boolean>();
    mocks.upload.mockReturnValueOnce(transfer.promise);
    mocks.cancel.mockReturnValueOnce(cancel.promise);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/local/real-error", remotePath: "/remote/real-error" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    click(button(mounted!.container, "Cancel this transfer task"));

    transfer.reject(new Error("real failure"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    expect(useTransferStore.getState().tasks[0].error).toBe("real failure");
    cancel.reject(new Error("late cancel rejection"));
    await flush();
    expect(useTransferStore.getState().tasks[0].error).toBe("real failure");
  });

  it("ignores a stale cancel rejection and preserves the new attempt timeout", async () => {
    const firstTransfer = deferred<number>();
    const secondTransfer = deferred<number>();
    const firstCancel = deferred<boolean>();
    const secondCancel = deferred<boolean>();
    mocks.upload.mockReturnValueOnce(firstTransfer.promise).mockReturnValueOnce(secondTransfer.promise);
    mocks.cancel.mockReturnValueOnce(firstCancel.promise).mockReturnValueOnce(secondCancel.promise);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/staged/stale-cancel", remotePath: "/remote/stale-cancel" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    const task = useTransferStore.getState().tasks[0];
    click(button(mounted!.container, "Cancel this transfer task"));
    emitProgress(task.id, 30, 100, true);
    firstTransfer.reject(new Error("first failure"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));

    clickResume();
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(2));
    vi.useFakeTimers();
    click(button(mounted!.container, "Cancel this transfer task"));
    secondCancel.resolve(true);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    firstCancel.reject(new Error("stale cancel rejection"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(useTransferStore.getState().tasks[0].cancelling).toBe(true);
    expect(useTransferStore.getState().tasks[0].error).toBeUndefined();
    act(() => {
      vi.advanceTimersByTime(10_000);
    });
    expect(useTransferStore.getState().tasks[0].error).toContain("the transfer has not stopped");
    vi.useRealTimers();
    secondTransfer.reject({ code: "cancelled", message: "The file transfer was canceled" });
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("cancelled"));
  });

  it("reset discards queued paths immediately but an active transfer only after it settles", async () => {
    const active = deferred<number>();
    mocks.download.mockReturnValueOnce(active.promise);
    enqueueDownload("s1", { remotePath: "/remote/same", localPath: "/staged/old" });
    enqueueUploads("s1", [{ localPath: "/staged/queued", remotePath: "/remote/same" }]);
    await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(1));

    resetTransferQueue();
    expect(mocks.discardStaged).toHaveBeenCalledWith("/staged/queued");
    expect(mocks.discardStaged).not.toHaveBeenCalledWith("/staged/old");
    active.resolve(100);
    await waitFor(() => expect(mocks.discardStaged).toHaveBeenCalledWith("/staged/old"));
    expect(mocks.finishSave).not.toHaveBeenCalled();
  });

  it("reset has the backend forget what an active transfer kept once it settles", async () => {
    const active = deferred<number>();
    mocks.download.mockReturnValueOnce(active.promise);
    enqueueDownload("s1", { remotePath: "/remote/a", localPath: "/staged/a" });
    await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(1));
    const { id } = useTransferStore.getState().tasks[0];
    resetTransferQueue();
    expect(mocks.discardTransfer).not.toHaveBeenCalled();
    active.reject(new Error("lost"));
    await waitFor(() => expect(mocks.discardTransfer).toHaveBeenCalledWith(id));
  });

  it("never runs two downloads into one local file at a time", async () => {
    const first = deferred<number>();
    mocks.download.mockReturnValueOnce(first.promise).mockResolvedValueOnce(1);
    enqueueDownload("s1", { remotePath: "/remote/a", localPath: "/staged/same" });
    enqueueDownload("s2", { remotePath: "/remote/b", localPath: "/staged/same" });
    await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(1));
    expect(useTransferStore.getState().tasks[1].status).toBe("queued");
    first.resolve(1);
    await waitFor(() => expect(useTransferStore.getState().tasks.map((task) => task.status)).toEqual(["done", "done"]));
  });

  it.each(["staging_quota", "too_large"])("waits for space on the server while other transfers hold it, and fails without them (%s)", async (reason) => {
    const quota = { code: "internal", message: "full", detail: { resource: "local_staging", reason } };
    const other = deferred<number>();
    mocks.download.mockReturnValueOnce(other.promise).mockRejectedValueOnce(quota).mockRejectedValueOnce(quota);
    enqueueDownload("s1", { remotePath: "/remote/big", localPath: "/staged/big" });
    enqueueDownload("s1", { remotePath: "/remote/next", localPath: "/staged/next" });
    await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(2));
    await act(flush);
    expect(useTransferStore.getState().tasks.map((task) => task.status)).toEqual(["running", "queued"]);
    expect(mocks.download).toHaveBeenCalledTimes(2);
    expect(mocks.discardStaged).not.toHaveBeenCalled();
    other.resolve(1);
    await waitFor(() => expect(useTransferStore.getState().tasks.map((task) => task.status)).toEqual(["done", "failed"]));
    expect(mocks.download).toHaveBeenCalledTimes(3);
  });

  it("does not leave downloads waiting for each other when the server refuses all of them at once", async () => {
    const quota = { code: "internal", message: "full", detail: { resource: "local_staging", reason: "staging_quota" } };
    mocks.download.mockRejectedValue(quota);
    enqueueDownload("s1", { remotePath: "/remote/a", localPath: "/staged/a" });
    enqueueDownload("s1", { remotePath: "/remote/b", localPath: "/staged/b" });
    await waitFor(() => expect(useTransferStore.getState().tasks.map((task) => task.status)).toEqual(["failed", "failed"]));
    expect(mocks.download.mock.calls.length).toBeLessThanOrEqual(5);
  });

  it("restarts a waiting browser upload cancelled by either button from its file", async () => {
    const cancels: [string, (id: string) => void][] = [["one", cancelTransferTask], ["all", () => cancelTransfers("global")]];
    for (const [name, cancel] of cancels) {
      const blocker = deferred<number>();
      mocks.upload.mockReturnValueOnce(blocker.promise);
      enqueueUploads("s1", [
        { localPath: "/staged/blocker", remotePath: `/remote/${name}` },
        { localPath: `/staged/${name}`, remotePath: `/remote/${name}`, file: new File(["x"], "x") },
      ]);
      const { id } = useTransferStore.getState().tasks.at(-1)!;
      act(() => cancel(id));
      expect(mocks.discardStaged).toHaveBeenCalledWith(`/staged/${name}`);
      blocker.resolve(1);
      await act(flush);
      mocks.stageFile.mockResolvedValueOnce({ id: name, path: `/staged/again-${name}` });
      mocks.upload.mockResolvedValueOnce(1);
      await act(() => restartTransferTask(id));
      await waitFor(() => expect(useTransferStore.getState().tasks.at(-1)!.status).toBe("done"));
      expect(mocks.upload.mock.calls.at(-1)![1]).toBe(`/staged/again-${name}`);
    }
  });
});

describe("transfer resume eligibility", () => {
  it("resumes a download with the same task id only while its staged partial remains available", async () => {
    const first = deferred<number>();
    mocks.download.mockReturnValueOnce(first.promise).mockResolvedValueOnce(100);
    mountPanel();
    enqueueDownload("s1", { remotePath: "/remote/file", localPath: "/staged/file" });
    await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(1));
    const task = useTransferStore.getState().tasks[0];
    emitProgress(task.id, 40, 100, true);
    first.reject(new Error("connection reset"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    await waitFor(() => expect(button(mounted!.container, "Resume this transfer")).toBeTruthy());
    expect(mocks.discardStaged).not.toHaveBeenCalledWith("/staged/file");

    clickResume();
    await waitFor(() =>
      expect(mocks.download).toHaveBeenNthCalledWith(2, "s1", "/remote/file", "/staged/file", true, task.id, expect.any(String)),
    );
    expect(mocks.download.mock.calls[1][5]).not.toBe(task.attemptId);
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));
    expect(mocks.finishSave).toHaveBeenCalledWith("/staged/file", "file");
  });

  it("continues a failed upload and starts a cancelled one over", async () => {
    const first = deferred<number>();
    const second = deferred<number>();
    mocks.upload.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise).mockResolvedValue(100);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/staged/big", remotePath: "/remote/big" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    const task = useTransferStore.getState().tasks[0];
    emitProgress(task.id, 30, 100, true);
    first.reject(new Error("connection reset"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    expect(hasButton(mounted!.container, "Retransfer this transfer task from the start")).toBe(false);
    expect(mocks.discardStaged).not.toHaveBeenCalledWith("/staged/big");

    clickResume();
    await waitFor(() =>
      expect(mocks.upload).toHaveBeenNthCalledWith(2, "s1", "/staged/big", "/remote/big", true, task.id, expect.any(String)),
    );
    click(button(mounted!.container, "Cancel this transfer task"));
    second.reject({ code: "cancelled", message: "cancelled" });
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("cancelled"));
    expect(hasButton(mounted!.container, "Resume this transfer")).toBe(false);
    click(button(mounted!.container, "Retransfer this transfer task from the start"));
    await waitFor(() =>
      expect(mocks.upload).toHaveBeenNthCalledWith(3, "s1", "/staged/big", "/remote/big", false, task.id, expect.any(String)),
    );
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));
  });

  it("starts a download over that failed before its first byte", async () => {
    mocks.download.mockRejectedValueOnce(new Error("lost")).mockResolvedValueOnce(1);
    mountPanel();
    enqueueDownload("s1", { remotePath: "/remote/file", localPath: "/staged/file" });
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    expect(mocks.discardStaged).not.toHaveBeenCalled();
    click(button(mounted!.container, "Retransfer this transfer task from the start"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));
    expect(mocks.download).toHaveBeenLastCalledWith("s1", "/remote/file", "/staged/file", false, expect.any(String), expect.any(String));
  });

  it("stages a browser file when its turn comes and again for a retry from the start", async () => {
    mocks.stageFile.mockResolvedValueOnce({ id: "1", path: "/staged/one" }).mockResolvedValueOnce({ id: "2", path: "/staged/two" });
    mocks.upload.mockRejectedValueOnce(new Error("lost")).mockResolvedValueOnce(1);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "", remotePath: "/remote/x", file: new File(["x"], "x") }]);
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    expect(mocks.discardStaged).toHaveBeenCalledWith("/staged/one");
    click(button(mounted!.container, "Retransfer this transfer task from the start"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));
    expect(mocks.upload.mock.calls.map((call) => call[1])).toEqual(["/staged/one", "/staged/two"]);
    expect(mocks.discardStaged).toHaveBeenCalledWith("/staged/two");
  });

  it("offers a full restart after an empty file commit failure", async () => {
    mocks.upload.mockRejectedValueOnce(new Error("rename failed")).mockResolvedValueOnce(0);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/staged/empty", remotePath: "/remote/empty" }]);
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    const task = useTransferStore.getState().tasks[0];
    expect(task.transferred).toBe(0);
    expect(task.total).toBe(0);
    expect(hasButton(mounted!.container, "Resume this transfer")).toBe(false);
    expect(hasButton(mounted!.container, "Retransfer this transfer task from the start")).toBe(true);
    expect(mocks.discardStaged).not.toHaveBeenCalledWith("/staged/empty");

    click(button(mounted!.container, "Retransfer this transfer task from the start"));
    await waitFor(() =>
      expect(mocks.upload).toHaveBeenNthCalledWith(2, "s1", "/staged/empty", "/remote/empty", false, task.id, expect.any(String)),
    );
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));
  });

  it("repeats only the last step of a download that arrived whole, and discards it when cleared", async () => {
    const first = deferred<number>();
    mocks.download.mockReturnValueOnce(first.promise).mockRejectedValueOnce(new Error("rename failed"));
    mountPanel();
    enqueueDownload("s1", { remotePath: "/remote/open", localPath: "/staged/open" });
    await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(1));
    const { id } = useTransferStore.getState().tasks[0];
    emitProgress(id, 100, 100);
    first.reject(new Error("rename failed"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    clickResume();
    await waitFor(() => expect(mocks.download).toHaveBeenNthCalledWith(2, "s1", "/remote/open", "/staged/open", true, id, expect.any(String)));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    clearFinishedTransfers("global");
    expect(mocks.discardTransfer).toHaveBeenCalledWith(id);
  });

  it("offers a full restart after cancellation at 100 percent", async () => {
    const first = deferred<number>();
    mocks.upload.mockReturnValueOnce(first.promise).mockResolvedValueOnce(100);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/staged/cancel-complete", remotePath: "/remote/cancel-complete" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    const task = useTransferStore.getState().tasks[0];
    click(button(mounted!.container, "Cancel this transfer task"));
    emitProgress(task.id, 100, 100, true);
    first.reject({ code: "cancelled", message: "cancelled" });
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("cancelled"));
    expect(hasButton(mounted!.container, "Retransfer this transfer task from the start")).toBe(true);
    expect(mocks.discardStaged).not.toHaveBeenCalledWith("/staged/cancel-complete");

    click(button(mounted!.container, "Retransfer this transfer task from the start"));
    await waitFor(() =>
      expect(mocks.upload).toHaveBeenNthCalledWith(2, "s1", "/staged/cancel-complete", "/remote/cancel-complete", false, task.id, expect.any(String)),
    );
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));
  });

  it("resumes a path upload but hides resume after its staged source is released", async () => {
    const first = deferred<number>();
    mocks.upload.mockReturnValueOnce(first.promise).mockResolvedValueOnce(100);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/staged/source", remotePath: "/remote/file" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    const task = useTransferStore.getState().tasks[0];
    emitProgress(task.id, 30, 100, true);
    first.reject(new Error("connection reset"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    clickResume();
    await waitFor(() =>
      expect(mocks.upload).toHaveBeenNthCalledWith(2, "s1", "/staged/source", "/remote/file", true, task.id, expect.any(String)),
    );
    expect(mocks.upload.mock.calls[1][5]).not.toBe(task.attemptId);
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));

    const rejected = deferred<number>();
    mocks.upload.mockReturnValueOnce(rejected.promise);
    enqueueUploads("s1", [{ localPath: "/staged/released", remotePath: "/remote/released" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(3));
    const releasedId = useTransferStore.getState().tasks[1].id;
    mocks.isStagedPath.mockReturnValue(false);
    emitProgress(releasedId, 20, 100, true);
    rejected.reject(new Error("source released"));
    await waitFor(() => expect(useTransferStore.getState().tasks[1].status).toBe("failed"));
    expect(mounted!.container.querySelector('[data-testid="transfer-panel"]')?.textContent).not.toContain("Resume");
    expect(mocks.discardStaged).toHaveBeenCalledWith("/staged/released");
  });

  it("cleans an expired upload source and requires a new source for full restart", async () => {
    const first = deferred<number>();
    const second = deferred<number>();
    mocks.upload.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise).mockResolvedValue(100);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/staged/expired", remotePath: "/remote/expired" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    const task = useTransferStore.getState().tasks[0];
    emitProgress(task.id, 25, 100, true);
    first.reject(new Error("connection reset"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));

    clickResume();
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(2));
    const resumeAttempt = useTransferStore.getState().tasks[0].attemptId;
    second.reject({
      code: "not_found",
      message: "The staged file does not exist or has expired",
      detail: { resource: "local_staging", reason: "staged_not_found" },
    });
    await waitFor(() => expect(useTransferStore.getState().tasks[0].resumeIssue).toBe("local_staging_missing"));
    expect(mocks.discardStaged).toHaveBeenCalledWith("/staged/expired");
    expect(hasButton(mounted!.container, "Resume this transfer")).toBe(false);

    click(button(mounted!.container, "Retransfer this transfer task from the start"));
    await waitFor(() => expect(mocks.pickLocalFile).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(mocks.upload).toHaveBeenNthCalledWith(
        3,
        "s1",
        "/staged/new-source",
        "/remote/expired",
        false,
        task.id,
        expect.any(String),
      ),
    );
    expect(mocks.upload.mock.calls[2][5]).not.toBe(resumeAttempt);
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));
  });

  for (const eventOrder of ["before", "after"] as const) {
    it(`preserves a download partial when an early 0/0 error arrives ${eventOrder} the IPC failure`, async () => {
      const first = deferred<number>();
      const second = deferred<number>();
      mocks.download.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise).mockResolvedValue(100);
      mountPanel();
      const localPath = `/staged/missing-${eventOrder}`;
      enqueueDownload("s1", { remotePath: "/remote/missing", localPath });
      await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(1));
      const task = useTransferStore.getState().tasks[0];
      emitProgress(task.id, 40, 100, true);
      first.reject(new Error("connection reset"));
      await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));

      clickResume();
      await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(2));
      if (eventOrder === "before") emitProgress(task.id, 0, 0, true);
      second.reject({ code: "not_found", message: "remote missing", detail: { resource: "path" } });
      await waitFor(() => expect(useTransferStore.getState().tasks[0].error).toContain("The content was not found. It may have been deleted."));
      if (eventOrder === "after") emitProgress(task.id, 0, 0, true);
      expect(useTransferStore.getState().tasks[0].transferred).toBe(40);
      expect(useTransferStore.getState().tasks[0].total).toBe(100);
      expect(mocks.discardStaged).not.toHaveBeenCalledWith(localPath);
      expect(hasButton(mounted!.container, "Resume this transfer")).toBe(true);

      clickResume();
      await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(3));
      await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));
    });
  }

  it("does not mistake a remote not_found for a released local source", async () => {
    const first = deferred<number>();
    const second = deferred<number>();
    mocks.upload.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise).mockResolvedValue(100);
    mountPanel();
    enqueueUploads("s1", [{ localPath: "/staged/remote-error", remotePath: "/remote/missing" }]);
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(1));
    const task = useTransferStore.getState().tasks[0];
    emitProgress(task.id, 25, 100, true);
    first.reject(new Error("connection reset"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));

    clickResume();
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(2));
    second.reject({ code: "not_found", message: "remote missing", detail: { resource: "path" } });
    await waitFor(() => expect(useTransferStore.getState().tasks[0].error).toContain("The content was not found. It may have been deleted."));
    expect(useTransferStore.getState().tasks[0].resumeIssue).toBeUndefined();
    expect(mocks.discardStaged).not.toHaveBeenCalledWith("/staged/remote-error");
    expect(hasButton(mounted!.container, "Resume this transfer")).toBe(true);
    expect(hasButton(mounted!.container, "Retransfer this transfer task from the start")).toBe(false);

    clickResume();
    await waitFor(() => expect(mocks.upload).toHaveBeenCalledTimes(3));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));
  });

  it("selects a new download target after the staged partial expires", async () => {
    const first = deferred<number>();
    const second = deferred<number>();
    mocks.download.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise).mockResolvedValue(100);
    mountPanel();
    enqueueDownload("s1", { remotePath: "/remote/file", localPath: "/staged/expired-download" });
    await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(1));
    const task = useTransferStore.getState().tasks[0];
    emitProgress(task.id, 25, 100, true);
    first.reject(new Error("connection reset"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));

    clickResume();
    await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(2));
    const resumeAttempt = useTransferStore.getState().tasks[0].attemptId;
    second.reject({
      code: "not_found",
      message: "The staged file does not exist or has expired",
      detail: { resource: "local_staging", reason: "staged_not_found" },
    });
    await waitFor(() => expect(useTransferStore.getState().tasks[0].resumeIssue).toBe("local_staging_missing"));
    expect(mocks.discardStaged).toHaveBeenCalledWith("/staged/expired-download");
    expect(hasButton(mounted!.container, "Resume this transfer")).toBe(false);

    click(button(mounted!.container, "Retransfer this transfer task from the start"));
    await waitFor(() => expect(mocks.pickSavePath).toHaveBeenCalledWith("file"));
    await waitFor(() =>
      expect(mocks.download).toHaveBeenNthCalledWith(
        3,
        "s1",
        "/remote/file",
        "/staged/new-file",
        false,
        task.id,
        expect.any(String),
      ),
    );
    expect(mocks.download.mock.calls[2][5]).not.toBe(resumeAttempt);
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("done"));
    expect(mocks.finishSave).toHaveBeenCalledWith("/staged/new-file", "file");
  });

  it("releases a retained partial when its finished task is cleared", async () => {
    const first = deferred<number>();
    mocks.download.mockReturnValueOnce(first.promise);
    enqueueDownload("s1", { remotePath: "/remote/cleared", localPath: "/staged/cleared" });
    await waitFor(() => expect(mocks.download).toHaveBeenCalledTimes(1));
    const taskId = useTransferStore.getState().tasks[0].id;
    emitProgress(taskId, 10, 100, true);
    first.reject(new Error("connection reset"));
    await waitFor(() => expect(useTransferStore.getState().tasks[0].status).toBe("failed"));
    expect(mocks.discardStaged).not.toHaveBeenCalledWith("/staged/cleared");

    clearFinishedTransfers("global");
    expect(useTransferStore.getState().tasks).toEqual([]);
    expect(mocks.discardStaged).toHaveBeenCalledWith("/staged/cleared");
    expect(mocks.discardTransfer).toHaveBeenCalledWith(taskId);
  });
});
