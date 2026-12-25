/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { mount, type MountedView } from "./reactTestUtils";
import { useWorkspaceSwitcher } from "../../app/shell/useWorkspaceSwitcher";
import { WorkspaceMoveStatus } from "../../app/shell/WorkspaceMoveStatus";
import { setShowWorkspaceTabBar } from "../../app/preferences";
import { useUi, useWorkspaceList, type SessionRuntimeInfo, type Workspace } from "../../app/store";
import type { ContextMenuState, MenuItem } from "../../ui/ContextMenu";
import { useHelperPanel } from "../../features/terminal/helperPanel";
import { terminalApi } from "../../ipc/commands";

function workspace(id: string): Workspace {
  return {
    id, kind: "session", title: `host ${id}`, sessionId: `session-${id}`, assetId: `asset-${id}`, assetKind: "ssh",
    panes: [{ id: `${id}-pane`, tabs: [], activeTabId: null }], activePaneId: `${id}-pane`, closable: true,
  };
}

function session(id: string, kind: string, status: SessionRuntimeInfo["status"] = "connected"): SessionRuntimeInfo {
  return { id: `session-${id}`, assetId: `asset-${id}`, name: id, kind, status, tabs: [], createdAt: 1 };
}

let mounted: MountedView | undefined;
let openSwitcher: ((anchor: HTMLElement) => void) | undefined;
let menu: ContextMenuState | null = null;

function Probe({ workspaces }: { workspaces: Workspace[] }) {
  const switcher = useWorkspaceSwitcher(workspaces, async () => undefined);
  openSwitcher = switcher.openWorkspaceSwitcher;
  menu = switcher.wsMenu;
  return null;
}

function componentItem(): Extract<MenuItem, { kind: "item" }> | undefined {
  return menu?.items.find((item): item is Extract<MenuItem, { kind: "item" }> => item.kind === "item" && item.label === "Persistent terminal component…");
}

function openMenu(list: Workspace[]) {
  mounted = mount(createElement(Probe, { workspaces: list }));
  act(() => openSwitcher?.(document.body));
}

beforeEach(() => {
  useHelperPanel.setState({ openSessionId: null, entries: {} });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  menu = null;
  vi.restoreAllMocks();
});

describe("workspace move status", () => {
  it("reads out the new position among the visible workspaces after a move, and nothing else", () => {
    const list = [workspace("a"), workspace("hidden"), workspace("b")];
    useUi.setState({ workspaces: list, movedWorkspace: null });
    function Status() {
      const visible = useWorkspaceList().filter((item) => item.id !== "hidden");
      return createElement(WorkspaceMoveStatus, { visibleWorkspaces: visible });
    }
    mounted = mount(createElement(Status));
    const text = () => mounted!.container.querySelector('[role="status"]')!.textContent;
    expect(text()).toBe("");
    act(() => useUi.getState().moveWorkspace(0, 2));
    expect(text()).toBe("host a: position 2 of 2");
    act(() => useUi.setState((s) => ({ workspaces: s.workspaces.filter((item) => item.id !== "b") })));
    expect(text()).toBe("host a: position 2 of 2");
  });
});

describe("workspace switcher order", () => {
  const move = (label: string) => menu?.items.find((item): item is Extract<MenuItem, { kind: "item" }> => item.kind === "item" && item.label === label);

  it("moves the active workspace while the tab bar is off", () => {
    const list = [workspace("a"), workspace("hidden"), workspace("b")];
    useUi.setState({ workspaces: list, activeWorkspaceId: "a", sessions: [] });
    openMenu([list[0]!, list[2]!]);
    expect(move("Move down")).toBeUndefined();

    act(() => setShowWorkspaceTabBar(false));
    act(() => openSwitcher?.(document.body));
    expect(move("Move up")?.disabled).toBe(true);
    act(() => move("Move down")?.onSelect?.());
    expect(useUi.getState().workspaces.map((item) => item.id)).toEqual(["hidden", "b", "a"]);
    act(() => setShowWorkspaceTabBar(true));
  });
});

describe("workspace switcher persistent terminal component entry", () => {
  it("opens the active SSH workspace's component without a terminal open", () => {
    const helperOperation = vi.spyOn(terminalApi, "helperOperation").mockReturnValue(new Promise(() => undefined));
    const list = [workspace("a"), workspace("b")];
    useUi.setState({ workspaces: list, activeWorkspaceId: "b", sessions: [session("a", "ssh"), session("b", "ssh")] });
    openMenu(list);
    const item = componentItem();
    expect(item?.hint).toBe("host b");
    act(() => item?.onSelect?.());
    expect(helperOperation).toHaveBeenCalledWith("session-b", "", "status");
    expect(useHelperPanel.getState().openSessionId).toBe("session-b");
  });

  it("offers no entry for a disconnected workspace or one whose component the app does not manage", () => {
    const list = [workspace("a")];
    useUi.setState({ workspaces: list, activeWorkspaceId: "a", sessions: [session("a", "ssh", "disconnected")] });
    openMenu(list);
    expect(componentItem()).toBeUndefined();
    mounted?.unmount();
    useUi.setState({ sessions: [session("a", "winrm")] });
    openMenu(list);
    expect(componentItem()).toBeUndefined();
  });
});
