import { useEffect, useState, type DragEvent, type KeyboardEvent, type MouseEvent } from "react";
import {
  focusedWorkspaces,
  projectFocusLabel,
  type ProjectFocus,
  type ProjectInventory,
} from "./projectFocus";
import {
  closeWorkspaces,
  reconnectWorkspaceConnection,
  sessionStatusText,
  useUi,
  workspaceConnectionState,
  workspaceNeedsReconnect,
  type Workspace,
} from "./store";
import { useWorkspaceAttention } from "./sessionAwarenessStore";
import { TabAttentionBadge } from "./workspace/tabStrip";
import { createDragSession, useDragSession } from "./workspace/tabDrag";
import { useShowWorkspaceTabBar } from "./preferences";
import { ContextMenu, type ContextMenuState, type MenuItem } from "../ui/ContextMenu";
import type { AssetGroup } from "../ipc/commands";
import { IconChevronLeft, IconChevronRight, IconClose, IconDatabase, IconLayers, IconRefresh, IconSettings, IconSparkles, assetIcon } from "../ui/icons";
import { canSaveLayoutTemplate } from "./layoutTemplates";
import { saveWorkspaceAsLayoutTemplate } from "./layoutTemplateOpen";
import { connectionModeMenu, deviceIdOfWorkspace, useDevicePathNote } from "../features/fleet/devicePath";
import { helperComponentMenuItem } from "../features/terminal/helperMenu";
import { isTouchShell } from "./shell";
import { t } from "../i18n";

const WORKSPACE_DRAG_MIME = "application/x-nexterm-workspace";

function workspaceIcon(workspace: Workspace) {
  if (workspace.kind === "db") return workspace.dbKind === "redis" ? IconLayers : IconDatabase;
  if (workspace.kind === "tools") return IconSettings;
  if (workspace.kind === "ai") return IconSparkles;
  return assetIcon(workspace.assetKind ?? "ssh");
}

// closeWorkspaceBatch closes the targets after one confirmation, the active workspace last like "Close all workspaces", so
// focus does not step through workspaces that are about to close.
function closeWorkspaceBatch(targets: Workspace[]): Promise<void> {
  const activeId = useUi.getState().activeWorkspaceId;
  const ids = targets.map((item) => item.id);
  return closeWorkspaces([...ids.filter((id) => id !== activeId), ...ids.filter((id) => id === activeId)]);
}

interface WorkspaceStripTabProps {
  workspace: Workspace;
  visibleWorkspaces: Workspace[];
  selected: boolean;
  draggable: boolean;
  dropEdge: "before" | "after" | null;
  dragging: boolean;
  onReorder?: (dragId: string, overId: string, before: boolean) => void;
  onClick: () => void;
  onKeyDown: (event: KeyboardEvent<HTMLButtonElement>) => void;
  onDragStart: (event: DragEvent<HTMLButtonElement>) => void;
  onDragEnd: () => void;
  onDragOver: (event: DragEvent<HTMLButtonElement>) => void;
  onDragLeave: () => void;
  onDrop: (event: DragEvent<HTMLButtonElement>) => void;
}

function WorkspaceStripTab({
  workspace,
  visibleWorkspaces,
  selected,
  draggable,
  dropEdge,
  dragging,
  onReorder,
  ...handlers
}: WorkspaceStripTabProps) {
  const Icon = workspaceIcon(workspace);
  const status = useUi((state) => workspaceConnectionState(workspace, state.sessions));
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const allTabs = workspace.panes.flatMap((pane) => pane.tabs);
  const tabCount = allTabs.length;
  const terminalTabIds = allTabs.flatMap((tab) => (tab.kind === "terminal" && !tab.exited && tab.tabId ? [tab.tabId] : []));
  const attention = useWorkspaceAttention(terminalTabIds);
  const pathDeviceId = deviceIdOfWorkspace(workspace);
  const pathNote = useDevicePathNote(workspace);
  const statusLabel = status ? sessionStatusText(status) : null;
  const needsReconnect = workspaceNeedsReconnect(status);
  const workspaceIndex = visibleWorkspaces.findIndex((candidate) => candidate.id === workspace.id);
  const closableLeft = visibleWorkspaces.slice(0, Math.max(0, workspaceIndex)).filter((candidate) => candidate.closable);
  const closableRight = workspaceIndex < 0 ? [] : visibleWorkspaces.slice(workspaceIndex + 1).filter((candidate) => candidate.closable);
  const onContextMenu = (event: MouseEvent<HTMLButtonElement>) => {
    event.preventDefault();
    const items: MenuItem[] = [];
    if (needsReconnect) {
      items.push({
        kind: "item",
        label: t("Reconnect"),
        icon: <IconRefresh size={13} />,
        hint: statusLabel ?? undefined,
        onSelect: () => void reconnectWorkspaceConnection(workspace.id),
      }, { kind: "separator" });
    }
    if (canSaveLayoutTemplate(workspace)) {
      items.push({
        kind: "item",
        label: t("Save current layout as template"),
        icon: <IconLayers size={13} />,
        onSelect: () => void saveWorkspaceAsLayoutTemplate(workspace.id),
      }, { kind: "separator" });
    }
    const pathItems = pathDeviceId ? connectionModeMenu(pathDeviceId, 13) : [];
    if (pathItems.length > 0) items.push(...pathItems, { kind: "separator" });
    const helperItem = helperComponentMenuItem(workspace, useUi.getState().sessions);
    if (helperItem) items.push(helperItem, { kind: "separator" });
    if (onReorder && visibleWorkspaces.length > 1) {
      const left = visibleWorkspaces[workspaceIndex - 1];
      const right = visibleWorkspaces[workspaceIndex + 1];
      items.push(
        {
          kind: "item",
          label: t("Move left"),
          icon: <IconChevronLeft size={13} />,
          accel: "Ctrl+Shift+←",
          disabled: !left,
          onSelect: () => left && onReorder(workspace.id, left.id, true),
        },
        {
          kind: "item",
          label: t("Move right"),
          icon: <IconChevronRight size={13} />,
          accel: "Ctrl+Shift+→",
          disabled: !right,
          onSelect: () => right && onReorder(workspace.id, right.id, false),
        },
        { kind: "separator" },
      );
    }
    items.push(
      {
        kind: "item",
        label: t("Close workspace"),
        icon: <IconClose size={13} />,
        disabled: !workspace.closable,
        onSelect: () => void closeWorkspaces([workspace.id]),
      },
      {
        kind: "item",
        label: t("Close all workspaces to the left"),
        icon: <IconClose size={13} />,
        disabled: closableLeft.length === 0,
        onSelect: () => void closeWorkspaceBatch(closableLeft),
      },
      {
        kind: "item",
        label: t("Close all workspaces to the right"),
        icon: <IconClose size={13} />,
        disabled: closableRight.length === 0,
        onSelect: () => void closeWorkspaceBatch(closableRight),
      },
    );
    setMenu({ x: event.clientX, y: event.clientY, items });
  };
  return (
    <>
      <button
        type="button"
        role="tab"
        data-project-workspace-id={workspace.id}
        aria-selected={selected}
        tabIndex={selected ? 0 : -1}
        draggable={draggable}
        className={`nx-tab ${selected ? "is-active" : ""}${dropEdge ? ` nx-drop-${dropEdge}` : ""}${dragging ? " nx-drag-source" : ""}`}
        title={[statusLabel, pathNote, attention?.label, t("{tabCount} tabs", { tabCount })].filter(Boolean).join(" · ")}
        onContextMenu={onContextMenu}
        {...handlers}
      >
        <Icon size={13} />
        <span className="truncate">{workspace.title}</span>
        <TabAttentionBadge badge={attention} />
        {statusLabel && (
          <span
            role="img"
            aria-label={statusLabel}
            title={statusLabel}
            data-status={status}
            className={`nx-ws-status ${status === "connected" ? "is-ok" : status === "failed" ? "is-bad" : "is-warn"}`}
          >
            <span className="h-1.5 w-1.5 rounded-full bg-current" />
          </span>
        )}
      </button>
      <ContextMenu state={menu} onClose={() => setMenu(null)} />
    </>
  );
}

export function ProjectWorkspaceStrip({
  workspaces,
  activeWorkspaceId,
  activeProject,
  projectInventory,
  groups,
  onSelect,
  onReorder,
}: {
  workspaces: Workspace[];
  activeWorkspaceId: string | null;
  activeProject: ProjectFocus;
  projectInventory: ProjectInventory | null;
  groups: readonly AssetGroup[];
  onSelect: (workspaceId: string) => void;
  onReorder?: (dragId: string, overId: string, before: boolean) => void;
}) {
  const show = useShowWorkspaceTabBar();
  // The dragged workspace lives in a drag session, so its greyed look ends with the gesture even when the webview
  // drops the source's dragend (a reorder moves the source in the DOM mid-drag).
  const [drag] = useState(() => createDragSession<string>());
  const draggingId = useDragSession(drag);
  const [dropHint, setDropHint] = useState<{ id: string; edge: "before" | "after" } | null>(null);
  useEffect(() => {
    if (draggingId === null) setDropHint(null);
  }, [draggingId]);
  useEffect(() => () => drag.end(), [drag]);
  if (!show) return null;
  const visible = focusedWorkspaces({ workspaces, activeWorkspaceId, activeProject, projectInventory });
  const ids = visible.map((workspace) => workspace.id);
  const label = projectFocusLabel(activeProject, groups);

  const focusWorkspace = (event: KeyboardEvent<HTMLButtonElement>, workspaceId: string) => {
    event.currentTarget
      .closest("[role='tablist']")
      ?.querySelector<HTMLElement>(`[data-project-workspace-id="${CSS.escape(workspaceId)}"]`)
      ?.focus();
  };

  // Ctrl+Shift+Arrow mirrors the pane tab-strip move keys; plain arrows keep their navigation role.
  const onKeyDown = (event: KeyboardEvent<HTMLButtonElement>, workspaceId: string) => {
    const index = ids.indexOf(workspaceId);
    if (index < 0) return;
    if ((event.key === "ArrowLeft" || event.key === "ArrowRight") && event.ctrlKey && event.shiftKey) {
      if (!onReorder) return;
      const to = event.key === "ArrowLeft" ? index - 1 : index + 1;
      if (to < 0 || to >= ids.length) return;
      event.preventDefault();
      onReorder(workspaceId, ids[to], event.key === "ArrowLeft");
      focusWorkspace(event, workspaceId);
      return;
    }
    let next = -1;
    if (event.key === "ArrowRight") next = (index + 1) % ids.length;
    else if (event.key === "ArrowLeft") next = (index - 1 + ids.length) % ids.length;
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = ids.length - 1;
    else return;
    event.preventDefault();
    const nextId = ids[next];
    if (!nextId) return;
    onSelect(nextId);
    const tabs = event.currentTarget.closest("[role='tablist']")
      ?.querySelectorAll<HTMLButtonElement>("[data-project-workspace-id]");
    tabs?.[next]?.focus();
  };

  const onDragStart = (event: DragEvent<HTMLButtonElement>, workspaceId: string) => {
    if (!onReorder) return;
    drag.begin(workspaceId);
    event.dataTransfer.setData(WORKSPACE_DRAG_MIME, workspaceId);
    event.dataTransfer.effectAllowed = "move";
  };

  const onDragOver = (event: DragEvent<HTMLButtonElement>, workspace: Workspace) => {
    if (!onReorder || !event.dataTransfer.types.includes(WORKSPACE_DRAG_MIME)) return;
    if (draggingId === workspace.id) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = "move";
    const rect = event.currentTarget.getBoundingClientRect();
    const edge = event.clientX < rect.left + rect.width / 2 ? "before" : "after";
    setDropHint((hint) => (hint?.id === workspace.id && hint.edge === edge ? hint : { id: workspace.id, edge }));
  };

  const onDrop = (event: DragEvent<HTMLButtonElement>, workspace: Workspace) => {
    if (!onReorder || !event.dataTransfer.types.includes(WORKSPACE_DRAG_MIME)) return;
    event.preventDefault();
    drag.end();
    setDropHint(null);
    const dragId = event.dataTransfer.getData(WORKSPACE_DRAG_MIME);
    if (!dragId || dragId === workspace.id) return;
    const rect = event.currentTarget.getBoundingClientRect();
    onReorder(dragId, workspace.id, event.clientX < rect.left + rect.width / 2);
  };

  return (
    <div className="nx-tabstrip shrink-0" data-project-focus={activeProject}>
      <span className="shrink-0 px-2 text-xs font-medium text-neutral-500">{label}</span>
      <div className="nx-tabstrip-scroll">
        {visible.length > 0 ? (
          <div role="tablist" aria-label={t("{label} workspace", { label })} className="flex items-center gap-[3px]">
            {visible.map((workspace) => (
              <WorkspaceStripTab
                key={workspace.id}
                workspace={workspace}
                visibleWorkspaces={visible}
                selected={workspace.id === activeWorkspaceId}
                // Touch shells move workspaces from the menu a long press opens, which a drag would take away. The webview does
                // not say which pointer starts a drag, so a mouse on an Android tablet uses the menu as well.
                draggable={Boolean(onReorder) && !isTouchShell()}
                onReorder={onReorder}
                dropEdge={dropHint?.id === workspace.id ? dropHint.edge : null}
                dragging={draggingId === workspace.id}
                onClick={() => onSelect(workspace.id)}
                onKeyDown={(event) => onKeyDown(event, workspace.id)}
                onDragStart={(event) => onDragStart(event, workspace.id)}
                onDragEnd={() => {
                  drag.end();
                  setDropHint(null);
                }}
                onDragOver={(event) => onDragOver(event, workspace)}
                onDragLeave={() => {
                  setDropHint((hint) => (hint?.id === workspace.id ? null : hint));
                }}
                onDrop={(event) => onDrop(event, workspace)}
              />
            ))}
          </div>
        ) : (
          <span className="px-2 text-xs text-neutral-500">{t("No open workspaces")}</span>
        )}
      </div>
    </div>
  );
}
