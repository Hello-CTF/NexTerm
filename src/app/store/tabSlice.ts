import { terminalApi, dbApi } from "../../ipc/commands";
import { describeError } from "../../ui/errorText";
import {
  clearUnknownFileEditorRename,
  fileEditorCaseInsensitive,
  unknownFileEditorRename,
} from "../../features/files/editorGuards";
import { isUnconfirmedDurableExit } from "./durableExit";
import { moveItem } from "../tabReorder";
import { clearTabUnread } from "../unreadStore";
import { closedTabEntryFromTab, useClosedTabs } from "../closedTabs";
import {
  consolidateToolsWorkspace,
  explicitWorkspaceMatchesTab,
  findTabLocation,
  isWorkspaceToolTab,
  makePane,
  migrateWorkspaceFileLocators,
  neighbourAfterRemoval,
  REMOTE_KILL_SKIPPED_TOAST,
  nextBroadcastGeneration,
  pickPaneForTab,
  pruneBroadcastToWorkspaces,
  rebindWorkspaceSession,
  sameTab,
} from "./model";
import { rejectPendingFileLocator, resolveWorkspaceId } from "./tabActions";
import { fallbackPaneAfterClose, syncWorkspaceTree } from "../paneLayout";
import type { AppTab, UiGet, UiSet, UiState } from "./types";
import { t as tr } from "../../i18n";

function tabPatchChanges(tab: AppTab, patch: Partial<AppTab>): boolean {
  const restorePending = patch.tabId ? undefined : (patch.restorePending ?? tab.restorePending);
  if (!Object.is(restorePending, tab.restorePending)) return true;
  return (Object.keys(patch) as (keyof AppTab)[]).some(
    (key) => key !== "restorePending" && !Object.is(tab[key], patch[key]),
  );
}

export function createTabSlice(set: UiSet, get: UiGet) {
  return {
    broadcast: null,
    setActiveTab: (id) => {
      clearTabUnread(id);
      set((st) => {
        const hit = findTabLocation(st.workspaces, st.activeWorkspaceId, id);
        if (!hit) return {};
        return {
          activeWorkspaceId: hit.workspace.id,
          workspaces: st.workspaces.map((x) =>
            x.id === hit.workspace.id
              ? {
                  ...x,
                  activePaneId: hit.pane.id,
                  panes: x.panes.map((q) =>
                    q.id === hit.pane.id ? { ...q, activeTabId: id } : q,
                  ),
                }
              : x,
          ),
        };
      });
    },

    addTab: (tab, paneId, options) => {
      if (rejectPendingFileLocator(tab)) return;
      const focus = options?.focus !== false;
      const paneWorkspace = paneId
        ? get().workspaces.find((w) => w.panes.some((p) => p.id === paneId))
        : undefined;
      if (paneId && (!paneWorkspace || !explicitWorkspaceMatchesTab(tab, paneWorkspace))) {
        get().pushToast("info", tr("This tab does not belong to the current workspace; no action was taken"));
        return;
      }
      if (tab.kind === "background" && !tab.sessionId && paneWorkspace?.kind !== "session") {
        get().pushToast("info", tr("Open this host's workspace first to see its background sessions"));
        return;
      }

      const wsId = resolveWorkspaceId(tab, get(), paneWorkspace?.id, focus);
      if (isWorkspaceToolTab(tab)) {
        const current = get();
        const consolidated = consolidateToolsWorkspace(current.workspaces, current.aiBoards);
        if (consolidated !== current.workspaces) set({ workspaces: consolidated });
      }
      const w = get().workspaces.find((x) => x.id === wsId);
      if (!w) return;
      let scopedTab = tab;
      if (tab.kind === "background") {
        const sessionId = tab.sessionId ?? paneWorkspace?.sessionId;
        if (w.kind !== "session" || !sessionId || w.sessionId !== sessionId) {
          get().pushToast("info", tr("Open this host's workspace first to see its background sessions"));
          return;
        }
        scopedTab = {
          ...tab,
          id: `background-${w.id}`,
          sessionId,
          ...(w.assetId ? { assetId: w.assetId } : {}),
        };
      }

      const panes = w.panes.length ? w.panes : [makePane()];
      const target = paneId
        ? panes.find((p) => p.id === paneId)
        : pickPaneForTab(panes, w.activePaneId, scopedTab);
      if (!target) {
        get().pushToast("info", tr("This tab does not belong to the current workspace; no action was taken"));
        return;
      }

      const caseInsensitive = scopedTab.sessionId
        ? fileEditorCaseInsensitive(get().sessions.find((s) => s.id === scopedTab.sessionId)?.kind ?? "")
        : false;
      for (const p of w.panes) {
        const exists = p.tabs.find((t) => sameTab(t, scopedTab, caseInsensitive));
        if (!exists) continue;
        const tabPatch =
          scopedTab.kind === "history" && scopedTab.assetId === undefined
            ? { ...scopedTab, assetId: exists.assetId }
            : scopedTab;
        set((st) => ({
          ...(focus ? { activeWorkspaceId: w.id } : {}),
          workspaces: st.workspaces.map((x) =>
            x.id === w.id
              ? {
                  ...x,
                  ...(focus ? { activePaneId: p.id } : {}),
                  panes: x.panes.map((q) =>
                    q.id === p.id
                      ? {
                          ...q,
                          tabs: q.tabs.map((t) =>
                            t.id === exists.id ? { ...t, ...tabPatch, id: exists.id } : t,
                          ),
                          ...(focus ? { activeTabId: exists.id } : {}),
                        }
                      : q,
                  ),
                }
              : x,
          ),
        }));
        return;
      }
      set((st) => ({
        ...(focus ? { activeWorkspaceId: wsId } : {}),
        workspaces: st.workspaces.map((x) =>
          x.id === wsId
            ? {
                ...x,
                activePaneId: focus || !x.panes.length ? target.id : x.activePaneId,
                panes: panes.map((q) =>
                  q.id === target.id
                    ? {
                        ...q,
                        tabs: [...q.tabs, scopedTab],
                        activeTabId: focus || !q.activeTabId ? scopedTab.id : q.activeTabId,
                      }
                    : q,
                ),
              }
            : x,
        ),
      }));
    },

    closeTab: async (id, mode, suppressErrorToast, report) => {
      const st = get();
      const hit = findTabLocation(st.workspaces, st.activeWorkspaceId, id);
      if (!hit) return false;
      const target = hit.tab;
      const wsId = hit.workspace.id;
      const paneId = hit.pane.id;
      const closedTabGeneration = useClosedTabs.getState().stack.generation;
      let closeMode: "kill" | "detach" | undefined;
      let detachConfirmed = false;
      let remoteCloseUnknown = false;
      let remoteKillSkipped = false;
      let remote = false;
      let regularRemote = false;
      if (target.tabId) {
        const tabId = target.tabId;
        try {
          const kind = st.sessions.find((session) => session.id === target.sessionId)?.kind
            ?? st.workspaces.find((workspace) => workspace.id === wsId)?.assetKind;
          remote = !target.containerId && (kind === "ssh" || kind === "device");
          // A regular remote PTY ends with its connection and can never run in the background, whatever was asked.
          regularRemote = remote && (target.durable === false || (target.durable === undefined && target.retainable === false));
          closeMode = regularRemote && target.exited !== true ? "kill" : (mode ?? (remote && (target.exited !== true || isUnconfirmedDurableExit(target)) ? "detach" : undefined));
          // While its host is not connected, a persistent terminal without exit evidence is only detached: the kill
          // could not reach the host now, and the tab may only be waiting for the connection to come back.
          const sessionStatus = st.sessions.find((session) => session.id === target.sessionId)?.status;
          if (closeMode === "kill" && !target.containerId && !regularRemote && (remote || target.durable === true) && target.exited !== true && sessionStatus !== "connected") {
            closeMode = "detach";
            // Only an explicit kill request was skipped; a default close never asked to end the process.
            if (mode === "kill") remoteKillSkipped = true;
          }
          if (remote) {
            try {
              await terminalApi.closeTab(tabId, closeMode, target.sessionId);
            } catch (e) {
              // A durable terminal on a host that cannot be reached cannot be ended now. Dropping only this client's
              // attachment needs no remote call, so the tab still closes and the process stays in Background sessions. A host
              // whose SSH connection is up but whose helper does not answer in time times out instead.
              const code = (e as { code?: string } | null)?.code;
              if (closeMode !== "kill" || regularRemote || (code !== "disconnected" && code !== "timeout")) throw e;
              closeMode = "detach";
              remoteKillSkipped = true;
              await terminalApi.closeTab(tabId, "detach", target.sessionId);
            }
          } else {
            await terminalApi.closeTab(tabId, closeMode);
          }
          detachConfirmed = closeMode === "detach";
        } catch (e) {
          const code = (e as { code?: string } | null)?.code;
          const endedTab = target.kind === "terminal" && (
            code === "not_found" || ((code === "disconnected" || code === "timeout") && (target.dead || target.exited))
          );
          if (!endedTab) {
            get().updateTab(id, { closeError: describeError(e) });
            if (!suppressErrorToast) get().pushToast("error", tr("Terminal action failed: {value}", { value: describeError(e) }));
            void get().resyncSessions({ silent: true });
            return false;
          }
          if (remote && closeMode === "detach" && (code === "not_found" || code === "disconnected" || code === "timeout")) {
            remoteCloseUnknown = true;
          }
          // The backend could not ask the host (the session is gone), so a durable process was not ended.
          if (remote && closeMode === "kill" && !regularRemote && (e as { detail?: { killSkipped?: unknown } } | null)?.detail?.killSkipped === true) {
            remoteKillSkipped = true;
          }
        }
      } else if (target.kind === "db" && target.connId) {
        try {
          await dbApi.disconnect(target.connId);
        } catch (e) {
          get().updateTab(id, { closeError: describeError(e) });
          get().pushToast("error", tr("Failed to disconnect database: {value}", { value: describeError(e) }));
          return false;
        }
      }
      set((s2) => {
        const workspaces = s2.workspaces.map((w) => {
          if (w.id !== wsId) return w;
          const pane = w.panes.find((p) => p.id === paneId);
          if (!pane) return w;
          const closedIndex = pane.tabs.findIndex((t) => t.id === id);
          const tabs = pane.tabs.filter((t) => t.id !== id);
          const dropPane = tabs.length === 0 && w.panes.length > 1;
          const panes = dropPane
            ? w.panes.filter((p) => p.id !== paneId)
            : w.panes.map((p) =>
                p.id === paneId
                  ? {
                      ...p,
                      tabs,
                      // Closing the active tab activates its right neighbour, or the left one at the end.
                      activeTabId: p.activeTabId === id ? (neighbourAfterRemoval(tabs, closedIndex)?.id ?? null) : p.activeTabId,
                    }
                  : p,
              );
          if (!dropPane) return { ...w, panes };
          // The emptied pane closes; its neighbour takes its space and, if it was focused, the focus.
          const activePaneId =
            w.activePaneId === paneId
              ? (fallbackPaneAfterClose(w, paneId) ?? panes[0]?.id ?? w.activePaneId)
              : w.activePaneId;
          return syncWorkspaceTree({ ...w, panes, activePaneId });
        });
        return {
          workspaces,
          ...(s2.broadcast
            ? { broadcast: pruneBroadcastToWorkspaces(s2.broadcast, workspaces) }
            : {}),
        };
      });
      const closedEntry = closedTabEntryFromTab(target, {
        workspaceId: wsId,
        detached: detachConfirmed,
      });
      if (closedEntry) useClosedTabs.getState().capture(closedEntry, closedTabGeneration);
      if (remoteKillSkipped) {
        if (report) report.remoteKillSkipped = true;
        if (!suppressErrorToast) {
          // A skipped kill leaves a process running: the notice stays until the user dismisses it.
          get().pushToast(
            "error",
            tr("\"{title}\" was closed locally, but the host is disconnected or unreachable and the remote process could not be ended; it remains in Background sessions, and you can take it over or end it after reconnecting", { title: target.title }),
            undefined,
            { persistent: true, group: REMOTE_KILL_SKIPPED_TOAST },
          );
        }
      } else if (remoteCloseUnknown && !suppressErrorToast) {
        get().pushToast("info", tr("The local tab was closed. The remote persistent terminal may still be running; check it in background sessions."));
      }
      void get().resyncSessions({ silent: true });
      return true;
    },

    updateTab: (id, patch) =>
      set((st) => {
        let target: AppTab | undefined;
        let from: string | undefined;
        let workspaceId: string | undefined;
        for (const w of st.workspaces) {
          for (const p of w.panes) {
            const t = p.tabs.find((x) => x.id === id);
            if (t) {
              target = t;
              from = t.sessionId;
              workspaceId = w.id;
            }
          }
        }
        if (!target || !tabPatchChanges(target, patch)) return st;
        const to =
          typeof patch.sessionId === "string" && from !== undefined && patch.sessionId !== from
            ? patch.sessionId
            : undefined;
        const workspaces =
          to !== undefined && workspaceId !== undefined
            ? rebindWorkspaceSession(st.workspaces, workspaceId, from, to)
            : st.workspaces;
        return {
          workspaces: workspaces.map((w) => {
            let changed = false;
            const panes = w.panes.map((p) => {
              if (!p.tabs.some((t) => t.id === id)) return p;
              changed = true;
              return {
                ...p,
                tabs: p.tabs.map((t) => t.id === id
                  ? { ...t, ...patch, restorePending: patch.tabId ? undefined : (patch.restorePending ?? t.restorePending) }
                  : t),
              };
            });
            return changed ? { ...w, panes } : w;
          }),
        };
      }),

    migrateFileEditorLocators: (sessionId, from, to, kind) =>
      set((st) => migrateWorkspaceFileLocators(st, sessionId, from, to, kind)),

    resolveUnknownFileEditorRename: (sessionId, path, renamed) =>
      set((st) => {
        const operation = unknownFileEditorRename(sessionId, path);
        if (!operation) return st;
        if (!renamed) {
          clearUnknownFileEditorRename(operation.token);
          return st;
        }
        const next = migrateWorkspaceFileLocators(
          st,
          sessionId,
          operation.from,
          operation.to,
          operation.kind,
        );
        clearUnknownFileEditorRename(operation.token);
        return next;
      }),

    moveTabInPane: (paneId, fromIndex, toIndex) =>
      set((st) => {
        for (const w of st.workspaces) {
          const pane = w.panes.find((p) => p.id === paneId);
          if (!pane) continue;
          const tabs = moveItem(pane.tabs, fromIndex, toIndex);
          if (tabs === pane.tabs) return {};
          return {
            workspaces: st.workspaces.map((x) =>
              x.id === w.id
                ? { ...x, panes: x.panes.map((q) => (q.id === paneId ? { ...q, tabs } : q)) }
                : x,
            ),
          };
        }
        return {};
      }),
    setBroadcast: (b) =>
      set({
        broadcast: b
          ? {
              origin: b.origin,
              targetIds: [...new Set(b.targetIds)],
              generation: nextBroadcastGeneration(),
              results: {},
            }
          : null,
      }),
    reportBroadcastTarget: (generation, update) =>
      set((state) => {
        const broadcast = state.broadcast;
        if (
          !broadcast ||
          broadcast.generation !== generation ||
          !broadcast.targetIds.includes(update.targetId)
        ) {
          return state;
        }
        return {
          broadcast: {
            ...broadcast,
            results: {
              ...broadcast.results,
              [update.targetId]: { status: update.status, reason: update.reason },
            },
          },
        };
      }),
  } satisfies Partial<UiState>;
}
