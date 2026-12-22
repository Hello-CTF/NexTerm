import { useCallback, useEffect, useRef, useState } from "react";
import { useUi } from "../store";
import { useEdgeGestures } from "../edgeGestures";
import { isMobileShell } from "./shellMode";

// Beside both docked sidebars a phone or tablet keeps at least this much width for the workspace (about 45 terminal
// columns); below it only one sidebar is docked at a time.
const DOCKED_WORKSPACE_MIN_PX = 360;
const RAIL_WIDTH_PX = 48;

export type OverlayDock = "left" | "right" | null;

export interface OverlayDocks {
  overlayDock: OverlayDock;
  setOverlayDock: (dock: OverlayDock) => void;
  leftDockOpen: boolean;
  rightDockOpen: boolean;
  setLeftOpen: (open: boolean) => void;
  setRightOpen: (open: boolean) => void;
}

// useOverlayDocks resolves which sidebar is shown. Docked layouts follow the persisted leftOpen/rightOpen;
// overlay layouts show at most one drawer, tracked per session in overlayDock.
export function useOverlayDocks(overlaySidebars: boolean): OverlayDocks {
  const leftOpen = useUi((s) => s.leftOpen);
  const setLeftOpenStore = useUi((s) => s.setLeftOpen);
  const rightOpen = useUi((s) => s.rightOpen);
  const setRightOpenStore = useUi((s) => s.setRightOpen);
  const connectFocusRevision = useUi((s) => s.connectFocusRevision);
  const [overlayDock, setOverlayDock] = useState<OverlayDock>(null);
  // The AI workspace is the assistants' own page: the sidebar is not shown there (its chats would be a second view of
  // the same assistants' kind of content), whatever the stored rightOpen says.
  const aiWorkspaceActive = useUi((s) => s.workspaces.find((item) => item.id === s.activeWorkspaceId)?.kind === "ai");
  // An unfolded phone or small tablet is wide enough to dock one sidebar, but two leave the terminal a sliver. Only the
  // one opened last shows then; the stored leftOpen/rightOpen are kept, so the other returns when it closes. The app
  // re-renders on every viewport change, so the width is read here.
  const lastDocked = useUi((s) => s.lastDocked);
  // Asking for assets or credentials outside the shell (the credentials page's button) only writes the store. The first
  // run only sees the stored state, which is no request.
  const leftMode = useUi((s) => s.leftMode);
  const leftOverride = useUi((s) => s.leftOverride);
  const shownPanel = useRef({ leftMode, leftOverride });
  useEffect(() => {
    const previous = shownPanel.current;
    shownPanel.current = { leftMode, leftOverride };
    if (previous.leftMode !== leftMode || (leftOverride && previous.leftOverride !== leftOverride)) useUi.setState({ lastDocked: "left" });
  }, [leftMode, leftOverride]);
  const leftWidth = useUi((s) => s.leftWidth);
  const rightWidth = useUi((s) => s.rightWidth);
  const oneDockOnly =
    !overlaySidebars && isMobileShell() &&
    window.innerWidth - RAIL_WIDTH_PX - leftWidth - rightWidth < DOCKED_WORKSPACE_MIN_PX;
  const bothOpen = leftOpen && rightOpen && !aiWorkspaceActive;
  const hiddenDock = oneDockOnly && bothOpen ? (lastDocked === "left" ? "right" : "left") : null;
  const leftDockOpen = overlaySidebars ? overlayDock === "left" && leftOpen : leftOpen && hiddenDock !== "left";
  const rightDockOpen = aiWorkspaceActive
    ? false
    : overlaySidebars ? overlayDock === "right" && rightOpen : rightOpen && hiddenDock !== "right";

  // Closing a drawer hides it for now; the stored choice is about the docked sidebar, which returns on a wider window
  // (an unfolded phone).
  const setLeftOpen = useCallback(
    (open: boolean) => {
      if (open || !overlaySidebars) setLeftOpenStore(open);
      setOverlayDock(overlaySidebars && open ? "left" : null);
    },
    [setLeftOpenStore, overlaySidebars],
  );
  const setRightOpen = useCallback(
    (open: boolean) => {
      if (open || !overlaySidebars) setRightOpenStore(open);
      setOverlayDock(overlaySidebars && open ? "right" : null);
    },
    [setRightOpenStore, overlaySidebars],
  );

  useEffect(() => {
    if (!overlaySidebars) return;
    setOverlayDock(null);
  }, [connectFocusRevision, overlaySidebars]);

  const remoteActive = useUi((s) => {
    const workspace = s.workspaces.find((item) => item.id === s.activeWorkspaceId);
    const pane = workspace?.panes.find((item) => item.id === workspace.activePaneId);
    return pane?.tabs.find((tab) => tab.id === pane.activeTabId)?.kind === "remote";
  });
  useEdgeGestures({
    overlayDock,
    openDisabled: remoteActive,
    openLeft: () => setLeftOpen(true),
    openRight: () => setRightOpen(true),
    closeOverlay: () => setOverlayDock(null),
  });

  return {
    overlayDock,
    setOverlayDock,
    leftDockOpen,
    rightDockOpen,
    setLeftOpen,
    setRightOpen,
  };
}

// useMobileTerminalDockCollapse: on phones, entering a terminal tab auto-collapses the overlay sidebar and switching back
// to a non-terminal tab restores it. Only the session-level overlayDock is touched: leftOpen/rightOpen are user-persisted
// and synced across devices; writing them would lose preferences and propagate to the other end.
export function useMobileTerminalDockCollapse(
  docks: Pick<OverlayDocks, "overlayDock" | "setOverlayDock">,
  overlaySidebars: boolean,
  activeTabKind: string | null,
): void {
  const { overlayDock, setOverlayDock } = docks;
  const rememberedOverlayDock = useRef<OverlayDock>(null);
  const prevActiveKind = useRef<string | null>(null);
  const connectFocusRevision = useUi((s) => s.connectFocusRevision);
  const prevConnectFocusRevision = useRef(connectFocusRevision);
  const isTerminalPaneKind = activeTabKind === "terminal" || activeTabKind === "remote";
  useEffect(() => {
    if (!overlaySidebars) return;
    const prev = prevActiveKind.current;
    prevActiveKind.current = activeTabKind;
    if (prevConnectFocusRevision.current !== connectFocusRevision) {
      // Opening a host shows its workspace, which may have no terminal yet: never bring a drawer back over it.
      prevConnectFocusRevision.current = connectFocusRevision;
      rememberedOverlayDock.current = null;
      return;
    }
    if (activeTabKind === prev) return;
    if (isTerminalPaneKind) {
      rememberedOverlayDock.current = overlayDock;
      if (overlayDock) setOverlayDock(null);
    } else if (rememberedOverlayDock.current) {
      const mem = rememberedOverlayDock.current;
      rememberedOverlayDock.current = null;
      setOverlayDock(mem);
    }
  }, [activeTabKind, connectFocusRevision, isTerminalPaneKind, overlaySidebars, overlayDock, setOverlayDock]);
}
