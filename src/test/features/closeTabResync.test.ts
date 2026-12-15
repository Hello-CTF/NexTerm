/** @vitest-environment jsdom */

import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  closeTab: vi.fn(),
  sessionList: vi.fn(),
}));

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    terminalApi: { ...actual.terminalApi, closeTab: mocks.closeTab },
    sessionApi: { ...actual.sessionApi, list: mocks.sessionList },
  };
});

import { useUi } from "../../app/store";
import type { SessionInfo } from "../../ipc/commands";

const SESSION: SessionInfo = {
  id: "s1",
  assetId: "asset-1",
  name: "web-01",
  kind: "ssh",
  status: "connected",
  tabs: ["bt1"],
  createdAt: 0,
};

function seedWorkspaceWithTerminal() {
  useUi.setState({
    sessions: [SESSION],
    workspaces: [
      {
        id: "ws-1",
        kind: "session",
        sessionId: "s1",
        title: "web-01",
        assetId: "asset-1",
        assetKind: "ssh",
        panes: [
          {
            id: "p1",
            tabs: [
              {
                id: "t1",
                kind: "terminal" as const,
                title: "Terminal 1",
                sessionId: "s1",
                tabId: "bt1",
                closable: true,
              },
            ],
            activeTabId: "t1",
          },
        ],
        activePaneId: "p1",
        closable: true,
      },
    ],
    activeWorkspaceId: "ws-1",
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  useUi.setState({ sessions: [], workspaces: [], activeWorkspaceId: null, toasts: [] });
  mocks.closeTab.mockResolvedValue(undefined);
  mocks.sessionList.mockResolvedValue([{ ...SESSION, tabs: [] }]);
});

describe("session list resynchronization after closeTab", () => {
  it("closing the last terminal tab refreshes sessions with no tabs so the status bar can show idle", async () => {
    seedWorkspaceWithTerminal();
    const ok = await useUi.getState().closeTab("t1", "kill");
    expect(ok).toBe(true);
    expect(mocks.closeTab).toHaveBeenCalledWith("bt1", "kill", "s1");
    await vi.waitFor(() => {
      expect(useUi.getState().sessions[0]?.tabs).toEqual([]);
    });
  });

  it("detaching to the background refreshes sessions while retaining the tab for background-session takeover", async () => {
    seedWorkspaceWithTerminal();
    mocks.sessionList.mockResolvedValue([{ ...SESSION, tabs: ["bt1"] }]);
    const ok = await useUi.getState().closeTab("t1", "detach");
    expect(ok).toBe(true);
    await vi.waitFor(() => {
      expect(mocks.sessionList).toHaveBeenCalled();
    });
    expect(useUi.getState().sessions[0]?.tabs).toEqual(["bt1"]);
  });

  it("refreshes sessions after a failed close while preserving the tab and its error", async () => {
    seedWorkspaceWithTerminal();
    mocks.closeTab.mockRejectedValueOnce(new Error("boom"));
    const ok = await useUi.getState().closeTab("t1", "detach");
    expect(ok).toBe(false);
    await vi.waitFor(() => {
      expect(mocks.sessionList).toHaveBeenCalled();
    });
    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs[0]?.closeError).toBe("boom");
  });

  it.each(["dead", "exited"] as const)("removes an already %s container exec when its stream has disconnected", async (state) => {
    seedWorkspaceWithTerminal();
    useUi.getState().updateTab("t1", { containerId: "container-1", [state]: true });
    mocks.closeTab.mockRejectedValueOnce({ code: "disconnected", message: "docker stream closed" });

    await expect(useUi.getState().closeTab("t1", "kill")).resolves.toBe(true);

    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs).toEqual([]);
    expect(useUi.getState().toasts).toEqual([]);
  });

  it("removes a container exec that no longer exists on the server", async () => {
    seedWorkspaceWithTerminal();
    useUi.getState().updateTab("t1", { containerId: "container-1" });
    mocks.closeTab.mockRejectedValueOnce({ code: "not_found", message: "tab not found" });

    await expect(useUi.getState().closeTab("t1", "kill")).resolves.toBe(true);

    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs).toEqual([]);
    expect(useUi.getState().toasts).toEqual([]);
  });

  it.each(["ssh", "device"] as const)("detaches a dead %s tab by default after its session has disconnected", async (kind) => {
    seedWorkspaceWithTerminal();
    useUi.setState((state) => ({
      sessions: [{ ...SESSION, kind }],
      workspaces: state.workspaces.map((workspace) => ({ ...workspace, assetKind: kind })),
    }));
    useUi.getState().updateTab("t1", { dead: true });
    mocks.closeTab.mockRejectedValueOnce({ code: "disconnected", message: "session unavailable" });

    await expect(useUi.getState().closeTab("t1")).resolves.toBe(true);

    expect(mocks.closeTab).toHaveBeenCalledWith("bt1", "detach", "s1");
    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs).toEqual([]);
    expect(useUi.getState().toasts.map((toast) => toast.text)).toContain(
      "The local tab was closed. The remote persistent terminal may still be running; check it in background sessions.",
    );
  });

  it("preserves the local default close semantics", async () => {
    seedWorkspaceWithTerminal();
    useUi.setState((state) => ({
      sessions: [{ ...SESSION, kind: "local" }],
      workspaces: state.workspaces.map((workspace) => ({ ...workspace, assetKind: "local" })),
    }));

    await expect(useUi.getState().closeTab("t1")).resolves.toBe(true);

    expect(mocks.closeTab).toHaveBeenCalledWith("bt1", undefined);
    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs).toEqual([]);
  });

  it("closes an SSH tab that the server no longer knows", async () => {
    seedWorkspaceWithTerminal();
    mocks.closeTab.mockRejectedValueOnce({ code: "not_found", message: "tab not found" });

    await expect(useUi.getState().closeTab("t1", "kill")).resolves.toBe(true);

    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs).toEqual([]);
    expect(useUi.getState().toasts).toEqual([]);
  });

  it("detaches a durable SSH tab to background sessions when a kill cannot reach the host", async () => {
    seedWorkspaceWithTerminal();
    useUi.getState().updateTab("t1", { durable: true });
    mocks.closeTab.mockRejectedValueOnce({ code: "disconnected", message: "network unavailable" });

    await expect(useUi.getState().closeTab("t1", "kill")).resolves.toBe(true);

    expect(mocks.closeTab).toHaveBeenCalledTimes(2);
    expect(mocks.closeTab).toHaveBeenLastCalledWith("bt1", "detach", "s1");
    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs).toEqual([]);
    expect(useUi.getState().toasts.map((toast) => toast.text).join("\n")).toContain("Background sessions");
  });

  it.each(["reconnecting", "disconnected", "failed"] as const)("only detaches a persistent terminal asked to be killed while its host is %s", async (status) => {
    seedWorkspaceWithTerminal();
    useUi.setState({ sessions: [{ ...SESSION, status }] });
    useUi.getState().updateTab("t1", { durable: true });

    const report: { remoteKillSkipped?: boolean } = {};
    await expect(useUi.getState().closeTab("t1", "kill", false, report)).resolves.toBe(true);

    expect(mocks.closeTab).toHaveBeenCalledTimes(1);
    expect(mocks.closeTab).toHaveBeenCalledWith("bt1", "detach", "s1");
    expect(report.remoteKillSkipped).toBe(true);
    expect(useUi.getState().toasts.map((toast) => toast.text).join("\n")).toContain("the remote process could not be ended");
  });

  it("detaches a persistent terminal closed by default on a disconnected host without a skipped-kill notice", async () => {
    seedWorkspaceWithTerminal();
    useUi.setState({ sessions: [{ ...SESSION, status: "disconnected" }] });
    useUi.getState().updateTab("t1", { durable: true });

    const report: { remoteKillSkipped?: boolean } = {};
    await expect(useUi.getState().closeTab("t1", undefined, false, report)).resolves.toBe(true);

    expect(mocks.closeTab).toHaveBeenCalledWith("bt1", "detach", "s1");
    expect(report.remoteKillSkipped).not.toBe(true);
    expect(useUi.getState().toasts.map((toast) => toast.text).join("\n")).not.toContain("the remote process could not be ended");
  });

  it("still kills a persistent terminal on a connected host when asked", async () => {
    seedWorkspaceWithTerminal();
    useUi.getState().updateTab("t1", { durable: true });

    await expect(useUi.getState().closeTab("t1", "kill")).resolves.toBe(true);

    expect(mocks.closeTab).toHaveBeenCalledWith("bt1", "kill", "s1");
  });

  it("preserves a running non-durable SSH tab when the close request only loses its connection", async () => {
    seedWorkspaceWithTerminal();
    useUi.getState().updateTab("t1", { durable: false });
    mocks.closeTab.mockRejectedValueOnce({ code: "disconnected", message: "network unavailable" });

    await expect(useUi.getState().closeTab("t1", "kill")).resolves.toBe(false);

    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs[0]?.id).toBe("t1");
    expect(useUi.getState().toasts[0]?.text).toContain("The connection was lost. Reconnect and try again.");
  });

  it("preserves a running container exec and reports a failed close when the transport is unavailable", async () => {
    seedWorkspaceWithTerminal();
    useUi.getState().updateTab("t1", { containerId: "container-1" });
    mocks.closeTab.mockRejectedValueOnce({ code: "disconnected", message: "network unavailable" });

    await expect(useUi.getState().closeTab("t1", "kill")).resolves.toBe(false);

    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs[0]?.id).toBe("t1");
    expect(useUi.getState().toasts[0]?.text).toContain("The connection was lost. Reconnect and try again.");
  });
});
