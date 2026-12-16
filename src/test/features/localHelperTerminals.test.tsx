/** @vitest-environment jsdom */

import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";

const mocks = vi.hoisted(() => ({
  ask: vi.fn(),
  listLive: vi.fn(),
  listDurable: vi.fn(),
  closeTab: vi.fn(),
  status: vi.fn(),
  restart: vi.fn(),
  endUnreachable: vi.fn(),
  retry: vi.fn(),
  getMode: vi.fn(),
  setMode: vi.fn(),
  listSessions: vi.fn(),
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask, askChoiceRemember: vi.fn() }));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const { createCommandsMock } = await import("../helpers/mockCommands");
  return createCommandsMock(await importOriginal<typeof import("../../ipc/commands")>(), {
    terminalApi: { listLive: mocks.listLive, listDurable: mocks.listDurable, closeTab: mocks.closeTab },
    sessionApi: { list: mocks.listSessions },
    localHelperApi: { status: mocks.status, restart: mocks.restart, endUnreachable: mocks.endUnreachable, retry: mocks.retry, getMode: mocks.getMode, setMode: mocks.setMode },
  });
});

import { BackgroundSessions } from "../../features/terminal/BackgroundSessions";
import { backgroundTargets, type BackgroundScope } from "../../features/terminal/backgroundSessionsAccess";
import { setLocalHelperStatusForTest } from "../../features/terminal/localHelperStatus";
import { LocalHelperSettings } from "../../features/settings/LocalHelperSettings";
import { useUi, type Workspace } from "../../app/store";
import { useAuth } from "../../features/auth/store";
import { flush, mount, waitForRendered } from "./reactTestUtils";
import type { SessionInfo } from "../../ipc/commands";

function session(kind: string, id: string): SessionInfo {
  return { id, assetId: `${kind}-asset`, name: kind === "local" ? "This computer" : id, kind, status: "connected", tabs: [], createdAt: 0 };
}

const localWorkspace: Workspace = {
  id: "ws-local",
  kind: "session",
  title: "This computer",
  sessionId: "local-1",
  assetId: "local-asset",
  assetKind: "local",
  panes: [{ id: "pane", tabs: [], activeTabId: null }],
  activePaneId: "pane",
  closable: true,
};

beforeEach(() => {
  vi.resetAllMocks();
  window.localStorage.clear();
  useAuth.setState({ user: null });
  setLocalHelperStatusForTest(null);
  mocks.ask.mockResolvedValue(true);
  mocks.listLive.mockResolvedValue([]);
  mocks.listDurable.mockResolvedValue([]);
  mocks.closeTab.mockResolvedValue(undefined);
  mocks.status.mockResolvedValue({ state: "ready" });
  mocks.listSessions.mockResolvedValue([session("local", "local-1")]);
});

describe("local terminals in the local helper", () => {
  it("lists local sessions as durable hosts only when a local helper runs", () => {
    const scope: BackgroundScope = { sessions: [session("local", "local-1"), session("ssh", "ssh-1")], workspaces: [], verified: {} };
    const withoutHelper = backgroundTargets(scope, { showAll: true, hostSessionId: null, remoteOwner: false });
    expect(withoutHelper.map((item) => item.id)).toEqual(["ssh-1"]);
    const withHelper = backgroundTargets({ ...scope, localDurable: true }, { showAll: true, hostSessionId: null, remoteOwner: false });
    expect(withHelper.map((item) => item.id)).toEqual(["local-1", "ssh-1"]);
  });

  it("stores the local terminal mode in the backend, where agent terminals read it", async () => {
    setLocalHelperStatusForTest({ state: "idle" });
    mocks.getMode.mockResolvedValue("durable");
    mocks.setMode.mockResolvedValue("regular");
    const view = mount(createElement(LocalHelperSettings));
    try {
      await flush();
      const regular = [...view.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === "Temporary terminal");
      await waitForRendered(() => expect(regular?.disabled).toBe(false));
      await act(async () => regular!.click());
      await flush();
      expect(mocks.setMode).toHaveBeenCalledWith("regular");
      expect(regular?.getAttribute("aria-pressed")).toBe("true");
    } finally {
      view.unmount();
    }
  });

  it("shows background local terminals from the helper and terminates them on request", async () => {
    setLocalHelperStatusForTest({ state: "ready" });
    useUi.setState({ workspaces: [localWorkspace], activeWorkspaceId: "ws-local", sessions: [session("local", "local-1")], toasts: [] });
    mocks.listDurable.mockResolvedValue([{ id: "local-shell", cols: 80, rows: 24, dead: false, title: "构建任务" }]);
    const view = mount(createElement(BackgroundSessions, { workspaceId: "ws-local" }));
    try {
      await flush();
      await waitForRendered(() => expect(view.container.textContent).toContain("构建任务"));
      expect(mocks.listDurable).toHaveBeenCalledWith("local-1");
      const kill = view.container.querySelector<HTMLButtonElement>('button[title="End the program running in this terminal; this cannot be undone"]');
      expect(kill).not.toBeNull();
      await act(async () => kill!.click());
      await flush();
      expect(mocks.ask).toHaveBeenCalled();
      expect(mocks.closeTab).toHaveBeenCalledWith("local-shell", "kill", "local-1");
    } finally {
      view.unmount();
    }
  });

  it("does not ask a disabled local helper for terminals", async () => {
    setLocalHelperStatusForTest({ state: "disabled" });
    useUi.setState({ workspaces: [localWorkspace], activeWorkspaceId: "ws-local", sessions: [session("local", "local-1")], toasts: [] });
    const view = mount(createElement(BackgroundSessions, { workspaceId: "ws-local" }));
    try {
      await flush();
      expect(mocks.listDurable).not.toHaveBeenCalled();
    } finally {
      view.unmount();
    }
  });

  it("restarts a helper of another build only after the user confirms ending its sessions", async () => {
    setLocalHelperStatusForTest({ state: "ready", updateAvailable: true, reason: "The local persistent terminal component is from a different version", activeSessions: 2, activityKnown: true, consentToken: "3:42:2:1" });
    mocks.getMode.mockResolvedValue("durable");
    mocks.restart.mockResolvedValue({ state: "ready" });
    const view = mount(createElement(LocalHelperSettings));
    try {
      await flush();
      expect(view.container.textContent).toContain("The local persistent terminal component is from a different version");
      const restart = [...view.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes("ends 2 sessions"));
      expect(restart).toBeDefined();
      mocks.ask.mockResolvedValueOnce(false);
      await act(async () => restart!.click());
      await flush();
      expect(mocks.restart).not.toHaveBeenCalled();
      expect(String(mocks.ask.mock.calls[0][0])).toContain("2 sessions");
      mocks.ask.mockResolvedValueOnce(true);
      await act(async () => restart!.click());
      await flush();
      expect(mocks.restart).toHaveBeenCalledWith("3:42:2:1");
    } finally {
      view.unmount();
    }
  });

  it("ends an unreachable helper only after the user confirms ending its terminals", async () => {
    setLocalHelperStatusForTest({ state: "failed", unreachable: true, reason: "connection endpoint was removed", activeSessions: 3, activityKnown: true, unreachableToken: "unreachable:42:7:3" });
    mocks.getMode.mockResolvedValue("durable");
    mocks.endUnreachable.mockResolvedValue({ state: "starting" });
    const view = mount(createElement(LocalHelperSettings));
    try {
      await flush();
      const end = [...view.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes("End unreachable"));
      expect(end?.textContent).toContain("3 sessions");
      mocks.ask.mockResolvedValueOnce(false);
      await act(async () => end!.click());
      await flush();
      expect(mocks.endUnreachable).not.toHaveBeenCalled();
      expect(String(mocks.ask.mock.calls[0][0])).toContain("3 sessions");
      mocks.ask.mockResolvedValueOnce(true);
      await act(async () => end!.click());
      await flush();
      expect(mocks.endUnreachable).toHaveBeenCalledWith("unreachable:42:7:3");
    } finally {
      view.unmount();
    }
  });

  it("offers a restart for a helper of another build without blocking it", async () => {
    setLocalHelperStatusForTest({ state: "ready", updateAvailable: true, activeSessions: 1, activityKnown: true, consentToken: "3:7:1:1" });
    mocks.getMode.mockResolvedValue("durable");
    const view = mount(createElement(LocalHelperSettings));
    try {
      await flush();
      expect(view.container.textContent).toContain("Update available");
      expect(view.container.textContent).toContain("Running");
      expect([...view.container.querySelectorAll("button")].some((button) => button.textContent?.includes("ends 1 session"))).toBe(true);
    } finally {
      view.unmount();
    }
  });

  // The backend omits a false activityKnown, so a missing flag must read as unknown too.
  it.each([
    { name: "marked unknown", status: { activityKnown: false } },
    { name: "without the known flag", status: {} },
  ])("names an unknown session count instead of zero when $name", async ({ status }) => {
    setLocalHelperStatusForTest({ state: "ready", updateAvailable: true, ...status, consentToken: "3:7:0:0" });
    mocks.getMode.mockResolvedValue("durable");
    const view = mount(createElement(LocalHelperSettings));
    try {
      await flush();
      expect(view.container.textContent).toContain("Sessions of unknown number");
      expect(view.container.textContent).not.toContain("0 sessions");
    } finally {
      view.unmount();
    }
  });

  it("shows why the local terminal mode could not be read", async () => {
    setLocalHelperStatusForTest({ state: "idle" });
    mocks.getMode.mockRejectedValue(new Error("settings unavailable"));
    useUi.setState({ toasts: [] });
    const view = mount(createElement(LocalHelperSettings));
    try {
      await flush();
      await waitForRendered(() => expect(useUi.getState().toasts.map((toast) => toast.text).join("\n")).toContain("Failed to read the local terminal mode"));
    } finally {
      view.unmount();
    }
  });
});
