/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Fragment, act, createElement } from "react";
import { click, flush, flushUntil, mount, type MountedView } from "./reactTestUtils";
import { ProjectWorkspaceStrip } from "../../app/ProjectWorkspaceStrip";
import {
  ALL_PROJECTS,
  UNGROUPED_PROJECT,
  projectFocusForGroup,
  type ProjectFocus,
  type ProjectInventory,
} from "../../app/projectFocus";
import { useUi, type SessionRuntimeInfo, type Workspace } from "../../app/store";
import { resetRemoteStatusForTest, setRemoteStatus } from "../../features/remote/remoteStatus";
import { terminalApi, type Asset, type AssetGroup, type HelperOperationResult } from "../../ipc/commands";
import { HelperPanelHost } from "../../features/terminal/HelperPanelHost";
import { useHelperPanel } from "../../features/terminal/helperPanel";
import {
  WORKSPACE_TAB_BAR_STORAGE_KEY,
  getShowWorkspaceTabBar,
  registerAccountPreferenceStore,
  reloadWorkspaceTabBarForTest,
  setShowWorkspaceTabBar,
} from "../../app/preferences";

const dialogMocks = vi.hoisted(() => ({ ask: vi.fn() }));
vi.mock("../../ui/dialogs", async (importOriginal) => ({ ...(await importOriginal<typeof import("../../ui/dialogs")>()), ask: dialogMocks.ask }));

const realCloseWorkspace = useUi.getState().closeWorkspace;

function group(id: string, parentId: string | null = null): AssetGroup {
  return { id, parentId, name: `Project ${id}`, sort: 0, createdAt: 1, updatedAt: 1 };
}

function asset(id: string, groupId: string | null): Asset {
  return {
    id,
    groupId,
    kind: "ssh",
    name: id,
    host: null,
    port: null,
    username: null,
    authKind: null,
    keyPath: null,
    credId: null,
    options: {},
    tags: "",
    note: "",
    sort: 0,
    createdAt: 1,
    updatedAt: 1,
    deletedAt: null,
    builtin: false,
  };
}

function workspace(id: string, assetId?: string): Workspace {
  const tab = { id: `${id}-tab`, kind: "terminal" as const, title: id, closable: true };
  return {
    id,
    kind: "session",
    title: id,
    sessionId: `session-${id}`,
    assetId,
    assetKind: "ssh",
    panes: [{ id: `${id}-pane`, tabs: [tab], activeTabId: tab.id }],
    activePaneId: `${id}-pane`,
    closable: true,
  };
}

const inventory: ProjectInventory = {
  groups: [group("p1"), group("child", "p1"), group("p2")],
  assets: [asset("root-asset", "p1"), asset("child-asset", "child"), asset("other-asset", "p2"), asset("free-asset", null)],
};
const workspaces = [
  workspace("ws-root", "root-asset"),
  workspace("ws-child", "child-asset"),
  workspace("ws-other", "other-asset"),
  workspace("ws-free", "free-asset"),
  workspace("ws-quick"),
];
const sessions: SessionRuntimeInfo[] = workspaces.map((item) => ({
  id: item.sessionId as string,
  assetId: item.assetId ?? null,
  name: item.title,
  kind: "ssh",
  status: "connected",
  tabs: [],
  createdAt: 1,
}));

let mounted: MountedView | undefined;

function renderStrip(activeProject: ProjectFocus, onSelect = vi.fn(), onReorder?: (dragId: string, overId: string, before: boolean) => void) {
  mounted = mount(createElement(ProjectWorkspaceStrip, {
    workspaces,
    activeWorkspaceId: "ws-root",
    activeProject,
    projectInventory: inventory,
    groups: inventory.groups,
    onSelect,
    onReorder,
  }));
  return onSelect;
}

function workspaceTab(id: string): HTMLButtonElement {
  const tab = mounted?.container.querySelector<HTMLButtonElement>(`[data-project-workspace-id="${id}"]`);
  if (!tab) throw new Error(`Workspace tab not found: ${id}`);
  return tab;
}

function stripWorkspaceIds(): string[] {
  return [...(mounted?.container.querySelectorAll("[data-project-workspace-id]") ?? [])]
    .map((node) => node.getAttribute("data-project-workspace-id") as string);
}

beforeEach(() => {
  document.body.replaceChildren();
  useUi.setState({ sessions, workspaces, closeWorkspace: realCloseWorkspace });
});

afterEach(() => {
  localStorage.removeItem(WORKSPACE_TAB_BAR_STORAGE_KEY);
  reloadWorkspaceTabBarForTest();
  resetRemoteStatusForTest();
  dialogMocks.ask.mockReset();
  mounted?.unmount();
  mounted = undefined;
});

describe("ProjectWorkspaceStrip", () => {
  it("shows every open workspace under All", () => {
    const onSelect = renderStrip(ALL_PROJECTS);
    expect(stripWorkspaceIds()).toEqual(["ws-root", "ws-child", "ws-other", "ws-free", "ws-quick"]);
    expect(mounted?.container.querySelector('[role="tablist"]')?.getAttribute("aria-label")).toBe("All workspace");

    click(workspaceTab("ws-other"));
    expect(onSelect).toHaveBeenCalledWith("ws-other");
  });

  it("reorders across projects under All by workspace id", () => {
    const onReorder = vi.fn();
    renderStrip(ALL_PROJECTS, vi.fn(), onReorder);
    const other = workspaceTab("ws-other");
    act(() => other.focus());
    act(() => {
      other.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", ctrlKey: true, shiftKey: true, bubbles: true, cancelable: true }));
    });
    expect(onReorder).toHaveBeenCalledWith("ws-other", "ws-free", false);
  });

  it("hides under every focus while the device-local tab bar setting is off, without writing to the account", async () => {
    const account = { getView: vi.fn().mockResolvedValue({ defaults: {}, overrides: {} }), putOverrides: vi.fn(), deleteOverrides: vi.fn() };
    registerAccountPreferenceStore(account);
    await flush();
    try {
      act(() => setShowWorkspaceTabBar(false));
      renderStrip(ALL_PROJECTS);
      expect(mounted?.container.childElementCount).toBe(0);
      mounted?.unmount();
      renderStrip(projectFocusForGroup("p1"));
      expect(mounted?.container.childElementCount).toBe(0);
      expect(JSON.parse(localStorage.getItem(WORKSPACE_TAB_BAR_STORAGE_KEY) ?? "{}")).toEqual({ show: false });

      act(() => setShowWorkspaceTabBar(true));
      expect(stripWorkspaceIds()).toEqual(["ws-root", "ws-child"]);
      expect(account.putOverrides).not.toHaveBeenCalled();
      expect(account.deleteOverrides).not.toHaveBeenCalled();
    } finally {
      registerAccountPreferenceStore(null);
    }
  });

  it("reads the tab bar setting from this device's storage", () => {
    localStorage.setItem(WORKSPACE_TAB_BAR_STORAGE_KEY, JSON.stringify({ show: false }));
    reloadWorkspaceTabBarForTest();
    expect(getShowWorkspaceTabBar()).toBe(false);
    localStorage.removeItem(WORKSPACE_TAB_BAR_STORAGE_KEY);
    reloadWorkspaceTabBarForTest();
    expect(getShowWorkspaceTabBar()).toBe(true);
  });

  it("shows only the selected top-level project, including nested groups", () => {
    const onSelect = renderStrip(projectFocusForGroup("p1"));
    expect(stripWorkspaceIds()).toEqual(["ws-root", "ws-child"]);
    expect(mounted?.container.textContent).toContain("Project p1");
    expect(mounted?.container.textContent).not.toContain("ws-other");

    const child = mounted?.container.querySelector<HTMLButtonElement>('[data-project-workspace-id="ws-child"]');
    if (!child) throw new Error("Nested project workspace not found");
    click(child);
    expect(onSelect).toHaveBeenCalledWith("ws-child");
  });

  it("collects ungrouped and quick-target workspaces", () => {
    renderStrip(UNGROUPED_PROJECT);
    expect(stripWorkspaceIds()).toEqual(["ws-free", "ws-quick"]);
    expect(mounted?.container.textContent).toContain("Ungrouped");
  });

  it("preserves tab keyboard navigation within the filtered workspaces", () => {
    const onSelect = renderStrip(projectFocusForGroup("p1"));
    const root = mounted?.container.querySelector<HTMLButtonElement>('[data-project-workspace-id="ws-root"]');
    if (!root) throw new Error("Root workspace not found");
    act(() => root.focus());
    act(() => {
      root.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true, cancelable: true }));
    });
    expect(onSelect).toHaveBeenCalledWith("ws-child");
    expect(document.activeElement?.getAttribute("data-project-workspace-id")).toBe("ws-child");
  });
});

describe("ProjectWorkspaceStrip close menu", () => {
  function openMenu(workspaceId: string): void {
    const tab = mounted?.container.querySelector(`[data-project-workspace-id="${workspaceId}"]`);
    if (!tab) throw new Error(`Workspace tab not found: ${workspaceId}`);
    act(() => {
      tab.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 8, clientY: 8 }));
    });
  }

  function menuItem(label: string): HTMLButtonElement {
    const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
      .find((candidate) => candidate.textContent?.trim() === label);
    if (!item) throw new Error(`Menu item not found: ${label}`);
    return item;
  }

  const batch = [
    workspace("ws-current", "root-asset"),
    workspace("ws-right-1", "root-asset"),
    workspace("ws-right-2", "root-asset"),
    workspace("ws-right-3", "root-asset"),
    workspace("ws-other", "other-asset"),
  ];

  function renderBatch(closeWorkspace: (id: string) => Promise<boolean>, list: Workspace[] = batch, activeId = "ws-current"): void {
    useUi.setState({ closeWorkspace: closeWorkspace as typeof realCloseWorkspace, workspaces: list });
    mounted = mount(createElement(ProjectWorkspaceStrip, {
      workspaces: list,
      activeWorkspaceId: activeId,
      activeProject: projectFocusForGroup("p1"),
      projectInventory: inventory,
      groups: inventory.groups,
      onSelect: vi.fn(),
    }));
  }

  it.each([
    [projectFocusForGroup("p1"), "ws-child"],
    [UNGROUPED_PROJECT, "ws-quick"],
  ] as const)("closes the current workspace in the selected strip", async (focus, workspaceId) => {
    const closeWorkspace = vi.fn().mockResolvedValue(true);
    useUi.setState({ closeWorkspace });
    renderStrip(focus);
    openMenu(workspaceId);

    expect(menuItem("Close workspace").disabled).toBe(false);
    click(menuItem("Close workspace"));
    await flush();

    expect(closeWorkspace).toHaveBeenCalledExactlyOnceWith(workspaceId);
  });

  it("closes only visible workspaces on the requested side and disables empty sides", async () => {
    const closeWorkspace = vi.fn().mockResolvedValue(true);
    useUi.setState({ closeWorkspace });
    renderStrip(projectFocusForGroup("p1"));

    openMenu("ws-child");
    expect(menuItem("Close all workspaces to the left").disabled).toBe(false);
    expect(menuItem("Close all workspaces to the right").disabled).toBe(true);
    click(menuItem("Close all workspaces to the left"));
    await flush();

    openMenu("ws-root");
    expect(menuItem("Close all workspaces to the left").disabled).toBe(true);
    expect(menuItem("Close all workspaces to the right").disabled).toBe(false);
    click(menuItem("Close all workspaces to the right"));
    await flush();

    expect(closeWorkspace.mock.calls).toEqual([["ws-root"], ["ws-child"]]);
  });

  it("moves a workspace past its visible neighbour from the menu and disables the ends", () => {
    const onReorder = vi.fn();
    renderStrip(projectFocusForGroup("p1"), vi.fn(), onReorder);
    openMenu("ws-root");
    expect(menuItem("Move leftCtrl+Shift+←").disabled).toBe(true);
    click(menuItem("Move rightCtrl+Shift+→"));
    openMenu("ws-child");
    expect(menuItem("Move rightCtrl+Shift+→").disabled).toBe(true);
    click(menuItem("Move leftCtrl+Shift+←"));
    expect(onReorder.mock.calls).toEqual([["ws-root", "ws-child", false], ["ws-child", "ws-root", true]]);
  });

  it("closes the whole side as one batch in strip order", async () => {
    const closeWorkspace = vi.fn().mockResolvedValue(true);
    renderBatch(closeWorkspace);
    openMenu("ws-current");
    click(menuItem("Close all workspaces to the right"));
    await flush();

    expect(closeWorkspace.mock.calls.map(([id]) => id)).toEqual(["ws-right-1", "ws-right-2", "ws-right-3"]);
    expect(closeWorkspace.mock.calls.every(([, options]) => options?.confirmed !== undefined)).toBe(true);
  });

  it("skips workspaces that are not closable", async () => {
    const closeWorkspace = vi.fn().mockResolvedValue(true);
    const pinned = { ...workspace("ws-pinned", "root-asset"), closable: false };
    renderBatch(closeWorkspace, [workspace("ws-current", "root-asset"), pinned, workspace("ws-right-1", "root-asset")]);
    openMenu("ws-current");
    click(menuItem("Close all workspaces to the right"));
    await flush();

    expect(closeWorkspace.mock.calls).toEqual([["ws-right-1"]]);
  });

  it("closes the active workspace last when it is part of the batch", async () => {
    const closeWorkspace = vi.fn().mockResolvedValue(true);
    renderBatch(closeWorkspace, batch, "ws-right-2");
    useUi.setState({ activeWorkspaceId: "ws-right-2" });
    openMenu("ws-current");
    click(menuItem("Close all workspaces to the right"));
    await flush();

    expect(closeWorkspace.mock.calls.map(([id]) => id)).toEqual(["ws-right-1", "ws-right-3", "ws-right-2"]);
  });

  it("closes left workspaces in strip order", async () => {
    const closeWorkspace = vi.fn().mockResolvedValue(true);
    renderBatch(closeWorkspace, [
      workspace("ws-left-1", "root-asset"),
      workspace("ws-left-2", "root-asset"),
      workspace("ws-left-3", "root-asset"),
      workspace("ws-current", "root-asset"),
    ], "ws-current");
    openMenu("ws-current");
    click(menuItem("Close all workspaces to the left"));
    await flush();

    expect(closeWorkspace.mock.calls.map(([id]) => id)).toEqual(["ws-left-1", "ws-left-2", "ws-left-3"]);
  });

  it("keeps the reconnect item beside the close items", () => {
    renderBatch(vi.fn().mockResolvedValue(true));
    useUi.setState({ sessions: sessions.map((item) => ({ ...item, status: "disconnected" as const })) });
    // The batch workspaces have no session records, so they read as disconnected.
    openMenu("ws-current");

    const labels = [...document.querySelectorAll('[role="menuitem"]')].map((node) => node.textContent?.trim());
    expect(labels).toEqual(expect.arrayContaining([expect.stringMatching(/^Reconnect/), "Close workspace", "Close all workspaces to the left", "Close all workspaces to the right"]));
  });

  describe("with the real close path", () => {
    function remoteWorkspace(id: string): Workspace {
      const tab = { id: `${id}-tab`, kind: "remote" as const, title: "Remote desktop", closable: true, assetId: "root-asset" };
      return {
        id,
        kind: "remote",
        title: id,
        assetId: "root-asset",
        assetKind: "rdp",
        panes: [{ id: `${id}-pane`, tabs: [tab], activeTabId: tab.id }],
        activePaneId: `${id}-pane`,
        closable: true,
      };
    }

    it("confirms the connected remote desktops of the batch once and closes them all once accepted", async () => {
      dialogMocks.ask.mockResolvedValue(true);
      setRemoteStatus("ws-remote-tab", "connected");
      setRemoteStatus("ws-remote-2-tab", "connected");
      renderBatch(realCloseWorkspace, [workspace("ws-current", "root-asset"), remoteWorkspace("ws-remote"), remoteWorkspace("ws-remote-2")]);
      openMenu("ws-current");
      click(menuItem("Close all workspaces to the right"));
      await flushUntil(() => dialogMocks.ask.mock.calls.length > 0);
      await flushUntil(() => useUi.getState().workspaces.length === 1);

      expect(dialogMocks.ask).toHaveBeenCalledTimes(1);
      expect(String(dialogMocks.ask.mock.calls[0][0])).toContain("the sessions end when disconnected");
      expect(useUi.getState().workspaces.map((item) => item.id)).toEqual(["ws-current"]);
    });

    it("keeps every workspace of the batch when the single confirmation is declined", async () => {
      dialogMocks.ask.mockResolvedValue(false);
      setRemoteStatus("ws-remote-tab", "connected");
      setRemoteStatus("ws-remote-2-tab", "connected");
      renderBatch(realCloseWorkspace, [workspace("ws-current", "root-asset"), remoteWorkspace("ws-remote"), remoteWorkspace("ws-remote-2")]);
      openMenu("ws-current");
      click(menuItem("Close all workspaces to the right"));
      await flushUntil(() => dialogMocks.ask.mock.calls.length > 0);
      await flush();

      expect(dialogMocks.ask).toHaveBeenCalledTimes(1);
      expect(useUi.getState().workspaces.map((item) => item.id)).toEqual(["ws-current", "ws-remote", "ws-remote-2"]);
    });
  });
});

describe("ProjectWorkspaceStrip reorder", () => {
  interface StubDataTransfer {
    types: string[];
    effectAllowed: string;
    dropEffect: string;
    setData: (type: string, value: string) => void;
    getData: (type: string) => string;
  }

  function makeDataTransfer(): StubDataTransfer {
    const data = new Map<string, string>();
    return {
      get types() {
        return [...data.keys()];
      },
      effectAllowed: "",
      dropEffect: "",
      setData: (type, value) => {
        data.set(type, value);
      },
      getData: (type) => data.get(type) ?? "",
    };
  }

  function dragEvent(type: string, dt: StubDataTransfer, init: MouseEventInit = {}): MouseEvent {
    const event = new MouseEvent(type, { bubbles: true, cancelable: true, ...init });
    Object.defineProperty(event, "dataTransfer", { value: dt });
    return event;
  }

  function stubRect(el: HTMLElement, left: number, width: number): void {
    el.getBoundingClientRect = () =>
      ({
        left,
        width,
        right: left + width,
        top: 0,
        bottom: 28,
        height: 28,
        x: left,
        y: 0,
        toJSON: () => ({}),
      }) as DOMRect;
  }

  function renderReorderStrip(onReorder = vi.fn()) {
    renderStrip(projectFocusForGroup("p1"), undefined, onReorder);
    return onReorder;
  }

  function workspaceButton(id: string): HTMLButtonElement {
    const button = mounted?.container.querySelector<HTMLButtonElement>(`[data-project-workspace-id="${id}"]`);
    if (!button) throw new Error(`Workspace button not found: ${id}`);
    return button;
  }

  it("drag-reorders a workspace onto another with edge awareness", () => {
    const onReorder = renderReorderStrip();
    const root = workspaceButton("ws-root");
    const child = workspaceButton("ws-child");
    stubRect(child, 100, 80);
    const dt = makeDataTransfer();

    act(() => {
      root.dispatchEvent(dragEvent("dragstart", dt));
    });
    expect(root.className).toContain("nx-drag-source");

    const over = dragEvent("dragover", dt, { clientX: 190 });
    act(() => {
      child.dispatchEvent(over);
    });
    expect(over.defaultPrevented).toBe(true);
    expect(child.className).toContain("nx-drop-after");

    const drop = dragEvent("drop", dt, { clientX: 190 });
    act(() => {
      child.dispatchEvent(drop);
    });
    expect(drop.defaultPrevented).toBe(true);
    expect(onReorder).toHaveBeenCalledWith("ws-root", "ws-child", false);

    act(() => {
      root.dispatchEvent(dragEvent("dragend", dt));
    });
    expect(root.className).not.toContain("nx-drag-source");
    expect(child.className).not.toContain("nx-drop-after");
  });

  it("drops before the target when dragging over the left half and ignores foreign drags", () => {
    const onReorder = renderReorderStrip();
    const root = workspaceButton("ws-root");
    const child = workspaceButton("ws-child");
    stubRect(child, 100, 80);
    const dt = makeDataTransfer();

    act(() => {
      root.dispatchEvent(dragEvent("dragstart", dt));
    });
    act(() => {
      child.dispatchEvent(dragEvent("drop", dt, { clientX: 105 }));
    });
    expect(onReorder).toHaveBeenCalledWith("ws-root", "ws-child", true);

    const foreign = makeDataTransfer();
    foreign.setData("text/plain", "ws-root");
    const over = dragEvent("dragover", foreign, { clientX: 110 });
    act(() => {
      child.dispatchEvent(over);
    });
    expect(over.defaultPrevented).toBe(false);
  });

  it("does not reorder when dropped onto itself", () => {
    const onReorder = renderReorderStrip();
    const root = workspaceButton("ws-root");
    stubRect(root, 0, 80);
    const dt = makeDataTransfer();

    act(() => {
      root.dispatchEvent(dragEvent("dragstart", dt));
    });
    act(() => {
      root.dispatchEvent(dragEvent("drop", dt, { clientX: 10 }));
    });
    expect(onReorder).not.toHaveBeenCalled();
  });

  // A drop that reorders moves the source tab in the DOM, and the webview may then never deliver its dragend.
  it("clears the dragged look on drop even when the source never receives dragend", () => {
    const onReorder = renderReorderStrip();
    const root = workspaceButton("ws-root");
    const child = workspaceButton("ws-child");
    stubRect(child, 100, 80);
    const dt = makeDataTransfer();

    act(() => {
      root.dispatchEvent(dragEvent("dragstart", dt));
    });
    act(() => {
      child.dispatchEvent(dragEvent("dragover", dt, { clientX: 110 }));
    });
    act(() => {
      child.dispatchEvent(dragEvent("drop", dt, { clientX: 110 }));
    });

    expect(onReorder).toHaveBeenCalledWith("ws-root", "ws-child", true);
    expect(workspaceButton("ws-root").className).not.toContain("nx-drag-source");
    expect(workspaceButton("ws-child").className).not.toContain("nx-drop-before");
  });

  it("clears the dragged look when the drag ends elsewhere without a dragend on the source", async () => {
    renderReorderStrip();
    const root = workspaceButton("ws-root");
    const dt = makeDataTransfer();

    act(() => {
      root.dispatchEvent(dragEvent("dragstart", dt));
    });
    // Pointer events of the gesture that started the drag do not end it.
    act(() => {
      window.dispatchEvent(new MouseEvent("mousemove"));
    });
    expect(root.className).toContain("nx-drag-source");

    // The first mouse event after the drag means it is over, wherever it was dropped.
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    act(() => {
      window.dispatchEvent(new MouseEvent("mousemove"));
    });
    expect(root.className).not.toContain("nx-drag-source");
  });

  it("clears the dragged look on Escape and on a drop outside the strip", () => {
    renderReorderStrip();
    const root = workspaceButton("ws-root");
    const dt = makeDataTransfer();

    act(() => {
      root.dispatchEvent(dragEvent("dragstart", dt));
    });
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
    });
    expect(root.className).not.toContain("nx-drag-source");

    act(() => {
      root.dispatchEvent(dragEvent("dragstart", dt));
    });
    expect(root.className).toContain("nx-drag-source");
    act(() => {
      document.body.dispatchEvent(dragEvent("drop", dt));
    });
    expect(root.className).not.toContain("nx-drag-source");
  });

  it("moves a workspace with Ctrl+Shift+ArrowRight and keeps focus on it", () => {
    const onReorder = renderReorderStrip();
    const root = workspaceButton("ws-root");
    act(() => root.focus());

    const event = new KeyboardEvent("keydown", { key: "ArrowRight", ctrlKey: true, shiftKey: true, bubbles: true, cancelable: true });
    act(() => {
      root.dispatchEvent(event);
    });

    expect(event.defaultPrevented).toBe(true);
    expect(onReorder).toHaveBeenCalledWith("ws-root", "ws-child", false);
    expect(document.activeElement?.getAttribute("data-project-workspace-id")).toBe("ws-root");
  });

  it("moves a workspace left with Ctrl+Shift+ArrowLeft and does not consume the key at the boundary", () => {
    const onReorder = renderReorderStrip();
    const root = workspaceButton("ws-root");
    act(() => root.focus());

    const boundary = new KeyboardEvent("keydown", { key: "ArrowLeft", ctrlKey: true, shiftKey: true, bubbles: true, cancelable: true });
    act(() => {
      root.dispatchEvent(boundary);
    });
    expect(boundary.defaultPrevented).toBe(false);
    expect(onReorder).not.toHaveBeenCalled();

    const child = workspaceButton("ws-child");
    act(() => child.focus());
    const move = new KeyboardEvent("keydown", { key: "ArrowLeft", ctrlKey: true, shiftKey: true, bubbles: true, cancelable: true });
    act(() => {
      child.dispatchEvent(move);
    });
    expect(move.defaultPrevented).toBe(true);
    expect(onReorder).toHaveBeenCalledWith("ws-child", "ws-root", true);
  });

  it("keeps the tabs non-draggable and consumes no reorder keys without an onReorder handler", () => {
    renderStrip(projectFocusForGroup("p1"));
    const root = workspaceButton("ws-root");
    expect(root.getAttribute("draggable")).toBe("false");

    act(() => root.focus());
    const event = new KeyboardEvent("keydown", { key: "ArrowRight", ctrlKey: true, shiftKey: true, bubbles: true, cancelable: true });
    act(() => {
      root.dispatchEvent(event);
    });
    expect(event.defaultPrevented).toBe(false);
  });
});

describe("ProjectWorkspaceStrip persistent terminal component entry", () => {
  const status: HelperOperationResult = {
    sessionId: "session-ws-child",
    action: "status",
    accepted: false,
    local: { known: true, release: "2.0.0-rc.2", commit: "c20", protocol: 3, sha256: "a".repeat(64) },
    running: { known: true, release: "1.4.3-rc.1", commit: "c143", protocol: 3, sha256: "b".repeat(64) },
    compatibility: "compatible",
    update: { status: "available", activityKnown: true, activeSessions: 0, activeExec: 0 },
  };

  function renderWithHost(list: Workspace[] = workspaces): void {
    useUi.setState({ workspaces: list });
    mounted = mount(createElement(Fragment, null,
      createElement(ProjectWorkspaceStrip, {
        workspaces: list,
        activeWorkspaceId: "ws-root",
        activeProject: projectFocusForGroup("p1"),
        projectInventory: inventory,
        groups: inventory.groups,
        onSelect: vi.fn(),
      }),
      createElement(HelperPanelHost)));
  }

  function openMenu(workspaceId: string): void {
    const tab = mounted?.container.querySelector(`[data-project-workspace-id="${workspaceId}"]`);
    if (!tab) throw new Error(`Workspace tab not found: ${workspaceId}`);
    act(() => {
      tab.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 8, clientY: 8 }));
    });
  }

  function componentItem(): HTMLButtonElement | undefined {
    return [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
      .find((candidate) => candidate.textContent?.trim() === "Persistent terminal component…");
  }

  beforeEach(() => {
    useHelperPanel.setState({ openSessionId: null, entries: {} });
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("opens the host component status of a connected SSH workspace without a terminal open", async () => {
    const helperOperation = vi.spyOn(terminalApi, "helperOperation").mockResolvedValue(status);
    const empty = { ...workspace("ws-child", "child-asset"), panes: [{ id: "ws-child-pane", tabs: [], activeTabId: null }] };
    renderWithHost([workspaces[0], empty]);
    openMenu("ws-child");
    const item = componentItem();
    if (!item) throw new Error("Persistent terminal component entry not found");
    click(item);
    await flushUntil(() => document.querySelector('[role="dialog"]')?.textContent?.includes("1.4.3-rc.1") === true);

    expect(helperOperation).toHaveBeenCalledWith("session-ws-child", "", "status");
    const dialog = document.querySelector('[role="dialog"]');
    expect(dialog?.textContent).toContain("2.0.0-rc.2");
    expect(dialog?.textContent).toContain("An update is available for the persistent terminal component.");
  });

  it("offers no entry while the workspace is disconnected", () => {
    useUi.setState({ sessions: sessions.map((item) => (item.id === "session-ws-child" ? { ...item, status: "disconnected" as const } : item)) });
    renderWithHost();
    openMenu("ws-child");
    expect(componentItem()).toBeUndefined();
  });
});
