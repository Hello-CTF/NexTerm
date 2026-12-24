import { useMemo, type ReactNode } from "react";
import {
  useUi,
  useHasSessions,
  useWorkspaceList,
  LEFT_WIDTH_RANGE,
  RIGHT_WIDTH_RANGE,
  type AppTab,
  type Workspace,
} from "../store";
import { ResizeHandle } from "../../ui/ResizeHandle";
import { Lazy } from "../../ui/LazyBoundary";
import { IconList } from "../../ui/icons";
import { PanelFallback } from "../../ui/PanelFallback";
import { AiConsole, AiSidebar, AssetTree, CredentialsSidebar, FileTree } from "../lazyPanels";
import { PaneGroup, PaneTabPanel, type PaneMoveTarget } from "../workspace/PaneGroup";
import { SplitView } from "../workspace/SplitView";
import { LeftDockToggleContext } from "../workspace/leftDockToggle";
import { workspaceLayoutTree } from "../paneLayout";
import { focusNeighbor, paneIdsInOrder, type FocusDirection } from "../splitTree";
import { WelcomePage, WorkspaceEmpty } from "../workspace/EmptyStates";
import { type OverlayDocks } from "./useOverlayDocks";
import { WorkspaceConnectionBar } from "./WorkspaceConnectionBar";
import { useLeftView } from "./leftView";
import { t as tr } from "../../i18n";

export interface WorkspaceBodyProps {
  ws: Workspace | null | undefined;
  visibleWorkspaces: Workspace[];
  activeTab: AppTab | null;
  activeSessionId: string | undefined;
  overlaySidebars: boolean;
  splitAllowed: boolean;
  // Show only the active pane of a split workspace (mobile shell and compact widths).
  singlePane: boolean;
  // The rail and header are hidden (landscape phone): pages without a tab strip offer the drawer button themselves.
  landscapeFull?: boolean;
  // Sync waits for a sign-in. The rail and the status bar say it, but a landscape phone hides both.
  syncSignIn?: boolean;
  docks: OverlayDocks;
  onNewTerminal: () => void;
  onLocalTerminal: () => void;
  onOpenPalette: () => void;
  onQuickConnect?: () => void;
  // home covers the workspace area (the mobile status wall) while it is not null; the docks stay usable beside or
  // over it. A shell with a home always passes it, null while closed, so the workspaces stay mounted underneath. While
  // covered, their terminals count as hidden: no backend output, no blinking cursor, and a refit when shown again.
  home?: ReactNode;
}

// WorkspaceBody is the row under the header: the left dock, the workspace panes and the right (AI) dock. In overlay
// layouts the docks float above the panes behind a tap-to-close backdrop.
export function WorkspaceBody({
  ws,
  visibleWorkspaces,
  activeTab,
  activeSessionId,
  overlaySidebars,
  splitAllowed,
  singlePane,
  landscapeFull = false,
  syncSignIn = false,
  docks,
  onNewTerminal,
  onLocalTerminal,
  onOpenPalette,
  onQuickConnect,
  home,
}: WorkspaceBodyProps) {
  const covered = home !== undefined && home !== null;
  const workspaces = useWorkspaceList();
  const hasSessions = useHasSessions();
  // The asset/credentials choice of a host workspace stays until the user picks the file tree again from the rail;
  // connecting, switching workspaces or working in the main area does not take it away.
  const leftView = useLeftView(ws);
  const leftWidth = useUi((s) => s.leftWidth);
  const setLeftWidth = useUi((s) => s.setLeftWidth);
  const rightWidth = useUi((s) => s.rightWidth);
  const setRightWidth = useUi((s) => s.setRightWidth);
  const accountEpoch = useUi((s) => s.accountEpoch);
  const aiAccountEpoch = useUi((s) => s.aiAccountEpoch);
  const splitPane = useUi((s) => s.splitPane);
  const closePane = useUi((s) => s.closePane);
  const moveTabToPane = useUi((s) => s.moveTabToPane);
  const splitPaneWithTab = useUi((s) => s.splitPaneWithTab);
  const setActivePane = useUi((s) => s.setActivePane);
  const setSplitRatio = useUi((s) => s.setSplitRatio);
  const { leftDockOpen, rightDockOpen, setLeftOpen, setOverlayDock } = docks;
  const leftDockToggle = useMemo(() => ({ open: leftDockOpen, toggle: () => setLeftOpen(!leftDockOpen) }), [leftDockOpen, setLeftOpen]);
  // Switching the left panel to one whose chunk is still loading suspends. The placeholder keeps the dock's width and
  // look, so the dock does not collapse and reopen, which would resize the terminals twice.
  const dockFallback = (
    <div className="h-full shrink-0 border-r border-neutral-800/60 bg-neutral-950" style={{ width: leftWidth }}>
      <PanelFallback />
    </div>
  );

  return (
    <div className="nx-workspace-body flex min-h-0 flex-1 bg-neutral-900">
      {overlaySidebars && (leftDockOpen || rightDockOpen) && (
        <button
          type="button"
          className="nx-dock-backdrop"
          aria-label={tr("Collapse sidebar")}
          onClick={() => setOverlayDock(null)}
        />
      )}
      {leftDockOpen && (
        <div className="nx-left-dock" role="navigation" aria-label={tr("Left sidebar")}>
          {leftView === "credentials" ? (
            <Lazy fallback={dockFallback}><CredentialsSidebar /></Lazy>
          ) : leftView === "files" && ws?.sessionId ? (
            <Lazy fallback={dockFallback}><FileTree key={ws.sessionId} sessionId={ws.sessionId} /></Lazy>
          ) : (
            // Keyed by account epoch: on account switch the tree remounts so template, runbook,
            // inventory discovery/watch, and bulk panels never show the previous account's state.
            <Lazy fallback={dockFallback}><AssetTree key={accountEpoch} /></Lazy>
          )}
          <ResizeHandle
            side="left"
            width={leftWidth}
            min={LEFT_WIDTH_RANGE.min}
            max={LEFT_WIDTH_RANGE.max}
            defaultWidth={LEFT_WIDTH_RANGE.default}
            onChange={setLeftWidth}
          />
        </div>
      )}

      <main id="nx-main" tabIndex={-1} className={`nx-workspace-main min-w-0 flex-1${workspaces.length > 0 || covered || landscapeFull ? " flex flex-col" : ""}`}>
        {landscapeFull && (covered || workspaces.length === 0 || visibleWorkspaces.length === 0 || ws?.kind === "ai") && (
          <div className="nx-landscape-menu">
            <button type="button" aria-expanded={leftDockOpen} onClick={() => setLeftOpen(true)}>
              <IconList size={16} />
              {tr("Menu")}
              {syncSignIn && <span className="text-amber-300">{tr("Not syncing · Sign in")}</span>}
            </button>
          </div>
        )}
        {home}
        <LeftDockToggleContext.Provider value={leftDockToggle}>
        <WorkspaceArea wrapped={home !== undefined} covered={covered}>
        {workspaces.length === 0 ? (
          hasSessions ? (
            <WorkspaceEmpty onNew={onNewTerminal} />
          ) : (
            <WelcomePage onLocal={onLocalTerminal} onQuickConnect={onQuickConnect} onPalette={onOpenPalette} />
          )
        ) : (
          <>
            <WorkspaceConnectionBar ws={ws} activeTab={activeTab} />
            <div className="min-h-0 flex-1">
              {visibleWorkspaces.length === 0 && (
                <div role="status" className="flex h-full items-center justify-center px-6 text-center text-sm text-neutral-500">
                  {tr("No open workspaces in the current project. Switching projects does not disconnect other workspaces.")}
                </div>
              )}
              {workspaces.map((w) => {
                const wsActive = w.id === ws?.id;
                const split = w.panes.length > 1;
                const tree = workspaceLayoutTree(w);
                const order = tree ? paneIdsInOrder(tree) : w.panes.map((p) => p.id);
                const cyclePane = (paneId: string, step: 1 | -1) => {
                  const index = order.indexOf(paneId);
                  const next = order[(index + step + order.length) % order.length];
                  if (next) setActivePane(next, w.id);
                };
                return (
                  <div
                    key={w.id}
                    id={`nx-ws-panel-${w.id}`}
                    className={wsActive ? "h-full min-h-0" : "hidden"}
                  >
                    {w.kind === "ai" ? (
                      // The assistants stay mounted while the workspace is hidden, like every workspace panel,
                      // so their runs keep applying events.
                      <Lazy><AiConsole key={aiAccountEpoch} visible={wsActive && !covered} /></Lazy>
                    ) : (
                    <SplitView
                      workspace={w}
                      singlePane={singlePane}
                      onRatio={(splitId, ratio) => setSplitRatio(splitId, ratio, w.id)}
                      onActivatePane={(paneId) => setActivePane(paneId, w.id)}
                      onTabDrop={(tabId, paneId, region) => {
                        if (region === "center") moveTabToPane(tabId, paneId);
                        else splitPaneWithTab(tabId, paneId, region, w.id);
                      }}
                      renderTab={(p, t, visible) => (
                        <PaneTabPanel
                          tab={t}
                          idPrefix={`${w.id}-${p.id}`}
                          workspaceId={w.id}
                          visible={wsActive && visible && !covered}
                        />
                      )}
                      renderPane={(p, view, stripRef) => (
                        <PaneGroup
                          pane={p}
                          idPrefix={`${w.id}-${p.id}`}
                          active={wsActive && view.focused}
                          stripRef={stripRef}
                          split={split}
                          singlePane={singlePane}
                          paneNumber={order.indexOf(p.id) + 1}
                          paneCount={order.length}
                          splitAllowed={splitAllowed}
                          moveTargets={tree ? paneMoveTargets(tree, p.id) : []}
                          onSplit={(direction) => splitPane(direction, p.id, w.id)}
                          onClosePane={() => closePane(p.id, w.id)}
                          onCyclePane={(step) => cyclePane(p.id, step)}
                          onActivate={() => setActivePane(p.id, w.id)}
                          onNewTerminal={onNewTerminal}
                          workspaceId={w.id}
                          leftOpen={leftDockOpen}
                          onToggleLeft={() => setLeftOpen(!leftDockOpen)}
                        />
                      )}
                    />
                    )}
                  </div>
                );
              })}
            </div>
          </>
        )}
        </WorkspaceArea>
        </LeftDockToggleContext.Provider>
      </main>

      <div className={`nx-right-dock ${rightDockOpen ? "" : "is-hidden"}`}>
        {rightDockOpen && (
          <ResizeHandle
            side="right"
            width={rightWidth}
            min={RIGHT_WIDTH_RANGE.min}
            max={RIGHT_WIDTH_RANGE.max}
            defaultWidth={RIGHT_WIDTH_RANGE.default}
            onChange={setRightWidth}
          />
        )}
        <Lazy>
          <AiSidebar
            key={aiAccountEpoch}
            sessionId={activeSessionId}
            tabId={activeTab?.kind === "terminal" ? activeTab.tabId : undefined}
          />
        </Lazy>
      </div>
    </div>
  );
}

// WorkspaceArea keeps the workspaces mounted under a home. Without one (wrapped false) it adds no element, so a shell
// without a home renders exactly as before; its element type never changes, so the panes never remount.
function WorkspaceArea({ wrapped, covered, children }: { wrapped: boolean; covered: boolean; children: ReactNode }) {
  if (!wrapped) return <>{children}</>;
  return <div className={covered ? "hidden" : "contents"} data-workspace-area="">{children}</div>;
}

const MOVE_DIRECTIONS: { direction: FocusDirection; label: string }[] = [
  { direction: "left", label: tr("Left pane") },
  { direction: "right", label: tr("Right pane") },
  { direction: "up", label: tr("Upper pane") },
  { direction: "down", label: tr("Lower pane") },
];

// paneMoveTargets lists the panes a tab can move to: the geometric neighbours of its pane.
function paneMoveTargets(tree: Parameters<typeof focusNeighbor>[0], paneId: string): PaneMoveTarget[] {
  const out: PaneMoveTarget[] = [];
  for (const { direction, label } of MOVE_DIRECTIONS) {
    const target = focusNeighbor(tree, paneId, direction);
    if (target && !out.some((entry) => entry.paneId === target)) out.push({ paneId: target, label });
  }
  return out;
}
