/** @vitest-environment jsdom */

import { act, createElement, useEffect, useRef, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { mount, type MountedView } from "./features/reactTestUtils";
import { handleAndroidBack, installAndroidBack, registerDockBackHandler } from "../app/androidBack";
import { useOverlayFocus } from "../ui/DialogHost";
import { useUi } from "../app/store";
import { isMobileHomeOpen, resetMobileHomeForTest, showMobileHome } from "../app/shell/mobileHome";
import type { Workspace } from "../app/store";

const ANDROID_UA = "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 Chrome/130 Mobile Safari/537.36";

// A closable overlay that, like the app's dialogs and menus, closes on Escape while it is the topmost layer.
function Overlay({ onClosed }: { onClosed: () => void }) {
  const [open, setOpen] = useState(true);
  const ref = useRef<HTMLDivElement>(null);
  const layer = useOverlayFocus(open, ref);
  useEffect(() => {
    if (!open) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || !layer.isTopmost()) return;
      event.preventDefault();
      setOpen(false);
      onClosed();
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [open, layer, onClosed]);
  if (!open) return null;
  return createElement("div", { ref, role: "dialog" }, createElement("button", null, "OK"));
}

function workspaceWithTabs(count: number): Workspace {
  return {
    id: "w1",
    panes: [{ id: "p1", tabs: Array.from({ length: count }, (_, i) => ({ id: `t${i}`, kind: "terminal" })), activeTabId: "t0" }],
    activePaneId: "p1",
  } as unknown as Workspace;
}

describe("Android back", () => {
  let view: MountedView | null = null;
  let initialWorkspaces: Workspace[];
  const offs: Array<() => void> = [];

  beforeEach(() => {
    initialWorkspaces = useUi.getState().workspaces;
    resetMobileHomeForTest();
  });

  afterEach(() => {
    view?.unmount();
    view = null;
    while (offs.length) offs.pop()?.();
    useUi.setState({ workspaces: initialWorkspaces });
    resetMobileHomeForTest();
    document.body.replaceChildren();
    delete (window as unknown as { __nexterm?: unknown }).__nexterm;
  });

  it("declines when nothing is open, so the system handles back", () => {
    useUi.setState({ workspaces: [] });
    expect(handleAndroidBack()).toBe(false);
  });

  it("closes the top overlay before a drawer", () => {
    const dock = vi.fn(() => true);
    offs.push(registerDockBackHandler(dock));
    const closed = vi.fn();
    view = mount(createElement(Overlay, { onClosed: closed }));
    act(() => {
      expect(handleAndroidBack()).toBe(true);
    });
    expect(closed).toHaveBeenCalledTimes(1);
    expect(dock).not.toHaveBeenCalled();
    expect(view.container.querySelector("[role=dialog]")).toBeNull();
    expect(handleAndroidBack()).toBe(true);
    expect(dock).toHaveBeenCalledTimes(1);
  });

  it("closes the drawer before the home and the home before copy mode", () => {
    let dockOpen = true;
    offs.push(registerDockBackHandler(() => {
      if (!dockOpen) return false;
      dockOpen = false;
      return true;
    }));
    useUi.setState({ workspaces: [workspaceWithTabs(1)] });
    showMobileHome();
    expect(handleAndroidBack()).toBe(true);
    expect(dockOpen).toBe(false);
    expect(isMobileHomeOpen()).toBe(true);
    expect(handleAndroidBack()).toBe(true);
    expect(isMobileHomeOpen()).toBe(false);
    expect(handleAndroidBack()).toBe(false);
  });

  it("keeps the home when there is no tab to return to", () => {
    useUi.setState({ workspaces: [workspaceWithTabs(0)] });
    showMobileHome();
    expect(handleAndroidBack()).toBe(false);
    expect(isMobileHomeOpen()).toBe(true);
  });

  it("exits terminal copy mode with Escape on the focused terminal", () => {
    useUi.setState({ workspaces: [] });
    const pane = document.createElement("div");
    pane.innerHTML = '<div class="host"><div class="xterm"><textarea></textarea></div></div><div data-testid="copy-mode"></div>';
    document.body.append(pane);
    const input = pane.querySelector("textarea")!;
    input.focus();
    const keys: string[] = [];
    input.addEventListener("keydown", (event) => keys.push(event.key));
    expect(handleAndroidBack()).toBe(true);
    expect(keys).toEqual(["Escape"]);
    pane.querySelector('[data-testid="copy-mode"]')!.remove();
    expect(handleAndroidBack()).toBe(false);
  });

  it("installs on Android only and keeps the existing bridge object", () => {
    useUi.setState({ workspaces: [] });
    const host = window as unknown as { __nexterm?: { back?: () => boolean; other?: number } };
    installAndroidBack("Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)");
    expect(host.__nexterm).toBeUndefined();
    host.__nexterm = { other: 1 };
    installAndroidBack(ANDROID_UA);
    expect(host.__nexterm.other).toBe(1);
    expect(host.__nexterm.back?.()).toBe(false);
  });
});
