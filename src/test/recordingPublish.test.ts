/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ start: vi.fn(), status: vi.fn(), announce: vi.fn(), android: vi.fn(() => true) }));

vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return { ...actual, terminalApi: { ...actual.terminalApi, recordStart: mocks.start, recordingStatus: mocks.status } };
});
vi.mock("../ui/dialogs", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../ui/dialogs")>()),
  announceMobileSave: mocks.announce,
}));
vi.mock("../ui/mobileDownload", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../ui/mobileDownload")>()),
  isAndroidShell: mocks.android,
}));

import { useUi } from "../app/store";
import { startRecordingTo } from "../features/terminal/recordingPublish";

const TARGET = "nexterm-mobile-download:web.log";
type State = "running" | "stopped" | "failed";

function setStatus(state: State, generation: number): void {
  useUi.getState().setRecordingStatus({ tabId: "k1", state, bytes: 1, generation });
}

function openTab(open: boolean): void {
  const workspaces = open ? [{ id: "w1", panes: [{ id: "p1", tabs: [{ id: "t1", tabId: "k1" }] }] }] : [];
  useUi.setState({ workspaces: workspaces as never });
}

// The backend's answer right after the start.
function started(generation: number): void {
  mocks.status.mockResolvedValueOnce({ tabId: "k1", state: "running", bytes: 0, generation });
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.clearAllMocks();
  mocks.android.mockReturnValue(true);
  mocks.start.mockResolvedValue(undefined);
  mocks.status.mockReset();
  started(1);
  useUi.setState({ recordings: {} });
  openTab(true);
});

afterEach(() => vi.useRealTimers());

describe("startRecordingTo", () => {
  it("publishes once when the recording stops, not for an older one's status", async () => {
    mocks.status.mockReset();
    started(2);
    await startRecordingTo("k1", TARGET, "web.log");
    setStatus("stopped", 1);
    expect(mocks.start).toHaveBeenCalledWith("k1", TARGET);
    expect(mocks.announce).not.toHaveBeenCalled();
    setStatus("running", 2);
    expect(mocks.announce).not.toHaveBeenCalled();
    setStatus("stopped", 2);
    setStatus("stopped", 3);
    openTab(false);
    expect(mocks.announce.mock.calls).toEqual([[TARGET, "web.log", { keepPrivate: false }]]);
  });

  it("keeps the private file of a failed recording, whose path stays on screen", async () => {
    await startRecordingTo("k1", TARGET, "web.log");
    setStatus("failed", 1);
    expect(mocks.announce).toHaveBeenCalledWith(TARGET, "web.log", { keepPrivate: true });
  });

  it("publishes after the terminal closed, once the backend no longer records", async () => {
    await startRecordingTo("k1", TARGET, "web.log");
    setStatus("running", 1);
    mocks.status.mockResolvedValueOnce({ tabId: "k1", state: "running", bytes: 1, generation: 1 });
    openTab(false);
    await vi.advanceTimersByTimeAsync(0);
    useUi.setState({ recordings: {} });
    useUi.setState({ recordings: {} });
    expect(mocks.status).toHaveBeenCalledTimes(2);
    expect(mocks.announce).not.toHaveBeenCalled();
    mocks.status.mockRejectedValueOnce({ code: "not_found" });
    await vi.advanceTimersByTimeAsync(5000);
    expect(mocks.announce.mock.calls).toEqual([[TARGET, "web.log", { keepPrivate: false }]]);
    await vi.advanceTimersByTimeAsync(20000);
    expect(mocks.status).toHaveBeenCalledTimes(3);
  });

  it("stops asking once a terminal that was briefly out of the layout is back", async () => {
    await startRecordingTo("k1", TARGET, "web.log");
    mocks.status.mockResolvedValue({ tabId: "k1", state: "running", bytes: 1, generation: 1 });
    openTab(false);
    await vi.advanceTimersByTimeAsync(0);
    openTab(true);
    await vi.advanceTimersByTimeAsync(20000);
    expect(mocks.status).toHaveBeenCalledTimes(2);
    setStatus("stopped", 1);
    expect(mocks.announce).toHaveBeenCalledTimes(1);
  });

  it("tracks nothing when the start fails or outside Android", async () => {
    mocks.start.mockRejectedValueOnce(new Error("denied"));
    await expect(startRecordingTo("k1", TARGET, "web.log")).rejects.toThrow("denied");
    mocks.android.mockReturnValue(false);
    await startRecordingTo("k1", "/home/me/web.log", "web.log");
    setStatus("stopped", 1);
    expect(mocks.announce).not.toHaveBeenCalled();
  });
});
