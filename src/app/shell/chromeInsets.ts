import { useEffect } from "react";

export function aiToastPlacement(
  width: number,
  overlaySidebars: boolean,
  rightDockOpen: boolean,
  rightWidth: number,
): "dock" | "left" | "overlay" | null {
  if (!rightDockOpen) return null;
  if (overlaySidebars) return "overlay";
  return width - rightWidth - 32 >= 200 ? "dock" : "left";
}

// The key toolbar can wrap into several rows on phones; toasts and overlays need its real height.
export function useKeysToolbarHeight(active: boolean, remountKey: string | undefined): void {
  useEffect(() => {
    const root = document.documentElement;
    if (!active || typeof ResizeObserver === "undefined") {
      root.style.removeProperty("--nx-keys-h");
      return;
    }
    const keys = document.querySelector<HTMLElement>(".nx-terminal-keys");
    if (!keys) return;
    const measure = () => {
      const height = Math.round(keys.getBoundingClientRect().height);
      if (height > 0) root.style.setProperty("--nx-keys-h", `${height}px`);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(keys);
    return () => {
      observer.disconnect();
      root.style.removeProperty("--nx-keys-h");
    };
  }, [active, remountKey]);
}

export function useAiToastInset(active: boolean): void {
  useEffect(() => {
    const root = document.documentElement;
    if (!active) {
      root.style.removeProperty("--nx-ai-toast-max");
      return;
    }
    const measure = () => {
      const input = document.querySelector(".nx-right-dock textarea");
      if (!input) return;
      const top = input.getBoundingClientRect().top;
      if (top <= 0) return;
      const stack = parseFloat(getComputedStyle(root).getPropertyValue("--nx-header-stack")) || 36;
      root.style.setProperty("--nx-ai-toast-max", `${Math.max(140, Math.round(top - 12 - stack - 8))}px`);
    };
    measure();
    const observer = typeof ResizeObserver !== "undefined" ? new ResizeObserver(measure) : null;
    const dock = document.querySelector(".nx-right-dock");
    const input = document.querySelector(".nx-right-dock textarea");
    if (dock) observer?.observe(dock);
    if (input) observer?.observe(input);
    window.addEventListener("resize", measure);
    window.visualViewport?.addEventListener("resize", measure);
    return () => {
      observer?.disconnect();
      window.removeEventListener("resize", measure);
      window.visualViewport?.removeEventListener("resize", measure);
      root.style.removeProperty("--nx-ai-toast-max");
    };
  }, [active]);
}

// The Android bridge pushes the window insets as "common:insets" {top, right, bottom, left, gestureLeft, gestureRight}
// in CSS px whenever they change (rotation, a foldable folding, the navigation mode switching). The system_insets
// command returns the first four on demand.
export const NATIVE_INSETS_EVENT = "common:insets";
// The iOS host reports safe-area changes as "common:safeArea" {top, bottom, left, right}. They can follow the resize of
// a fold or rotation, when an insets request sent on resize still answered the old values.
export const NATIVE_SAFE_AREA_EVENT = "common:safeArea";
// The bridge reports a hardware keyboard attaching or detaching as "common:hardwareKeyboard" {connected}.
export const NATIVE_HARDWARE_KEYBOARD_EVENT = "common:hardwareKeyboard";

export interface SystemInsets {
  top: number;
  right: number;
  bottom: number;
  left: number;
  gestureLeft: number;
  gestureRight: number;
}

const ZERO_INSETS: SystemInsets = { top: 0, right: 0, bottom: 0, left: 0, gestureLeft: 0, gestureRight: 0 };
let currentInsets: SystemInsets = ZERO_INSETS;

function payloadObject(payload: unknown): Record<string, unknown> | null {
  let value = payload;
  if (typeof value === "string") {
    try {
      value = JSON.parse(value) as unknown;
    } catch {
      return null;
    }
  }
  return value && typeof value === "object" ? (value as Record<string, unknown>) : null;
}

function insetValue(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) && value > 0 ? value : 0;
}

// parseSystemInsets reads an insets payload (an object or its JSON text); null when it carries no usable inset.
// system_insets does not know the gesture insets, so a payload without them keeps the previous ones.
export function parseSystemInsets(payload: unknown, previous: SystemInsets = ZERO_INSETS): SystemInsets | null {
  const value = payloadObject(payload);
  if (!value) return null;
  const keys = ["top", "right", "bottom", "left"] as const;
  if (!keys.some((key) => typeof value[key] === "number")) return null;
  return {
    top: insetValue(value.top),
    right: insetValue(value.right),
    bottom: insetValue(value.bottom),
    left: insetValue(value.left),
    gestureLeft: "gestureLeft" in value ? insetValue(value.gestureLeft) : previous.gestureLeft,
    gestureRight: "gestureRight" in value ? insetValue(value.gestureRight) : previous.gestureRight,
  };
}

// applySystemInsets writes the safe-area insets to the chrome's CSS variables and keeps the gesture insets for the
// edge swipes. A payload it cannot read leaves the previous values (or the env()/0 fallbacks) in place.
export function applySystemInsets(payload: unknown): boolean {
  const insets = parseSystemInsets(payload, currentInsets);
  if (!insets) return false;
  currentInsets = insets;
  const style = document.documentElement.style;
  style.setProperty("--nx-inset-top", `${insets.top}px`);
  style.setProperty("--nx-inset-right", `${insets.right}px`);
  style.setProperty("--nx-inset-bottom", `${insets.bottom}px`);
  style.setProperty("--nx-inset-left", `${insets.left}px`);
  style.setProperty("--nx-gesture-left", `${insets.gestureLeft}px`);
  style.setProperty("--nx-gesture-right", `${insets.gestureRight}px`);
  return true;
}

export function systemInsets(): SystemInsets {
  return currentInsets;
}

export function resetSystemInsetsForTest(): void {
  currentInsets = ZERO_INSETS;
  hardwareKeyboard = null;
}

let hardwareKeyboard: boolean | null = null;

// hardwareKeyboardAttached is what the bridge last reported; null where nothing reports it (iOS, a browser).
export function hardwareKeyboardAttached(): boolean | null {
  return hardwareKeyboard;
}

// applyHardwareKeyboard marks the root while a hardware keyboard is attached, so the chrome can drop touch-only aids.
export function applyHardwareKeyboard(payload: unknown): void {
  const value = payloadObject(payload);
  if (!value || typeof value.connected !== "boolean") return;
  hardwareKeyboard = value.connected;
  const root = document.documentElement;
  if (value.connected) root.dataset.nxHwKeyboard = "1";
  else delete root.dataset.nxHwKeyboard;
}
