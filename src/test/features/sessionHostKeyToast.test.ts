/** @vitest-environment jsdom */

import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../ipc/commands", () => ({
  assetApi: {},
  dbApi: {},
  vaultApi: {},
  terminalApi: { recordingStatus: vi.fn() },
  sessionApi: { list: vi.fn(), reconnect: vi.fn(), probeHostKey: vi.fn() },
}));

import { applySessionStatusEvent, useUi } from "../../app/store";

const pendingMessage = "The fingerprint of host jump.example.com:2222 has not been confirmed; check it in the confirmation window and trust the host";

beforeEach(() => {
  useUi.getState().resetSessions();
  useUi.setState({ sessions: [], toasts: [], connectProgress: {} });
});

describe("host key status events", () => {
  it("does not toast a first-connect failure that the confirmation dialog answers", () => {
    applySessionStatusEvent({ sessionId: "s1", status: "failed", error: pendingMessage, errorCode: "host_key_pending", version: 1 });
    applySessionStatusEvent({ sessionId: "s2", status: "failed", error: "changed", errorCode: "host_key_changed", version: 1 });
    expect(useUi.getState().toasts).toEqual([]);
  });

  it("still reports other first-connect failures", () => {
    applySessionStatusEvent({ sessionId: "s1", status: "failed", error: "Authentication failed", errorCode: "auth", version: 1 });
    expect(useUi.getState().toasts.map((toast) => toast.text)).toEqual(["Session failed: Authentication failed"]);
  });

  it("keeps the toast when an established session is blocked by a host key", () => {
    useUi.setState({
      sessions: [{ id: "s1", assetId: "a1", name: "jump", kind: "ssh", status: "reconnecting", tabs: [], createdAt: 1 }],
      workspaces: [{
        id: "w1", kind: "session", title: "jump", sessionId: "s1",
        panes: [{ id: "p1", tabs: [], activeTabId: null }], activePaneId: "p1", closable: true,
      }],
    });
    applySessionStatusEvent({ sessionId: "s1", status: "failed", error: pendingMessage, errorCode: "host_key_pending", version: 2 });
    expect(useUi.getState().toasts.map((toast) => toast.text)).toEqual([`Session failed: ${pendingMessage}`]);
  });
});
