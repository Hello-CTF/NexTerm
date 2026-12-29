/** @vitest-environment jsdom */
// Terminal panes share one listener per terminal event topic, and the recording status is reread only for the
// control events that can carry a recording change.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { TerminalControlEvent } from "../../ipc/events";

const mocks = vi.hoisted(() => ({
  listenEvent: vi.fn(),
  unlisten: vi.fn(),
  handlers: new Map<string, (payload: unknown) => void>(),
  resyncRecording: vi.fn(),
  recordings: {} as Record<string, { state: string }>,
  workspaces: [] as Array<{ panes: Array<{ tabs: Array<{ id: string; tabId?: string }> }> }>,
  reconcileBackendTabTitle: vi.fn(),
  patchAggregateSessionTitle: vi.fn(),
}));

vi.mock("../../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/events")>()),
  listenEvent: mocks.listenEvent,
}));
vi.mock("../../app/store", () => ({
  useUi: {
    getState: () => ({
      resyncRecording: mocks.resyncRecording,
      recordings: mocks.recordings,
      workspaces: mocks.workspaces,
    }),
  },
}));
vi.mock("../../app/terminalViewStore", () => ({
  reconcileBackendTabTitle: mocks.reconcileBackendTabTitle,
}));
vi.mock("../../app/sessionAggregate", () => ({
  patchAggregateSessionTitle: mocks.patchAggregateSessionTitle,
}));

import {
  attachTerminalEvents,
  pendingTerminalControl,
  resetTerminalEventsForTest,
  subscribeTerminalControl,
  type TerminalEventSink,
} from "../../features/terminal/terminalEventFanout";

const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

function control(tabId: string, version: number, patch: Partial<TerminalControlEvent> = {}): TerminalControlEvent {
  return {
    tabId, version, sizeOwner: null, subscribers: 1, viewers: 1, exited: false, cols: 80, rows: 24, gridRevision: 1,
    ...patch,
  };
}

function sink(tabId: string | null) {
  return {
    tabId: () => tabId,
    control: vi.fn<TerminalEventSink["control"]>(),
    throttled: vi.fn<TerminalEventSink["throttled"]>(),
    inputSource: vi.fn<TerminalEventSink["inputSource"]>(),
  };
}

const emit = (topic: string, payload: unknown) => {
  const handler = mocks.handlers.get(topic);
  if (!handler) throw new Error(`${topic} is not subscribed`);
  handler(payload);
};

beforeEach(() => {
  vi.clearAllMocks();
  resetTerminalEventsForTest();
  mocks.handlers.clear();
  for (const key of Object.keys(mocks.recordings)) delete mocks.recordings[key];
  mocks.workspaces.length = 0;
  mocks.listenEvent.mockImplementation((topic: string, handler: (payload: unknown) => void) => {
    mocks.handlers.set(topic, handler);
    return Promise.resolve(mocks.unlisten);
  });
});

afterEach(() => {
  resetTerminalEventsForTest();
});

describe("terminal event fan-out", () => {
  it("subscribes each topic once for any number of panes and routes events by the pane's tab", async () => {
    const a = sink("tab-a");
    const b = sink("tab-b");
    const offA = attachTerminalEvents(a);
    const offB = attachTerminalEvents(b);
    await flush();
    expect(mocks.listenEvent).toHaveBeenCalledTimes(3);

    emit("terminal://control", control("tab-a", 1));
    emit("terminal://throttled", { tabId: "tab-b", version: 1 });
    emit("terminal://input-source", { tabId: "tab-a", source: "ai" });
    expect(a.control).toHaveBeenCalledTimes(1);
    expect(b.control).not.toHaveBeenCalled();
    expect(b.throttled).toHaveBeenCalledTimes(1);
    expect(a.throttled).not.toHaveBeenCalled();
    expect(a.inputSource).toHaveBeenCalledTimes(1);

    offA();
    expect(mocks.unlisten).not.toHaveBeenCalled();
    offB();
    expect(mocks.unlisten).toHaveBeenCalledTimes(3);
  });

  it("rereads the recording status only for a first event, a recording change and an exit", async () => {
    attachTerminalEvents(sink("tab-a"));
    attachTerminalEvents(sink("tab-a"));
    await flush();

    emit("terminal://control", control("tab-a", 1));
    expect(mocks.resyncRecording).toHaveBeenCalledTimes(1);

    // Resize, directory and title updates do not touch the recording.
    emit("terminal://control", control("tab-a", 2, { cols: 120 }));
    emit("terminal://control", control("tab-a", 3, { cols: 120, cwd: "/srv" }));
    emit("terminal://control", control("tab-a", 4, { cols: 120, cwd: "/srv", title: "vim" }));
    expect(mocks.resyncRecording).toHaveBeenCalledTimes(1);

    // An unchanged state repeat is not a recording notification by itself.
    emit("terminal://control", control("tab-a", 5, { cols: 120, cwd: "/srv", title: "vim" }));
    expect(mocks.resyncRecording).toHaveBeenCalledTimes(1);

    // The event a recording status change emits is marked.
    emit("terminal://control", control("tab-a", 6, { cols: 120, cwd: "/srv", title: "vim", recordingChanged: true }));
    expect(mocks.resyncRecording).toHaveBeenCalledTimes(2);

    // An older event delivered late is ignored.
    emit("terminal://control", control("tab-a", 4, { cols: 120, cwd: "/srv", title: "vim", recordingChanged: true }));
    expect(mocks.resyncRecording).toHaveBeenCalledTimes(2);

    emit("terminal://control", control("tab-a", 7, { cols: 120, cwd: "/srv", title: "vim", exited: true }));
    expect(mocks.resyncRecording).toHaveBeenCalledTimes(3);
    expect(mocks.resyncRecording).toHaveBeenCalledWith("tab-a");
  });

  it("rereads the recording status on every control event while a recording runs", async () => {
    attachTerminalEvents(sink("tab-a"));
    await flush();
    emit("terminal://control", control("tab-a", 1));
    mocks.recordings["tab-a"] = { state: "running" };
    emit("terminal://control", control("tab-a", 2, { cols: 100 }));
    emit("terminal://control", control("tab-a", 3, { cols: 110 }));
    expect(mocks.resyncRecording).toHaveBeenCalledTimes(3);
  });

  it("does not reread the recording status of a tab no pane shows, but keeps its newest state for a pane about to attach", async () => {
    attachTerminalEvents(sink(null));
    await flush();

    emit("terminal://control", control("tab-x", 1, { cwd: "/home", previewViewers: [] }));
    emit("terminal://control", control("tab-x", 2));

    expect(mocks.resyncRecording).not.toHaveBeenCalled();
    // The newest state wins: its missing cwd means the directory is unknown again, not the older "/home".
    expect(pendingTerminalControl("tab-x")?.version).toBe(2);
    expect(pendingTerminalControl("tab-x")?.cwd).toBeUndefined();
    emit("terminal://control", control("tab-x", 1, { cwd: "/late" }));
    expect(pendingTerminalControl("tab-x")?.version).toBe(2);
  });

  it("shares one terminal://control subscription between control listeners and terminal panes", async () => {
    const cwdListener = vi.fn();
    const offControl = subscribeTerminalControl(cwdListener);
    const pane = sink("tab-a");
    const offPane = attachTerminalEvents(pane);
    await flush();

    // One terminal://control, one terminal://throttled, one terminal://input-source.
    expect(mocks.listenEvent).toHaveBeenCalledTimes(3);

    emit("terminal://control", control("tab-a", 1, { cwd: "/srv" }));
    expect(cwdListener).toHaveBeenCalledTimes(1);
    expect(pane.control).toHaveBeenCalledTimes(1);

    // Detaching the pane keeps terminal://control alive for cwdListener.
    offPane();
    expect(mocks.unlisten).toHaveBeenCalledTimes(2);
    emit("terminal://control", control("tab-a", 2, { cwd: "/var" }));
    expect(cwdListener).toHaveBeenCalledTimes(2);

    // Detaching the last control listener cleans up terminal://control.
    offControl();
    expect(mocks.unlisten).toHaveBeenCalledTimes(3);
  });

  it("reconciles workspace tab titles and patches aggregate sessions even when no TerminalPane is mounted", async () => {
    mocks.workspaces.push({
      panes: [{ tabs: [{ id: "ui-bg-tab", tabId: "kernel-bg" }] }],
    });
    attachTerminalEvents(sink("other-tab"));
    await flush();

    const evt = control("kernel-bg", 1, { title: "remote-renamed", titleCustom: true, titleChangedAt: 5000 });
    emit("terminal://control", evt);

    expect(mocks.reconcileBackendTabTitle).toHaveBeenCalledWith("ui-bg-tab", evt, null);
    expect(mocks.patchAggregateSessionTitle).toHaveBeenCalledWith("kernel-bg", "remote-renamed", true);
  });
});
