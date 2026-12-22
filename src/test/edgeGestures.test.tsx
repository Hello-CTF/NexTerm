/** @vitest-environment jsdom */

import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { mount, type MountedView } from "./features/reactTestUtils";
import { useEdgeGestures } from "../app/edgeGestures";
import { applySystemInsets, resetSystemInsetsForTest, systemInsets } from "../app/shell/chromeInsets";
import { handleAndroidBack } from "../app/androidBack";

const realMatchMedia = window.matchMedia;

beforeAll(() => {
  window.matchMedia = ((query: string) => ({
    matches: query === "(pointer: coarse)",
    media: query,
    addEventListener: () => {},
    removeEventListener: () => {},
  })) as unknown as typeof window.matchMedia;
});

afterAll(() => {
  window.matchMedia = realMatchMedia;
});

function fireTouch(type: "touchstart" | "touchmove" | "touchend" | "touchcancel", x: number, y: number, target?: Element): void {
  const event = new Event(type, { bubbles: true });
  const point = { clientX: x, clientY: y };
  Object.assign(event, { touches: [point], changedTouches: [point] });
  (target ?? window).dispatchEvent(event);
}

function swipe(fromX: number, fromY: number, toX: number, toY: number, target?: Element): void {
  fireTouch("touchstart", fromX, fromY, target);
  fireTouch("touchend", toX, toY, target);
}

function harness(overlayDock: "left" | "right" | null) {
  const handlers = {
    openLeft: vi.fn(),
    openRight: vi.fn(),
    closeOverlay: vi.fn(),
  };
  function Harness() {
    useEdgeGestures({ overlayDock, ...handlers });
    return null;
  }
  const view: MountedView = mount(createElement(Harness));
  return { handlers, view };
}

describe("edge swipe gestures", () => {
  let current: MountedView | null = null;
  afterEach(() => {
    current?.unmount();
    current = null;
  });

  it("right swipe from the left edge opens the left dock", () => {
    const { handlers, view } = harness(null);
    current = view;
    swipe(10, 200, 90, 205);
    expect(handlers.openLeft).toHaveBeenCalledTimes(1);
    expect(handlers.openRight).not.toHaveBeenCalled();
    expect(handlers.closeOverlay).not.toHaveBeenCalled();
  });

  it("left swipe from the right edge opens the AI dock", () => {
    const { handlers, view } = harness(null);
    current = view;
    swipe(window.innerWidth - 10, 200, window.innerWidth - 90, 205);
    expect(handlers.openRight).toHaveBeenCalledTimes(1);
    expect(handlers.openLeft).not.toHaveBeenCalled();
  });

  it("swipes starting away from the edges stay with the content", () => {
    const { handlers, view } = harness(null);
    current = view;
    swipe(200, 200, 320, 200);
    expect(handlers.openLeft).not.toHaveBeenCalled();
    expect(handlers.openRight).not.toHaveBeenCalled();
  });

  it("vertical-dominant drags are not treated as edge gestures", () => {
    const { handlers, view } = harness(null);
    current = view;
    swipe(5, 100, 60, 400);
    expect(handlers.openLeft).not.toHaveBeenCalled();
    expect(handlers.openRight).not.toHaveBeenCalled();
  });

  it("short swipes below the threshold are ignored", () => {
    const { handlers, view } = harness(null);
    current = view;
    swipe(10, 200, 30, 200);
    expect(handlers.openLeft).not.toHaveBeenCalled();
  });

  it("reverse swipe on the backdrop closes the open left overlay", () => {
    const backdrop = document.createElement("div");
    backdrop.className = "nx-dock-backdrop";
    document.body.appendChild(backdrop);
    const { handlers, view } = harness("left");
    current = view;
    swipe(400, 200, 280, 200, backdrop);
    expect(handlers.closeOverlay).toHaveBeenCalledTimes(1);
    expect(handlers.openLeft).not.toHaveBeenCalled();
    backdrop.remove();
  });

  it("reverse swipe on the backdrop closes the open right overlay", () => {
    const backdrop = document.createElement("div");
    backdrop.className = "nx-dock-backdrop";
    document.body.appendChild(backdrop);
    const { handlers, view } = harness("right");
    current = view;
    swipe(300, 200, 420, 200, backdrop);
    expect(handlers.closeOverlay).toHaveBeenCalledTimes(1);
    expect(handlers.openRight).not.toHaveBeenCalled();
    backdrop.remove();
  });

  it("reverse swipe starting in the content keeps the overlay open", () => {
    const { handlers, view } = harness("left");
    current = view;
    swipe(400, 200, 280, 200);
    expect(handlers.closeOverlay).not.toHaveBeenCalled();
  });

  it("forward swipe from the edge keeps the overlay open instead of closing it", () => {
    const { handlers, view } = harness("left");
    current = view;
    swipe(5, 200, 120, 200);
    expect(handlers.closeOverlay).not.toHaveBeenCalled();
    expect(handlers.openLeft).toHaveBeenCalledTimes(1);
  });

  describe("with system insets", () => {
    it("keeps the gesture insets when a payload does not carry them", () => {
      applySystemInsets({ top: 24, right: 0, bottom: 16, left: 0, gestureLeft: 30, gestureRight: 20 });
      applySystemInsets({ top: 10, right: 0, bottom: 0, left: 0 });
      expect(systemInsets()).toEqual({ top: 10, right: 0, bottom: 0, left: 0, gestureLeft: 30, gestureRight: 20 });
      applySystemInsets({ top: 10, gestureLeft: 0, gestureRight: 0 });
      expect(systemInsets()).toMatchObject({ gestureLeft: 0, gestureRight: 0 });
    });

    afterEach(() => resetSystemInsetsForTest());

    it("widens the edge zone past the system back-gesture strip", () => {
      applySystemInsets({ top: 24, right: 0, bottom: 16, left: 0, gestureLeft: 30, gestureRight: 30 });
      const { handlers, view } = harness(null);
      current = view;
      swipe(45, 200, 130, 205);
      expect(handlers.openLeft).toHaveBeenCalledTimes(1);
      swipe(window.innerWidth - 45, 200, window.innerWidth - 130, 205);
      expect(handlers.openRight).toHaveBeenCalledTimes(1);
      swipe(60, 200, 150, 205);
      expect(handlers.openLeft).toHaveBeenCalledTimes(1);
    });

    it("measures the edge zone from the landscape safe area", () => {
      applySystemInsets({ top: 0, right: 0, bottom: 0, left: 48, gestureLeft: 0, gestureRight: 0 });
      const { handlers, view } = harness(null);
      current = view;
      swipe(60, 200, 150, 205);
      expect(handlers.openLeft).toHaveBeenCalledTimes(1);
    });
  });

  describe("over content at the screen edge", () => {
    let content: HTMLElement;
    beforeEach(() => {
      content = document.createElement("div");
      document.body.append(content);
    });
    afterEach(() => {
      content.remove();
      vi.restoreAllMocks();
    });

    it("opens the drawer from content that stops its touches, like the terminal", () => {
      for (const type of ["touchstart", "touchmove", "touchend"]) content.addEventListener(type, (event) => event.stopPropagation());
      const { handlers, view } = harness(null);
      current = view;
      swipe(10, 200, 90, 205, content);
      expect(handlers.openLeft).toHaveBeenCalledTimes(1);
    });

    it("leaves a selection handle dragged from the edge alone", () => {
      content.className = "nx-touch-handle";
      const { handlers, view } = harness(null);
      current = view;
      swipe(10, 200, 90, 205, content);
      expect(handlers.openLeft).not.toHaveBeenCalled();
    });

    it("leaves a long press that extends a selection from the edge alone", () => {
      let clock = 1000;
      vi.spyOn(performance, "now").mockImplementation(() => clock);
      const { handlers, view } = harness(null);
      current = view;
      const drag = (heldMs: number) => {
        fireTouch("touchstart", 10, 200, content);
        clock += heldMs;
        fireTouch("touchmove", 60, 200, content);
        fireTouch("touchend", 90, 200, content);
      };
      drag(600);
      expect(handlers.openLeft).not.toHaveBeenCalled();
      drag(50);
      expect(handlers.openLeft).toHaveBeenCalledTimes(1);
    });
  });

  it("a cancelled edge touch does not open a drawer on the next touch end", () => {
    const { handlers, view } = harness(null);
    current = view;
    fireTouch("touchstart", 10, 200);
    fireTouch("touchcancel", 10, 200);
    fireTouch("touchend", 120, 205);
    expect(handlers.openLeft).not.toHaveBeenCalled();
  });

  it("Android back closes the open overlay drawer and declines when none is open", () => {
    const open = harness("left");
    current = open.view;
    expect(handleAndroidBack()).toBe(true);
    expect(open.handlers.closeOverlay).toHaveBeenCalledTimes(1);
    open.view.unmount();
    const closed = harness(null);
    current = closed.view;
    expect(handleAndroidBack()).toBe(false);
    expect(closed.handlers.closeOverlay).not.toHaveBeenCalled();
  });
});
