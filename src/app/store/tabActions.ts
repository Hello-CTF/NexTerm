import type { FocusDirection } from "../splitTree";
import type { SessionInfo } from "../../ipc/commands";
import { fileEditorRenamePending } from "../../features/files/editorGuards";
import { baseName } from "../../features/files/pathUtils";
import { focusedActiveWorkspace, focusedWorkspaces } from "../projectFocus";
import { regularTerminalReason } from "./durableReadiness";
import { AI_CONSOLE_BOARD_KEY, isWorkspaceToolTab, nextTabId } from "./model";
import type { AppTab, LeftMode, SessionRuntimeInfo, UiState, Workspace, WorkspaceSpec } from "./types";
import { useUi } from "./useUi";
import { hideMobileHome } from "../shell/mobileHome";
import { clipText } from "../../ui/textClip";
import { t as tr } from "../../i18n";

export function rejectPendingFileLocator(tab: AppTab): boolean {
  if (
    (tab.kind !== "files" && tab.kind !== "log") ||
    !tab.sessionId ||
    !tab.path ||
    !fileEditorRenamePending(tab.sessionId, tab.path)
  ) {
    return false;
  }
  useUi.getState().pushToast("info", tr("A rename is in progress. You can open the file after it finishes."));
  return true;
}

export function resolveWorkspaceId(
  tab: AppTab,
  st: { workspaces: Workspace[]; sessions: SessionRuntimeInfo[]; activeWorkspaceId: string | null },
  workspaceId?: string,
  activate = true,
): string {
  const ensureWorkspace = (spec: WorkspaceSpec) => useUi.getState().ensureWorkspace(spec, { activate });
  if (isWorkspaceToolTab(tab)) return ensureWorkspace({ kind: "tools", title: tr("Tools") });
  if (tab.sessionId) {
    const hit = st.workspaces.find((w) => w.sessionId === tab.sessionId);
    if (hit) return hit.id;
  }
  if (tab.connId) {
    const hit = st.workspaces.find((w) => w.connId === tab.connId);
    if (hit) return hit.id;
  }
  if (tab.sessionId) {
    const s = st.sessions.find((x) => x.id === tab.sessionId);
    return ensureWorkspace({
      kind: "session",
      sessionId: tab.sessionId,
      title: s?.name ?? tr("Sessions"),
      assetId: s?.assetId ?? undefined,
      assetKind: s?.kind,
    });
  }
  if (tab.connId) {
    return ensureWorkspace({
      kind: "db",
      connId: tab.connId,
      dbKind: tab.dbKind,
      title: tab.title,
    });
  }
  if (workspaceId) {
    const explicit = st.workspaces.find((w) => w.id === workspaceId && w.kind !== "ai");
    if (explicit) return explicit.id;
  }
  // The AI workspace holds assistants only; a tab opened while it is in front goes to the tools workspace.
  const activeWorkspace = st.workspaces.find((w) => w.id === st.activeWorkspaceId);
  if (st.activeWorkspaceId && activeWorkspace?.kind !== "ai") return st.activeWorkspaceId;
  return ensureWorkspace({ kind: "tools", title: tr("Tools") });
}

export function useActiveWorkspace(): Workspace | null {
  return useUi((state) => focusedActiveWorkspace(state));
}

function workspaceForNavigation(
  state: Pick<UiState, "workspaces" | "activeWorkspaceId" | "activeProject" | "projectInventory">,
): Workspace | null {
  return focusedActiveWorkspace(state);
}

function cycleIndex(current: number, length: number, direction: 1 | -1): number {
  return (current + direction + length) % length;
}

export function cycleActiveWorkspace(direction: 1 | -1): string | null {
  const state = useUi.getState();
  const current = workspaceForNavigation(state);
  if (!current) return null;
  const visible = focusedWorkspaces(state);
  const index = visible.indexOf(current);
  const target = visible[cycleIndex(index, visible.length, direction)];
  if (!target) return null;
  state.setActiveWorkspace(target.id);
  return target.id;
}

export function cycleActiveTab(direction: 1 | -1): string | null {
  const state = useUi.getState();
  const workspace = workspaceForNavigation(state);
  const panes = workspace?.panes ?? [];
  const pane = panes.find((candidate) => candidate.id === workspace?.activePaneId) ?? panes[0];
  if (!workspace || !pane || pane.tabs.length === 0) return null;
  const current = pane.tabs.find((tab) => tab.id === pane.activeTabId) ?? pane.tabs[pane.tabs.length - 1];
  const target = pane.tabs[cycleIndex(pane.tabs.indexOf(current), pane.tabs.length, direction)];
  if (!target) return null;
  state.setActiveTab(target.id);
  return target.id;
}

// focusActivePane moves focus to the pane next to the active one in `direction` within the focused
// workspace, following the on-screen geometry of the split tree.
export function focusActivePane(direction: FocusDirection): string | null {
  const state = useUi.getState();
  const workspace = workspaceForNavigation(state);
  if (!workspace) return null;
  const target = state.focusPane(direction, workspace.id);
  if (target && state.activeWorkspaceId !== workspace.id) state.setActiveWorkspace(workspace.id);
  return target;
}

// Terminal opens per session that are still deciding their mode, so quick repeated opens get distinct titles.
const pendingTerminalOpens = new Map<string, number>();

function sessionTerminalCount(sessionId: string): number {
  const ws = useUi.getState().workspaces.find((w) => w.sessionId === sessionId);
  return ws?.panes.flatMap((p) => p.tabs).filter((t) => t.kind === "terminal").length ?? 0;
}

// openTerminalTab is the explicit "new terminal" action. It opens a durable terminal when the session's durable
// helper is ready; while the helper of a remote host is still preparing, or a helper is unavailable, it opens a regular
// terminal without waiting for the helper and records the reason on the tab, so the degradation is visible. The mode
// decision itself is bounded (see regularTerminalReason). It resolves to the new tab's store id.
export async function openTerminalTab(
  session: SessionInfo,
  title?: string,
  paneId?: string,
  options?: { directory?: string },
): Promise<string> {
  const pending = pendingTerminalOpens.get(session.id) ?? 0;
  const number = sessionTerminalCount(session.id) + pending + 1;
  pendingTerminalOpens.set(session.id, pending + 1);
  let regularReason: string | undefined;
  try {
    regularReason = await regularTerminalReason(session);
  } finally {
    const left = (pendingTerminalOpens.get(session.id) ?? 1) - 1;
    if (left > 0) pendingTerminalOpens.set(session.id, left);
    else pendingTerminalOpens.delete(session.id);
  }
  useUi.getState().ensureWorkspace({
    kind: "session",
    sessionId: session.id,
    assetId: session.assetId ?? undefined,
    title: session.name,
    assetKind: session.kind,
  });
  const id = nextTabId(`term-${session.id}`);
  useUi.getState().addTab(
    {
      id,
      kind: "terminal",
      title: title ?? tr("Terminal {number}", { number }),
      sessionId: session.id,
      pendingDirectory: options?.directory,
      ...(regularReason ? { regularReason } : {}),
      closable: true,
    },
    paneId,
  );
  return id;
}

export function findTab(id: string): { tab: AppTab; ws: Workspace } | null {
  for (const w of useUi.getState().workspaces) {
    for (const p of w.panes) {
      const t = p.tabs.find((x) => x.id === id);
      if (t) return { tab: t, ws: w };
    }
  }
  return null;
}

// Tab titles are capped at the backend's rename limit, counted in code points (maxTabTitleRunes).
export const MAX_TAB_TITLE_CODE_POINTS = 80;

// Controls become spaces; zero-width space, bidi embedding/override/isolate controls and the
// deprecated format controls U+206A-206F are dropped so a title cannot hide or reorder tab
// strip text (LRM/RLM/ALM, ZWJ and ZWNJ stay). Emoji-forming characters (ZWJ, variation selectors, skin
// tones, tags, keycaps, regional indicators) are kept, and clipping never splits a cluster.
export function sanitizeRemoteTabTitle(raw: string): string {
  const cleaned = raw
    .replace(/[\u0000-\u001f\u007f-\u009f]/g, " ")
    // Lone surrogates become U+FFFD here, as JSON decoding does on the backend, so the
    // displayed and the stored title agree.
    .replace(/\p{Cs}/gu, "\ufffd")
    .replace(/[\u200b\u202a-\u202e\u2066-\u206f]/g, "")
    .replace(/\s+/g, " ")
    .trim();
  return clipText(cleaned, MAX_TAB_TITLE_CODE_POINTS).trim();
}

// A custom title needs both the lock and its decision timestamp (see AppTab.customTitleAt).
export function hasCustomTitle(tab: Pick<AppTab, "renamedByUser" | "customTitleAt">): boolean {
  return tab.renamedByUser === true && typeof tab.customTitleAt === "number";
}

export function applyRemoteTabTitle(id: string, rawTitle: string): boolean {
  const found = findTab(id);
  if (!found) return false;
  if (hasCustomTitle(found.tab)) return false;
  const title = sanitizeRemoteTabTitle(rawTitle);
  if (!title || title === found.tab.title) return false;
  useUi.getState().updateTab(id, { title });
  return true;
}

export function takePendingDirectory(storeTabId: string): string | null {
  const st = useUi.getState();
  for (const w of st.workspaces) {
    for (const p of w.panes) {
      const tab = p.tabs.find((t) => t.id === storeTabId);
      if (tab?.pendingDirectory) {
        const directory = tab.pendingDirectory;
        st.updateTab(storeTabId, { pendingDirectory: undefined });
        return directory;
      }
    }
  }
  return null;
}

// findWritableTerminal picks a live terminal of the session: the active workspace first, then its focused pane and that
// pane's active tab, so text goes where the user is looking rather than to the first terminal in tab order.
export function findWritableTerminal(
  sessionId: string,
): { id: string; tabId: string; shell: "powershell" | "cmd" | "posix" | "unknown" } | null {
  const st = useUi.getState();
  const first = <T>(items: T[], pick: (item: T) => boolean) => [...items.filter(pick), ...items.filter((item) => !pick(item))];
  const workspaces = first(
    st.workspaces.filter((w) => w.sessionId === sessionId),
    (w) => w.id === st.activeWorkspaceId,
  );
  for (const w of workspaces) {
    for (const p of first(w.panes, (pane) => pane.id === w.activePaneId)) {
      for (const t of first(p.tabs, (tab) => tab.id === p.activeTabId)) {
        if (t.kind === "terminal" && t.tabId && !t.dead && !t.exited) {
          return { id: t.id, tabId: t.tabId, shell: t.shell ?? "unknown" };
        }
      }
    }
  }
  return null;
}

export function openFileTab(sessionId: string, path: string) {
  useUi.getState().addTab(fileTabSpec(sessionId, path, baseName(path)));
}

export function openFileTabInSplit(sessionId: string, path: string) {
  useUi.getState().openInLowerPane(fileTabSpec(sessionId, path, baseName(path)));
}

export function openLogTab(sessionId: string, path: string) {
  useUi.getState().addTab({
    id: `log-${sessionId}-${path}`,
    kind: "log",
    title: baseName(path),
    sessionId,
    path,
    closable: true,
  });
}

function fileTabSpec(sessionId: string, path: string, name: string): AppTab {
  return {
    id: nextTabId("file"),
    kind: "files",
    title: name,
    sessionId,
    path,
    closable: true,
  };
}

// isHostWorkspace reports whether the workspace is a session workspace, whose sidebar defaults to its file tree.
export function isHostWorkspace(ws: Workspace | null | undefined): boolean {
  return ws?.kind === "session" && Boolean(ws.sessionId);
}

// showLeftPanel is the asset/credentials switch of the left sidebar. In a host workspace it is an override that stays until changed,
// and a click on the already active button while the dock is open reverts to the file tree; elsewhere it sets the
// persisted choice. dockOpen is whether the dock is visible now; the return value says whether the caller should
// open the dock.
export function showLeftPanel(mode: LeftMode, dockOpen = true): boolean {
  const st = useUi.getState();
  const ws = st.workspaces.find((w) => w.id === st.activeWorkspaceId);
  if (!isHostWorkspace(ws)) {
    st.setLeftMode(mode);
    st.setLeftOverride(null);
    return true;
  }
  if (st.leftOverride === mode && dockOpen) {
    st.setLeftOverride(null);
    return false;
  }
  st.setLeftOverride(mode);
  return true;
}

export function openCredentialsSidebar() {
  // This asks to show the panel, never to toggle it: a narrow tablet can hide a sidebar that is stored as open.
  showLeftPanel("credentials", false);
  useUi.getState().setLeftOpen(true);
}

export function openCredentialsTab(credId?: string) {
  hideMobileHome();
  useUi.getState().addTab({
    id: "tab-credentials",
    kind: "credentials",
    title: tr("Credentials"),
    ...(credId !== undefined ? { credId } : {}),
    closable: true,
  });
}

export function useCredentialsTabId(): string | undefined {
  return useUi((s) => {
    for (const w of s.workspaces) {
      for (const p of w.panes) {
        const t = p.tabs.find((x) => x.id === "tab-credentials");
        if (t) return t.credId;
      }
    }
    return undefined;
  });
}

// openAiWorkspace shows the AI workspace, creating it (and its assistants board) on first use. There is one per
// account; a second call only brings it to the front.
export function openAiWorkspace(options: { activate?: boolean } = {}): string {
  const st = useUi.getState();
  st.ensureAiBoard(AI_CONSOLE_BOARD_KEY);
  return st.ensureWorkspace({ kind: "ai", title: tr("AI assistant") }, { activate: options.activate !== false });
}
