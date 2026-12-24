/** @vitest-environment jsdom */

import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  sessionList: vi.fn(),
  sessionReconnect: vi.fn(),
  probeHostKey: vi.fn(),
}));

vi.mock("../../ipc/commands", () => ({
  assetApi: {},
  dbApi: {},
  vaultApi: {},
  terminalApi: { recordingStatus: vi.fn() },
  sessionApi: {
    list: mocks.sessionList,
    reconnect: mocks.sessionReconnect,
    probeHostKey: mocks.probeHostKey,
  },
}));

import {
  applySessionStatusEvent,
  reconnectSessionAndWait,
  sessionReconnectStatusText,
  useUi,
  type SessionRuntimeInfo,
} from "../../app/store";

function session(
  status: SessionRuntimeInfo["status"],
  extra: Partial<SessionRuntimeInfo> = {},
): SessionRuntimeInfo {
  return {
    id: "s1",
    assetId: "a1",
    name: "web-01",
    kind: "ssh",
    status,
    tabs: [],
    createdAt: 1,
    ...extra,
  };
}

function showSessionInWorkspace(): void {
  useUi.setState({
    workspaces: [{
      id: "ws1",
      kind: "session",
      title: "web-01",
      sessionId: "s1",
      assetId: "a1",
      assetKind: "ssh",
      panes: [{ id: "p1", tabs: [], activeTabId: null }],
      activePaneId: "p1",
      closable: true,
    }],
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  useUi.getState().resetSessions();
  useUi.setState({
    sessions: [session("connected")],
    workspaces: [],
    activeWorkspaceId: null,
    toasts: [],
    connectProgress: {},
  });
  mocks.sessionReconnect.mockResolvedValue(true);
  mocks.probeHostKey.mockResolvedValue({ state: "known" });
  // A manual reconnect must observe the session engage before the connected frame counts as fresh.
  mocks.sessionList.mockResolvedValueOnce([session("reconnecting")]).mockResolvedValue([session("connected")]);
});

describe("session reconnect status", () => {
  it("carries typed code, attempt, and nextRetryAt through status events", () => {
    applySessionStatusEvent({
      sessionId: "s1",
      status: "reconnecting",
      error: "temporary network failure",
      errorCode: "ssh",
      attempt: 2,
      nextRetryAt: "2026-10-19T12:00:00Z",
      version: 1,
    });

    expect(useUi.getState().sessions[0]).toMatchObject({
      status: "reconnecting",
      error: "temporary network failure",
      errorCode: "ssh",
      attempt: 2,
      nextRetryAt: "2026-10-19T12:00:00Z",
    });
    expect(sessionReconnectStatusText(useUi.getState().sessions[0])).toContain("2 reconnect attempts");
    expect(sessionReconnectStatusText(useUi.getState().sessions[0])).toContain("Next reconnect");
    expect(useUi.getState().toasts).toEqual([]);
  });

  it("shows one success toast when a reconnect completes", () => {
    showSessionInWorkspace();
    applySessionStatusEvent({ sessionId: "s1", status: "connected", error: null, version: 1 });
    expect(useUi.getState().toasts).toEqual([]);

    applySessionStatusEvent({ sessionId: "s1", status: "reconnecting", error: null, version: 2 });
    applySessionStatusEvent({ sessionId: "s1", status: "connected", error: null, version: 3 });
    applySessionStatusEvent({ sessionId: "s1", status: "connected", error: null, version: 4 });

    expect(useUi.getState().toasts).toHaveLength(1);
    expect(useUi.getState().toasts[0]).toMatchObject({
      kind: "success",
      text: "Session \"web-01\" reconnected",
    });
  });

  it("keeps the typed failure code in both the session and polling error", async () => {
    applySessionStatusEvent({
      sessionId: "s1",
      status: "failed",
      error: "Authentication failed",
      errorCode: "auth",
      attempt: 1,
      nextRetryAt: null,
      version: 1,
    });
    expect(useUi.getState().sessions[0]).toMatchObject({ errorCode: "auth", attempt: 1 });

    mocks.sessionList
      .mockResolvedValueOnce([session("reconnecting")])
      .mockResolvedValue([session("failed", {
        error: "Authentication failed",
        errorCode: "auth",
        attempt: 1,
        nextRetryAt: null,
      })]);
    await expect(reconnectSessionAndWait(session("disconnected"), {
      timeoutMs: 500,
      intervalMs: 1,
    })).rejects.toMatchObject({
      message: "Authentication failed",
      code: "auth",
      attempt: 1,
      nextRetryAt: null,
    });
  });

  it("notifies once for an abnormal disconnect and provides a working reconnect action", async () => {
    showSessionInWorkspace();
    applySessionStatusEvent({ sessionId: "s1", status: "reconnecting", error: null, version: 1 });
    applySessionStatusEvent({
      sessionId: "s1",
      status: "disconnected",
      error: "connection reset",
      errorCode: "disconnected",
      version: 2,
    });
    applySessionStatusEvent({
      sessionId: "s1",
      status: "disconnected",
      error: "connection reset",
      errorCode: "disconnected",
      version: 3,
    });

    const toasts = useUi.getState().toasts;
    expect(toasts).toHaveLength(1);
    expect(toasts[0].text).toContain("disconnected unexpectedly");
    expect(toasts[0].action?.label).toBe("Reconnect");

    toasts[0].action?.onSelect();
    await vi.waitFor(() => expect(mocks.sessionReconnect).toHaveBeenCalledWith("s1", false));
    await vi.waitFor(() => expect(useUi.getState().sessions[0]?.status).toBe("connected"));
  });

  it.each(["ssh", "timeout", "disconnected"])(
    "notifies once per outage for retryable %s failure and reconnects from the action",
    async (errorCode) => {
      showSessionInWorkspace();
      const fail = (version: number) => applySessionStatusEvent({
        sessionId: "s1",
        status: "failed",
        error: "temporary failure",
        errorCode,
        attempt: 10,
        nextRetryAt: null,
        version,
      });
      applySessionStatusEvent({ sessionId: "s1", status: "reconnecting", error: null, version: 1 });
      fail(2);
      const firstToast = useUi.getState().toasts[0];
      expect(firstToast.text).toMatch(/Automatic reconnect of session ".*" failed/);
      expect(firstToast.action?.label).toBe("Reconnect");

      // Later retry rounds of the same outage do not repeat it.
      applySessionStatusEvent({ sessionId: "s1", status: "reconnecting", error: null, version: 3 });
      fail(4);
      expect(useUi.getState().toasts).toHaveLength(1);
      expect(useUi.getState().toasts[0].id).toBe(firstToast.id);

      // A new outage after a reconnect is reported again.
      applySessionStatusEvent({ sessionId: "s1", status: "connected", error: null, version: 5 });
      applySessionStatusEvent({ sessionId: "s1", status: "reconnecting", error: null, version: 6 });
      fail(7);
      const latest = useUi.getState().toasts.filter((toast) => toast.action?.label === "Reconnect");
      expect(latest).toHaveLength(1);
      expect(latest[0].id).not.toBe(firstToast.id);

      latest[0].action?.onSelect();
      await vi.waitFor(() => expect(mocks.sessionReconnect).toHaveBeenCalledWith("s1", false));
      await vi.waitFor(() => expect(useUi.getState().sessions[0]?.status).toBe("connected"));
    },
  );

  it("leaves the outcome of a reconnect this client started to that reconnect", async () => {
    showSessionInWorkspace();
    useUi.setState({ sessions: [session("failed")] });
    const pending = reconnectSessionAndWait(session("failed"));
    applySessionStatusEvent({ sessionId: "s1", status: "reconnecting", error: null, version: 1 });
    applySessionStatusEvent({
      sessionId: "s1",
      status: "failed",
      error: "temporary failure",
      errorCode: "timeout",
      attempt: 3,
      nextRetryAt: null,
      version: 2,
    });
    expect(useUi.getState().toasts).toHaveLength(0);
    await pending.catch(() => undefined);
  });

  it("does not toast background retries of a session no open workspace shows", () => {
    // Closing a workspace whose durable terminals moved to the background leaves the host session
    // retrying for as long as they live; each round must not raise a toast.
    for (let round = 0; round < 3; round += 1) {
      applySessionStatusEvent({ sessionId: "s1", status: "reconnecting", error: null, version: round * 2 + 1 });
      applySessionStatusEvent({
        sessionId: "s1",
        status: "failed",
        error: "dial tcp: i/o timeout",
        errorCode: "timeout",
        attempt: 6,
        nextRetryAt: null,
        version: round * 2 + 2,
      });
    }

    expect(useUi.getState().toasts).toHaveLength(0);
    expect(useUi.getState().sessions[0]?.status).toBe("failed");
  });

  it("uses a positive attempt to offer the action when the reconnecting event was missed", () => {
    showSessionInWorkspace();
    applySessionStatusEvent({
      sessionId: "s1",
      status: "failed",
      error: "timeout",
      errorCode: "timeout",
      attempt: 10,
      nextRetryAt: null,
      version: 1,
    });

    expect(useUi.getState().toasts[0]?.action?.label).toBe("Reconnect");
  });

  it.each([
    "auth",
    "host_key_pending",
    "host_key_changed",
    "config",
    "bad_param",
    "vault_locked",
    "vault_not_init",
  ])("keeps permanent %s failure on the plain error path", (errorCode) => {
    showSessionInWorkspace();
    applySessionStatusEvent({ sessionId: "s1", status: "reconnecting", error: null, version: 1 });
    applySessionStatusEvent({
      sessionId: "s1",
      status: "failed",
      error: "permanent failure",
      errorCode,
      attempt: 1,
      nextRetryAt: null,
      version: 2,
    });

    const toasts = useUi.getState().toasts;
    expect(toasts).toHaveLength(1);
    expect(toasts[0].text).toBe("Session failed: permanent failure");
    expect(toasts[0].action).toBeUndefined();
  });

  it("does not offer an automatic retry action for the initial connection failure", () => {
    useUi.setState({ sessions: [session("connecting")] });
    applySessionStatusEvent({
      sessionId: "s1",
      status: "failed",
      error: "initial network failure",
      errorCode: "ssh",
      attempt: 0,
      nextRetryAt: null,
      version: 1,
    });

    expect(useUi.getState().toasts[0]?.text).toBe("Session failed: initial network failure");
    expect(useUi.getState().toasts[0]?.action).toBeUndefined();
  });

  it("does not toast a deliberate disconnect", () => {
    applySessionStatusEvent({
      sessionId: "s1",
      status: "disconnected",
      error: null,
      errorCode: null,
      attempt: 0,
      nextRetryAt: null,
      version: 1,
    });

    expect(useUi.getState().sessions[0]?.status).toBe("disconnected");
    expect(useUi.getState().toasts).toEqual([]);
  });
});
