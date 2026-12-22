import { topOverlayElement } from "../ui/DialogHost";
import { useUi } from "./store";
import { hideMobileHome, isMobileHomeOpen } from "./shell/mobileHome";

// The Android activity asks the page before it handles the system back gesture or button:
// window.__nexterm.back() returning true means the page closed something and the app stays where it is.

type BackHandler = () => boolean;

// Sidebar drawers register here while one is open over the content; the newest registration is asked first.
const dockHandlers: BackHandler[] = [];

export function registerDockBackHandler(handler: BackHandler): () => void {
  dockHandlers.push(handler);
  return () => {
    const index = dockHandlers.lastIndexOf(handler);
    if (index >= 0) dockHandlers.splice(index, 1);
  };
}

function pressEscape(target: Element): void {
  target.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", code: "Escape", bubbles: true, cancelable: true }));
}

// The top overlay (dialog, modal, context menu sheet) closes the way Escape closes it, so each keeps its own rules
// (a busy dialog that ignores Escape also ignores back, and the app stays put rather than leaving under it).
function closeTopOverlay(): boolean {
  const root = topOverlayElement();
  if (!root) return false;
  const active = document.activeElement;
  pressEscape(active instanceof Element && root.contains(active) ? active : root);
  return true;
}

function closeDock(): boolean {
  for (let index = dockHandlers.length - 1; index >= 0; index -= 1) {
    if (dockHandlers[index]()) return true;
  }
  return false;
}

// The home covers the workspaces; back returns to them only when there is a tab to return to.
function closeHome(): boolean {
  if (!isMobileHomeOpen()) return false;
  const hasTab = useUi.getState().workspaces.some((workspace) => workspace.panes.some((pane) => pane.tabs.length > 0));
  if (!hasTab) return false;
  hideMobileHome();
  return true;
}

// Terminal copy mode exits on Escape from the focused terminal.
function exitCopyMode(): boolean {
  const active = document.activeElement;
  if (!(active instanceof Element)) return false;
  const terminal = active.closest(".xterm");
  if (!terminal) return false;
  // The copy mode overlay sits beside the terminal's host; stop before reaching a box that holds another terminal.
  for (let box = terminal.parentElement; box && box.querySelectorAll(".xterm").length === 1; box = box.parentElement) {
    if (!box.querySelector('[data-testid="copy-mode"]')) continue;
    pressEscape(active);
    return true;
  }
  return false;
}

export function handleAndroidBack(): boolean {
  return closeTopOverlay() || closeDock() || closeHome() || exitCopyMode();
}

export function isAndroidUserAgent(userAgent: string): boolean {
  return /Android/i.test(userAgent);
}

type NexTermGlobal = { back?: () => boolean } & Record<string, unknown>;

export function installAndroidBack(userAgent: string = typeof navigator === "undefined" ? "" : navigator.userAgent): void {
  if (typeof window === "undefined" || !isAndroidUserAgent(userAgent)) return;
  const host = window as unknown as { __nexterm?: NexTermGlobal };
  const existing = host.__nexterm && typeof host.__nexterm === "object" ? host.__nexterm : {};
  existing.back = () => {
    try {
      return handleAndroidBack();
    } catch {
      return false;
    }
  };
  host.__nexterm = existing;
}
