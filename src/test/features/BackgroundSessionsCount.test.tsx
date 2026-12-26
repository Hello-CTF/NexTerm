/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement, Fragment } from "react";

const mocks = vi.hoisted(() => ({ listLive: vi.fn(), listDurable: vi.fn() }));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const { createCommandsMock } = await import("../helpers/mockCommands");
  return createCommandsMock(await importOriginal<typeof import("../../ipc/commands")>(), {
    terminalApi: { listLive: mocks.listLive, listDurable: mocks.listDurable },
  });
});

import { BackgroundSessions } from "../../features/terminal/BackgroundSessions";
import { COUNT_REFRESH_MS, resetDisconnectedResyncForTest, useBackgroundSessionCount } from "../../features/terminal/backgroundSessionsAccess";
import { useUi, type Workspace } from "../../app/store";
import type { LiveTabInfo, SessionInfo } from "../../ipc/commands";
import { flush, mount, waitForRendered } from "./reactTestUtils";

function session(id: string, kind: string, name: string, assetId: string | null): SessionInfo {
  return { id, assetId, name, kind, status: "connected", tabs: [], createdAt: 0 };
}

function workspace(id: string, sessionId: string, assetKind: string, assetId?: string): Workspace {
  return {
    id,
    kind: "session",
    title: id,
    sessionId,
    assetKind,
    assetId,
    panes: [{ id: `${id}-pane`, tabs: [], activeTabId: null }],
    activePaneId: `${id}-pane`,
    closable: true,
  } as Workspace;
}

function live(tabId: string, sessionId: string, kind: string, title: string): LiveTabInfo {
  return {
    tabId, sessionId, sessionName: sessionId, sessionKind: kind, cols: 80, rows: 24, sizeOwner: null,
    subscribers: 0, viewers: 0, exited: false, lastOutputMsAgo: 1000, title,
  };
}

function Probe({ id }: { id: string }) {
  const ws = useUi((s) => s.workspaces.find((w) => w.id === id));
  const count = useBackgroundSessionCount(ws, true);
  return createElement(Fragment, null,
    createElement("span", { "data-testid": "badge" }, count === null ? "?" : String(count)),
    createElement(BackgroundSessions, { workspaceId: id, sessionId: ws?.sessionId }));
}

function DualBadge({ id, testId }: { id: string; testId: string }) {
  const ws = useUi((s) => s.workspaces.find((w) => w.id === id));
  const count = useBackgroundSessionCount(ws, true);
  return createElement("span", { "data-testid": testId }, count === null ? "?" : String(count));
}

let hidden = false;
Object.defineProperty(document, "hidden", { configurable: true, get: () => hidden });

afterEach(() => {
  hidden = false;
});

describe("background session badge and page share one rule", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    resetDisconnectedResyncForTest();
    useUi.setState({
      sessions: [
        session("sA", "ssh", "主机甲", "asset-a"),
        session("sB", "ssh", "主机乙", "asset-b"),
        session("sL", "local", "This computer", null),
      ],
      workspaces: [workspace("wA", "sA", "ssh", "asset-a"), workspace("wB", "sB", "ssh", "asset-b"), workspace("wL", "sL", "local")],
      activeWorkspaceId: "wA",
      toasts: [],
    });
    mocks.listLive.mockResolvedValue([
      live("l1", "sL", "local", "本机构建"),
      live("a1", "sA", "ssh", "甲-实时"),
    ]);
    mocks.listDurable.mockImplementation(async (id: string) => id === "sA"
      ? [{ id: "d1", title: "甲-持久", cols: 80, rows: 24, dead: false }, { id: "d2", title: "甲-已死", cols: 80, rows: 24, dead: true }]
      : id === "sB" ? [] : []);
  });

  const badge = (c: HTMLElement) => c.querySelector('[data-testid="badge"]')?.textContent;
  const rows = (c: HTMLElement) =>
    [...c.querySelectorAll("tbody button")].filter((b) => b.textContent?.trim() === "Take over").length;

  it("matches rows on the page, excludes local terminals from a remote host and follows host switches", async () => {
    const view = mount(createElement(Probe, { id: "wA" }));
    try {
      await flush();
      await waitForRendered(() => expect(badge(view.container)).toBe("2"));
      await waitForRendered(() => expect(rows(view.container)).toBe(2));
      expect(view.container.textContent).toContain("甲-持久");
      expect(view.container.textContent).not.toContain("本机构建");
      expect(view.container.querySelector('[data-testid="background-count"]')?.textContent).toBe("2 can be taken over");

      view.unmount();
      const other = mount(createElement(Probe, { id: "wB" }));
      try {
        await flush();
        await waitForRendered(() => expect(badge(other.container)).toBe("0"));
        await waitForRendered(() => expect(other.container.textContent).toContain("No terminals are running in the background on this host"));
        expect(rows(other.container)).toBe(0);
        expect(other.container.querySelector('[data-testid="background-host"]')?.textContent).toBe("主机乙");
      } finally {
        other.unmount();
      }

      const local = mount(createElement(Probe, { id: "wL" }));
      try {
        await flush();
        await waitForRendered(() => expect(badge(local.container)).toBe("1"));
        await waitForRendered(() => expect(local.container.textContent).toContain("本机构建"));
        expect(local.container.textContent).not.toContain("甲-");
      } finally {
        local.unmount();
      }
    } finally {
      view.unmount();
    }
  });

  it("shares one poll across host readers and pauses while the page is hidden", async () => {
    vi.useFakeTimers();
    const view = mount(createElement(Fragment, null,
      createElement(DualBadge, { id: "wA", testId: "rail" }),
      createElement(DualBadge, { id: "wA", testId: "empty" }),
    ));
    try {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(view.container.querySelector('[data-testid="rail"]')?.textContent).toBe("2");
      expect(view.container.querySelector('[data-testid="empty"]')?.textContent).toBe("2");
      expect(mocks.listDurable).toHaveBeenCalledTimes(1);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(COUNT_REFRESH_MS);
      });
      expect(mocks.listDurable).toHaveBeenCalledTimes(2);

      hidden = true;
      await act(async () => document.dispatchEvent(new Event("visibilitychange")));
      await act(async () => {
        await vi.advanceTimersByTimeAsync(30_000);
      });
      expect(mocks.listDurable).toHaveBeenCalledTimes(2);

      hidden = false;
      await act(async () => {
        document.dispatchEvent(new Event("visibilitychange"));
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(mocks.listDurable).toHaveBeenCalledTimes(3);
    } finally {
      view.unmount();
      vi.useRealTimers();
    }
  });

  it("reloads the page at once when a followed session changes state, but not for other session updates", async () => {
    vi.useFakeTimers();
    const view = mount(createElement(BackgroundSessions, { workspaceId: "wA", sessionId: "sA" }));
    try {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      const initial = mocks.listDurable.mock.calls.length;
      expect(initial).toBeGreaterThan(0);

      // A resync copy with new tabs and a new name is not a reason to list the host again.
      await act(async () => {
        useUi.setState((state) => ({
          sessions: state.sessions.map((s) => (s.id === "sA" ? { ...s, name: "主机甲-新", tabs: [] } : s)),
        }));
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(mocks.listDurable).toHaveBeenCalledTimes(initial);

      for (const status of ["reconnecting", "connected"] as const) {
        await act(async () => {
          useUi.setState((state) => ({
            sessions: state.sessions.map((s) => (s.id === "sA" ? { ...s, status } : s)),
          }));
          await vi.advanceTimersByTimeAsync(0);
        });
      }
      expect(mocks.listDurable.mock.calls.length).toBeGreaterThan(initial);
    } finally {
      view.unmount();
      vi.useRealTimers();
    }
  });

  it("triggers a silent session resync when listDurable reports disconnected", async () => {
    vi.useFakeTimers();
    const resyncSessions = vi.fn().mockResolvedValue(undefined);
    const prevResync = useUi.getState().resyncSessions;
    useUi.setState({ resyncSessions });
    mocks.listDurable.mockRejectedValue(Object.assign(new Error("session disconnected"), { code: "disconnected" }));
    const view = mount(createElement(DualBadge, { id: "wA", testId: "rail" }));
    try {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(resyncSessions).toHaveBeenCalledTimes(1);
      expect(resyncSessions).toHaveBeenCalledWith({ silent: true });

      // A second disconnected failure after the throttle gap triggers resync again if still marked connected.
      await act(async () => {
        await vi.advanceTimersByTimeAsync(COUNT_REFRESH_MS);
      });
      expect(resyncSessions).toHaveBeenCalledTimes(2);
    } finally {
      view.unmount();
      useUi.setState({ resyncSessions: prevResync });
      vi.useRealTimers();
    }
  });

  it("does not count a terminal that is already open in a tab", async () => {
    useUi.setState((state) => ({
      workspaces: state.workspaces.map((w) => w.id === "wA"
        ? { ...w, panes: [{ id: "wA-pane", activeTabId: "t", tabs: [{ id: "t", kind: "terminal", title: "t", sessionId: "sA", tabId: "d1", closable: true }] }] }
        : w) as Workspace[],
    }));
    const view = mount(createElement(Probe, { id: "wA" }));
    try {
      await flush();
      await waitForRendered(() => expect(badge(view.container)).toBe("1"));
      await waitForRendered(() => expect(rows(view.container)).toBe(1));
      expect(view.container.textContent).not.toContain("甲-持久");
    } finally {
      view.unmount();
    }
  });
});
