/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { mount, type MountedView } from "./features/reactTestUtils";

const device = vi.hoisted(() => ({ mobileUserAgent: true }));

// platform.ts reads the mobile user agent once at load; the shell follows this flag instead.
vi.mock("../app/platform", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../app/platform")>();
  return { ...actual, isMobile: () => device.mobileUserAgent };
});

import { isAndroidDevice, isAppleKeyboardDevice, isIPhone, isMobileDevice, phoneScreenFor } from "../app/device";
import { isLandscapeFullScreen } from "../app/platform";
import { installPointerKind, pointerKindOf } from "../app/pointerKind";
import {
  isSinglePaneViewport,
  overlaySidebarsFor,
  phoneScreenAt,
  shellModeFor,
  singlePaneFor,
} from "../app/shell/shellMode";
import { useShellLayout } from "../app/shell/useShell";
import { useUi, type Workspace } from "../app/store";
import { SplitView } from "../app/workspace/SplitView";
import { workspaceViewport } from "../features/terminal/workspaceLayout";

const PIXEL_UA = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0 Mobile Safari/537.36";
const SMALL_PHONE_UA =
  "Mozilla/5.0 (Linux; Android 12; SM-A135F) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0 Mobile Safari/537.36";
const FOLD_UA = "Mozilla/5.0 (Linux; Android 14; SM-F946B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0 Mobile Safari/537.36";
// Galaxy Tab and other Android tablets drop the "Mobile" token.
const GALAXY_TAB_UA = "Mozilla/5.0 (Linux; Android 14; SM-X710) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0 Safari/537.36";
// The Android app's WebView on a Chromebook (ARC) and in Samsung DeX still reports Android.
const CHROMEBOOK_ARC_UA =
  "Mozilla/5.0 (Linux; Android 13; sdk_gphone64_x86_64; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/128.0 Safari/537.36";
const IPHONE_UA =
  "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1";
const IPAD_MAC_UA =
  "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15";
const CROS_BROWSER_UA = "Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0 Safari/537.36";

const realUserAgent = navigator.userAgent;
const realMatchMedia = window.matchMedia;
const realInnerWidth = window.innerWidth;
const realInnerHeight = window.innerHeight;

function stubUserAgent(userAgent: string): void {
  Object.defineProperty(navigator, "userAgent", { configurable: true, get: () => userAgent });
}

function stubWindow(width: number, height: number, coarse = true): void {
  window.matchMedia = ((query: string) => ({
    matches: coarse && query === "(pointer: coarse)",
    media: query,
    onchange: null,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  Object.defineProperty(window, "innerWidth", { configurable: true, value: width });
  Object.defineProperty(window, "innerHeight", { configurable: true, value: height });
}

// Pending animation frames, run by resize() the way a browser runs them after the resize event.
const frames = new Map<number, FrameRequestCallback>();

function runFrames(): void {
  for (const [id, callback] of [...frames]) {
    frames.delete(id);
    callback(0);
  }
}

function resize(width: number, height: number): void {
  act(() => {
    stubWindow(width, height);
    window.dispatchEvent(new Event("resize"));
  });
  act(() => runFrames());
}

beforeEach(() => {
  device.mobileUserAgent = true;
  stubUserAgent(PIXEL_UA);
});

afterEach(() => {
  stubUserAgent(realUserAgent);
  window.matchMedia = realMatchMedia;
  Object.defineProperty(window, "innerWidth", { configurable: true, value: realInnerWidth });
  Object.defineProperty(window, "innerHeight", { configurable: true, value: realInnerHeight });
});

describe("Android device classes", () => {
  it("treats phones, foldables, tablets without the Mobile token and the Android app on ChromeOS as mobile Android", () => {
    for (const userAgent of [PIXEL_UA, SMALL_PHONE_UA, FOLD_UA, GALAXY_TAB_UA, CHROMEBOOK_ARC_UA]) {
      const signals = { userAgent, platform: "Linux armv8l", maxTouchPoints: 5 };
      expect(isMobileDevice(signals)).toBe(true);
      expect(isAndroidDevice(signals)).toBe(true);
      expect(isAppleKeyboardDevice(signals)).toBe(false);
    }
    expect(isAndroidDevice({ userAgent: IPHONE_UA, platform: "iPhone", maxTouchPoints: 5 })).toBe(false);
    // ChromeOS's own browser is a desktop.
    expect(isMobileDevice({ userAgent: CROS_BROWSER_UA, platform: "Linux x86_64", maxTouchPoints: 10 })).toBe(false);
  });

  it("decides phone or tablet by the Android window, so split-screen, freeform windows and folds count", () => {
    const android = (windowWidth: number, windowHeight: number, screenWidth = 1280, screenHeight = 800) =>
      phoneScreenFor({ android: true, iphone: false, windowWidth, windowHeight, screenWidth, screenHeight });
    // Small and tall phones, and a foldable's cover screen, in either orientation.
    expect(android(360, 640, 360, 640)).toBe(true);
    expect(android(915, 412, 915, 412)).toBe(true);
    expect(android(344, 882, 344, 882)).toBe(true);
    expect(android(882, 344, 882, 344)).toBe(true);
    // The unfolded inner screen is near square; both orientations are a tablet.
    expect(android(673, 841, 673, 841)).toBe(false);
    expect(android(841, 673, 841, 673)).toBe(false);
    // A 600dp tablet and a full-screen 1280x800 tablet.
    expect(android(600, 960, 600, 960)).toBe(false);
    expect(android(1280, 800)).toBe(false);
    // Half of an unfolded screen in split-screen, a small freeform window on a tablet or Chromebook: a phone, even
    // though the screen behind them is a tablet's.
    expect(android(673, 415, 673, 841)).toBe(true);
    expect(android(500, 700)).toBe(true);
    // Half of a landscape tablet keeps the tablet layout.
    expect(android(640, 800)).toBe(false);
    // A window size the WebView has not reported yet falls back to the screen.
    expect(android(0, 0, 673, 841)).toBe(false);
    expect(android(0, 0, 0, 0)).toBe(true);
  });

  it("decides by the window on an iPhone, so iPhone Duo's displays and Split View halves count", () => {
    const iphone = (windowWidth: number, windowHeight: number, screenWidth = 669, screenHeight = 951) =>
      phoneScreenFor({ android: false, iphone: true, windowWidth, windowHeight, screenWidth, screenHeight });
    expect(isIPhone({ userAgent: IPHONE_UA })).toBe(true);
    expect(isIPhone({ userAgent: IPAD_MAC_UA })).toBe(false);
    expect(iphone(393, 852, 393, 852)).toBe(true);
    // The outer display, whatever screen is still reported, and the inner one while the outer is still reported.
    expect(iphone(466, 678)).toBe(true);
    expect(iphone(678, 466)).toBe(true);
    expect(iphone(669, 951, 466, 678)).toBe(false);
    expect(iphone(951, 669, 466, 678)).toBe(false);
    expect(iphone(469, 669)).toBe(true);
    expect(iphone(0, 0)).toBe(false);
  });

  it("keeps the screen-based rule on iPadOS unless the window alone is a tablet's", () => {
    const ipad = (windowWidth: number, windowHeight: number, screenWidth: number, screenHeight: number) =>
      phoneScreenFor({ android: false, iphone: false, windowWidth, windowHeight, screenWidth, screenHeight });
    // iPad Slide Over: a phone-wide window on a tablet screen stays a tablet; the compact rule gives it one pane.
    expect(ipad(375, 1000, 1024, 1366)).toBe(false);
    expect(ipad(507, 1024, 1024, 1366)).toBe(false);
    // A stale screen size does not turn a tablet-size window into a phone.
    expect(ipad(669, 951, 466, 678)).toBe(false);
    expect(ipad(393, 852, 393, 852)).toBe(true);
  });
});

describe("layouts per Android viewport", () => {
  function layoutAt(width: number, height: number) {
    stubWindow(width, height);
      const viewport = workspaceViewport(width, true, height);
    const landscapeFull = isLandscapeFullScreen();
    const overlay = overlaySidebarsFor(viewport.overlaySidebars, landscapeFull);
    const mode = shellModeFor(true, overlay);
    return {
      mode,
      overlay,
      landscapeFull,
      singlePane: singlePaneFor(mode, viewport.compact, phoneScreenAt(width, height)),
      splitAllowed: viewport.splitAllowed,
      keys: viewport.terminalKeys,
    };
  }

  it("gives phones one pane with overlay docks and the key bar, and landscape phones the fullscreen terminal", () => {
    expect(layoutAt(360, 640)).toEqual({
      mode: "mobile",
      overlay: true,
      landscapeFull: false,
      singlePane: true,
      splitAllowed: true,
      keys: true,
    });
    expect(layoutAt(412, 915)).toMatchObject({ overlay: true, landscapeFull: false, singlePane: true });
    expect(layoutAt(640, 360)).toMatchObject({ overlay: true, landscapeFull: true, singlePane: true, splitAllowed: false });
    // Wider than the 820px overlay line, but landscape fullscreen still floats the docks.
    expect(layoutAt(915, 412)).toMatchObject({ overlay: true, landscapeFull: true, singlePane: true, splitAllowed: false });
  });

  it("gives a foldable's cover screen the phone layout and its near-square inner screen split panes in both orientations", () => {
    expect(layoutAt(344, 882)).toMatchObject({ overlay: true, landscapeFull: false, singlePane: true });
    expect(layoutAt(882, 344)).toMatchObject({ overlay: true, landscapeFull: true, singlePane: true });
    expect(layoutAt(673, 841)).toEqual({
      mode: "mobile",
      overlay: true,
      landscapeFull: false,
      singlePane: false,
      splitAllowed: true,
      keys: true,
    });
    expect(layoutAt(841, 673)).toEqual({
      mode: "mobile",
      overlay: false,
      landscapeFull: false,
      singlePane: false,
      splitAllowed: true,
      keys: true,
    });
  });

  it("gives half of an unfolded screen in split-screen one pane", () => {
    // Top/bottom halves of the portrait inner screen are short landscape windows.
    expect(layoutAt(673, 415)).toMatchObject({ overlay: true, landscapeFull: true, singlePane: true, splitAllowed: false });
    // Side-by-side halves of the landscape inner screen are narrow and compact.
    expect(layoutAt(418, 673)).toMatchObject({ overlay: true, landscapeFull: false, singlePane: true });
  });

  it("keeps tablets in split panes, docking beside them above 820px", () => {
    expect(layoutAt(800, 1280)).toMatchObject({ overlay: true, singlePane: false, landscapeFull: false });
    expect(layoutAt(1280, 800)).toMatchObject({ overlay: false, singlePane: false, landscapeFull: false });
  });

  it("follows the window for the non-React single-pane rule", () => {
    stubWindow(344, 882);
    expect(isSinglePaneViewport()).toBe(true);
    stubWindow(673, 841);
    expect(isSinglePaneViewport()).toBe(false);
  });
});

describe("folding and unfolding with a split workspace open", () => {
  const workspace: Workspace = {
    id: "ws",
    kind: "session",
    title: "prod",
    panes: [
      { id: "left", tabs: [{ id: "tab-a", kind: "terminal", title: "a", closable: true }], activeTabId: "tab-a" },
      {
        id: "right",
        tabs: [
          { id: "tab-b", kind: "terminal", title: "b", closable: true },
          { id: "tab-c", kind: "terminal", title: "c", closable: true },
        ],
        activeTabId: "tab-c",
      },
    ] as Workspace["panes"],
    activePaneId: "right",
    layoutTree: {
      type: "split",
      id: "root",
      dir: "row",
      ratio: 0.5,
      a: { type: "leaf", id: "leaf-left", paneId: "left" },
      b: { type: "leaf", id: "leaf-right", paneId: "right" },
    },
    closable: true,
  };

  function Workspaces() {
    const layout = useShellLayout();
    const current = useUi((state) => state.workspaces[0]);
    return createElement(
      "div",
      { "data-phone": String(layout.phoneScreen) },
      createElement(SplitView, {
        workspace: current,
        singlePane: singlePaneFor(layout.mode, layout.viewport.compact, layout.phoneScreen),
        onRatio: () => {},
        onActivatePane: () => {},
        renderPane: (pane) => createElement("div", { "data-pane": pane.id }, pane.id),
        renderTab: (_pane, tab) => createElement("div", { "data-tab": tab.id }, tab.id),
      }),
    );
  }

  let view: MountedView | null = null;

  beforeEach(() => {
    frames.clear();
    let nextFrame = 0;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      nextFrame += 1;
      frames.set(nextFrame, cb);
      return nextFrame;
    });
    vi.stubGlobal("cancelAnimationFrame", (id: number) => frames.delete(id));
    stubUserAgent(FOLD_UA);
    useUi.setState({ workspaces: [structuredClone(workspace)], activeWorkspaceId: "ws", zoomedPanes: {} });
  });

  afterEach(() => {
    view?.unmount();
    view = null;
    vi.unstubAllGlobals();
  });

  const shownPanes = () =>
    [...view!.container.querySelectorAll<HTMLElement>("[data-pane-id]")]
      .filter((element) => !element.classList.contains("hidden"))
      .map((element) => element.dataset.paneId);
  const visibleTabs = () =>
    [...view!.container.querySelectorAll<HTMLElement>("[data-tab-content]")]
      .filter((element) => !element.classList.contains("hidden"))
      .map((element) => element.dataset.tabContent);

  it.each([
    { name: "an Android foldable", userAgent: FOLD_UA, cover: [344, 882], inner: [[673, 841], [841, 673]] },
    { name: "iPhone Duo", userAgent: IPHONE_UA, cover: [466, 678], inner: [[951, 669], [669, 951]] },
  ] as const)("shows one pane on the cover screen of $name and both on its inner screen, keeping panes, tab and content", ({ userAgent, cover, inner }) => {
    stubUserAgent(userAgent);
    stubWindow(cover[0], cover[1]);
    view = mount(createElement(Workspaces));
    act(() => runFrames());
    expect(shownPanes()).toEqual(["right"]);
    expect(visibleTabs()).toEqual(["tab-c"]);
    const terminalNode = view.container.querySelector('[data-tab="tab-a"]');
    expect(terminalNode).not.toBeNull();

    for (const [width, height] of inner) {
      resize(width, height);
      expect(shownPanes()).toEqual(["left", "right"]);
      expect(visibleTabs()).toEqual(["tab-a", "tab-c"]);
    }

    resize(cover[0], cover[1]);
    expect(shownPanes()).toEqual(["right"]);
    expect(visibleTabs()).toEqual(["tab-c"]);

    // Only the presentation changed: the store still holds both panes, the focus and each pane's tab, and tab content
    // kept its DOM node (a terminal keeps its connection).
    expect(useUi.getState().workspaces[0]).toEqual(workspace);
    expect(view.container.querySelector('[data-tab="tab-a"]')).toBe(terminalNode);
  });
});


describe("pointer kind", () => {
  function pointer(type: string, pointerType: string): Event {
    return Object.assign(new Event(type, { bubbles: true }), { pointerType });
  }

  it("marks a mouse or trackpad from its movement and a touch from its press, and clears on release", () => {
    const root = document.documentElement;
    const stop = installPointerKind();
    const stopAgain = installPointerKind();
    expect(root.dataset.nxPointer).toBeUndefined();
    window.dispatchEvent(pointer("pointermove", "mouse"));
    expect(root.dataset.nxPointer).toBe("mouse");
    window.dispatchEvent(pointer("pointerdown", "touch"));
    expect(root.dataset.nxPointer).toBe("touch");
    // Touch movement does not mark a mouse.
    window.dispatchEvent(pointer("pointermove", "touch"));
    expect(root.dataset.nxPointer).toBe("touch");
    window.dispatchEvent(pointer("pointerdown", "pen"));
    expect(root.dataset.nxPointer).toBe("pen");
    stop();
    window.dispatchEvent(pointer("pointermove", "mouse"));
    expect(root.dataset.nxPointer).toBe("mouse");
    stopAgain();
    expect(root.dataset.nxPointer).toBeUndefined();
    window.dispatchEvent(pointer("pointermove", "mouse"));
    expect(root.dataset.nxPointer).toBeUndefined();
  });

  it("ignores unknown pointer types", () => {
    expect(pointerKindOf("mouse")).toBe("mouse");
    expect(pointerKindOf("")).toBeNull();
    expect(pointerKindOf("gamepad")).toBeNull();
  });
});
