import { useEffect } from "react";
import {
  useUi,
  cycleActiveWorkspace,
  cycleActiveTab,
  focusActivePane,
  requestCloseTab,
  restoreClosedTab,
} from "../store";
import { keybindingRepeats, matchAppKeybinding, matchKeybinding } from "../keybindings";
import { resetTerminalFontSize, stepTerminalFontSize } from "../preferences";
import { toggleShortcutsOverlay } from "./ShortcutsOverlay";
import { hideMobileHome } from "./mobileHome";
import { isKeyboardCaptured } from "../inputCapture";
import { requestAppLock } from "../appLock";

export interface AppKeybindingHandlers {
  leftDockOpen: boolean;
  rightDockOpen: boolean;
  activeTabId: string | null;
  setLeftOpen: (open: boolean) => void;
  setRightOpen: (open: boolean) => void;
  openLocalTerminal: () => Promise<void>;
  openNewTerminal: () => Promise<void>;
  lockVault: () => Promise<void>;
  openCommandPalette: () => void;
  openQuickConnect: () => void;
  openSettings: () => void;
}

// The AI panel may mount only after the dock opens, so retry for a few frames before giving up.
function focusAiInput(attempt = 0, selector = "aside textarea.nx-textarea"): void {
  const input = document.querySelector<HTMLTextAreaElement>(selector);
  if (input) {
    input.focus();
    return;
  }
  if (attempt < 10) window.requestAnimationFrame(() => focusAiInput(attempt + 1, selector));
}

function aiWorkspaceActive(): boolean {
  const state = useUi.getState();
  return state.workspaces.find((workspace) => workspace.id === state.activeWorkspaceId)?.kind === "ai";
}

// useAppKeybindings handles the app-level rebindable shortcuts on window keydown.
export function useAppKeybindings({
  leftDockOpen,
  rightDockOpen,
  activeTabId,
  setLeftOpen,
  setRightOpen,
  openLocalTerminal,
  openNewTerminal,
  lockVault,
  openCommandPalette,
  openQuickConnect,
  openSettings,
}: AppKeybindingHandlers): void {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      // A focused remote desktop owns every key; its release chord is handled by the pane, not here.
      if (isKeyboardCaptured()) return;
      // A terminal that released the chord to its program (alternate screen) and sent bytes for it has consumed it.
      if (e.defaultPrevented && e.target instanceof Element && e.target.closest(".xterm")) return;
      const hit = matchAppKeybinding(e);
      if (!hit) {
        // The cheat sheet is not withheld from terminals or editors: a chord they already handled stays theirs.
        if (!e.defaultPrevented && !e.repeat && matchKeybinding(e, "showShortcuts")) {
          e.preventDefault();
          toggleShortcutsOverlay();
        }
        return;
      }
      // Only navigation repeats while held; the same rule applies when a terminal has focus (terminalInput).
      if (e.repeat && !keybindingRepeats(hit.action)) {
        e.preventDefault();
        return;
      }
      switch (hit.action) {
        case "restoreClosedTab":
          e.preventDefault();
          void restoreClosedTab();
          return;
        case "commandPalette":
          e.preventDefault();
          openCommandPalette();
          return;
        case "quickConnect":
          e.preventDefault();
          openQuickConnect();
          return;
        case "openSettings":
          e.preventDefault();
          openSettings();
          return;
        case "focusAiInput":
          e.preventDefault();
          // In the AI workspace the sidebar stays closed and the selected assistant's composer is the input.
          if (aiWorkspaceActive()) {
            focusAiInput(0, "[data-ai-console] textarea.nx-textarea");
            return;
          }
          if (!rightDockOpen) setRightOpen(true);
          focusAiInput();
          return;
        case "toggleSidebar":
          e.preventDefault();
          setLeftOpen(!leftDockOpen);
          return;
        case "toggleAiSidebar":
          e.preventDefault();
          if (aiWorkspaceActive()) return;
          setRightOpen(!rightDockOpen);
          return;
        case "newTerminal":
          e.preventDefault();
          void openNewTerminal();
          return;
        case "nextWorkspace":
          if (cycleActiveWorkspace(1)) e.preventDefault();
          return;
        case "previousWorkspace":
          if (cycleActiveWorkspace(-1)) e.preventDefault();
          return;
        case "nextTab":
          if (cycleActiveTab(1)) e.preventDefault();
          return;
        case "previousTab":
          if (cycleActiveTab(-1)) e.preventDefault();
          return;
        case "focusPaneLeft":
          if (focusActivePane("left")) e.preventDefault();
          return;
        case "focusPaneRight":
          if (focusActivePane("right")) e.preventDefault();
          return;
        case "focusPaneUp":
          if (focusActivePane("up")) e.preventDefault();
          return;
        case "focusPaneDown":
          if (focusActivePane("down")) e.preventDefault();
          return;
        case "splitRight":
        case "splitDown": {
          e.preventDefault();
          const cur = useUi.getState();
          const id = cur.activeWorkspaceId;
          if (!id || !cur.workspaces.some((w) => w.id === id && w.kind !== "ai")) return;
          cur.splitPane(hit.action === "splitRight" ? "right" : "down", undefined, id);
          return;
        }
        case "closePane": {
          const cur = useUi.getState();
          const target = cur.workspaces.find((w) => w.id === cur.activeWorkspaceId);
          if (!target || target.kind === "ai" || target.panes.length < 2) return;
          e.preventDefault();
          cur.closePane(target.activePaneId, target.id);
          return;
        }
        case "closeTab":
          if (!activeTabId) return;
          e.preventDefault();
          void requestCloseTab(activeTabId, { viaShortcut: true });
          return;
        case "terminalFontIncrease":
        case "terminalFontDecrease":
          e.preventDefault();
          stepTerminalFontSize(hit.action === "terminalFontIncrease" ? 1 : -1);
          return;
        case "terminalFontReset":
          e.preventDefault();
          resetTerminalFontSize();
          return;
        case "toggleZoomPane":
          if (!aiWorkspaceActive() && useUi.getState().toggleZoomPane()) e.preventDefault();
          return;
        case "equalizeSplits":
          if (!aiWorkspaceActive() && useUi.getState().equalizeSplits()) e.preventDefault();
          return;
        case "lockVault": {
          e.preventDefault();
          void lockVault();
          return;
        }
        case "lockApp":
          e.preventDefault();
          void requestAppLock();
          return;
        case "switchTab": {
          if (hit.digit === null) return;
          const st = useUi.getState();
          const current = st.workspaces.find((w) => w.id === st.activeWorkspaceId);
          const currentPane =
            current?.panes.find((p) => p.id === current.activePaneId) ?? current?.panes[0];
          const target = currentPane?.tabs[hit.digit - 1];
          if (!target) return;
          e.preventDefault();
          hideMobileHome();
          st.setActiveTab(target.id);
          return;
        }
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [
    leftDockOpen,
    rightDockOpen,
    activeTabId,
    setLeftOpen,
    setRightOpen,
    openLocalTerminal,
    openNewTerminal,
    lockVault,
    openCommandPalette,
    openQuickConnect,
    openSettings,
  ]);
}
