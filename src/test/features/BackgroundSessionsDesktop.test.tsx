/** @vitest-environment jsdom */

import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { deferred, flush, flushUntil, mount } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    status: vi.fn(),
    linkGet: vi.fn(),
    listLive: vi.fn(),
    listDurable: vi.fn(),
  };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const { createCommandsMock } = await import("../helpers/mockCommands");
  return createCommandsMock(await importOriginal<typeof import("../../ipc/commands")>(), {
    syncApi: { status: mocks.status, linkGet: mocks.linkGet },
    terminalApi: { listLive: mocks.listLive, listDurable: mocks.listDurable },
  });
});
vi.mock("../../ipc/events", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/events")>();
  return { ...actual, listenEvent: vi.fn(async () => () => {}) };
});

import { BackgroundSessions } from "../../features/terminal/BackgroundSessions";
import { useUi } from "../../app/store";
import { emitShellSyncStatus } from "../../app/syncEvents";

describe("desktop background durable account scope", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    window.localStorage.clear();
    mocks.listLive.mockResolvedValue([]);
    mocks.listDurable.mockResolvedValue([]);
  });

  it("refreshes the account scope on sync status and discards the previous account's late discovery", async () => {
    let account = "account-a";
    mocks.status.mockImplementation(async () => ({ loggedIn: true, userId: account, username: account }));
    mocks.linkGet.mockImplementation(async () => ({ url: "https://sync.invalid", username: account, insecure: false }));
    mocks.listDurable.mockResolvedValue([{ id: "private-tab", cols: 80, rows: 24, dead: false, title: "账号 A 的任务" }]);
    useUi.setState({
      sessions: [{ id: "session-a", assetId: "asset-a", name: "Test host", kind: "ssh", status: "connected", tabs: [], createdAt: 0 }],
      workspaces: [{
        id: "workspace-a", kind: "session", title: "Test host", sessionId: "session-a", assetId: "asset-a", assetKind: "ssh",
        panes: [{ id: "pane-a", tabs: [], activeTabId: null }], activePaneId: "pane-a", closable: true,
      }],
      activeWorkspaceId: "workspace-a",
    });
    const view = mount(createElement(BackgroundSessions, { workspaceId: "workspace-a" }));
    try {
      await flushUntil(() => view.container.textContent?.includes("账号 A 的任务") ?? false);
      expect([...Array(window.localStorage.length)].some((_, index) =>
        window.localStorage.getItem(window.localStorage.key(index) ?? "")?.includes("账号 A 的任务") ?? false)).toBe(false);

      const late = deferred<unknown>();
      mocks.listDurable.mockImplementation(async () => account === "account-a" ? late.promise : []);
      await act(async () => {
        const refresh = [...view.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes("Refresh"));
        refresh?.click();
        await flush();
      });
      const beforeSwitch = mocks.status.mock.calls.length;
      account = "account-b";
      const pendingStatus = deferred<unknown>();
      mocks.status.mockImplementationOnce(() => pendingStatus.promise);
      act(() => {
        emitShellSyncStatus();
      });
      await act(async () => {
        pendingStatus.resolve({ loggedIn: true, userId: account, username: account });
        await flush();
      });
      await flushUntil(() => mocks.status.mock.calls.length > beforeSwitch);
      await flushUntil(() => !view.container.textContent?.includes("账号 A 的任务"));
      await act(async () => {
        late.resolve([{ id: "private-tab", cols: 80, rows: 24, dead: false, title: "账号 A 的任务" }]);
        await flush();
      });
      expect(view.container.textContent).not.toContain("账号 A 的任务");
      const activeCalls = mocks.status.mock.calls.length;
      act(() => { emitShellSyncStatus(); });
      await flushUntil(() => mocks.status.mock.calls.length > activeCalls);
    } finally {
      view.unmount();
    }
    const unmountedCalls = mocks.status.mock.calls.length;
    await act(async () => {
      emitShellSyncStatus();
      await flush();
    });
    expect(mocks.status.mock.calls.length).toBe(unmountedCalls);
  });

  it("reads identity after the desktop event subscription becomes active", async () => {
    let account = "account-a";
    mocks.status.mockImplementation(async () => ({ loggedIn: true, userId: account, username: account }));
    mocks.linkGet.mockImplementation(async () => ({ url: "https://sync.invalid", username: account, insecure: false }));
    useUi.setState({
      sessions: [],
      workspaces: [{ id: "tools", kind: "tools", title: "Tools", panes: [{ id: "pane", tabs: [], activeTabId: null }], activePaneId: "pane", closable: true }],
      activeWorkspaceId: "tools",
    });
    const view = mount(createElement(BackgroundSessions, { workspaceId: "tools" }));
    try {
      expect(mocks.status).not.toHaveBeenCalled();
      account = "account-b";
      await act(async () => {
        await flush();
      });
      await flushUntil(() => mocks.status.mock.calls.length === 1);
    } finally {
      view.unmount();
    }
  });

  it("hides in-memory terminal titles across login, account switch, and logout", async () => {
    let account: { id: string; username: string } | null = null;
    mocks.status.mockImplementation(async () => ({ loggedIn: account !== null, userId: account?.id ?? "", username: account?.username ?? "" }));
    mocks.linkGet.mockImplementation(async () => ({ url: "https://sync.invalid", username: account?.username ?? "", insecure: false }));
    mocks.listDurable.mockImplementation(async () => [{
      id: "private-tab", cols: 80, rows: 24, dead: false,
      title: account?.id === "a" ? "账号 A 的私有任务" : "账号 B 的私有任务",
    }]);
    const connected = { id: "session-a", assetId: "asset-a", name: "Test host", kind: "ssh", status: "connected" as const, tabs: [], createdAt: 0 };
    useUi.setState({
      sessions: [],
      workspaces: [{
        id: "workspace-a", kind: "session", title: "Test host", sessionId: "session-a", assetId: "asset-a", assetKind: "ssh",
        panes: [{ id: "pane-a", tabs: [], activeTabId: null }], activePaneId: "pane-a", closable: true,
      }],
      activeWorkspaceId: "workspace-a",
    });
    const view = mount(createElement(BackgroundSessions, { workspaceId: "workspace-a" }));
    try {
      await flush();
      await flush();
      expect(view.container.textContent).toContain("Terminals not found yet");

      account = { id: "a", username: "alice" };
      act(() => { emitShellSyncStatus(); });
      await flush();
      act(() => useUi.setState({ sessions: [connected] }));
      await flushUntil(() => view.container.textContent?.includes("账号 A 的私有任务") ?? false);
      act(() => useUi.setState({ sessions: [{ ...connected, status: "disconnected" }] }));
      expect(view.container.textContent).toContain("账号 A 的私有任务");

      account = { id: "b", username: "bob" };
      act(() => { emitShellSyncStatus(); });
      await flush();
      expect(view.container.textContent).not.toContain("账号 A 的私有任务");
      expect(view.container.textContent).toContain("Terminals not found yet");
      act(() => useUi.setState({ sessions: [connected] }));
      await flushUntil(() => view.container.textContent?.includes("账号 B 的私有任务") ?? false);
      act(() => useUi.setState({ sessions: [{ ...connected, status: "disconnected" }] }));

      account = null;
      act(() => { emitShellSyncStatus(); });
      await flush();
      expect(view.container.textContent).not.toContain("账号 B 的私有任务");
      expect(view.container.textContent).toContain("Terminals not found yet");
      expect([...Array(window.localStorage.length)].some((_, index) =>
        window.localStorage.getItem(window.localStorage.key(index) ?? "")?.includes("私有任务") ?? false)).toBe(false);
    } finally {
      view.unmount();
    }
  });

  it("keeps the list and does not re-poll hosts when a status event leaves the account unchanged", async () => {
    const status = { loggedIn: true, userId: "account-a", username: "alice" };
    mocks.status.mockResolvedValue(status);
    mocks.linkGet.mockResolvedValue({ url: "https://sync.invalid", username: "alice", insecure: false });
    mocks.listDurable.mockResolvedValue([{ id: "known-tab", cols: 80, rows: 24, dead: false, title: "当前账号的任务" }]);
    const connected = { id: "session-a", assetId: "asset-a", name: "Test host", kind: "ssh", status: "connected" as const, tabs: [], createdAt: 0 };
    useUi.setState({
      sessions: [connected],
      workspaces: [{
        id: "workspace-a", kind: "session", title: "Test host", sessionId: "session-a", assetId: "asset-a", assetKind: "ssh",
        panes: [{ id: "pane-a", tabs: [], activeTabId: null }], activePaneId: "pane-a", closable: true,
      }],
      activeWorkspaceId: "workspace-a",
    });
    const view = mount(createElement(BackgroundSessions, { workspaceId: "workspace-a" }));
    try {
      await flushUntil(() => view.container.textContent?.includes("当前账号的任务") ?? false);
      const listCalls = mocks.listDurable.mock.calls.length;
      const pending = deferred<unknown>();
      mocks.status.mockImplementationOnce(() => pending.promise);
      act(() => { emitShellSyncStatus(); });
      expect(view.container.textContent).toContain("当前账号的任务");
      await act(async () => {
        pending.resolve(status);
        await flush();
      });
      expect(view.container.textContent).toContain("当前账号的任务");
      expect(mocks.listDurable.mock.calls.length).toBe(listCalls);
    } finally {
      view.unmount();
    }
  });

  it("does not reload the list when the owner workspace changes only in title or tabs", async () => {
    const status = { loggedIn: true, userId: "account-a", username: "alice" };
    mocks.status.mockResolvedValue(status);
    mocks.linkGet.mockResolvedValue({ url: "https://sync.invalid", username: "alice", insecure: false });
    mocks.listDurable.mockResolvedValue([{ id: "known-tab", cols: 80, rows: 24, dead: false, title: "当前账号的任务" }]);
    const connected = { id: "session-a", assetId: "asset-a", name: "Test host", kind: "ssh", status: "connected" as const, tabs: [], createdAt: 0 };
    const workspace = {
      id: "workspace-a", kind: "session" as const, title: "Test host", sessionId: "session-a", assetId: "asset-a", assetKind: "ssh" as const,
      panes: [{ id: "pane-a", tabs: [], activeTabId: null }], activePaneId: "pane-a", closable: true,
    };
    useUi.setState({ sessions: [connected], workspaces: [workspace], activeWorkspaceId: "workspace-a" });
    const view = mount(createElement(BackgroundSessions, { workspaceId: "workspace-a" }));
    try {
      await flushUntil(() => view.container.textContent?.includes("当前账号的任务") ?? false);
      const listCalls = mocks.listDurable.mock.calls.length;
      act(() => useUi.setState({ workspaces: [{ ...workspace, title: "改名后的主机" }] }));
      await flush();
      expect(mocks.listDurable.mock.calls.length).toBe(listCalls);
      expect(view.container.textContent).toContain("当前账号的任务");
    } finally {
      view.unmount();
    }
  });
});
