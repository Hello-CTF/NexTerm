/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { flush } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    sessionConnect: vi.fn(),
    sessionDisconnect: vi.fn(),
    sessionReconnect: vi.fn(),
    prepareDurable: vi.fn(),
    assetGet: vi.fn(),
    dbConnect: vi.fn(),
    vaultStatus: vi.fn(),
    listDurable: vi.fn(),
    listLive: vi.fn(),
    attachTab: vi.fn(),
    toast: vi.fn(),
  };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const { createCommandsMock } = await import("../helpers/mockCommands");
  return createCommandsMock(await importOriginal<typeof import("../../ipc/commands")>(), {
    sessionApi: {
      connect: mocks.sessionConnect,
      disconnect: mocks.sessionDisconnect,
      reconnect: mocks.sessionReconnect,
      prepareDurable: mocks.prepareDurable,
    },
    assetApi: { get: mocks.assetGet },
    dbApi: { connect: mocks.dbConnect },
    vaultApi: { status: mocks.vaultStatus },
    terminalApi: { listDurable: mocks.listDurable, listLive: mocks.listLive, attachTab: mocks.attachTab },
  });
});

import { READINESS_QUERY_TIMEOUT_MS, connectAsset, forgetDurableReadiness, noteHelperProgress, openTerminalTab, useUi, type AppTab, type Workspace } from "../../app/store";
import { setTerminalDefaultMode } from "../../app/preferences";
import { tabTooltip } from "../../app/workspace/tabStrip";
import type { SessionInfo } from "../../ipc/commands";

const SSH_ASSET = { id: "asset-1", name: "web-01", kind: "ssh" };
const SSH_SESSION: SessionInfo = {
  id: "s1", assetId: "asset-1", name: "web-01", kind: "ssh", status: "connected", tabs: [], createdAt: 0,
};
const LOCAL_SESSION: SessionInfo = {
  id: "local-1", assetId: "local", name: "This device", kind: "local", status: "connected", tabs: [], createdAt: 0,
};

function allTabs(): AppTab[] {
  return useUi.getState().workspaces.flatMap((workspace) => workspace.panes.flatMap((pane) => pane.tabs));
}

function terminalTabs(): AppTab[] {
  return allTabs().filter((tab) => tab.kind === "terminal");
}

beforeEach(async () => {
  vi.clearAllMocks();
  localStorage.clear();
  await setTerminalDefaultMode("durable");
  forgetDurableReadiness();
  useUi.setState({
    sessions: [],
    workspaces: [],
    activeWorkspaceId: null,
    workspaceRuntime: {},
    connectionProblems: {},
    connectingAssetIds: [],
    connectFocusRevision: 0,
    pushToast: mocks.toast,
  });
  mocks.sessionConnect.mockResolvedValue(SSH_SESSION);
  mocks.prepareDurable.mockResolvedValue({ state: "preparing" });
  mocks.vaultStatus.mockResolvedValue({ initialized: true, unlocked: true });
  mocks.assetGet.mockResolvedValue({ id: "asset-1", name: "web-01", kind: "ssh", credId: null });
  mocks.listDurable.mockResolvedValue([{ tabId: "durable-old", sessionId: "s1", durable: true }]);
  mocks.listLive.mockResolvedValue([]);
});

afterEach(() => {
  useUi.setState({ workspaces: [], activeWorkspaceId: null, sessions: [] });
});

describe("clicking a host asset opens its workspace", () => {
  it("opens the SSH workspace without a terminal and prepares durable terminals in the background", async () => {
    expect(await connectAsset(SSH_ASSET)).toEqual({ ok: true });
    await flush();

    const state = useUi.getState();
    const workspace = state.workspaces.find((item) => item.sessionId === "s1");
    expect(workspace).toBeDefined();
    expect(state.activeWorkspaceId).toBe(workspace?.id);
    expect(terminalTabs()).toEqual([]);
    expect(mocks.prepareDurable).toHaveBeenCalledWith("s1");
  });

  it("leaves existing durable terminals on the host in the background", async () => {
    await connectAsset(SSH_ASSET);
    await flush();

    expect(terminalTabs()).toEqual([]);
    expect(mocks.listDurable).not.toHaveBeenCalled();
    expect(mocks.attachTab).not.toHaveBeenCalled();
  });

  it("switches to the open workspace when the asset is clicked again", async () => {
    await connectAsset(SSH_ASSET);
    const first = useUi.getState().activeWorkspaceId;
    useUi.getState().addTab({ id: "settings", kind: "settings", title: "Settings", closable: true });
    expect(useUi.getState().activeWorkspaceId).not.toBe(first);

    expect(await connectAsset(SSH_ASSET)).toEqual({ ok: true });
    expect(mocks.sessionConnect).toHaveBeenCalledTimes(1);
    expect(useUi.getState().activeWorkspaceId).toBe(first);
    expect(terminalTabs()).toEqual([]);
  });

  it("opens the local device as a workspace without a terminal and only reads the local helper readiness", async () => {
    mocks.sessionConnect.mockResolvedValue(LOCAL_SESSION);
    expect(await connectAsset({ id: "local", name: "This device", kind: "local" })).toEqual({ ok: true });
    await flush();

    expect(useUi.getState().workspaces.some((item) => item.sessionId === "local-1")).toBe(true);
    expect(terminalTabs()).toEqual([]);
    expect(mocks.prepareDurable).toHaveBeenCalledWith("local-1");
  });

  it("does not prepare durable terminals when the default terminal mode is regular", async () => {
    await setTerminalDefaultMode("regular");
    await connectAsset(SSH_ASSET);
    await flush();

    expect(terminalTabs()).toEqual([]);
    expect(mocks.prepareDurable).not.toHaveBeenCalled();
  });

  it("keeps opening database assets in the database workbench", async () => {
    mocks.dbConnect.mockResolvedValue({ connId: "conn-1" });
    expect(await connectAsset({ id: "db-1", name: "orders", kind: "mysql" })).toEqual({ ok: true });
    await flush();

    expect(allTabs().map((tab) => tab.kind)).toEqual(["db"]);
    expect(mocks.prepareDurable).not.toHaveBeenCalled();
  });

  it("reconnects a restored workspace without creating a terminal and prepares durable terminals", async () => {
    const restored: Workspace = {
      id: "ws-restored", kind: "session", title: "web-01", assetId: "asset-1", assetKind: "ssh", restorePending: true,
      panes: [{ id: "pane-1", tabs: [], activeTabId: null }], activePaneId: "pane-1", closable: true,
    };
    useUi.setState({ workspaces: [restored], activeWorkspaceId: null });

    expect(await connectAsset(SSH_ASSET)).toMatchObject({ ok: true });
    await flush();

    const workspace = useUi.getState().workspaces.find((item) => item.id === "ws-restored");
    expect(workspace?.sessionId).toBe("s1");
    expect(workspace?.restorePending).toBeUndefined();
    expect(terminalTabs()).toEqual([]);
    expect(mocks.prepareDurable).toHaveBeenCalledWith("s1");
  });
});

describe("explicitly opening a terminal", () => {
  it("opens a durable terminal when the helper is ready", async () => {
    mocks.prepareDurable.mockResolvedValue({ state: "ready" });
    await openTerminalTab(SSH_SESSION);

    const [tab] = terminalTabs();
    expect(tab?.sessionId).toBe("s1");
    expect(tab?.regularReason).toBeUndefined();
  });

  it("opens a regular terminal at once while the helper is preparing and says so", async () => {
    mocks.prepareDurable.mockResolvedValue({ state: "preparing" });
    await openTerminalTab(SSH_SESSION);

    expect(terminalTabs()[0]?.regularReason).toBe("Preparing persistent terminal component");
  });

  it("opens a regular terminal with the failure reason when the helper is unavailable", async () => {
    mocks.prepareDurable.mockResolvedValue({ state: "unavailable", reason: "The target host does not support the persistent terminal component" });
    await openTerminalTab(SSH_SESSION);

    expect(terminalTabs()[0]?.regularReason).toBe("Persistent terminal component unavailable: The target host does not support the persistent terminal component");
  });

  it("reports a failed readiness query as unavailable instead of degrading silently", async () => {
    mocks.prepareDurable.mockRejectedValue(new Error("network down"));
    await openTerminalTab(SSH_SESSION);

    expect(terminalTabs()[0]?.regularReason).toMatch(/^Persistent terminal component unavailable: .*network down/);
  });

  it("opens regular terminals without asking the helper when the default mode is regular", async () => {
    await setTerminalDefaultMode("regular");
    await openTerminalTab(SSH_SESSION);

    expect(mocks.prepareDurable).not.toHaveBeenCalled();
    expect(terminalTabs()[0]?.regularReason).toBeUndefined();
  });

  it("opens local terminals durable once the local helper is ready", async () => {
    mocks.prepareDurable.mockResolvedValue({ state: "ready" });
    await openTerminalTab(LOCAL_SESSION);

    expect(mocks.prepareDurable).toHaveBeenCalledWith("local-1");
    expect(terminalTabs()[0]?.regularReason).toBeUndefined();
  });

  it.each([
    ["is still starting", () => Promise.resolve({ state: "preparing" })],
    ["does not answer in time", () => new Promise(() => {})],
  ])("leaves the wait to the backend when the local helper %s, so the terminal does not end with the app", async (_, answer) => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      mocks.prepareDurable.mockImplementation(answer);
      const opening = openTerminalTab(LOCAL_SESSION);
      await vi.advanceTimersByTimeAsync(READINESS_QUERY_TIMEOUT_MS);
      await opening;

      expect(terminalTabs()).toHaveLength(1);
      expect(terminalTabs()[0]?.regularReason).toBeUndefined();
    } finally {
      vi.useRealTimers();
    }
  });

  it("names why a local terminal opens regular while the local helper is unavailable", async () => {
    mocks.prepareDurable.mockResolvedValue({ state: "unavailable", reason: "本机持久终端组件为旧版本（协议 v2），有 2 个会话在运行" });
    await openTerminalTab(LOCAL_SESSION);

    expect(terminalTabs()[0]?.regularReason).toBe("Persistent terminal component unavailable: 本机持久终端组件为旧版本（协议 v2），有 2 个会话在运行");
  });

  it("opens local terminals regular without a reason when this device keeps them regular", async () => {
    mocks.prepareDurable.mockResolvedValue({ state: "disabled" });
    await openTerminalTab(LOCAL_SESSION);

    expect(mocks.prepareDurable).toHaveBeenCalledWith("local-1");
    expect(terminalTabs()[0]?.regularReason).toBeUndefined();
  });

  it("names the regular terminal reason in the tab tooltip", async () => {
    mocks.prepareDurable.mockResolvedValue({ state: "preparing" });
    await openTerminalTab(SSH_SESSION);

    const [tab] = terminalTabs();
    expect(tab && tabTooltip(tab, false)).toBe("Terminal 1 (Temporary terminal: Preparing persistent terminal component)");
  });

  it("does not wait longer than the readiness timeout and opens a regular terminal meanwhile", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      mocks.prepareDurable.mockReturnValue(new Promise(() => {}));
      const opening = openTerminalTab(SSH_SESSION);
      await vi.advanceTimersByTimeAsync(READINESS_QUERY_TIMEOUT_MS);
      await opening;

      expect(terminalTabs()).toHaveLength(1);
      expect(terminalTabs()[0]?.regularReason).toBe("Preparing persistent terminal component");
    } finally {
      vi.useRealTimers();
    }
  });

  it("gives terminals opened in quick succession distinct titles", async () => {
    let answer: (value: unknown) => void = () => {};
    mocks.prepareDurable.mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    const first = openTerminalTab(SSH_SESSION);
    const second = openTerminalTab(SSH_SESSION);
    answer({ state: "ready" });
    await Promise.all([first, second]);

    expect(terminalTabs().map((tab) => tab.title).sort()).toEqual(["Terminal 1", "Terminal 2"]);
  });

  it("uses a settled answer from opening the workspace without waiting again", async () => {
    mocks.prepareDurable.mockResolvedValueOnce({ state: "unavailable", reason: "The target host does not support the persistent terminal component" });
    await connectAsset(SSH_ASSET);
    await flush();
    mocks.prepareDurable.mockReturnValue(new Promise(() => {}));

    await openTerminalTab(SSH_SESSION);

    expect(terminalTabs()[0]?.regularReason).toBe("Persistent terminal component unavailable: The target host does not support the persistent terminal component");
  });

  it("opens durable terminals once a helper progress event reports the helper ready", async () => {
    await connectAsset(SSH_ASSET);
    await flush();
    noteHelperProgress({
      sessionId: "s1", assetId: "asset-1", step: 6, steps: 6, stage: "ready", transferred: 0, total: 0, percent: 100, done: true,
    });
    mocks.prepareDurable.mockReturnValue(new Promise(() => {}));

    await openTerminalTab(SSH_SESSION);

    expect(terminalTabs()[0]?.regularReason).toBeUndefined();
  });
});

describe("connecting a non-SSH host whose workspace lost its session", () => {
  const TELNET_ASSET = { id: "telnet-1", name: "switch", kind: "telnet" };
  const FRESH: SessionInfo = {
    id: "s-new", assetId: "telnet-1", name: "switch", kind: "telnet", status: "connected", tabs: [], createdAt: 0,
  };
  const DOCKER_ASSET = { id: "docker-1", name: "containers", kind: "docker" };

  function deadWorkspace(patch: Partial<Workspace> = {}): Workspace {
    const tab: AppTab = { id: "tab-old", kind: "terminal", title: "switch", sessionId: "s-old", tabId: "t-old", closable: true };
    return {
      id: "ws-telnet",
      kind: "session",
      title: "switch",
      sessionId: "s-old",
      assetId: "telnet-1",
      assetKind: "telnet",
      panes: [{ id: "pane-1", tabs: [tab], activeTabId: tab.id }],
      activePaneId: "pane-1",
      closable: true,
      ...patch,
    };
  }

  function expectReboundWorkspace(): void {
    const state = useUi.getState();
    expect(state.workspaces.map((item) => item.id)).toEqual(["ws-telnet"]);
    expect(state.workspaces[0]?.sessionId).toBe("s-new");
    expect(allTabs()).toEqual([expect.objectContaining({ id: "tab-old", sessionId: "s-new" })]);
    expect(state.activeWorkspaceId).toBe("ws-telnet");
    expect(state.connectFocusRevision).toBeGreaterThan(0);
  }

  it("keeps the workspace and binds the new session when the old session record is gone", async () => {
    mocks.sessionConnect.mockResolvedValue(FRESH);
    mocks.assetGet.mockResolvedValue({ ...TELNET_ASSET, credId: null });
    useUi.setState({ workspaces: [deadWorkspace()], activeWorkspaceId: null });

    expect(await connectAsset(TELNET_ASSET)).toEqual({ ok: true });

    expect(mocks.sessionConnect).toHaveBeenCalledWith("telnet-1", false);
    expectReboundWorkspace();
  });

  it("keeps the workspace when the backend no longer knows the old session", async () => {
    mocks.sessionConnect.mockResolvedValue(FRESH);
    mocks.assetGet.mockResolvedValue({ ...TELNET_ASSET, credId: null });
    mocks.sessionReconnect.mockRejectedValue(Object.assign(new Error("session not found"), { code: "not_found" }));
    useUi.setState({
      sessions: [{ ...FRESH, id: "s-old", status: "disconnected" }],
      workspaces: [deadWorkspace()],
      activeWorkspaceId: null,
    });

    expect(await connectAsset(TELNET_ASSET)).toEqual({ ok: true });

    expect(mocks.sessionReconnect).toHaveBeenCalledWith("s-old", false);
    expectReboundWorkspace();
  });

  it("lets dead terminals reopen and holds container shells for an explicit restart", async () => {
    mocks.sessionConnect.mockResolvedValue({ ...FRESH, assetId: "docker-1", kind: "docker" });
    mocks.assetGet.mockResolvedValue({ ...DOCKER_ASSET, credId: null });
    const shell: AppTab = { id: "tab-shell", kind: "terminal", title: "sh", sessionId: "s-old", tabId: "t-exec", containerId: "c1", dead: true, closable: true };
    const host: AppTab = { id: "tab-host", kind: "terminal", title: "host", sessionId: "s-old", tabId: "t-host", dead: true, closable: true };
    const list: AppTab = { id: "tab-list", kind: "docker", title: "Containers", sessionId: "s-old", closable: true };
    useUi.setState({
      workspaces: [deadWorkspace({
        assetId: "docker-1",
        assetKind: "docker",
        panes: [{ id: "pane-1", tabs: [list, shell, host], activeTabId: list.id }],
      })],
    });

    expect(await connectAsset(DOCKER_ASSET)).toEqual({ ok: true });

    expect(allTabs()).toEqual([
      expect.objectContaining({ id: "tab-list", sessionId: "s-new" }),
      expect.objectContaining({ id: "tab-shell", sessionId: "s-new", tabId: undefined, restorePending: true, exited: true }),
      expect.objectContaining({ id: "tab-host", sessionId: "s-new", tabId: "t-host", dead: false }),
    ]);
    expect(allTabs()[1]?.dead).toBeUndefined();
  });

  it("gives a reconnected container workspace its container list back", async () => {
    mocks.sessionConnect.mockResolvedValue({ ...FRESH, assetId: "docker-1", kind: "docker" });
    mocks.assetGet.mockResolvedValue({ ...DOCKER_ASSET, credId: null });
    useUi.setState({
      workspaces: [deadWorkspace({ assetId: "docker-1", assetKind: "docker", panes: [{ id: "pane-1", tabs: [], activeTabId: null }] })],
    });

    expect(await connectAsset(DOCKER_ASSET)).toEqual({ ok: true });

    expect(useUi.getState().workspaces.map((item) => item.id)).toEqual(["ws-telnet"]);
    expect(allTabs()).toEqual([expect.objectContaining({ kind: "docker", sessionId: "s-new" })]);
    expect(useUi.getState().workspaces[0]?.panes[0]?.activeTabId).toBe(allTabs()[0]?.id);
  });
});
