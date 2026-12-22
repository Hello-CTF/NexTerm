/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { mount, type MountedView } from "./features/reactTestUtils";
import { openCredentialsSidebar, useUi } from "../app/store";
import { useOverlayDocks, type OverlayDocks } from "../app/shell/useOverlayDocks";

const device = vi.hoisted(() => ({ mobile: false }));

vi.mock("../app/platform", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../app/platform")>()),
  isMobile: () => device.mobile,
}));

let docks: OverlayDocks | null = null;
let view: MountedView | null = null;

let overlay = false;

function Docks() {
  docks = useOverlayDocks(overlay);
  return null;
}

function open(mobile: boolean, width: number) {
  device.mobile = mobile;
  vi.stubGlobal("innerWidth", width);
  view = mount(createElement(Docks));
}

beforeEach(() => {
  useUi.setState({ workspaces: [], activeWorkspaceId: null, leftOpen: true, rightOpen: true, leftMode: "assets", leftOverride: null, leftWidth: 253, rightWidth: 350, lastDocked: "right" });
});

afterEach(() => {
  view?.unmount();
  view = null;
  docks = null;
  overlay = false;
});

describe("docked sidebars on a mobile device", () => {
  it("docks one sidebar at a time when two would squeeze the workspace", () => {
    open(true, 841);
    expect([docks?.leftDockOpen, docks?.rightDockOpen]).toEqual([false, true]);
    expect(useUi.getState().leftOpen).toBe(true);

    act(() => docks?.setLeftOpen(true));
    expect([docks?.leftDockOpen, docks?.rightDockOpen]).toEqual([true, false]);
    // The stored choice syncs between devices, so stepping aside does not write it.
    expect(useUi.getState().rightOpen).toBe(true);

    act(() => docks?.setRightOpen(true));
    expect([docks?.leftDockOpen, docks?.rightDockOpen]).toEqual([false, true]);

    act(() => docks?.setRightOpen(false));
    expect([docks?.leftDockOpen, docks?.rightDockOpen]).toEqual([true, false]);
  });

  it("brings the left sidebar forward when the credentials page asks for it", () => {
    open(true, 841);
    expect([docks?.leftDockOpen, docks?.rightDockOpen]).toEqual([false, true]);
    act(() => openCredentialsSidebar());
    expect([docks?.leftDockOpen, docks?.rightDockOpen]).toEqual([true, false]);
  });

  it("brings a sidebar forward when a component opens it through the store", () => {
    open(true, 841);
    act(() => useUi.getState().setLeftOpen(true));
    expect([docks?.leftDockOpen, docks?.rightDockOpen]).toEqual([true, false]);
    act(() => useUi.getState().setRightOpen(true));
    expect([docks?.leftDockOpen, docks?.rightDockOpen]).toEqual([false, true]);
  });

  it("keeps both sidebars on a wide tablet and in a desktop window", () => {
    open(true, 1280);
    expect([docks?.leftDockOpen, docks?.rightDockOpen]).toEqual([true, true]);
    view?.unmount();
    open(false, 841);
    expect([docks?.leftDockOpen, docks?.rightDockOpen]).toEqual([true, true]);
  });

  it("does not store that a drawer was closed, so the sidebar is back on the unfolded screen", () => {
    overlay = true;
    open(true, 412);
    act(() => docks?.setLeftOpen(true));
    expect(docks?.leftDockOpen).toBe(true);
    act(() => docks?.setLeftOpen(false));
    expect(docks?.leftDockOpen).toBe(false);
    expect(useUi.getState().leftOpen).toBe(true);
  });
});
