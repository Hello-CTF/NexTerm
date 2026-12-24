import { useEffect } from "react";
import { WEB } from "../ipc/env";

// Keeps a secret out of pictures of the screen. Android blocks screenshots, recordings and the picture in the list of
// recent apps (window.wails, WailsJSBridge.java). iOS has no way to block a screenshot; there the app covers its window
// in the app switcher (build/ios/main.m). The desktop windows are not protected.

interface NativeHost {
  wails?: { setScreenProtect?: (on: boolean) => Promise<unknown> };
  webkit?: { messageHandlers?: { nextermScreenCover?: { postMessage: (on: boolean) => unknown } } };
}

function apply(on: boolean): void {
  if (WEB || typeof window === "undefined") return;
  const host = window as unknown as NativeHost;
  try {
    void host.wails?.setScreenProtect?.(on)?.catch(() => undefined);
    host.webkit?.messageHandlers?.nextermScreenCover?.postMessage(on);
  } catch {
    // The secret still has to be shown.
  }
}

/** A page that crashed could not take its protection back, so a new page starts without any. */
export function resetScreenProtect(): void {
  apply(false);
}

let holders = 0;

function release(): void {
  holders -= 1;
  if (holders === 0) apply(false);
}

/** Protects the screen while `active` is set and the component is mounted. */
export function useScreenProtect(active: boolean): void {
  useEffect(() => {
    if (!active) return;
    holders += 1;
    if (holders === 1) apply(true);
    return release;
  }, [active]);
}

// The native side outlives the page.
if (typeof window !== "undefined") window.addEventListener("pagehide", () => holders > 0 && apply(false));
