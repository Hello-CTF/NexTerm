/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { mount, mountWithClient, type MountedView } from "../features/reactTestUtils";
import { workspaceBodyProps } from "../helpers/splitViewHarness";

vi.mock("../../ui/dialogs", () => ({ ask: vi.fn(async () => true), askChoice: vi.fn() }));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const { createCommandsMock } = await import("../helpers/mockCommands");
  return createCommandsMock(await importOriginal<typeof import("../../ipc/commands")>(), {
    terminalApi: { closeTab: vi.fn(async () => undefined), detach: vi.fn(async () => undefined), listLive: vi.fn(async () => []) },
  });
});
vi.mock("../../app/lazyPanels", async () => (await import("../helpers/splitViewHarness")).lazyPanelsMock());

import { useUi, type Workspace } from "../../app/store";
import { WorkspaceBody } from "../../app/shell/WorkspaceBody";
import { resolveLeftView } from "../../app/shell/leftView";
import { AppRail } from "../../app/shell/AppRail";
import type { WorkspaceActions } from "../../app/shell/useWorkspaceActions";

let view: MountedView | null = null;

function workspace(assetKind: string): Workspace {
  return {
    id: "ws",
    kind: "session",
    title: "host",
    sessionId: "s",
    assetId: "a",
    assetKind,
    panes: [{ id: "p1", tabs: [], activeTabId: null }],
    activePaneId: "p1",
    closable: true,
  };
}

function render(assetKind: string): void {
  useUi.setState({ workspaces: [workspace(assetKind)], activeWorkspaceId: "ws", sessions: [], toasts: [], leftMode: "assets", leftOverride: null });
  const props = workspaceBodyProps(useUi.getState().workspaces, true);
  view = mount(createElement(WorkspaceBody, { ...props, docks: { ...props.docks, leftDockOpen: true } }));
}

beforeEach(() => {
  view?.unmount();
  view = null;
});

afterEach(() => {
  view?.unmount();
  view = null;
});

describe("terminal-only hosts have no file tree", () => {
  it("shows the asset tree instead of the file tree in a Telnet workspace", () => {
    render("telnet");
    expect(view!.container.querySelector('[data-panel="files"]')).toBeNull();
    expect(view!.container.querySelector('[data-panel="assets"]')).not.toBeNull();
  });

  it("keeps the file tree for an SSH workspace", () => {
    render("ssh");
    expect(view!.container.querySelector('[data-panel="files"]')).not.toBeNull();
  });

  it("follows the user's sidebar choice or a temporary override", () => {
    const telnet = workspace("telnet");
    expect(resolveLeftView(telnet, "credentials", null)).toBe("credentials");
    expect(resolveLeftView(telnet, "assets", "credentials")).toBe("credentials");
    expect(resolveLeftView(workspace("ssh"), "assets", null)).toBe("files");
  });
});

describe("terminal-only hosts have no host tools in the rail", () => {
  function railLabels(assetKind: string): string[] {
    const ws = workspace(assetKind);
    useUi.setState({ workspaces: [ws], activeWorkspaceId: "ws", sessions: [], toasts: [] });
    const actions = new Proxy({}, { get: () => vi.fn() }) as unknown as WorkspaceActions;
    view = mount(
      createElement(AppRail, {
        overlaySidebars: false,
        setOverlayDock: vi.fn(),
        setLeftOpen: vi.fn(),
        leftDockOpen: true,
        backgroundAvailable: false,
        workspace: ws,
        hasDbAssets: false,
        actions,
      }),
    );
    return [...view.container.querySelectorAll("button[aria-label]")].map((button) => button.getAttribute("aria-label") ?? "");
  }

  it("offers no containers, mounts, forwarding or logs on a Telnet host", () => {
    const labels = railLabels("telnet");
    for (const label of ["Containers", "Disk mount", "Port forwarding", "Logs"]) expect(labels).not.toContain(label);
    expect(labels).toContain("Terminal history");
  });

  it("keeps them on an SSH host", () => {
    const labels = railLabels("ssh");
    for (const label of ["Containers", "Port forwarding", "Logs"]) expect(labels).toContain(label);
  });
});

describe("landscape phones without the rail and header", () => {
  const menu = () => view!.container.querySelector<HTMLButtonElement>(".nx-landscape-menu button");

  it("offers the menu on a page without a tab strip", () => {
    useUi.setState({ workspaces: [], activeWorkspaceId: null, sessions: [], toasts: [] });
    const setLeftOpen = vi.fn();
    const props = workspaceBodyProps([], true);
    view = mountWithClient(createElement(WorkspaceBody, { ...props, landscapeFull: true, docks: { ...props.docks, setLeftOpen } }));
    act(() => menu()!.click());
    expect(setLeftOpen).toHaveBeenCalledWith(true);
  });

  it("says next to the menu that sync waits for a sign-in, because the marked settings button is in the drawer", () => {
    useUi.setState({ workspaces: [], activeWorkspaceId: null, sessions: [], toasts: [] });
    const props = { ...workspaceBodyProps([], true), landscapeFull: true };
    view = mountWithClient(createElement(WorkspaceBody, { ...props, syncSignIn: true }));
    expect(menu()!.textContent).toBe("MenuNot syncing · Sign in");
    view.unmount();
    view = mountWithClient(createElement(WorkspaceBody, props));
    expect(menu()!.textContent).toBe("Menu");
  });

  it("takes no row from an open terminal, and none anywhere else outside landscape", () => {
    useUi.setState({ workspaces: [workspace("ssh")], activeWorkspaceId: "ws", sessions: [], toasts: [] });
    const props = workspaceBodyProps(useUi.getState().workspaces, true);
    view = mount(createElement(WorkspaceBody, { ...props, landscapeFull: true }));
    expect(menu()).toBeNull();
    view.unmount();
    view = mountWithClient(createElement(WorkspaceBody, workspaceBodyProps([], true)));
    expect(menu()).toBeNull();
  });
});
