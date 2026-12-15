/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { click, clickButton, flush, mount, mountWithClient, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  reconnect: vi.fn(async (_id: string) => true),
  probe: vi.fn(async (_id: string) => undefined),
  reconnectNow: vi.fn(async (_id: string) => undefined),
  confirm: vi.fn(async (_message: string) => true),
  reattach: vi.fn(async (_ids: string[]) => ({ taken: 1, failed: 0 })),
}));

vi.mock("../../features/terminal/backgroundSessionsAccess", async (importOriginal) => {
  const original = await importOriginal<typeof import("../../features/terminal/backgroundSessionsAccess")>();
  return { ...original, reattachLostTabs: mocks.reattach };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const original = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...original, sessionApi: { ...original.sessionApi, probeLiveness: mocks.probe, reconnectNow: mocks.reconnectNow } };
});

vi.mock("../../ui/dialogs", async (importOriginal) => {
  const original = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...original, confirmDialog: mocks.confirm };
});

vi.mock("../../app/store/workspaceReconnect", async (importOriginal) => {
  const original = await importOriginal<typeof import("../../app/store/workspaceReconnect")>();
  return { ...original, reconnectWorkspaceConnection: mocks.reconnect };
});

import { WorkspaceConnectionBar } from "../../app/shell/WorkspaceConnectionBar";
import { ProjectWorkspaceStrip } from "../../app/ProjectWorkspaceStrip";
import { projectFocusForGroup } from "../../app/projectFocus";
import { useUi, type AppTab, type SessionRuntimeInfo, type Workspace } from "../../app/store";

function session(status: SessionRuntimeInfo["status"], extra: Partial<SessionRuntimeInfo> = {}): SessionRuntimeInfo {
  return { id: "s1", assetId: "a1", name: "prod", kind: "ssh", status, tabs: [], createdAt: 1, ...extra };
}

function workspace(tabs: AppTab[]): Workspace {
  return {
    id: "ws1",
    kind: "session",
    title: "prod-host",
    sessionId: "s1",
    assetId: "a1",
    assetKind: "ssh",
    panes: [{ id: "p1", tabs, activeTabId: tabs[0]?.id ?? null }],
    activePaneId: "p1",
    closable: true,
  };
}

const filesTab = { id: "t-files", kind: "files", title: "Files", closable: true, sessionId: "s1" } as AppTab;
const termTab = { id: "t-term", kind: "terminal", title: "Terminal", closable: true, sessionId: "s1" } as AppTab;

let mounted: MountedView | undefined;

function renderBar(ws: Workspace, activeTab: AppTab | null) {
  mounted = mount(createElement(WorkspaceConnectionBar, { ws, activeTab }));
}

const bar = () => mounted?.container.querySelector('[data-testid="workspace-connection-bar"]');

beforeEach(() => {
  document.body.replaceChildren();
  mocks.reconnect.mockClear();
  mocks.probe.mockClear();
  mocks.confirm.mockReset();
  mocks.confirm.mockResolvedValue(true);
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  useUi.setState({ sessions: [], workspaces: [] });
});

describe("WorkspaceConnectionBar", () => {
  it("shows for a disconnected workspace with no tabs and with a files tab", () => {
    useUi.setState({ sessions: [session("disconnected", { error: "connection reset" })] });
    renderBar(workspace([]), null);
    expect(bar()?.textContent).toContain("Connection to prod-host was lost");
    expect(bar()?.textContent).toContain("connection reset");
    mounted?.unmount();
    renderBar(workspace([filesTab]), filesTab);
    expect(bar()).not.toBeNull();
  });

  describe("durable terminals that lost their attachment", () => {
    const lostTab = (id: string, extra: Partial<AppTab> = {}) =>
      ({ ...termTab, id, tabId: `k-${id}`, durable: true, exited: true, ...extra }) as AppTab;

    it("counts exited durable terminals without proof and offers to take them over or list them", async () => {
      useUi.setState({ sessions: [session("connected")] });
      const tabs = [lostTab("a"), lostTab("b", { durableLost: true, exited: undefined }), lostTab("c", { exitCode: 0 }), filesTab];
      renderBar(workspace(tabs), filesTab);
      expect(bar()?.getAttribute("data-state")).toBe("terminals-lost");
      expect(bar()?.textContent).toContain("2 terminal connections were lost");
      clickButton(mounted!.container, "Take over again");
      await flush();
      expect(mocks.reattach).toHaveBeenCalledWith(["a", "b"]);
    });

    it("opens the background sessions page from the banner", () => {
      useUi.setState({ sessions: [session("connected")] });
      const ws = workspace([lostTab("a"), lostTab("b"), filesTab]);
      useUi.setState({ workspaces: [ws], activeWorkspaceId: ws.id });
      renderBar(ws, filesTab);
      clickButton(mounted!.container, "View in background sessions");
      const opened = useUi.getState().workspaces[0].panes.flatMap((pane) => pane.tabs).find((tab) => tab.kind === "background");
      expect(opened?.sessionId).toBe("s1");
    });

    it("stays out of the way when the only lost terminal is the active tab (its pane has the actions) or none are lost", () => {
      useUi.setState({ sessions: [session("connected")] });
      const only = lostTab("a");
      renderBar(workspace([only]), only);
      expect(bar()).toBeNull();
      mounted?.unmount();
      renderBar(workspace([lostTab("c", { exitCode: 1 }), filesTab]), filesTab);
      expect(bar()).toBeNull();
    });
  });

  it("is absent while connected", () => {
    useUi.setState({ sessions: [session("connected")] });
    renderBar(workspace([filesTab]), filesTab);
    expect(bar()).toBeNull();
  });

  it("calls the shared reconnect helper once with the workspace id", async () => {
    useUi.setState({ sessions: [session("failed")] });
    renderBar(workspace([]), null);
    clickButton(mounted!.container, "Reconnect");
    await flush();
    expect(mocks.reconnect).toHaveBeenCalledTimes(1);
    expect(mocks.reconnect).toHaveBeenCalledWith("ws1");
  });

  it("shows the attempt count and retry countdown while reconnecting, with only a retry-now button", () => {
    useUi.setState({ sessions: [session("reconnecting", { attempt: 3, nextRetryAt: Date.now() + 30_000 })] });
    renderBar(workspace([filesTab]), filesTab);
    expect(bar()?.textContent).toMatch(/Reconnecting \(attempt 3, retrying in \d+ seconds\)/);
    const buttons = [...mounted!.container.querySelectorAll("button")].map((b) => b.textContent?.trim());
    expect(buttons).toEqual(["Retry now"]);
  });

  it("Retry now asks for an attempt now and shows it dialing until the next status", async () => {
    useUi.setState({ sessions: [session("reconnecting", { attempt: 2, nextRetryAt: Date.now() + 30_000 })] });
    renderBar(workspace([]), null);
    clickButton(mounted!.container, "Retry now");
    await flush();
    expect(mocks.reconnectNow).toHaveBeenCalledWith("s1");
    expect(mocks.reconnect).not.toHaveBeenCalled();
    expect(bar()?.textContent).toContain("attempt 3 in progress");
    const button = bar()?.querySelector<HTMLButtonElement>("button");
    expect(button?.disabled).toBe(true);
    expect(button?.textContent?.trim()).toBe("Connecting");

    // The attempt failed and the backend scheduled the next one: the button is usable again.
    act(() => useUi.setState({ sessions: [session("reconnecting", { attempt: 3, nextRetryAt: Date.now() + 30_000 })] }));
    expect(bar()?.textContent).toMatch(/attempt 3, retrying in \d+ seconds/);
    expect(bar()?.querySelector<HTMLButtonElement>("button")?.disabled).toBe(false);
  });

  it("says an attempt is running once its scheduled time has passed instead of counting down from zero", () => {
    useUi.setState({ sessions: [session("reconnecting", { attempt: 4, nextRetryAt: Date.now() - 1_000 })] });
    renderBar(workspace([]), null);
    expect(bar()?.textContent).toContain("attempt 5 in progress");
    expect(bar()?.querySelector<HTMLButtonElement>("button")?.disabled).toBe(true);
  });

  describe("suspect connection", () => {
    const durableTerm = { ...termTab, id: "t-durable", durable: true } as AppTab;
    const ordinaryTerm = { ...termTab, id: "t-ordinary", durable: false } as AppTab;
    const suspectSession = () => session("connected", { liveness: "suspect" });

    function setup(tabs: AppTab[]) {
      const ws = workspace(tabs);
      useUi.setState({ sessions: [suspectSession()], workspaces: [ws] });
      renderBar(ws, tabs[0] ?? null);
    }

    it("shows Unstable connection with Reconnect now while connected but suspect", () => {
      setup([filesTab]);
      expect(bar()?.textContent).toContain("Connection unstable");
      expect(bar()?.getAttribute("data-state")).toBe("connected");
      const buttons = [...mounted!.container.querySelectorAll("button")].map((b) => b.textContent?.trim());
      expect(buttons).toEqual(["Reconnect now"]);
    });

    it("stays hidden for a connected session whose liveness is alive", () => {
      useUi.setState({ sessions: [session("connected", { liveness: "alive" })] });
      renderBar(workspace([filesTab]), filesTab);
      expect(bar()).toBeNull();
    });

    it("reconnects without a confirm when the workspace has no ordinary terminals", async () => {
      setup([filesTab, durableTerm]);
      clickButton(mounted!.container, "Reconnect now");
      await flush();
      expect(mocks.confirm).not.toHaveBeenCalled();
      expect(mocks.reconnect).toHaveBeenCalledWith("ws1");
    });

    it("warns before reconnecting when an ordinary terminal would be dropped", async () => {
      setup([durableTerm, ordinaryTerm]);
      clickButton(mounted!.container, "Reconnect now");
      await flush();
      expect(mocks.confirm).toHaveBeenCalledWith("The temporary terminal will disconnect and running programs will end");
      expect(mocks.reconnect).toHaveBeenCalledWith("ws1");
    });

    it("does not reconnect when the warning is declined", async () => {
      mocks.confirm.mockResolvedValue(false);
      setup([ordinaryTerm]);
      clickButton(mounted!.container, "Reconnect now");
      await flush();
      expect(mocks.confirm).toHaveBeenCalledTimes(1);
      expect(mocks.reconnect).not.toHaveBeenCalled();
    });
  });

  // The pane of a terminal only waits for the host; the bar is the one place to reconnect it, whatever tab is active.
  it("stays the reconnect surface while the active terminal waits for its host", () => {
    const dead = { ...termTab, dead: true } as AppTab;
    useUi.setState({ sessions: [session("disconnected")] });
    renderBar(workspace([dead]), dead);
    expect(bar()?.getAttribute("data-state")).toBe("disconnected");
    expect(bar()?.textContent).toContain("Reconnect");
  });

  it("says the host is connecting while the first connection is dialed", () => {
    useUi.setState({ sessions: [session("connecting")] });
    renderBar(workspace([termTab]), termTab);
    expect(bar()?.getAttribute("data-state")).toBe("connecting");
    expect(bar()?.textContent).toContain("Connecting to prod-host");
    expect(bar()?.querySelector("button")).toBeNull();
  });

  // The bar stays one row: the reason opens on request below it, and the message keeps its full text as a title.
  it("keeps the disconnect reason behind View details and names its buttons for icon-only narrow layouts", () => {
    useUi.setState({ sessions: [session("disconnected", { error: "connection reset by peer" })] });
    renderBar(workspace([termTab]), termTab);
    const details = mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="View details"]');
    const reason = bar()?.querySelector<HTMLElement>(`#${details?.getAttribute("aria-controls")}`);
    expect(details?.getAttribute("aria-expanded")).toBe("false");
    expect(reason?.hidden).toBe(true);
    expect(reason?.textContent).toBe("connection reset by peer");
    expect(bar()?.querySelector('[title="Connection to prod-host was lost"]')).not.toBeNull();
    expect(bar()?.querySelector('button[aria-label="Reconnect"]')).not.toBeNull();
    click(details!);
    expect(details?.getAttribute("aria-expanded")).toBe("true");
    expect(reason?.hidden).toBe(false);
    click(details!);
    expect(reason?.hidden).toBe(true);
  });

  it("offers no details while reconnecting or unstable, where there is no reason to show", () => {
    useUi.setState({ sessions: [session("reconnecting", { attempt: 2, error: "timeout" })] });
    renderBar(workspace([termTab]), termTab);
    expect(bar()?.querySelector('button[aria-label="View details"]')).toBeNull();
    expect(bar()?.textContent).not.toContain("timeout");
  });
});

describe("workspace strip reconnect menu", () => {
  function openMenu(status: SessionRuntimeInfo["status"]) {
    const ws = workspace([]);
    useUi.setState({ sessions: [session(status)] });
    mounted = mount(createElement(ProjectWorkspaceStrip, {
      workspaces: [ws],
      activeWorkspaceId: "ws1",
      activeProject: projectFocusForGroup("g"),
      projectInventory: {
        groups: [{ id: "g", parentId: null, name: "g", sort: 0, createdAt: 1, updatedAt: 1 }],
        assets: [{ id: "a1", groupId: "g" } as never],
      },
      groups: [],
      onSelect: vi.fn(),
    }));
    const tab = mounted.container.querySelector('[data-project-workspace-id="ws1"]');
    if (!tab) throw new Error("tab missing");
    act(() => {
      tab.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 }));
    });
  }
  const menuItem = () =>
    [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Reconnect"));

  it("offers Reconnect only when disconnected, and runs the shared helper", () => {
    openMenu("disconnected");
    const item = menuItem();
    expect(item).toBeDefined();
    click(item as Element);
    expect(mocks.reconnect).toHaveBeenCalledWith("ws1");
  });

  it("does not offer reconnect when connected", () => {
    openMenu("connected");
    expect(menuItem()).toBeUndefined();
  });
});

describe("jump command", () => {
  async function commandIds(status: SessionRuntimeInfo["status"]): Promise<string[]> {
    const { useJumpCommands } = await import("../../app/jump/useJumpCommands");
    useUi.setState({ sessions: [session(status)], workspaces: [workspace([])], activeWorkspaceId: "ws1" });
    let ids: string[] = [];
    function Probe() {
      ids = useJumpCommands({ assets: [], snippets: [], onShowHosts: () => undefined }).map((c) => c.id);
      return null;
    }
    mounted = mountWithClient(createElement(Probe));
    return ids;
  }

  it("lists the reconnect command only when the workspace is not connected", async () => {
    expect(await commandIds("failed")).toContain("reconnect-workspace");
    mounted?.unmount();
    expect(await commandIds("connected")).not.toContain("reconnect-workspace");
  });
});
