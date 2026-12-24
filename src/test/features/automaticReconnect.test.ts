/** @vitest-environment jsdom */

import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  reconnect: vi.fn(),
  connect: vi.fn(),
  connectQuick: vi.fn(),
  disconnect: vi.fn(),
  probeHostKey: vi.fn(),
  assetGet: vi.fn(),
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
      connectQuick: mocks.connectQuick,
      disconnect: mocks.disconnect,
      probeHostKey: mocks.probeHostKey,
    },
  };
});

import { reconnectDroppedWorkspaces, reconnectWorkspaceConnection, resetAutoReconnectState, useUi, type SessionRuntimeInfo, type Workspace } from "../../app/store";

const dropped = { id: "old", assetId: "a1", name: "h", kind: "ssh", status: "failed", tabs: [], createdAt: 1, error: "connection reset" } as SessionRuntimeInfo;

function start(extra: Partial<Workspace> = {}) {
  const workspace = {
    id: "w1", kind: "session", title: "h", sessionId: "old", assetId: "a1", assetKind: "ssh",
    panes: [{ id: "p1", tabs: [], activeTabId: null }], activePaneId: "p1", closable: true, ...extra,
  } as Workspace;
  useUi.setState({ sessions: [dropped], workspaces: [workspace], activeWorkspaceId: "w1", toasts: [] });
}

beforeEach(() => {
  vi.clearAllMocks();
  useUi.getState().resetSessions();
  resetAutoReconnectState();
  mocks.probeHostKey.mockResolvedValue({ state: "known" });
  mocks.assetGet.mockResolvedValue({ id: "a1", kind: "ssh", name: "h" });
  mocks.list.mockResolvedValue([]);
  mocks.disconnect.mockResolvedValue(undefined);
  // The backend no longer has the session, so the reconnect becomes a new connection.
  mocks.reconnect.mockRejectedValue({ code: "not_found", message: "gone" });
  mocks.connect.mockResolvedValue({ ...dropped, id: "new", status: "connected", error: null });
});

describe("reconnecting a dropped session when the app returns", () => {
  it("marks every step as automatic and never checks the stored host first", async () => {
    start();
    await reconnectDroppedWorkspaces();
    expect(mocks.probeHostKey).not.toHaveBeenCalled();
    expect(mocks.reconnect).toHaveBeenCalledWith("old", true);
    expect(mocks.connect).toHaveBeenCalledWith("a1", true);
  });

  it("does not dial a quick connection again on its own", async () => {
    start({ assetId: undefined, quickTarget: { id: "q", host: "h", port: 22, authKind: "agent", jumpAssetId: "j" } as Workspace["quickTarget"] });
    await reconnectDroppedWorkspaces();
    expect(mocks.connectQuick).not.toHaveBeenCalled();
    expect(useUi.getState().toasts.some((toast) => toast.text.includes("by hand"))).toBe(true);
  });

  it("starts a reconnect of its own when the user asks for one during an automatic attempt", async () => {
    start();
    let answer!: (started: boolean) => void;
    mocks.reconnect.mockImplementation((_id: string, automatic: boolean) =>
      automatic ? new Promise((resolve) => { answer = resolve; }) : Promise.resolve(true));
    const automatic = reconnectDroppedWorkspaces();
    await vi.waitFor(() => expect(mocks.reconnect).toHaveBeenCalledWith("old", true));
    mocks.list.mockResolvedValue([{ ...dropped, status: "connected", error: null }]);
    expect(await reconnectWorkspaceConnection("w1")).toBe(true);
    expect(mocks.reconnect).toHaveBeenCalledWith("old", false);
    answer(true);
    await automatic;
    expect(useUi.getState().toasts).toEqual([]);
  });

  it("connects by hand when the user asks while the automatic attempt already dials anew", async () => {
    start();
    let refuse!: (error: unknown) => void;
    mocks.connect.mockImplementation((_id: string, automatic: boolean) =>
      automatic ? new Promise((_resolve, reject) => { refuse = reject; }) : Promise.resolve({ ...dropped, id: "new", status: "connected", error: null }));
    const automatic = reconnectDroppedWorkspaces();
    await vi.waitFor(() => expect(mocks.connect).toHaveBeenCalledWith("a1", true));
    expect(await reconnectWorkspaceConnection("w1")).toBe(true);
    expect(mocks.connect).toHaveBeenCalledWith("a1", false);
    refuse({ code: "connection_unconfirmed", message: "Nobody has connected" });
    await automatic;
    expect(useUi.getState().toasts.filter((toast) => toast.kind === "error")).toEqual([]);
    expect(useUi.getState().workspaces[0].sessionId).toBe("new");
  });

  it("leaves the session alone that a replaced automatic attempt shares with the user's one", async () => {
    start();
    const shared = { ...dropped, id: "new", status: "connected", error: null };
    let connected!: (session: unknown) => void;
    let connectedByHand!: (session: unknown) => void;
    mocks.connect.mockImplementation((_id: string, automatic: boolean) =>
      new Promise((resolve) => { if (automatic) connected = resolve; else connectedByHand = resolve; }));
    const automatic = reconnectDroppedWorkspaces();
    await vi.waitFor(() => expect(mocks.connect).toHaveBeenCalledWith("a1", true));
    const byHand = reconnectWorkspaceConnection("w1");
    await vi.waitFor(() => expect(mocks.connect).toHaveBeenCalledWith("a1", false));
    connected(shared);
    await automatic;
    connectedByHand(shared);
    expect(await byHand).toBe(true);
    expect(mocks.disconnect).not.toHaveBeenCalled();
  });

  it("uses the stored settings when the user reconnects", async () => {
    start();
    expect(await reconnectWorkspaceConnection("w1")).toBe(true);
    expect(mocks.probeHostKey).toHaveBeenCalledWith("a1");
    expect(mocks.reconnect).toHaveBeenCalledWith("old", false);
    expect(mocks.connect).toHaveBeenCalledWith("a1", false);
  });
});
