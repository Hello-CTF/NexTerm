/** @vitest-environment jsdom */

import { afterEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { mount, type MountedView } from "../features/reactTestUtils";
import { AppRail, type AppRailProps } from "../../app/shell/AppRail";
import { railFit } from "../../app/shell/railFit";
import type { Workspace } from "../../app/store";

const HOST_KEYS = [
  "assets", "credentials", "home", "ai-console", "history", "ai-workbench", "db",
  "background", "host-detail", "docker", "mount", "forward", "logs",
  "devices", "audit", "settings",
];

let mounted: MountedView | undefined;

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  document.body.replaceChildren();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("railFit", () => {
  it("shows every entry while the rail is tall enough, or not measured", () => {
    for (const height of [0, 900]) {
      const fit = railFit(HOST_KEYS, 3, height);
      expect(fit.density).toBeUndefined();
      expect(fit.overflow.size).toBe(0);
    }
  });

  it("drops the logo and the gaps before it hides an entry", () => {
    const fit = railFit(HOST_KEYS, 3, 700);
    expect(fit.density).toBe("compact");
    expect(fit.overflow.size).toBe(0);
  });

  it.each([570, 325, 300, 120, 30])("keeps 40px per button at a height of %i, with settings always in the rail", (height) => {
    const fit = railFit(HOST_KEYS, 3, height);
    expect(fit.density).toBe("overflow");
    const shown = HOST_KEYS.filter((key) => !fit.overflow.has(key));
    expect(shown).toContain("settings");
    expect(shown.length).toBeGreaterThan(0);
    if (shown.length > 1) expect((shown.length + 1) * 40).toBeLessThanOrEqual(height);
  });
});

describe("a rail too short for its entries", () => {
  function railProps(): AppRailProps {
    const workspace = {
      id: "w1", kind: "session", title: "web-01", sessionId: "s1", assetId: "a1", assetKind: "ssh", closable: true, panes: [], activePaneId: "",
    } as unknown as Workspace;
    const names = ["openBackground", "openHistory", "openAiWorkbench", "openDocker", "openDatabase", "openMount", "openForward", "openLogs", "openDevices", "openAudit", "openSettings"];
    return {
      overlaySidebars: true,
      setOverlayDock: vi.fn(),
      setLeftOpen: vi.fn(),
      leftDockOpen: false,
      backgroundAvailable: true,
      workspace,
      hasDbAssets: true,
      actions: Object.fromEntries(names.map((name) => [name, vi.fn()])) as unknown as AppRailProps["actions"],
    };
  }

  function mountRail(height: number, coarse: boolean): AppRailProps {
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(height);
    vi.stubGlobal("matchMedia", (query: string) => ({
      matches: coarse && query.includes("pointer: coarse"), media: query, onchange: null,
      addEventListener: () => undefined, removeEventListener: () => undefined, addListener: () => undefined, removeListener: () => undefined, dispatchEvent: () => false,
    }));
    const props = railProps();
    mounted = mount(createElement(AppRail, props));
    return props;
  }

  const railButton = (name: string) => mounted!.container.querySelector<HTMLButtonElement>(`nav > button[aria-label="${name}"]`);

  it("offers the hidden entries under More, and they work from there", () => {
    const props = mountRail(330, true);
    expect(railButton("Audit log")).toBeNull();
    expect(railButton("Settings")).not.toBeNull();
    act(() => railButton("More")!.click());
    const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((entry) => entry.textContent?.includes("Audit log"));
    expect(item).toBeDefined();
    act(() => item!.click());
    expect(props.actions.openAudit).toHaveBeenCalledTimes(1);
    expect(props.setOverlayDock).toHaveBeenCalledWith(null);
  });

  it("carries the header's entries while landscape fullscreen hides the header", () => {
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(330);
    vi.stubGlobal("matchMedia", (query: string) => ({ matches: query.includes("pointer: coarse"), media: query, addEventListener: () => undefined, removeEventListener: () => undefined }));
    const headerActions = { onOpenPalette: vi.fn(), onOpenWorkspaceSwitcher: vi.fn(), onOpenAi: vi.fn() };
    mounted = mount(createElement(AppRail, { ...railProps(), headerActions }));
    for (const name of ["Settings", "Assets", "Credentials", "Jump palette", "Switch workspace"]) expect(railButton(name), name).not.toBeNull();
    act(() => railButton("Jump palette")!.click());
    act(() => railButton("Switch workspace")!.click());
    expect(headerActions.onOpenPalette).toHaveBeenCalledTimes(1);
    expect(headerActions.onOpenWorkspaceSwitcher).toHaveBeenCalledTimes(1);
  });

  it("leaves the rail of a mouse-driven window alone", () => {
    mountRail(330, false);
    expect(railButton("More")).toBeNull();
    expect(railButton("Audit log")).not.toBeNull();
  });
});
