/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, deferred, flush, mount, type MountedView } from "./reactTestUtils";
import type { SessionInfo } from "../../ipc/commands";

const mocks = vi.hoisted(() => ({
  assetList: vi.fn(),
  assetSearch: vi.fn(),
  sessionList: vi.fn(),
  sessionReconnect: vi.fn(),
  probeHostKey: vi.fn(),
  vaultStatus: vi.fn(),
  ask: vi.fn(),
}));

vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask };
});

vi.mock("../../ipc/commands", () => ({
  assetApi: { list: mocks.assetList, search: mocks.assetSearch },
  sessionApi: {
    list: mocks.sessionList,
    connectLocal: vi.fn(),
    connect: vi.fn(),
    reconnect: mocks.sessionReconnect,
    probe: vi.fn(),
    probeHostKey: mocks.probeHostKey,
  },
  vaultApi: { status: mocks.vaultStatus, listCredentials: vi.fn() },
  layoutApi: {
    get: vi.fn().mockResolvedValue({ revision: 0, updatedAt: 0, data: null }),
    put: vi.fn().mockResolvedValue({ saved: true, revision: 1, conflict: false }),
  },
  terminalApi: {},
  dbApi: {},
}));

vi.mock("../../features/terminal/TerminalPane", () => ({ TerminalPane: () => null }));
vi.mock("../../features/terminal/BackgroundSessions", () => ({ BackgroundSessions: () => null }));
vi.mock("../../features/files/FileTree", () => ({ FileTree: () => null }));
vi.mock("../../features/files/MountPanel", () => ({ MountPanel: () => null }));
vi.mock("../../features/files/FileEditor", () => ({ FileEditor: () => null }));
vi.mock("../../features/forward/ForwardPanel", () => ({ ForwardPanel: () => null }));
vi.mock("../../features/docker/DockerPanel", () => ({ DockerPanel: () => null }));
vi.mock("../../features/db/DbPanel", () => ({ DbPanel: () => null }));
vi.mock("../../features/ai/AiSidebar", () => ({ AiSidebar: () => null }));
vi.mock("../../features/settings/SettingsView", () => ({ SettingsView: () => null }));
vi.mock("../../features/settings/AuditView", () => ({ AuditView: () => null }));
vi.mock("../../features/credentials/CredentialsPanel", () => ({ CredentialsPanel: () => null }));
vi.mock("../../features/credentials/CredentialsSidebar", () => ({ CredentialsSidebar: () => null }));
vi.mock("../../features/explorer/AssetTree", () => ({ AssetTree: () => null }));
vi.mock("../../app/JumpPalette", () => ({ JumpPalette: () => null }));
vi.mock("../../app/TakeoverBanner", () => ({ TakeoverBanner: () => null }));
vi.mock("../../features/fleet/DeviceSessionBoundary", () => ({ DeviceSessionBoundary: () => null }));

import App from "../../app/App";
import {
  assetConnectionProblemKey,
  isSessionReconnectPending,
  reconnectSessionAndWait,
  SESSION_RECONNECT_WAIT_MS,
  useUi,
  type AppTab,
} from "../../app/store";

function session(status: SessionInfo["status"]): SessionInfo {
  return { id: "s1", assetId: "a1", name: "web-01", kind: "ssh", status, tabs: [], createdAt: 0 };
}

let mounted: MountedView | undefined;

function mountApp(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(App)));
}

async function waitUntil(assertion: () => void, timeout = 5000): Promise<void> {
  await act(async () => {
    await vi.waitFor(assertion, { timeout, interval: 25 });
  });
}

function newTerminalButton(): HTMLButtonElement {
  const btn = document.querySelector<HTMLButtonElement>('button[aria-label="New terminal tab"]');
  if (!btn) throw new Error("workspace new terminal button not found");
  return btn;
}

function terminalTabs(): AppTab[] {
  const tabs = useUi.getState().workspaces[0]?.panes[0]?.tabs ?? [];
  return tabs.filter((t) => t.kind === "terminal");
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.assetList.mockResolvedValue([]);
  mocks.assetSearch.mockResolvedValue([]);
  mocks.sessionList.mockResolvedValue([session("disconnected")]);
  mocks.sessionReconnect.mockResolvedValue(true);
  mocks.probeHostKey.mockResolvedValue({ state: "known" });
  mocks.vaultStatus.mockResolvedValue({ initialized: true, unlocked: true });
  useUi.setState({
    sessions: [session("disconnected")],
    toasts: [],
    leftOpen: false,
    rightOpen: false,
    leftMode: "assets",
    workspaces: [
      {
        id: "ws1",
        kind: "session",
        title: "web-01",
        closable: true,
        sessionId: "s1",
        assetId: "a1",
        panes: [
          {
            id: "p1",
            activeTabId: "t1",
            tabs: [{ id: "t1", kind: "settings", title: "Settings", closable: true }],
          },
        ],
        activePaneId: "p1",
      },
    ],
    activeWorkspaceId: "ws1",
  });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("New terminal after disconnect: one-click reconnect", () => {
  it("opens a terminal tab automatically after a successful reconnect without a second click", async () => {
    mocks.sessionList
      .mockResolvedValueOnce([session("disconnected")])
      .mockResolvedValueOnce([session("reconnecting")])
      .mockResolvedValue([session("connected")]);
    mounted = mountApp();
    await flush();

    click(newTerminalButton());
    await waitUntil(() => expect(terminalTabs()).toHaveLength(1));

    expect(mocks.probeHostKey).toHaveBeenCalledWith("a1");
    expect(mocks.sessionReconnect).toHaveBeenCalledTimes(1);
    expect(mocks.sessionReconnect).toHaveBeenCalledWith("s1", false);
    expect(useUi.getState().sessions.find((s) => s.id === "s1")?.status).toBe("connected");
    const toasts = useUi.getState().toasts;
    expect(toasts.some((t) => t.text.includes("Reconnecting"))).toBe(true);
    expect(toasts.filter((t) => t.kind === "error").map((t) => t.text)).toEqual([]);
  });

  it("records a failed reconnect and clears it after a successful retry", async () => {
    mocks.sessionReconnect.mockResolvedValue(false);
    mounted = mountApp();
    await flush();

    click(newTerminalButton());
    await waitUntil(() =>
      expect(
        useUi.getState().toasts.some(
          (t) => t.kind === "error" && t.text === "Reconnect failed: Reconnecting could not start",
        ),
      ).toBe(true),
    );

    expect(terminalTabs()).toHaveLength(0);
    expect(mocks.sessionList).toHaveBeenCalledTimes(1);
    expect(isSessionReconnectPending("s1")).toBe(false);
    expect(useUi.getState().workspaceRuntime.ws1?.problems?.[0]).toMatchObject({
      connectionKey: assetConnectionProblemKey("a1"),
      summary: "Reconnecting could not start",
    });

    mocks.sessionReconnect.mockResolvedValue(true);
    mocks.sessionList.mockResolvedValue([session("connected")]);
    click(newTerminalButton());
    await waitUntil(() => expect(terminalTabs()).toHaveLength(1));
    expect(useUi.getState().workspaceRuntime.ws1?.problems ?? []).toEqual([]);
  });

  it("does not duplicate reconnects or terminal tabs when clicked repeatedly while waiting", async () => {
    mocks.sessionList
      .mockResolvedValueOnce([session("disconnected")])
      .mockResolvedValueOnce([session("reconnecting")])
      .mockResolvedValue([session("connected")]);
    mounted = mountApp();
    await flush();

    const btn = newTerminalButton();
    click(btn);
    click(btn);
    click(btn);
    await waitUntil(() => expect(terminalTabs()).toHaveLength(1));

    expect(mocks.sessionReconnect).toHaveBeenCalledTimes(1);
    const toasts = useUi.getState().toasts;
    expect(toasts.some((t) => t.text === "Reconnecting. A terminal will be created automatically once connected.")).toBe(true);
  });

  it("does not open duplicate terminals when the session becomes connected while reconnect is pending", async () => {
    mocks.sessionList
      .mockResolvedValueOnce([session("disconnected")])
      .mockResolvedValue([session("reconnecting")]);
    mounted = mountApp();
    await flush();

    click(newTerminalButton());
    await waitUntil(() => expect(mocks.sessionReconnect).toHaveBeenCalledTimes(1));

    // The connected event reaches the store before the helper's polling; repeated clicks now take the pending check instead of the alive fast path
    act(() => useUi.setState({ sessions: [session("connected")] }));
    click(newTerminalButton());
    click(newTerminalButton());
    expect(terminalTabs()).toHaveLength(0);

    mocks.sessionList.mockResolvedValue([session("connected")]);
    await waitUntil(() => expect(terminalTabs()).toHaveLength(1));
    expect(mocks.sessionReconnect).toHaveBeenCalledTimes(1);
    expect(useUi.getState().toasts.some((t) => t.kind === "error")).toBe(false);
  });
});

describe("reconnectSessionAndWait", () => {
  it("stops a previous account's reconnect poll and lets the next account reconnect the same session ID", async () => {
    const oldList = deferred<SessionInfo[]>();
    mocks.sessionList.mockReturnValueOnce(oldList.promise).mockResolvedValue([session("connected")]);

    const first = reconnectSessionAndWait(session("disconnected"), { intervalMs: 10 });
    await vi.waitFor(() => expect(mocks.sessionList).toHaveBeenCalledTimes(1));
    useUi.getState().resetAccountWorkspaces();
    expect(isSessionReconnectPending("s1")).toBe(false);
    expect(await reconnectSessionAndWait(session("disconnected"), { intervalMs: 10 })).toMatchObject({ status: "connected" });

    oldList.resolve([session("reconnecting")]);
    expect(await first).toBeNull();
    expect(mocks.sessionReconnect).toHaveBeenCalledTimes(2);
    expect(mocks.sessionList).toHaveBeenCalledTimes(2);
  });

  it("covers the backend reconnect lifecycle with the default wait limit: 10 attempts and 181 seconds of backoff", () => {
    expect(SESSION_RECONNECT_WAIT_MS).toBeGreaterThanOrEqual(181_000);
  });

  it("ignores a stale pre-start disconnected result from the first list and returns after reconnecting becomes connected", async () => {
    mocks.sessionList
      .mockResolvedValueOnce([session("disconnected")])
      .mockResolvedValueOnce([session("disconnected")])
      .mockResolvedValueOnce([session("reconnecting")])
      .mockResolvedValue([session("connected")]);

    const result = await reconnectSessionAndWait(session("disconnected"), {
      timeoutMs: 2000,
      intervalMs: 10,
    });
    expect(result?.status).toBe("connected");
  });

  it("rejects with the localized reason when the session fails after entering reconnect", async () => {
    mocks.sessionList
      .mockResolvedValueOnce([session("reconnecting")])
      .mockResolvedValue([session("failed")]);

    await expect(
      reconnectSessionAndWait(session("disconnected"), { timeoutMs: 500, intervalMs: 10 }),
    ).rejects.toThrow("Session status: Connection failed");
    expect(isSessionReconnectPending("s1")).toBe(false);
  });

  it("rejects on timeout when the connection never succeeds", async () => {
    mocks.sessionList.mockResolvedValue([session("reconnecting")]);

    await expect(
      reconnectSessionAndWait(session("disconnected"), { timeoutMs: 60, intervalMs: 10 }),
    ).rejects.toThrow("Reconnecting timed out");
  });

  it("clears the inflight request after timeout so reconnect can be started again", async () => {
    mocks.sessionList.mockResolvedValue([session("reconnecting")]);
    await expect(
      reconnectSessionAndWait(session("disconnected"), { timeoutMs: 30, intervalMs: 10 }),
    ).rejects.toThrow("Reconnecting timed out");
    expect(isSessionReconnectPending("s1")).toBe(false);

    mocks.sessionList.mockResolvedValue([session("connected")]);
    await expect(
      reconnectSessionAndWait(session("disconnected"), { timeoutMs: 500, intervalMs: 10 }),
    ).resolves.toMatchObject({ status: "connected" });
    expect(mocks.sessionReconnect).toHaveBeenCalledTimes(2);
    expect(isSessionReconnectPending("s1")).toBe(false);
  });

  it("still returns success after 20 seconds with the default timeout and short polling simulating a long reconnect", async () => {
    vi.useFakeTimers();
    try {
      let calls = 0;
      mocks.sessionList.mockImplementation(async () => {
        calls += 1;
        return [session(calls <= 25 ? "reconnecting" : "connected")];
      });

      const promise = reconnectSessionAndWait(session("disconnected"), { intervalMs: 1000 });
      await vi.advanceTimersByTimeAsync(0);
      await vi.advanceTimersByTimeAsync(26_000);

      await expect(promise).resolves.toMatchObject({ status: "connected" });
      expect(calls).toBeGreaterThan(20);
      expect(isSessionReconnectPending("s1")).toBe(false);
    } finally {
      vi.useRealTimers();
    }
  });

  it("returns null and does not reconnect when host key confirmation is canceled", async () => {
    mocks.probeHostKey.mockResolvedValue({
      state: "unknown",
      host: "10.0.0.8",
      port: 22,
      keyType: "ssh-ed25519",
      fingerprint: "ab",
      known: [],
    });
    mocks.ask.mockResolvedValue(false);

    const result = await reconnectSessionAndWait(session("disconnected"), {
      timeoutMs: 200,
      intervalMs: 10,
    });
    expect(result).toBeNull();
    expect(mocks.sessionReconnect).not.toHaveBeenCalled();
  });
});
