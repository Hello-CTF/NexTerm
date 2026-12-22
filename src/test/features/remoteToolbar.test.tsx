/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { RemoteToolbar, type RemoteToolbarProps } from "../../features/remote/RemoteToolbar";
import { KEY_COMBOS } from "../../features/remote/keys";
import type { ModifierKey } from "../../features/remote/remoteTypes";
import { mount, type MountedView } from "./reactTestUtils";

function props(patch: Partial<RemoteToolbarProps> = {}): RemoteToolbarProps {
  return {
    protocol: "rdp",
    visible: true,
    scale: "fit",
    onScale: vi.fn(),
    held: new Set<ModifierKey>(),
    onToggleHeld: vi.fn(),
    onCombo: vi.fn(),
    clipboardEnabled: true,
    onSendClipboard: vi.fn(),
    onFetchClipboard: vi.fn(),
    resolution: "follow",
    onResolution: vi.fn(),
    viewOnly: false,
    onViewOnly: vi.fn(),
    captured: true,
    onReleaseKeyboard: vi.fn(),
    fullscreen: false,
    canFullscreen: true,
    onFullscreen: vi.fn(),
    touch: false,
    touchMode: "direct",
    onTouchMode: vi.fn(),
    onDisconnect: vi.fn(),
    onPinnedChange: vi.fn(),
    onReveal: vi.fn(),
    ...patch,
  };
}

let view: MountedView | undefined;

afterEach(() => {
  view?.unmount();
  view = undefined;
  document.body.replaceChildren();
});

function render(initial: RemoteToolbarProps) {
  view = mount(createElement(RemoteToolbar, initial));
  return {
    rerender: (next: RemoteToolbarProps) => act(() => view!.root.render(createElement(RemoteToolbar, next))),
  };
}

const toolbar = () => document.querySelector<HTMLElement>("[data-testid='remote-toolbar']")!;

function button(name: string): HTMLButtonElement {
  const found = [...toolbar().querySelectorAll<HTMLButtonElement>("button")].find(
    (candidate) => candidate.getAttribute("aria-label") === name || candidate.textContent?.trim() === name,
  );
  if (!found) throw new Error(`no toolbar button ${name}`);
  return found;
}

function click(element: HTMLElement) {
  act(() => element.click());
}

function menuItem(label: string): HTMLElement {
  const found = [...document.querySelectorAll<HTMLElement>("[role='menuitem']")].find((item) => item.textContent?.includes(label));
  if (!found) throw new Error(`no menu item ${label}`);
  return found;
}

const isDisabled = (element: HTMLElement) => (element as HTMLButtonElement).disabled || element.getAttribute("aria-disabled") === "true";

function typeInto(input: HTMLInputElement, value: string) {
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("RemoteToolbar send files", () => {
  it("offers files to an RDP desktop only where it is asked to", () => {
    const onSendFiles = vi.fn();
    const ui = render(props({ onSendFiles }));
    click(button("Clipboard"));
    click(menuItem("Send files…"));
    expect(onSendFiles).toHaveBeenCalledTimes(1);
    ui.rerender(props());
    click(button("Clipboard"));
    expect(() => menuItem("Send files…")).toThrow();
  });

  it("says why VNC cannot take files", () => {
    render(props({ protocol: "vnc", onSendFiles: vi.fn() }));
    click(button("Clipboard"));
    expect(isDisabled(menuItem("Send files…"))).toBe(true);
    expect(menuItem("Send files…").textContent).toContain("VNC carries text only");
  });
});

describe("RemoteToolbar visibility", () => {
  it("is hidden when not revealed and nothing pins it", () => {
    render(props({ visible: false }));
    expect(toolbar().dataset.visible).toBe("false");
    expect(toolbar().className).toContain("pointer-events-none");
  });

  it("is shown while revealed", () => {
    render(props({ visible: true }));
    expect(toolbar().dataset.visible).toBe("true");
  });

  it("stays on screen and reports a pin while a modifier is held, and unpins when released", () => {
    const onPinnedChange = vi.fn();
    const ui = render(props({ visible: false, onPinnedChange }));
    expect(onPinnedChange).toHaveBeenLastCalledWith(false);
    ui.rerender(props({ visible: false, onPinnedChange, held: new Set<ModifierKey>(["ControlLeft"]) }));
    expect(toolbar().dataset.visible).toBe("true");
    expect(onPinnedChange).toHaveBeenLastCalledWith(true);
    expect(button("Ctrl").getAttribute("aria-pressed")).toBe("true");
    expect(button("Alt").getAttribute("aria-pressed")).toBe("false");
    ui.rerender(props({ visible: false, onPinnedChange }));
    expect(toolbar().dataset.visible).toBe("false");
    expect(onPinnedChange).toHaveBeenLastCalledWith(false);
  });

  it("pins while a menu is open and unpins when the menu closes", () => {
    const onPinnedChange = vi.fn();
    render(props({ visible: false, onPinnedChange }));
    click(button("Zoom"));
    expect(onPinnedChange).toHaveBeenLastCalledWith(true);
    expect(toolbar().dataset.visible).toBe("true");
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(document.querySelector("[role='menu']")).toBeNull();
    expect(onPinnedChange).toHaveBeenLastCalledWith(false);
  });

  it("keeps the remote screen focused: a toolbar mouse down is not allowed to move focus", () => {
    render(props());
    const event = new MouseEvent("mousedown", { bubbles: true, cancelable: true });
    act(() => {
      button("Zoom").dispatchEvent(event);
    });
    expect(event.defaultPrevented).toBe(true);
  });
});

describe("RemoteToolbar left dock toggle", () => {
  it("offers no sidebar toggle unless one is given", () => {
    render(props());
    expect(() => button("Collapse left sidebar")).toThrow();
    expect(() => button("Expand left sidebar")).toThrow();
  });

  it("collapses an open left dock and expands a closed one", () => {
    const toggle = vi.fn();
    const ui = render(props({ leftDock: { open: true, toggle } }));
    expect(button("Collapse left sidebar").getAttribute("aria-pressed")).toBe("true");
    click(button("Collapse left sidebar"));
    expect(toggle).toHaveBeenCalledTimes(1);
    ui.rerender(props({ leftDock: { open: false, toggle } }));
    click(button("Expand left sidebar"));
    expect(toggle).toHaveBeenCalledTimes(2);
  });
});

describe("RemoteToolbar scale menu", () => {
  it("lists fit and the fixed zoom levels, marks the current one and selects", () => {
    const onScale = vi.fn();
    render(props({ onScale, scale: 1.25 }));
    click(button("Zoom"));
    expect(menuItem("125%").textContent).toContain("Current");
    expect(menuItem("Fit to window").textContent).not.toContain("Current");
    click(menuItem("150%"));
    expect(onScale).toHaveBeenCalledWith(1.5);
    expect(document.querySelector("[role='menu']")).toBeNull();
  });

  it("selects fit", () => {
    const onScale = vi.fn();
    render(props({ onScale, scale: 2 }));
    click(button("Zoom"));
    click(menuItem("Fit to window"));
    expect(onScale).toHaveBeenCalledWith("fit");
  });

  it("disables the zooms VNC cannot show but leaves fit and 100 percent", () => {
    const onScale = vi.fn();
    render(props({ protocol: "vnc", onScale }));
    click(button("Zoom"));
    for (const label of ["50%", "75%", "125%", "150%", "200%"]) expect(isDisabled(menuItem(label))).toBe(true);
    expect(isDisabled(menuItem("100%"))).toBe(false);
    expect(isDisabled(menuItem("Fit to window"))).toBe(false);
    click(menuItem("50%"));
    expect(onScale).not.toHaveBeenCalled();
    click(menuItem("100%"));
    expect(onScale).toHaveBeenCalledWith(1);
  });
});

describe("RemoteToolbar modifiers", () => {
  it("toggles a modifier and cannot hold one in read-only mode", () => {
    const onToggleHeld = vi.fn();
    const ui = render(props({ onToggleHeld }));
    click(button("Shift"));
    expect(onToggleHeld).toHaveBeenCalledWith("ShiftLeft");
    ui.rerender(props({ onToggleHeld, viewOnly: true }));
    for (const name of ["Ctrl", "Alt", "Shift", "Win"]) expect(button(name).disabled).toBe(true);
  });
});

describe("RemoteToolbar key combinations", () => {
  const dialog = () => document.querySelector<HTMLElement>("[role='dialog']")!;
  const search = () => dialog().querySelector<HTMLInputElement>("input")!;

  it("opens a grouped list, focuses the search and sends the picked combo, then closes", () => {
    const onCombo = vi.fn();
    render(props({ onCombo }));
    click(button("Keys"));
    expect(document.activeElement).toBe(search());
    expect(dialog().querySelectorAll("[role='group']").length).toBeGreaterThan(1);
    const target = KEY_COMBOS.find((combo) => combo.label === "Alt+Tab")!;
    click([...dialog().querySelectorAll<HTMLButtonElement>("button")].find((item) => item.textContent?.includes("Alt+Tab"))!);
    expect(onCombo).toHaveBeenCalledWith(target);
    expect(document.querySelector("[role='dialog']")).toBeNull();
  });

  it("narrows the list by the search text and says when nothing matches", () => {
    render(props());
    click(button("Keys"));
    typeInto(search(), "alt+tab");
    const labels = [...dialog().querySelectorAll("button .font-mono")].map((node) => node.textContent);
    expect(labels).toEqual(["Alt+Tab"]);
    typeInto(search(), "zzzz-no-such-combo");
    expect(dialog().textContent).toContain("No matching key combinations");
  });

  it("closes on Escape and when the pointer goes down outside, but not inside", () => {
    render(props());
    click(button("Keys"));
    act(() => {
      search().dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    });
    expect(dialog()).not.toBeNull();
    act(() => {
      search().dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(document.querySelector("[role='dialog']")).toBeNull();
    click(button("Keys"));
    act(() => {
      document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    });
    expect(document.querySelector("[role='dialog']")).toBeNull();
  });

  it("toggles closed on a second press and gives way to a menu", () => {
    render(props());
    click(button("Keys"));
    expect(button("Keys").getAttribute("aria-pressed")).toBe("true");
    click(button("Keys"));
    expect(document.querySelector("[role='dialog']")).toBeNull();
    click(button("Keys"));
    click(button("Zoom"));
    expect(document.querySelector("[role='dialog']")).toBeNull();
    expect(document.querySelector("[role='menu']")).not.toBeNull();
  });
});

describe("RemoteToolbar clipboard", () => {
  it("sends and fetches the clipboard", () => {
    const onSendClipboard = vi.fn();
    const onFetchClipboard = vi.fn();
    render(props({ onSendClipboard, onFetchClipboard }));
    click(button("Clipboard"));
    click(menuItem("Send local clipboard to remote"));
    expect(onSendClipboard).toHaveBeenCalledTimes(1);
    click(button("Clipboard"));
    click(menuItem("Fetch remote clipboard to local"));
    expect(onFetchClipboard).toHaveBeenCalledTimes(1);
  });

  it("does not send in read-only mode but still lets the remote text be fetched", () => {
    const onSendClipboard = vi.fn();
    render(props({ viewOnly: true, onSendClipboard }));
    click(button("Clipboard"));
    expect(isDisabled(menuItem("Send local clipboard to remote"))).toBe(true);
    expect(isDisabled(menuItem("Fetch remote clipboard to local"))).toBe(false);
    click(menuItem("Send local clipboard to remote"));
    expect(onSendClipboard).not.toHaveBeenCalled();
  });

  it("disables both directions and explains when the asset turned clipboard off", () => {
    render(props({ clipboardEnabled: false }));
    click(button("Clipboard"));
    expect(isDisabled(menuItem("Send local clipboard to remote"))).toBe(true);
    expect(isDisabled(menuItem("Fetch remote clipboard to local"))).toBe(true);
    expect(menuItem("The clipboard is turned off for this asset")).toBeDefined();
  });
});

describe("RemoteToolbar more menu", () => {
  it("toggles read-only in both directions", () => {
    const onViewOnly = vi.fn();
    const ui = render(props({ onViewOnly }));
    click(button("More"));
    click(menuItem("Read-only mode"));
    expect(onViewOnly).toHaveBeenLastCalledWith(true);
    ui.rerender(props({ onViewOnly, viewOnly: true }));
    click(button("More"));
    click(menuItem("Exit read-only mode"));
    expect(onViewOnly).toHaveBeenLastCalledWith(false);
  });

  it("releases the keyboard only while it is captured", () => {
    const onReleaseKeyboard = vi.fn();
    const ui = render(props({ onReleaseKeyboard, captured: false }));
    click(button("More"));
    expect(isDisabled(menuItem("Release keyboard"))).toBe(true);
    click(menuItem("Release keyboard"));
    expect(onReleaseKeyboard).not.toHaveBeenCalled();
    ui.rerender(props({ onReleaseKeyboard, captured: true }));
    click(button("More"));
    click(menuItem("Release keyboard"));
    expect(onReleaseKeyboard).toHaveBeenCalledTimes(1);
  });

  it("disconnects from the menu and from the close button", () => {
    const onDisconnect = vi.fn();
    render(props({ onDisconnect }));
    click(button("More"));
    click(menuItem("Disconnect"));
    expect(onDisconnect).toHaveBeenCalledTimes(1);
    click(button("Disconnect"));
    expect(onDisconnect).toHaveBeenCalledTimes(2);
  });

  it("offers RDP resolutions on the toolbar itself, marks the current one and selects presets", () => {
    const onResolution = vi.fn();
    const onCustomResolution = vi.fn();
    render(props({ onResolution, onCustomResolution, resolution: { width: 1600, height: 900 } }));
    click(button("Resolution"));
    expect(menuItem("1600 x 900").textContent).toContain("Current");
    expect(menuItem("Follow window size").textContent).not.toContain("Current");
    expect(menuItem("3840 x 2160")).toBeTruthy();
    expect(menuItem("1366 x 768")).toBeTruthy();
    click(menuItem("1920 x 1080"));
    expect(onResolution).toHaveBeenCalledWith({ width: 1920, height: 1080 });
    click(button("Resolution"));
    click(menuItem("Follow window size"));
    expect(onResolution).toHaveBeenLastCalledWith("follow");
    click(button("Resolution"));
    click(menuItem("Custom…"));
    expect(onCustomResolution).toHaveBeenCalledTimes(1);
  });

  it("says plainly that VNC resolution is the server's, with no choice to pick", () => {
    const onResolution = vi.fn();
    render(props({ protocol: "vnc", onResolution, desktopSize: { width: 1024, height: 768 } }));
    click(button("Resolution"));
    const note = menuItem("VNC resolution is decided by the server");
    expect(note.textContent).toContain("1024 x 768");
    click(note);
    expect(onResolution).not.toHaveBeenCalled();
    expect(document.body.textContent).not.toContain("1920 x 1080");
  });

  it("offers the touch mode only on touch devices", () => {
    const onTouchMode = vi.fn();
    const ui = render(props({ touch: false, onTouchMode }));
    click(button("More"));
    expect(document.body.textContent).not.toContain("Virtual trackpad");
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    ui.rerender(props({ touch: true, touchMode: "trackpad", onTouchMode }));
    click(button("More"));
    expect(menuItem("Virtual trackpad").textContent).toContain("Current");
    click(menuItem("Tap directly"));
    expect(onTouchMode).toHaveBeenCalledWith("direct");
  });
});

describe("RemoteToolbar fullscreen", () => {
  it("shows the fullscreen button only when possible and reports its state", () => {
    const onFullscreen = vi.fn();
    const ui = render(props({ canFullscreen: false, onFullscreen }));
    expect(toolbar().querySelector("[aria-label='全屏']")).toBeNull();
    ui.rerender(props({ canFullscreen: true, fullscreen: true, onFullscreen }));
    expect(button("Full screen").getAttribute("aria-pressed")).toBe("true");
    click(button("Full screen"));
    expect(onFullscreen).toHaveBeenCalledTimes(1);
  });
});
