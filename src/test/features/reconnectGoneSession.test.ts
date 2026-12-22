/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  reconnect: vi.fn(),
  connect: vi.fn(),
  probeHostKey: vi.fn(),
  assetGet: vi.fn(),
  connectLocal: vi.fn(),
  connectQuick: vi.fn(),
  disconnect: vi.fn(),
}));

vi.mock("../../ipc/commands", async (importOriginal) => {
  const original = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...original,
    assetApi: { ...original.assetApi, get: mocks.assetGet },
    sessionApi: {
      ...original.sessionApi,
      list: mocks.list,
      reconnect: mocks.reconnect,
      connect: mocks.connect,
      connectLocal: mocks.connectLocal,
      connectQuick: mocks.connectQuick,
      disconnect: mocks.disconnect,
      probeHostKey: mocks.probeHostKey,
    },
  };
});

import {
  applySessionStatusEvent,
  reconnectRestoredWorkspace,
  reconnectWorkspaceConnection,
  reconnectWorkspaceSession,
  useUi,
  type AppTab,
  type SessionRuntimeInfo,
  type Workspace,
} from "../../app/store";

import { useWorkspaceActions } from "../../app/shell/useWorkspaceActions";
import { deferred, mount, type MountedView } from "./reactTestUtils";

const gone = { code: "not_found", message: "The session does not exist or has been closed; refresh and try again" };

function session(id: string, kind: string, status: SessionRuntimeInfo["status"], extra: Partial<SessionRuntimeInfo> = {}): SessionRuntimeInfo {
  return { id, assetId: "a1", name: "This device", kind, status, tabs: [], createdAt: 1, ...extra };
}

function workspace(kind: string, tabs: AppTab[] = []): Workspace {
  return {
    id: "ws1", kind: "session", title: "This device", sessionId: "old", assetId: "a1", assetKind: kind,
    panes: [{ id: "p1", tabs, activeTabId: tabs[0]?.id ?? null }], activePaneId: "p1", closable: true,
  };
}

const errors = () => useUi.getState().toasts.filter((toast) => toast.kind === "error").map((toast) => toast.text);
const sessionIds = () => useUi.getState().sessions.map((item) => item.id);

function start(kind: string, tabs: AppTab[] = []) {
  useUi.setState({ sessions: [session("old", kind, "disconnected")], workspaces: [workspace(kind, tabs)], activeWorkspaceId: "ws1", toasts: [] });
}

beforeEach(() => {
  vi.clearAllMocks();
  useUi.getState().resetSessions();
  mocks.list.mockResolvedValue([]);
  mocks.reconnect.mockRejectedValue(gone);
  mocks.probeHostKey.mockResolvedValue({ state: "known" });
  mocks.assetGet.mockResolvedValue({ id: "a1", kind: "local", name: "This device" });
});

describe("reconnecting a session the backend no longer has", () => {
  it.each(["local", "telnet", "ssh"])("replaces a removed %s session and moves the workspace and its tabs to the new one", async (kind) => {
    mocks.connect.mockResolvedValue(session("new", kind, "connected"));
    start(kind, [{ id: "t1", kind: "files", title: "Files", sessionId: "old", closable: true } as AppTab]);

    expect(await reconnectWorkspaceConnection("ws1")).toBe(true);

    expect(mocks.connect).toHaveBeenCalledTimes(1);
    expect(sessionIds()).toEqual(["new"]);
    const ws = useUi.getState().workspaces[0];
    expect(ws.sessionId).toBe("new");
    expect(ws.panes[0].tabs[0].sessionId).toBe("new");
    expect(errors()).toEqual([]);
  });

  it("gives the new terminal button a working session", async () => {
    mocks.connect.mockResolvedValue(session("new", "local", "connected"));
    start("local");
    const state = useUi.getState();
    expect(await reconnectWorkspaceSession(state.workspaces[0], state.sessions[0])).toMatchObject({ id: "new" });
    expect(useUi.getState().workspaces[0].sessionId).toBe("new");
  });

  it("recovers from the reconnect action of the disconnect notice", async () => {
    mocks.connect.mockResolvedValue(session("new", "local", "connected"));
    start("local");
    applySessionStatusEvent({ sessionId: "old", status: "disconnected", error: "gone", errorCode: "disconnected", version: 1 });
    useUi.getState().toasts.find((toast) => toast.action?.label === "Reconnect")!.action!.onSelect();
    await vi.waitFor(() => expect(useUi.getState().workspaces[0].sessionId).toBe("new"));
    expect(sessionIds()).toEqual(["new"]);
  });

  it("recovers a dead workspace reconnected from the restore banner", async () => {
    mocks.connect.mockResolvedValue(session("new", "local", "connected"));
    start("local");
    expect(await reconnectRestoredWorkspace("ws1")).toEqual({ ok: true });
    expect(sessionIds()).toEqual(["new"]);
    expect(useUi.getState().workspaces[0].sessionId).toBe("new");
  });

  it("reports why the replacement could not connect, and a later try works", async () => {
    mocks.connect.mockRejectedValueOnce({ code: "ssh", message: "dial refused" });
    start("ssh");
    expect(await reconnectWorkspaceConnection("ws1")).toBe(false);
    expect(errors()).toHaveLength(1);
    expect(errors()[0]).toContain("Reconnect failed: The SSH connection or operation failed");

    mocks.connect.mockResolvedValue(session("new", "ssh", "connected"));
    expect(await reconnectWorkspaceConnection("ws1")).toBe(true);
    expect(useUi.getState().workspaces[0].sessionId).toBe("new");
  });

  it("keeps the session when something else was not found", async () => {
    mocks.reconnect.mockRejectedValue({ code: "not_found", message: "The asset does not exist" });
    mocks.list.mockResolvedValue([session("old", "ssh", "disconnected")]);
    start("ssh");
    expect(await reconnectWorkspaceConnection("ws1")).toBe(false);
    expect(mocks.connect).not.toHaveBeenCalled();
    expect(sessionIds()).toEqual(["old"]);
    expect(errors()).toEqual(["Reconnect failed: The asset does not exist"]);
  });
});

describe("after the replacement did not connect", () => {
  let view: MountedView | undefined;
  afterEach(() => {
    view?.unmount();
    view = undefined;
  });

  async function newTerminal() {
    let run!: () => Promise<void>;
    function Harness() {
      const ws = useUi((state) => state.workspaces[0]);
      run = useWorkspaceActions({ ws, backgroundAvailable: false, openDatabasePicker: () => undefined }).openNewTerminal;
      return null;
    }
    view ??= mount(createElement(Harness));
    await act(async () => run());
    view.unmount();
    view = undefined;
  }

  it("New terminal retries in the same workspace instead of opening a second one", async () => {
    mocks.connect.mockRejectedValueOnce({ code: "ssh", message: "dial refused" });
    start("ssh");
    await newTerminal();
    expect(errors()).toHaveLength(1);

    mocks.connect.mockResolvedValue(session("new", "ssh", "connected"));
    await newTerminal();
    const { workspaces } = useUi.getState();
    expect(workspaces.map((item) => [item.id, item.sessionId])).toEqual([["ws1", "new"]]);
    expect(workspaces[0].panes[0].tabs.filter((tab) => tab.kind === "terminal")).toHaveLength(1);
  });

  it.each([true, false])("opens one terminal however often New terminal is pressed while the host connects (stale record: %s)", async (stale) => {
    const dial = deferred<SessionRuntimeInfo>();
    mocks.connect.mockReturnValue(dial.promise);
    start("ssh");
    if (!stale) useUi.setState({ sessions: [] });
    let run!: () => Promise<void>;
    function Harness() {
      const ws = useUi((state) => state.workspaces[0]);
      run = useWorkspaceActions({ ws, backgroundAvailable: false, openDatabasePicker: () => undefined }).openNewTerminal;
      return null;
    }
    view = mount(createElement(Harness));
    await act(async () => {
      const clicks = [run(), run()];
      await vi.waitFor(() => expect(mocks.connect).toHaveBeenCalledTimes(1));
      clicks.push(run(), run());
      dial.resolve(session("new", "ssh", "connected"));
      await Promise.all(clicks);
    });
    expect(useUi.getState().workspaces[0].panes[0].tabs.filter((tab) => tab.kind === "terminal")).toHaveLength(1);
    expect(useUi.getState().toasts.some((toast) => toast.text.startsWith("Reconnecting."))).toBe(true);
  });

  it("New terminal in a quick connection never opens a shell on this computer", async () => {
    mocks.connectQuick.mockRejectedValueOnce({ code: "ssh", message: "dial refused" });
    start("ssh");
    useUi.setState({
      sessions: [session("old", "ssh", "disconnected", { assetId: null })],
      workspaces: [{ ...workspace("ssh"), assetId: undefined, quickTarget: { id: "q1", host: "10.0.0.8", port: 22, username: "root", authKind: "agent" } } as Workspace],
    });
    await newTerminal();
    mocks.connectQuick.mockResolvedValue(session("new", "ssh", "connected", { assetId: null }));
    await newTerminal();
    expect(mocks.connectLocal).not.toHaveBeenCalled();
    expect(mocks.connectQuick).toHaveBeenCalledTimes(2);
    expect(useUi.getState().workspaces.map((item) => item.sessionId)).toEqual(["new"]);
  });
});

describe("while the replacement connects", () => {
  it("survives a tab switch", async () => {
    const dial = deferred<SessionRuntimeInfo>();
    mocks.connect.mockReturnValue(dial.promise);
    start("ssh", ["t1", "t2"].map((id) => ({ id, kind: "files", title: id, sessionId: "old", closable: true }) as AppTab));
    const pending = reconnectWorkspaceConnection("ws1");
    await vi.waitFor(() => expect(mocks.connect).toHaveBeenCalled());
    useUi.setState((state) => ({
      workspaces: state.workspaces.map((ws) => ({ ...ws, panes: ws.panes.map((pane) => ({ ...pane, activeTabId: "t2" })) })),
    }));
    dial.resolve(session("new", "ssh", "connected"));
    expect(await pending).toBe(true);
    expect(mocks.disconnect).not.toHaveBeenCalled();
    expect(useUi.getState().workspaces[0].sessionId).toBe("new");
    expect(useUi.getState().workspaces[0].panes[0].activeTabId).toBe("t2");
  });

  it("does not disconnect the session another attempt already put into use", async () => {
    const dial = deferred<SessionRuntimeInfo>();
    mocks.connect.mockReturnValue(dial.promise);
    start("ssh");
    const pending = reconnectWorkspaceConnection("ws1");
    await vi.waitFor(() => expect(mocks.connect).toHaveBeenCalled());
    const fresh = session("new", "ssh", "connected");
    useUi.getState().setSessions([fresh]);
    useUi.getState().updateWorkspaceSession("ws1", "new");
    dial.resolve(fresh);
    expect(await pending).toBe(true);
    expect(mocks.disconnect).not.toHaveBeenCalled();
    expect(errors()).toEqual([]);
  });

  it("disconnects the new session when the workspace was closed meanwhile", async () => {
    const dial = deferred<SessionRuntimeInfo>();
    mocks.connect.mockReturnValue(dial.promise);
    mocks.disconnect.mockResolvedValue(undefined);
    start("ssh");
    const pending = reconnectWorkspaceConnection("ws1");
    await vi.waitFor(() => expect(mocks.connect).toHaveBeenCalled());
    useUi.setState({ workspaces: [], activeWorkspaceId: null });
    dial.resolve(session("new", "ssh", "connected"));
    expect(await pending).toBe(false);
    expect(mocks.disconnect).toHaveBeenCalledWith("new");
  });

  it("gives a second caller the session the first one connected", async () => {
    const slow = deferred<SessionRuntimeInfo[]>();
    mocks.list.mockReturnValueOnce(slow.promise);
    start("ssh");
    const state = useUi.getState();
    const second = reconnectWorkspaceSession(state.workspaces[0], state.sessions[0]);
    await vi.waitFor(() => expect(mocks.list).toHaveBeenCalled());
    const fresh = session("new", "ssh", "connected");
    useUi.getState().setSessions([fresh]);
    useUi.getState().updateWorkspaceSession("ws1", "new");
    slow.resolve([fresh]);
    expect(await second).toMatchObject({ id: "new" });
    expect(mocks.connect).not.toHaveBeenCalled();
  });
});
