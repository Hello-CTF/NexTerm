import { useEffect, useRef } from "react";
import { isTouchShell } from "./shell/shellMode";
import { systemInsets } from "./shell/chromeInsets";
import { registerDockBackHandler } from "./androidBack";

const EDGE_PX = 20;
const SWIPE_MIN_PX = 32;
// A finger that rested this long before moving is a long press, which selects text in a terminal.
const SWIPE_START_MS = 450;

// edgeZoneLimits is how far from each screen edge a touch still starts a drawer swipe: EDGE_PX past the display
// cutout (landscape safe area) or the system back-gesture strip, whichever reaches further in, so the zone stays
// reachable where the system claims the outermost strip; both are 0 where the platform reports none.
export function edgeZoneLimits(width: number): { left: number; right: number } {
  const insets = systemInsets();
  const left = Math.max(insets.left, insets.gestureLeft) + EDGE_PX;
  const right = width - Math.max(insets.right, insets.gestureRight) - EDGE_PX;
  return { left, right };
}

interface EdgeGestureHandlers {
  overlayDock: "left" | "right" | null;
  // Opening a drawer by edge swipe is off while a remote desktop is on screen: the edges belong to the remote screen.
  openDisabled?: boolean;
  openLeft: () => void;
  openRight: () => void;
  closeOverlay: () => void;
}

// Recognize a sidebar-pull gesture only when the touch starts within 20pt of the left/right screen edge; other touches pass through to terminal and list scrolling;
// once the overlay is open, swipe back from the scrim/panel (or tap the scrim) to collapse. Touch screens only (coarse/mobile); desktop is unaffected.
export function useEdgeGestures(handlers: EdgeGestureHandlers): void {
  const ref = useRef(handlers);
  ref.current = handlers;
  useEffect(() => {
    if (!isTouchShell()) return;
    let startX = 0;
    let startY = 0;
    let startedAt = 0;
    let swiping = false;
    let edge: "left" | "right" | null = null;
    let startTarget: EventTarget | null = null;

    const reset = () => {
      edge = null;
      startTarget = null;
    };
    const onTouchStart = (e: TouchEvent) => {
      const t = e.touches[0];
      if (!t) return;
      startX = t.clientX;
      startY = t.clientY;
      startTarget = e.target;
      startedAt = performance.now();
      swiping = false;
      const zone = edgeZoneLimits(window.innerWidth);
      edge =
        ref.current.openDisabled || (e.target instanceof Element && e.target.closest(".nx-touch-handle"))
          ? null
          : startX <= zone.left ? "left" : startX >= zone.right ? "right" : null;
    };
    const onTouchMove = (e: TouchEvent) => {
      if (!edge) return;
      const t = e.touches[0];
      if (!t) return;
      const dx = t.clientX - startX;
      const dy = t.clientY - startY;
      if (!swiping && Math.hypot(dx, dy) > 8) {
        swiping = true;
        if (performance.now() - startedAt >= SWIPE_START_MS) {
          edge = null;
          return;
        }
      }
      // Intercept once the edge horizontal swipe is established, so xterm does not also treat it as text selection
      if (Math.abs(dx) > 8 && Math.abs(dx) > Math.abs(dy)) e.preventDefault();
    };
    const onTouchEnd = (e: TouchEvent) => {
      const t = e.changedTouches[0];
      const from = edge;
      const target = startTarget;
      edge = null;
      startTarget = null;
      if (!t) return;
      const dx = t.clientX - startX;
      const dy = t.clientY - startY;
      if (Math.abs(dx) < SWIPE_MIN_PX || Math.abs(dx) <= Math.abs(dy)) return;
      const { overlayDock, openLeft, openRight, closeOverlay } = ref.current;
      const inOverlayChrome =
        target instanceof Element &&
        target.closest(".nx-dock-backdrop, .nx-left-dock, .nx-right-dock") !== null;
      if (inOverlayChrome && overlayDock === "left" && dx < 0) closeOverlay();
      else if (inOverlayChrome && overlayDock === "right" && dx > 0) closeOverlay();
      else if (from === "left" && dx > 0) openLeft();
      else if (from === "right" && dx < 0) openRight();
    };
    // Capture phase: xterm stops the touches on its screen, and in landscape the terminal reaches the screen edge.
    window.addEventListener("touchstart", onTouchStart, { capture: true, passive: true });
    window.addEventListener("touchmove", onTouchMove, { capture: true, passive: false });
    window.addEventListener("touchend", onTouchEnd, { capture: true, passive: true });
    window.addEventListener("touchcancel", reset, { capture: true, passive: true });
    const offBack = registerDockBackHandler(() => {
      if (!ref.current.overlayDock) return false;
      ref.current.closeOverlay();
      return true;
    });
    return () => {
      offBack();
      window.removeEventListener("touchcancel", reset, true);
      window.removeEventListener("touchstart", onTouchStart, true);
      window.removeEventListener("touchmove", onTouchMove, true);
      window.removeEventListener("touchend", onTouchEnd, true);
    };
  }, []);
}
