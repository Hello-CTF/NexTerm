import { useCallback, useEffect, useMemo, useState } from "react";
import {
  useUi,
  closeWorkspaces,
  openTerminalTab,
  nextTabId,
  hostHistoryTab,
  hostAiHistoryTab,
  aiWorkbenchTab,
  connectAsset,
  dbKindOf,
  isSessionReconnectPending,
  reconnectDeadHost,
  reconnectRestoredWorkspace,
  reconnectWorkspaceSession,
  type Workspace,
} from "../store";
import { assetApi, sessionApi } from "../../ipc/commands";
import { connectHostFirstText } from "../connectHint";
import { describeError } from "../../ui/errorText";
import { showSettingsSection } from "../../features/settings/settingsNavigation";
import { createMultiHostLogTabId } from "../../features/logs/logTailTab";
import { startCwdTracking } from "../../features/files/cwdFollow";
import { isMobileShell } from "./shellMode";
import { hideMobileHome } from "./mobileHome";
import { t } from "../../i18n";

function isSessionAlive(status: string): boolean {
  return status === "connected" || status === "connecting" || status === "reconnecting";
}

// Workspaces whose New terminal request waits for their host session to be replaced.
const reconnectingForTerminal = new Set<string>();

export interface WorkspaceActionsInput {
  ws: Workspace | null | undefined;
  backgroundAvailable: boolean;
  openDatabasePicker: () => void;
}

// useWorkspaceActions holds the commands the rail, header, keyboard shortcuts and empty states share.
export function useWorkspaceActions({ ws, backgroundAvailable, openDatabasePicker }: WorkspaceActionsInput) {
  const setSessions = useUi((s) => s.setSessions);
  const pushToast = useUi((s) => s.pushToast);
  const [vaultProtectionSeq, setVaultProtectionSeq] = useState(0);
  const activeSessionId = ws?.kind === "session" ? ws.sessionId : undefined;

  const needSession = useCallback(() => {
    pushToast("info", connectHostFirstText());
  }, [pushToast]);

  const openLocalTerminal = useCallback(async () => {
    if (isMobileShell()) {
      pushToast("info", t("Local terminals are not supported on mobile. Double-tap an asset to connect to a remote host."));
      return;
    }
    const epoch = useUi.getState().workspaceRuntimeEpoch;
    try {
      const s = await sessionApi.connectLocal();
      if (useUi.getState().workspaceRuntimeEpoch !== epoch) return;
      const list = useUi.getState().sessions;
      setSessions([...list.filter((x) => x.id !== s.id), s]);
      await openTerminalTab(s);
    } catch (e) {
      pushToast("error", describeError(e));
    }
  }, [pushToast, setSessions]);

  useEffect(() => startCwdTracking(), []);

  // openLogs opens the merged log tab in the tools workspace; from a host workspace that host starts selected.
  const openLogs = useCallback(() => {
    const sessionId = ws?.kind === "session" ? ws.sessionId : undefined;
    useUi.getState().addTab({
      id: createMultiHostLogTabId(),
      kind: "log",
      title: t("Multi-host logs"),
      ...(sessionId ? { logSessionIds: [sessionId] } : {}),
      closable: true,
    });
  }, [ws?.kind, ws?.sessionId]);

  const openMount = useCallback(() => {
    if (!activeSessionId) return needSession();
    useUi.getState().addTab({
      id: nextTabId(`mount-${activeSessionId}`),
      kind: "mount",
      title: t("Disk mount"),
      sessionId: activeSessionId,
      closable: true,
    });
  }, [activeSessionId, needSession]);

  const openForward = useCallback(() => {
    if (!activeSessionId) return needSession();
    useUi.getState().addTab({
      id: nextTabId(`forward-${activeSessionId}`),
      kind: "forward",
      title: t("Port forwarding"),
      sessionId: activeSessionId,
      closable: true,
    });
  }, [activeSessionId, needSession]);

  const openDocker = useCallback(() => {
    if (!activeSessionId) return needSession();
    useUi.getState().addTab({
      id: nextTabId(`docker-${activeSessionId}`),
      kind: "docker",
      title: t("Containers"),
      sessionId: activeSessionId,
      closable: true,
    });
  }, [activeSessionId, needSession]);

  const openDatabase = useCallback(async () => {
    const epoch = useUi.getState().workspaceRuntimeEpoch;
    try {
      const assets = (await assetApi.list()).filter((asset) => dbKindOf(asset.kind) !== null);
      if (useUi.getState().workspaceRuntimeEpoch !== epoch) return;
      if (assets.length === 0) {
        pushToast("info", t("No database assets yet. Create one in the asset tree first."));
        return;
      }
      if (assets.length === 1) {
        await connectAsset(assets[0]);
        return;
      }
      openDatabasePicker();
    } catch (e) {
      if (useUi.getState().workspaceRuntimeEpoch === epoch) pushToast("error", describeError(e));
    }
  }, [pushToast, openDatabasePicker]);

  const openAudit = useCallback(() => {
    useUi.getState().addTab({
      id: "audit",
      kind: "audit",
      title: t("Audit log"),
      closable: true,
    });
  }, []);

  const openDevices = useCallback(() => {
    useUi.getState().addTab({
      id: "devices",
      kind: "devices",
      title: t("Devices"),
      closable: true,
    });
  }, []);

  const openSettings = useCallback(() => {
    useUi.getState().addTab({ id: "settings", kind: "settings", title: t("Settings"), closable: true });
  }, []);
  const openSyncSettings = useCallback(() => {
    openSettings();
    window.location.hash = "#settings-account";
    showSettingsSection("settings-account");
  }, [openSettings]);

  useEffect(() => {
    if (window.location.hash === "#settings-account") openSettings();
  }, [openSettings]);

  // The session list auth guard (drop late responses / clear on logout) lives in the store's resyncSessions/resetSessions.
  // Vault state is cleared and refetched by resetQueries on the shared vault-status query; nothing extra is maintained here.
  const openVaultProtection = useCallback(() => {
    openSettings();
    setVaultProtectionSeq((n) => n + 1);
  }, [openSettings]);

  useEffect(() => {
    if (vaultProtectionSeq === 0) return;
    const wsId = useUi.getState().activeWorkspaceId;
    if (!wsId) return;
    for (const panel of document.querySelectorAll<HTMLElement>(
      `#nx-ws-panel-${CSS.escape(wsId)} [data-tab-content]:not(.hidden) [role='tabpanel']`,
    )) {
      const card = [...panel.querySelectorAll<HTMLElement>(".nx-card-title")]
        .find((el) => el.textContent?.trim() === t("Credential protection"))
        ?.closest<HTMLElement>(".nx-card");
      if (!card) continue;
      card.scrollIntoView({ block: "start" });
      break;
    }
  }, [vaultProtectionSeq]);

  const openBackground = useCallback(() => {
    if (ws?.kind !== "session" || !ws.sessionId) return needSession();
    if (!backgroundAvailable) return;
    useUi.getState().addTab({
      id: `background-${ws.id}`,
      kind: "background",
      title: t("Background sessions"),
      sessionId: ws.sessionId,
      closable: true,
    });
  }, [ws?.id, ws?.kind, ws?.sessionId, backgroundAvailable, needSession]);

  const openHistory = useCallback(() => {
    useUi.getState().addTab(
      hostHistoryTab(ws) ?? { id: "history", kind: "history", title: t("Terminal history"), closable: true },
    );
  }, [ws]);

  // Like the history entry: a host workspace opens its own AI history, anywhere else the global AI workbench.
  const openAiWorkbench = useCallback(() => {
    useUi.getState().addTab(hostAiHistoryTab(ws) ?? aiWorkbenchTab());
  }, [ws]);

  const openNewTerminal = useCallback(async () => {
    const epoch = useUi.getState().workspaceRuntimeEpoch;
    const workspaceId = ws?.id;
    const workspaceAssetId = ws?.assetId;
    const isCurrent = () => {
      const state = useUi.getState();
      return state.workspaceRuntimeEpoch === epoch &&
        (!workspaceId || state.workspaces.some((workspace) => workspace.id === workspaceId && workspace.assetId === workspaceAssetId));
    };
    const sid = ws?.sessionId;
    const s = sid ? useUi.getState().sessions.find((x) => x.id === sid) : undefined;
    if (s && ws) {
      if (isSessionReconnectPending(s.id)) {
        pushToast("info", t("Reconnecting. A terminal will be created automatically once connected."));
        return;
      }
      if (isSessionAlive(s.status)) {
        void openTerminalTab(s);
        return;
      }
      pushToast("info", t("Reconnecting. A terminal will be created automatically once connected."));
      try {
        reconnectingForTerminal.add(ws.id);
        const fresh = await reconnectWorkspaceSession(ws, s, { isCurrent })
          .finally(() => reconnectingForTerminal.delete(ws.id));
        if (!isCurrent()) return;
        if (!fresh) {
          pushToast("info", t("Reconnect canceled"));
          return;
        }
        const list = useUi.getState().sessions;
        setSessions([...list.filter((x) => x.id !== fresh.id), fresh]);
        await openTerminalTab(fresh);
      } catch (e) {
        if (isCurrent()) pushToast("error", t("Reconnect failed: {value}", { value: describeError(e) }));
      }
      return;
    }
    // The host session is gone or not restored yet: the workspace itself reconnects and moves to the new session. A
    // host workspace never falls back to a local terminal.
    if (ws?.kind === "session" && (ws.sessionId || ws.restorePending)) {
      pushToast("info", t("Reconnecting. A terminal will be created automatically once connected."));
      // Further clicks would join the same attempt and each open a terminal of its own.
      if (reconnectingForTerminal.has(ws.id)) return;
      reconnectingForTerminal.add(ws.id);
      const outcome = await reconnectRestoredWorkspace(ws.id, { preserveUserFocus: true })
        .finally(() => reconnectingForTerminal.delete(ws.id));
      if (!isCurrent()) return;
      if (!outcome.ok) {
        if (outcome.canceled) pushToast("info", t("Reconnect canceled"));
        else pushToast("error", t("Reconnect failed: {value}", { value: outcome.error ?? t("Unknown error") }));
        return;
      }
      const state = useUi.getState();
      const sessionId = state.workspaces.find((item) => item.id === ws.id)?.sessionId;
      const fresh = state.sessions.find((item) => item.id === sessionId);
      if (fresh) await openTerminalTab(fresh);
      return;
    }
    if (ws?.assetId && ws.kind !== "db" && ws.kind !== "remote") {
      try {
        const fresh = await reconnectDeadHost(ws, { isCurrent });
        if (!isCurrent()) return;
        if (!fresh) {
          pushToast("info", t("Reconnect canceled"));
          return;
        }
        const list = useUi.getState().sessions;
        setSessions([...list.filter((x) => x.id !== fresh.id), fresh]);
        await openTerminalTab(fresh);
      } catch (e) {
        if (isCurrent()) pushToast("error", t("Reconnect failed: {value}", { value: describeError(e) }));
      }
      return;
    }
    if (isMobileShell()) {
      pushToast("info", t("Local terminals are not supported on mobile. Double-tap an asset to connect to a remote host."));
      return;
    }
    void openLocalTerminal();
  }, [ws, setSessions, openLocalTerminal, pushToast]);

  const closeAllWorkspaces = useCallback(async () => {
    const state = useUi.getState();
    const activeId = state.activeWorkspaceId;
    const ids = state.workspaces
      .filter((workspace) => workspace.closable && workspace.id !== activeId)
      .map((workspace) => workspace.id);
    const active = state.workspaces.find((workspace) => workspace.id === activeId);
    if (active?.closable) ids.push(active.id);
    await closeWorkspaces(ids);
  }, []);

  // Each command opens something in the workspaces, so on the mobile shell it leaves the home first.
  const opening = useMemo(() => {
    const leaving = <A extends unknown[], R>(action: (...args: A) => R) => (...args: A): R => {
      hideMobileHome();
      return action(...args);
    };
    return {
      openLocalTerminal: leaving(openLocalTerminal),
      openLogs: leaving(openLogs),
      openMount: leaving(openMount),
      openForward: leaving(openForward),
      openDocker: leaving(openDocker),
      openDatabase: leaving(openDatabase),
      openAudit: leaving(openAudit),
      openDevices: leaving(openDevices),
      openSettings: leaving(openSettings),
      openSyncSettings: leaving(openSyncSettings),
      openVaultProtection: leaving(openVaultProtection),
      openBackground: leaving(openBackground),
      openHistory: leaving(openHistory),
      openAiWorkbench: leaving(openAiWorkbench),
      openNewTerminal: leaving(openNewTerminal),
    };
  }, [openLocalTerminal, openLogs, openMount, openForward, openDocker, openDatabase, openAudit, openDevices,
    openSettings, openSyncSettings, openVaultProtection, openBackground, openHistory, openAiWorkbench, openNewTerminal]);

  return {
    needSession,
    ...opening,
    closeAllWorkspaces,
  };
}

export type WorkspaceActions = ReturnType<typeof useWorkspaceActions>;
