import {
  fileEditorCaseInsensitive,
  fileEditorPathMatches,
  migratedFileEditorPath,
  migrateFileEditorDirty,
} from "../../features/files/editorGuards";
import { baseName } from "../../features/files/pathUtils";
import { isFleetHealthTabId } from "../../features/fleet/fleetHealthTab";
import { isMultiHostLogTabId } from "../../features/logs/logTailTab";
import { syncWorkspaceTree } from "../paneLayout";
import type {
  AiBoard,
  AiDockTab,
  AppTab,
  BroadcastState,
  DbKind,
  Pane,
  PaneKind,
  UiState,
  Workspace,
  WorkspaceKind,
  WorkspaceRuntime,
  WorkspaceSpec,
} from "./types";
import { t as tr } from "../../i18n";

const TOOL_TAB_KINDS = new Set<PaneKind>([
  "credentials",
  "settings",
  "audit",
  "devices",
  "history",
  "aiWorkbench",
  "execBatch",
  "host",
]);

export function isToolTabKind(kind: PaneKind): boolean {
  return TOOL_TAB_KINDS.has(kind);
}

export function isGlobalToolTab(tab: { kind: PaneKind; sessionId?: string }): boolean {
  return tab.kind === "forward" && !tab.sessionId;
}

// The merged multi-host log tab spans hosts, so it lives in the tools workspace; single-host log tabs stay in
// their host workspace.
export function isWorkspaceToolTab(tab: { id?: string; kind: PaneKind; sessionId?: string }): boolean {
  return (
    isToolTabKind(tab.kind) ||
    isGlobalToolTab(tab) ||
    (tab.kind === "log" && tab.id !== undefined && isMultiHostLogTabId(tab.id))
  );
}

// toolTabKey identifies a workspace tool tab: one tab per kind, except host detail tabs, one per host.
export function toolTabKey(tab: { id?: string; kind: PaneKind; assetId?: string }): string {
  return tab.kind === "host" ? `host:${tab.assetId ?? tab.id ?? ""}` : tab.kind;
}

// The history tab of one host workspace, scoped to that host; null selects the global tools view.
export function hostHistoryTab(
  workspace: { kind: string; sessionId?: string; assetId?: string } | null | undefined,
): AppTab | null {
  if (workspace?.kind !== "session" || !workspace.sessionId || !workspace.assetId) return null;
  return {
    id: `history-${workspace.sessionId}`,
    kind: "hostHistory",
    title: tr("终端历史"),
    sessionId: workspace.sessionId,
    assetId: workspace.assetId,
    closable: true,
  };
}

// The AI history tab of one host workspace, listing only that host's conversations; null selects the global
// AI workbench in the tools workspace.
export function hostAiHistoryTab(
  workspace: { kind: string; sessionId?: string; assetId?: string } | null | undefined,
): AppTab | null {
  if (workspace?.kind !== "session" || !workspace.sessionId || !workspace.assetId) return null;
  return {
    id: `ai-history-${workspace.sessionId}`,
    kind: "hostAiHistory",
    title: tr("AI 工作台"),
    sessionId: workspace.sessionId,
    assetId: workspace.assetId,
    closable: true,
  };
}

// The global AI workbench tool tab; an assetId preselects that host in its filter.
export function aiWorkbenchTab(assetId?: string): AppTab {
  return { id: "aiWorkbench", kind: "aiWorkbench", title: tr("AI 工作台"), closable: true, ...(assetId ? { assetId } : {}) };
}

export const DB_KIND_LABEL: Record<DbKind, string> = {
  mysql: "SQL",
  postgres: "PostgreSQL",
  redis: "Redis",
};

export function dbKindOf(kind: string): DbKind | null {
  return kind === "mysql" || kind === "postgres" || kind === "redis" ? kind : null;
}

// Without a remote-host workspace (no workspace or the "tools" workspace), the AI board falls into the global group.
export const GLOBAL_AI_BOARD_KEY = "global";

// The AI workspace keeps its assistants under this fixed key rather than its workspace id, so closing the
// workspace closes the view without deleting them.
export const AI_CONSOLE_BOARD_KEY = "ai-console";

// aiBoardKeyForWorkspace is the board whose chats belong to a workspace of this kind.
export function aiBoardKeyForWorkspace(kind: WorkspaceKind, workspaceId: string): string {
  if (kind === "ai") return AI_CONSOLE_BOARD_KEY;
  return kind === "tools" ? GLOBAL_AI_BOARD_KEY : workspaceId;
}

// aiSidebarBoardKey is the board the right-hand AI sidebar shows while this workspace is active. The AI workspace
// shows the global board there, never its own assistants, so no chat is mounted twice.
export function aiSidebarBoardKey(workspace: Pick<Workspace, "kind" | "id"> | null | undefined): string {
  return workspace && workspace.kind !== "tools" && workspace.kind !== "ai" ? workspace.id : GLOBAL_AI_BOARD_KEY;
}

let tabSeq = 1;

let broadcastGeneration = 0;

export function pruneBroadcastToWorkspaces(
  broadcast: BroadcastState,
  workspaces: readonly Workspace[],
): BroadcastState | null {
  const openTabIds = new Set(
    workspaces.flatMap((workspace) =>
      workspace.panes.flatMap((pane) => pane.tabs.map((tab) => tab.id)),
    ),
  );
  const originExists = workspaces.some(
    (workspace) =>
      workspace.id === broadcast.origin.workspaceId &&
      workspace.panes.some((pane) => pane.tabs.some((tab) => tab.id === broadcast.origin.storeTabId)),
  );
  const remaining = broadcast.targetIds.filter((targetId) => openTabIds.has(targetId));
  if (!originExists || remaining.length === 0) return null;
  if (remaining.length === broadcast.targetIds.length) return broadcast;
  return {
    ...broadcast,
    targetIds: remaining,
    generation: ++broadcastGeneration,
    results: {},
  };
}

// The toast group of every "remote kill skipped" notice: a newer one replaces the older and counts them.
export const REMOTE_KILL_SKIPPED_TOAST = "remote-kill-skipped";

// neighbourAfterRemoval picks what takes over from the item that sat at removedIndex before it was removed from
// remaining: its right neighbour, or its left one when it was last (the browser and editor convention).
export function neighbourAfterRemoval<T>(remaining: readonly T[], removedIndex: number): T | undefined {
  if (removedIndex < 0) return remaining[remaining.length - 1];
  return remaining[removedIndex] ?? remaining[removedIndex - 1] ?? remaining[remaining.length - 1];
}

export function nextTabId(prefix: string): string {
  return `${prefix}-${Date.now().toString(36)}-${tabSeq++}`;
}

export function makeAiDockTab(): AiDockTab {
  return { id: nextTabId("ai"), title: tr("新对话") };
}

export function makeAiBoard(): AiBoard {
  const tab = makeAiDockTab();
  return { tabs: [tab], activeTabId: tab.id };
}

export function omitAiBoard(boards: Record<string, AiBoard>, key: string): Record<string, AiBoard> {
  const next = { ...boards };
  delete next[key];
  return next;
}

export function omitWorkspaceRuntime(
  runtime: Record<string, WorkspaceRuntime>,
  key: string,
): Record<string, WorkspaceRuntime> {
  const next = { ...runtime };
  delete next[key];
  return next;
}

// Stored layouts keep the placeholder titles of the language they were saved in: the source text and the current
// language's both count.
const PLACEHOLDER_WS_TITLES = new Set(["工作区", "会话", "标签", tr("工作区"), tr("会话"), tr("标签页")]);

export function workspaceFieldPatch(
  w: Workspace,
  spec: WorkspaceSpec,
): Partial<Pick<Workspace, "title" | "assetId" | "assetKind" | "quickTarget">> | null {
  const patch: Partial<Pick<Workspace, "title" | "assetId" | "assetKind" | "quickTarget">> = {};
  let changed = false;
  if (!w.assetId && spec.assetId) {
    patch.assetId = spec.assetId;
    changed = true;
  }
  if (!w.assetKind && spec.assetKind) {
    patch.assetKind = spec.assetKind;
    changed = true;
  }
  if (!w.quickTarget && spec.quickTarget) {
    patch.quickTarget = spec.quickTarget;
    changed = true;
  }
  if (spec.title && spec.title !== w.title && (!w.title || PLACEHOLDER_WS_TITLES.has(w.title))) {
    patch.title = spec.title;
    changed = true;
  }
  return changed ? patch : null;
}

export function migrateWorkspaceFileLocators(
  st: UiState,
  sessionId: string,
  from: string,
  to: string,
  kind: string,
): UiState {
  const caseInsensitive = fileEditorCaseInsensitive(
    st.sessions.find((session) => session.id === sessionId)?.kind ?? "",
  );
  let changed = false;
  const workspaces = st.workspaces.map((workspace) => {
    let workspaceChanged = false;
    const panes = workspace.panes.map((pane) => {
      let paneChanged = false;
      const tabs = pane.tabs.map((tab) => {
        if ((tab.kind !== "files" && tab.kind !== "log") || tab.sessionId !== sessionId || !tab.path) {
          return tab;
        }
        const path = migratedFileEditorPath(tab.path, from, to, kind, caseInsensitive);
        if (path === null || path === tab.path) return tab;
        changed = true;
        workspaceChanged = true;
        paneChanged = true;
        return { ...tab, path, title: baseName(path) };
      });
      return paneChanged ? { ...pane, tabs } : pane;
    });
    return workspaceChanged ? { ...workspace, panes } : workspace;
  });
  migrateFileEditorDirty(sessionId, from, to, kind, caseInsensitive);
  return changed ? { ...st, workspaces } : st;
}

export function explicitWorkspaceMatchesTab(tab: AppTab, workspace: Workspace): boolean {
  if (workspace.kind === "ai") return false;
  if (isWorkspaceToolTab(tab)) return workspace.kind === "tools";
  if (tab.kind === "background" && workspace.kind !== "session") return false;
  if (tab.sessionId) return workspace.sessionId === tab.sessionId;
  if (tab.connId) return workspace.connId === tab.connId;
  return true;
}

export function rebindWorkspaceSession(
  workspaces: Workspace[],
  workspaceId: string,
  fromSessionId: string | undefined,
  sessionId: string,
): Workspace[] {
  if (fromSessionId === sessionId) return workspaces;
  return workspaces.map((w) => {
    if (w.id !== workspaceId || w.sessionId !== fromSessionId) return w;
    return {
      ...w,
      sessionId,
      panes:
        w.kind === "session" && fromSessionId !== undefined
          ? w.panes.map((pane) => ({
              ...pane,
              tabs: pane.tabs.map((tab) =>
                tab.sessionId === fromSessionId ? { ...tab, sessionId } : tab,
              ),
            }))
          : w.panes,
    };
  });
}

function randomSuffix(): string {
  const bytes = new Uint8Array(6);
  if (typeof crypto !== "undefined" && typeof crypto.getRandomValues === "function") {
    crypto.getRandomValues(bytes);
  } else {
    for (let index = 0; index < bytes.length; index += 1) bytes[index] = Math.floor(Math.random() * 256);
  }
  return [...bytes].map((byte) => byte.toString(16).padStart(2, "0")).join("");
}

// Pane ids are placed in the synced split tree and merged by id across devices, so they carry a
// random part: two devices splitting in the same millisecond must not mint the same id.
export function makePane(): Pane {
  return { id: `${nextTabId("pane")}-${randomSuffix()}`, tabs: [], activeTabId: null };
}

export function normalizeWorkspacePanes(w: Workspace): Workspace {
  const withActiveTabs = w.panes.map((pane) => ({
    ...pane,
    activeTabId:
      pane.activeTabId && pane.tabs.some((tab) => tab.id === pane.activeTabId)
        ? pane.activeTabId
        : (pane.tabs[pane.tabs.length - 1]?.id ?? null),
  }));
  const nonEmpty = withActiveTabs.filter((pane) => pane.tabs.length > 0);
  let panes: Pane[] = nonEmpty.length > 0 ? nonEmpty : withActiveTabs.slice(0, 1);
  if (panes.length === 0) panes = [makePane()];
  return syncWorkspaceTree({
    ...w,
    panes,
    activePaneId: panes.some((pane) => pane.id === w.activePaneId)
      ? w.activePaneId
      : panes[0].id,
  });
}

function hasValidAiBoard(aiBoards: Record<string, unknown> | undefined, workspaceId: string): boolean {
  const board = aiBoards?.[workspaceId];
  if (typeof board !== "object" || board === null || Array.isArray(board)) return false;
  const tabs = (board as { tabs?: unknown }).tabs;
  if (!Array.isArray(tabs)) return false;
  return tabs.some((tab) => {
    if (typeof tab !== "object" || tab === null || Array.isArray(tab)) return false;
    const id = (tab as { id?: unknown }).id;
    return typeof id === "string" && id.length > 0;
  });
}

export function migrateToolTabs(
  workspaces: Workspace[],
  aiBoards?: Record<string, unknown>,
): Workspace[] {
  const toolsIndex = workspaces.findIndex((w) => w.kind === "tools");
  const sourceTools = toolsIndex >= 0 ? workspaces[toolsIndex] : undefined;
  const hasToolTabs = workspaces.some((w) =>
    w.panes.some((pane) => pane.tabs.some((tab) => isWorkspaceToolTab(tab))),
  );
  if (!sourceTools && !hasToolTabs) return workspaces;

  const preservedTools = new Set(
    workspaces.filter((w) => w.kind === "tools" && hasValidAiBoard(aiBoards, w.id)),
  );
  const multipleTools = workspaces.some((w, index) => w.kind === "tools" && index !== toolsIndex);
  const hasExternalToolTabs = workspaces.some(
    (w) =>
      w !== sourceTools &&
      w.panes.some((pane) => pane.tabs.some((tab) => isWorkspaceToolTab(tab))),
  );
  const keys = new Set<string>();
  let hasDuplicateToolTabs = false;
  for (const pane of sourceTools?.panes ?? []) {
    for (const tab of pane.tabs) {
      if (!isWorkspaceToolTab(tab)) continue;
      const key = toolTabKey(tab);
      if (keys.has(key)) hasDuplicateToolTabs = true;
      keys.add(key);
    }
  }
  if (sourceTools && !multipleTools && !hasExternalToolTabs && !hasDuplicateToolTabs) {
    if (sourceTools.title === tr("工具")) return workspaces;
    return workspaces.map((w) => (w === sourceTools ? { ...w, title: tr("工具") } : w));
  }

  let tools: Workspace;
  if (sourceTools) {
    tools = { ...sourceTools, title: tr("工具") };
  } else {
    const pane = makePane();
    tools = {
      id: nextTabId("ws-tools"),
      kind: "tools",
      title: tr("工具"),
      panes: [pane],
      activePaneId: pane.id,
      closable: true,
    };
  }

  const selected = new Map<string, AppTab>();
  const collect = (w: Workspace) => {
    for (const pane of w.panes) {
      for (const tab of pane.tabs) {
        if (!isWorkspaceToolTab(tab)) continue;
        const candidate =
          tab.kind === "history" && w.kind === "session"
            ? {
                ...tab,
                sessionId: tab.sessionId ?? w.sessionId,
                assetId: tab.assetId ?? w.assetId,
              }
            : tab;
        const key = toolTabKey(tab);
        const existing = selected.get(key);
        if (!existing) {
          selected.set(key, candidate);
          continue;
        }
        if (tab.kind !== "history") continue;
        const sessionId = existing.sessionId ?? candidate.sessionId;
        const assetId = existing.assetId ?? candidate.assetId;
        if (sessionId !== existing.sessionId || assetId !== existing.assetId) {
          selected.set(key, { ...existing, sessionId, assetId });
        }
      }
    }
  };
  if (sourceTools) collect(sourceTools);
  for (const w of workspaces) {
    if (w !== sourceTools) collect(w);
  }

  const kept = new Set<AppTab>();
  const basePanes = (tools.panes.length > 0 ? tools.panes : [makePane()]).map((pane) => ({
    ...pane,
    tabs: pane.tabs.filter((tab) => {
      if (!isWorkspaceToolTab(tab)) return true;
      if (selected.get(toolTabKey(tab)) !== tab) return false;
      kept.add(tab);
      return true;
    }),
  }));
  const additions = [...selected.values()].filter((tab) => !kept.has(tab));
  for (const w of workspaces) {
    if (w.kind !== "tools" || w === sourceTools) continue;
    for (const pane of w.panes) {
      additions.push(...pane.tabs.filter((tab) => !isWorkspaceToolTab(tab)));
    }
  }
  const targetPaneId = basePanes.some((pane) => pane.id === tools.activePaneId)
    ? tools.activePaneId
    : basePanes[0].id;
  const normalizedTools = normalizeWorkspacePanes({
    ...tools,
    panes: basePanes.map((pane) =>
      pane.id === targetPaneId ? { ...pane, tabs: [...pane.tabs, ...additions] } : pane,
    ),
  });

  const next: Workspace[] = [];
  let inserted = false;
  for (let i = 0; i < workspaces.length; i++) {
    const w = workspaces[i];
    if (i === toolsIndex) {
      next.push(normalizedTools);
      inserted = true;
      continue;
    }
    if (w.kind === "tools") {
      if (preservedTools.has(w)) {
        const panes = w.panes.map((pane) => ({ ...pane, tabs: [], activeTabId: null }));
        next.push({
          ...w,
          panes,
          activePaneId: panes.some((pane) => pane.id === w.activePaneId)
            ? w.activePaneId
            : (panes[0]?.id ?? w.activePaneId),
        });
      }
      continue;
    }
    const panes = w.panes.map((pane) => ({
      ...pane,
      tabs: pane.tabs.filter((tab) => !isWorkspaceToolTab(tab)),
    }));
    const changed = w.panes.some((pane, index) => pane.tabs.length !== panes[index].tabs.length);
    next.push(changed ? normalizeWorkspacePanes({ ...w, panes }) : w);
  }
  if (!inserted) next.push(normalizedTools);
  return next;
}

export function findTabLocation(
  workspaces: Workspace[],
  preferredWorkspaceId: string | null,
  id: string,
): { workspace: Workspace; pane: Pane; tab: AppTab } | null {
  let first: { workspace: Workspace; pane: Pane; tab: AppTab } | null = null;
  for (const workspace of workspaces) {
    for (const pane of workspace.panes) {
      const tab = pane.tabs.find((t) => t.id === id);
      if (!tab) continue;
      if (workspace.id === preferredWorkspaceId) return { workspace, pane, tab };
      if (!first) first = { workspace, pane, tab };
    }
  }
  return first;
}

export function sameTab(t: AppTab, tab: AppTab, caseInsensitive = false): boolean {
  if (t.id === tab.id) return true;
  if (t.tabId && tab.tabId && t.tabId === tab.tabId) return true;
  if (tab.kind === "background" && t.kind === "background") return true;
  if (isWorkspaceToolTab(tab) && t.kind === tab.kind) return toolTabKey(t) === toolTabKey(tab);
  if ((tab.kind === "files" || tab.kind === "log") && tab.path && t.path) {
    return (
      t.kind === tab.kind &&
      t.sessionId === tab.sessionId &&
      fileEditorPathMatches(t.path, tab.path, "file", caseInsensitive)
    );
  }
  return (
    tab.kind !== "terminal" &&
    t.kind === tab.kind &&
    t.sessionId === tab.sessionId &&
    t.connId === tab.connId &&
    !t.tabId &&
    !tab.tabId &&
    t.path === tab.path &&
    t.url === tab.url &&
    !isFleetHealthTabId(t.id) &&
    !isFleetHealthTabId(tab.id)
  );
}

export function pickPaneForTab(panes: Pane[], activePaneId: string, tab: AppTab): Pane {
  const active = panes.find((p) => p.id === activePaneId) ?? panes[0];
  if (tab.kind !== "files" || !tab.path) return active;
  return panes.find((p) => p.tabs.some((t) => t.kind === "files" && t.path)) ?? active;
}

export function nextBroadcastGeneration(): number {
  return ++broadcastGeneration;
}
