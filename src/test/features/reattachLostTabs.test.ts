/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  listDurable: vi.fn(),
  closeTab: vi.fn(),
  listSessions: vi.fn(),
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const { createCommandsMock } = await import("../helpers/mockCommands");
  return createCommandsMock(await importOriginal<typeof import("../../ipc/commands")>(), {
    sessionApi: { list: mocks.listSessions },
    terminalApi: { listDurable: mocks.listDurable, closeTab: mocks.closeTab, listLive: vi.fn().mockResolvedValue([]) },
  });
});

import { REATTACH_RELIST_DELAY_MS, reattachLostTabs } from "../../features/terminal/backgroundSessionsAccess";
import { useUi, type AppTab, type SessionRuntimeInfo, type Workspace } from "../../app/store";

const session = (status: SessionRuntimeInfo["status"]): SessionRuntimeInfo =>
  ({ id: "s1", assetId: "a1", name: "box", kind: "device", status, tabs: [], createdAt: 1 }) as SessionRuntimeInfo;
const lost = { id: "t1", kind: "terminal", title: "shell", sessionId: "s1", tabId: "k1", closable: true, durable: true, exited: true } as AppTab;

function seed(status: SessionRuntimeInfo["status"]) {
  const ws: Workspace = {
    id: "ws", kind: "session", title: "box", sessionId: "s1", assetId: "a1", assetKind: "device",
    panes: [{ id: "p", tabs: [lost], activeTabId: "t1" }], activePaneId: "p", closable: true,
  };
  useUi.setState({ workspaces: [ws], activeWorkspaceId: "ws", sessions: [session(status)], toasts: [] });
  mocks.listSessions.mockResolvedValue([session(status)]);
}
const tabs = () => useUi.getState().workspaces[0].panes.flatMap((pane) => pane.tabs);

beforeEach(() => {
  vi.resetAllMocks();
  mocks.closeTab.mockResolvedValue(undefined);
});

afterEach(() => {
  vi.useRealTimers();
});

describe("reattachLostTabs", () => {
  it("detaches the stale tab and opens the same host terminal again", async () => {
    seed("connected");
    mocks.listDurable.mockResolvedValue([{ id: "k1", dead: false, cols: 80, rows: 24 }]);
    const outcome = await reattachLostTabs(["t1"]);
    expect(outcome).toEqual({ taken: 1, failed: 0, waiting: 0 });
    expect(mocks.closeTab).toHaveBeenCalledWith("k1", "detach", "s1");
    expect(tabs().map((tab) => [tab.kind, tab.tabId, tab.exited])).toEqual([["terminal", "k1", undefined]]);
  });

  // A host that just reconnected may not list a running terminal yet: a miss is not proof the process ended.
  it("asks again after a miss and takes the terminal over once the host lists it", async () => {
    vi.useFakeTimers();
    seed("connected");
    mocks.listDurable.mockResolvedValueOnce([]).mockResolvedValueOnce([{ id: "k1", dead: false, cols: 80, rows: 24 }]);
    const pending = reattachLostTabs(["t1"]);
    await vi.advanceTimersByTimeAsync(REATTACH_RELIST_DELAY_MS);
    const outcome = await pending;
    expect(outcome).toMatchObject({ taken: 1, failed: 0 });
    expect(mocks.listDurable).toHaveBeenCalledTimes(2);
  });

  it("keeps the tab recoverable when the host still does not list it", async () => {
    vi.useFakeTimers();
    seed("connected");
    mocks.listDurable.mockResolvedValue([]);
    const pending = reattachLostTabs(["t1"]);
    await vi.advanceTimersByTimeAsync(REATTACH_RELIST_DELAY_MS);
    const outcome = await pending;
    expect(outcome.failed).toBe(1);
    expect(outcome.error).toContain("The host does not list this terminal yet");
    expect(mocks.closeTab).not.toHaveBeenCalled();
    expect(tabs()[0].durableLost).toBeUndefined();
  });

  it("marks the terminal lost only when the host reports it dead", async () => {
    seed("connected");
    mocks.listDurable.mockResolvedValue([{ id: "k1", dead: true, cols: 80, rows: 24 }]);
    const outcome = await reattachLostTabs(["t1"]);
    expect(outcome.failed).toBe(1);
    expect(mocks.closeTab).not.toHaveBeenCalled();
    expect(tabs()[0]).toMatchObject({ id: "t1", durableLost: true });
  });

  it("waits while the host is not connected instead of failing", async () => {
    seed("disconnected");
    const outcome = await reattachLostTabs(["t1"]);
    expect(outcome).toEqual({ taken: 0, failed: 0, waiting: 1 });
    expect(mocks.listDurable).not.toHaveBeenCalled();
    expect(tabs()).toHaveLength(1);
  });
});
