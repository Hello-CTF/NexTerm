import { useCallback, useMemo } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useUi, nextTabId, hostHistoryTab, hostAiHistoryTab, aiWorkbenchTab, openAiWorkspace, openTerminalTab, requestKillTab, reconnectWorkspaceConnection, workspaceConnectionState, workspaceNeedsReconnect, type Workspace, useSessionList, useWorkspaceList } from "../store";
import { formatBinding, useKeybindings, type KeybindingActionId } from "../keybindings";
import { sessionApi, type Asset } from "../../ipc/commands";
import type { SnippetDto } from "../../ipc/types";
import { describeError } from "../../ui/errorText";
import { isMobileShell } from "../shell";
import { useBackgroundSessionsAccess } from "../../features/terminal/backgroundSessionsAccess";
import { executeSnippet, insertSnippet, isMultiStep } from "../../features/explorer/snippetInsert";
import { analyzeSnippetSteps } from "../../features/explorer/snippetVariables";
import { cloneAsset } from "../../features/explorer/assetClone";
import { useAssetVisibility } from "../../features/explorer/assetVisibility";
import { createMultiHostLogTabId, MULTI_HOST_LOG_TAB_ID } from "../../features/logs/logTailTab";
import { createFleetHealthTabId, FLEET_HEALTH_TAB_ID } from "../../features/fleet/fleetHealthTab";
import { KUBE_OVERVIEW_TAB_ID, kubeOverviewTab } from "../../features/kube/kubeModel";
import { terminalLinkCommands } from "./terminalLinkCommands";
import { terminalLinkSource } from "../../features/terminal/terminalLinkRegistry";
import { workspaceLayoutTree } from "../paneLayout";
import { resolveActivePane } from "../splitTree";
import { connectHostFirstText } from "../connectHint";
import { toggleShortcutsOverlay } from "../shell/ShortcutsOverlay";
import { requestAppLock } from "../appLock";
import { canSaveLayoutTemplate, layoutTemplatePanes, useLayoutTemplates } from "../layoutTemplates";
import { openLayoutTemplate, saveWorkspaceAsLayoutTemplate } from "../layoutTemplateOpen";
import {
  IconActivity,
  IconBot,
  IconClock,
  IconCommand,
  IconCopy,
  IconDatabase,
  IconEdit,
  IconEye,
  IconEyeOff,
  IconLock,
  IconLayers,
  IconMergeH,
  IconMonitor,
  IconNetwork,
  IconRefresh,
  IconSettings,
  IconSparkles,
  IconShieldCheck,
  IconSplitH,
  IconSplitV,
  IconTerminal,
  IconZap,
  assetIcon,
} from "../../ui/icons";
import { t } from "../../i18n";

export interface JumpCommand {
  id: string;
  label: string;
  hint?: string;
  section?: string;
  icon: typeof IconTerminal;
  // keepOpen leaves the palette open after running, for commands that change what it shows.
  keepOpen?: boolean;
  // ephemeral commands (an id that names a position, such as the Nth link on screen) are not remembered for ranking.
  ephemeral?: boolean;
  run: () => void;
}

function snippetHint(snippet: SnippetDto): string {
  const steps = snippet.steps ?? [];
  const source = steps.length > 0 ? steps[0].command : snippet.body;
  const first = source.split(/\r?\n/, 1)[0]?.trim() ?? "";
  const text = first.length > 36 ? `${first.slice(0, 36)}…` : first;
  return steps.length > 0 ? t("{length} steps · {text}", { length: steps.length, text }) : text;
}

function workspaceIcon(workspace: Workspace) {
  if (workspace.kind === "db") return IconDatabase;
  if (workspace.kind === "tools") return IconSettings;
  if (workspace.kind === "ai") return IconSparkles;
  return assetIcon(workspace.assetKind ?? "ssh");
}

export interface JumpCommandOptions {
  assets: Asset[];
  snippets: SnippetDto[];
  onEditAsset?: (asset: Asset) => void;
  onShowHosts: () => void;
}

// useJumpCommands lists the jump palette's commands: app actions, open workspaces, asset management and
// snippets. Connecting to an asset is a host row, not a command.
export function useJumpCommands({ assets, snippets, onEditAsset, onShowHosts }: JumpCommandOptions): JumpCommand[] {
  const qc = useQueryClient();
  const sessions = useSessionList();
  const setSessions = useUi((s) => s.setSessions);
  const addTab = useUi((s) => s.addTab);
  const pushToast = useUi((s) => s.pushToast);
  const themeMode = useUi((s) => s.themeMode);
  const setThemeMode = useUi((s) => s.setThemeMode);
  const workspaces = useWorkspaceList();
  const activeWorkspaceId = useUi((s) => s.activeWorkspaceId);
  const { hiddenIds, showHidden } = useAssetVisibility();
  const layoutTemplates = useLayoutTemplates();
  const bindings = useKeybindings();
  const keyHint = useCallback((id: KeybindingActionId, description?: string): string | undefined => {
    const binding = bindings[id];
    if (!binding) return description;
    return description ? `${formatBinding(binding)} · ${description}` : formatBinding(binding);
  }, [bindings]);

  const runClone = useCallback(async (asset: Asset) => {
    try {
      const created = await cloneAsset(asset);
      if (!created) return;
      await qc.invalidateQueries({ queryKey: ["assets"] });
      pushToast("success", t("Copied as \"{name}\"", { name: created.name }));
    } catch (e) {
      pushToast("error", t("Copy failed: {value}", { value: describeError(e) }));
    }
  }, [qc, pushToast]);

  const hideAsset = useCallback((asset: Asset) => {
    useAssetVisibility.getState().hide(asset.id);
    pushToast("info", t("Hid \"{name}\". Use the eye icon in the asset tree to show it again", { name: asset.name }));
  }, [pushToast]);

  const unhideAsset = useCallback((asset: Asset) => {
    useAssetVisibility.getState().unhide(asset.id);
    pushToast("info", t("Unhide canceled for \"{name}\"", { name: asset.name }));
  }, [pushToast]);

  const backgroundAvailable = useBackgroundSessionsAccess(workspaces.find((workspace) => workspace.id === activeWorkspaceId) ?? workspaces[workspaces.length - 1]);
  const linkSource = useMemo(() => {
    const ws = workspaces.find((workspace) => workspace.id === activeWorkspaceId) ?? workspaces[workspaces.length - 1];
    const pane = ws?.panes.find((item) => item.id === ws.activePaneId) ?? ws?.panes[0];
    const tab = pane?.tabs.find((item) => item.id === pane.activeTabId) ?? pane?.tabs[pane.tabs.length - 1];
    return tab?.kind === "terminal" ? terminalLinkSource(tab.id) : undefined;
  }, [workspaces, activeWorkspaceId]);
  const linkHint = useMemo(() => keyHint("terminalLinks"), [keyHint]);
  const linkCommands = useMemo(
    () => (linkSource ? terminalLinkCommands(linkSource, linkHint) : []),
    [linkSource, linkHint],
  );
  const base = useMemo(() => {
    const currentWorkspace = workspaces.find((workspace) => workspace.id === activeWorkspaceId) ??
      workspaces[workspaces.length - 1];
    const workspaceActions: JumpCommand[] = workspaces.map((workspace) => ({
      id: `workspace-${workspace.id}`,
      label: workspace.title,
      section: t("Open workspaces"),
      hint: [
        workspace.id === currentWorkspace?.id ? t("Current") : null,
        workspace.kind === "ai" ? null : t("{length} tabs", { length: workspace.panes.flatMap((pane) => pane.tabs).length }),
        workspace.panes.length > 1 ? t("Split") : null,
      ].filter(Boolean).join(" · "),
      icon: workspaceIcon(workspace),
      run: () => {
        const current = useUi.getState();
        if (current.workspaces.some((item) => item.id === workspace.id)) {
          current.setActiveWorkspace(workspace.id);
        }
      },
    }));
    const reconnectCommands: JumpCommand[] =
      currentWorkspace && workspaceNeedsReconnect(workspaceConnectionState(currentWorkspace, sessions))
        ? [{
            id: "reconnect-workspace",
            label: t("Reconnect current workspace"),
            hint: currentWorkspace.title,
            icon: IconRefresh,
            run: () => void reconnectWorkspaceConnection(currentWorkspace.id),
          }]
        : [];
    const list: JumpCommand[] = [
      ...reconnectCommands,
      {
        id: "quick-connect",
        label: t("Quick connect…"),
        hint: keyHint("quickConnect", t("Hosts only · Tab to switch")),
        icon: IconZap,
        keepOpen: true,
        run: onShowHosts,
      },
      ...(isMobileShell()
        ? []
        : [
            {
              id: "local-terminal",
              label: t("Open local terminal"),
              hint: t("This device"),
              icon: IconTerminal,
              run: () => {
                void sessionApi
                  .connectLocal()
                  .then((session) => {
                    setSessions([...sessions.filter((item) => item.id !== session.id), session]);
                    return openTerminalTab(session);
                  })
                  .catch((error) => pushToast("error", describeError(error)));
              },
            } satisfies JumpCommand,
          ]),
      ...([
        { id: "split-right", label: t("Split right"), direction: "right", icon: IconSplitV },
        { id: "split-down", label: t("Split down"), direction: "down", icon: IconSplitH },
      ] as const).map(({ id, label, direction, icon }): JumpCommand => ({
        id,
        label,
        hint: keyHint(direction === "right" ? "splitRight" : "splitDown", t("Split current pane")),
        icon,
        run: () => {
          const current = useUi.getState();
          const workspace = current.workspaces.find((item) => item.id === current.activeWorkspaceId);
          if (!workspace) {
            pushToast("info", connectHostFirstText());
            return;
          }
          current.splitPane(direction, undefined, workspace.id);
        },
      })),
      {
        id: "close-pane",
        label: t("Close current pane (keep tabs)"),
        hint: keyHint("closePane", t("The tab will move to the adjacent pane")),
        icon: IconMergeH,
        run: () => {
          const current = useUi.getState();
          const workspace = current.workspaces.find((item) => item.id === current.activeWorkspaceId);
          if (!workspace || workspace.panes.length < 2) {
            pushToast("info", t("The current workspace has no split panes"));
            return;
          }
          current.closePane(workspace.activePaneId, workspace.id);
        },
      },
      {
        id: "equalize-panes",
        label: t("Equalize all panes"),
        hint: keyHint("equalizeSplits"),
        icon: IconSplitV,
        run: () => {
          const current = useUi.getState();
          const workspace = current.workspaces.find((item) => item.id === current.activeWorkspaceId);
          if (!workspace || workspace.panes.length < 2) {
            pushToast("info", t("The current workspace has no split panes"));
            return;
          }
          current.equalizeSplits(workspace.id);
        },
      },
      // Keyboard equivalents of dropping the current tab on the current pane's right or bottom edge.
      ...([
        { id: "tab-to-new-pane-right", label: t("Move to new pane on the right"), edge: "right", icon: IconSplitV },
        { id: "tab-to-new-pane-down", label: t("Move to new pane below"), edge: "bottom", icon: IconSplitH },
      ] as const).map(({ id, label, edge, icon }): JumpCommand => ({
        id,
        label,
        hint: t("Move the current tab to a new split pane"),
        icon,
        run: () => {
          const current = useUi.getState();
          const workspace = current.workspaces.find((item) => item.id === current.activeWorkspaceId);
          const tree = workspace ? workspaceLayoutTree(workspace) : null;
          // The pane the user sees as focused, even when the stored id is stale.
          const paneId = tree ? resolveActivePane(tree, workspace?.activePaneId) : null;
          const pane = workspace?.panes.find((item) => item.id === paneId);
          const tabId = pane?.activeTabId ?? pane?.tabs[pane.tabs.length - 1]?.id;
          if (!workspace || !pane || !tabId) {
            pushToast("info", t("The current pane has no tabs"));
            return;
          }
          current.splitPaneWithTab(tabId, pane.id, edge, workspace.id);
        },
      })),
      {
        id: "port-forward",
        label: t("Open port forwarding"),
        hint: t("Local / SOCKS5"),
        icon: IconNetwork,
        run: () => {
          const current = useUi.getState();
          const workspace =
            current.workspaces.find((item) => item.id === current.activeWorkspaceId) ??
            current.workspaces[current.workspaces.length - 1];
          const sessionId = workspace?.kind === "session" ? workspace.sessionId : undefined;
          if (!sessionId) {
            current.pushToast("info", connectHostFirstText());
            return;
          }
          current.addTab({
            id: nextTabId(`forward-${sessionId}`),
            kind: "forward",
            title: t("Port forwarding"),
            sessionId,
            closable: true,
          });
        },
      },
      {
        id: "forward-overview",
        label: t("View all port forwarding"),
        hint: t("All sessions"),
        icon: IconNetwork,
        run: () =>
          addTab({
            id: "forward-overview",
            kind: "forward",
            title: t("Port forwarding"),
            closable: true,
          }),
      },
      {
        id: "exec-batch",
        label: t("Run batch command"),
        hint: t("Connected SSH / devices"),
        icon: IconZap,
        run: () => addTab({ id: "exec-batch", kind: "execBatch", title: t("Batch run"), closable: true }),
      },
      {
        id: MULTI_HOST_LOG_TAB_ID,
        label: t("Merge multi-host logs"),
        hint: t("Files / journalctl / Docker · Connected SSH / devices"),
        icon: IconCommand,
        run: () => addTab({ id: createMultiHostLogTabId(), kind: "log", title: t("Multi-host logs"), closable: true }),
      },
      {
        id: FLEET_HEALTH_TAB_ID,
        label: t("Host overview"),
        hint: t("Host status of the current project · read-only · refresh manually"),
        icon: IconActivity,
        run: () => addTab({ id: createFleetHealthTabId(), kind: "log", title: t("Host overview"), closable: true }),
      },
      {
        id: KUBE_OVERVIEW_TAB_ID,
        label: t("Kubernetes overview"),
        hint: t("Health of every Kubernetes cluster asset · search across clusters"),
        icon: IconLayers,
        run: () => addTab(kubeOverviewTab()),
      },
      {
        id: "settings",
        label: t("Open Settings"),
        hint: t("AI / Credential vault"),
        icon: IconSettings,
        run: () => addTab({ id: "settings", kind: "settings", title: t("Settings"), closable: true }),
      },
      {
        id: "keyboard-shortcuts",
        label: t("Keyboard shortcuts"),
        hint: keyHint("showShortcuts"),
        icon: IconCommand,
        run: () => toggleShortcutsOverlay(),
      },
      {
        id: "lock-app",
        label: t("Lock NexTerm"),
        hint: keyHint("lockApp", t("Hides the interface until you enter your password; terminals keep running")),
        icon: IconLock,
        run: () => void requestAppLock(),
      },
      ...(backgroundAvailable ? [{
        id: "background",
        label: t("Open background sessions"),
        hint: t("View terminal processes moved to the background on a host"),
        icon: IconActivity,
        run: () => {
          const current = useUi.getState();
          const workspace =
            current.workspaces.find((item) => item.id === current.activeWorkspaceId) ??
            current.workspaces[current.workspaces.length - 1];
          if (workspace?.kind !== "session" || !workspace.sessionId) {
            current.pushToast("info", connectHostFirstText());
            return;
          }
          current.addTab({
            id: `background-${workspace.id}`,
            kind: "background",
            title: t("Background sessions"),
            sessionId: workspace.sessionId,
            closable: true,
          });
        },
      }] : []),
      {
        id: "history",
        label: t("Open terminal history"),
        hint: t("Review and search terminal output"),
        icon: IconClock,
        run: () => {
          const current = useUi.getState();
          const active =
            current.workspaces.find((item) => item.id === current.activeWorkspaceId) ??
            current.workspaces[current.workspaces.length - 1];
          addTab(hostHistoryTab(active) ?? { id: "history", kind: "history", title: t("Terminal history"), closable: true });
        },
      },
      {
        id: "ai-console",
        label: t("Open AI assistant workspace"),
        hint: t("Multiple AI assistants work at the same time, across hosts"),
        icon: IconSparkles,
        run: () => {
          openAiWorkspace();
        },
      },
      {
        id: "ai-workbench",
        label: t("Open AI workbench"),
        hint: t("Review AI conversations, run records and approvals"),
        icon: IconBot,
        run: () => {
          const current = useUi.getState();
          const active =
            current.workspaces.find((item) => item.id === current.activeWorkspaceId) ??
            current.workspaces[current.workspaces.length - 1];
          addTab(hostAiHistoryTab(active) ?? aiWorkbenchTab());
        },
      },
      {
        id: "ai-workbench-global",
        label: t("Open global AI workbench"),
        hint: t("Filter AI conversations across all hosts"),
        icon: IconBot,
        run: () => addTab(aiWorkbenchTab()),
      },
      {
        id: "refresh-status",
        label: t("Refresh session list and credential vault status"),
        icon: IconRefresh,
        run: () => {
          void useUi.getState().resyncSessions();
          void qc.invalidateQueries({ queryKey: ["vault-status"] });
        },
      },
      {
        id: "devices",
        label: t("Open Devices"),
        hint: t("Devices with the device agent installed"),
        icon: IconMonitor,
        run: () => addTab({ id: "devices", kind: "devices", title: t("Devices"), closable: true }),
      },
      ...(
        [
          ["system", t("Theme: Follow system")],
          ["light", t("Theme: Light")],
          ["dark", t("Theme: Dark")],
        ] as const
      ).map(([value, label]) => ({
        id: `theme-${value}`,
        label,
        hint: themeMode === value ? t("Current") : undefined,
        icon: IconMonitor,
        run: () => setThemeMode(value),
      })),
      {
        id: "audit",
        label: t("View audit log"),
        hint: t("Records of user and AI actions"),
        icon: IconShieldCheck,
        run: () => addTab({ id: "audit", kind: "audit", title: t("Audit log"), closable: true }),
      },
      {
        id: "kill-terminal",
        label: t("End current terminal process…"),
        hint: t("The process will end and cannot be recovered"),
        icon: IconTerminal,
        run: () => {
          const st = useUi.getState();
          const ws = st.workspaces.find((item) => item.id === st.activeWorkspaceId);
          const pane = ws?.panes.find((item) => item.id === ws.activePaneId) ?? ws?.panes[0];
          const tab =
            pane?.tabs.find((item) => item.id === pane.activeTabId) ??
            pane?.tabs[pane.tabs.length - 1];
          if (!tab || tab.kind !== "terminal" || !tab.tabId || tab.dead || tab.exited) {
            pushToast("info", t("The current tab is not a running terminal"));
            return;
          }
          void requestKillTab(tab.id);
        },
      },
    ];
    const linkInsertAt = list.length;
    list.push(...workspaceActions);
    const isHidden = (id: string) => hiddenIds.includes(id);
    for (const asset of assets.filter((a) => showHidden || !isHidden(a.id))) {
      const hidden = isHidden(asset.id);
      list.push({
        id: `edit-${asset.id}`,
        label: t("Edit asset {name}", { name: asset.name }),
        section: t("Asset actions"),
        hint: t("Host / port / credential"),
        icon: IconEdit,
        run: () => onEditAsset?.(asset),
      });
      list.push({
        id: `clone-${asset.id}`,
        label: t("Copy asset {name}", { name: asset.name }),
        section: t("Asset actions"),
        hint: t("Shares credentials with the original asset"),
        icon: IconCopy,
        run: () => void runClone(asset),
      });
      list.push({
        id: `${hidden ? "unhide" : "hide"}-${asset.id}`,
        label: t("{value} asset {name}", { value: hidden ? t("Unhide") : t("Hide"), name: asset.name }),
        section: t("Asset actions"),
        hint: hidden ? t("Show again") : t("Hidden in the UI only"),
        icon: hidden ? IconEye : IconEyeOff,
        run: () => (hidden ? unhideAsset(asset) : hideAsset(asset)),
      });
    }
    for (const template of layoutTemplates) {
      list.push({
        id: `layout-template-${template.id}`,
        label: t("Open layout template {name}", { name: template.name }),
        section: t("Layout templates"),
        hint: template.description || t("{count} panes", { count: layoutTemplatePanes(template.layout).length }),
        icon: IconLayers,
        run: () => void openLayoutTemplate(template),
      });
    }
    if (currentWorkspace && canSaveLayoutTemplate(currentWorkspace)) {
      list.push({
        id: "layout-template-save",
        label: t("Save current layout as template"),
        section: t("Layout templates"),
        hint: currentWorkspace.title,
        icon: IconLayers,
        run: () => void saveWorkspaceAsLayoutTemplate(currentWorkspace.id),
      });
    }
    for (const s of snippets) {
      // A multi-step snippet cannot be inserted; running it confirms each step that asks for it.
      const multi = isMultiStep(s);
      // Variables are only asked for and rendered in the snippets panel.
      const needsPanel = multi && analyzeSnippetSteps((s.steps ?? []).map((x) => x.command)).hasVariables;
      list.push({
        id: `snippet-${s.id}`,
        label: t("{value} snippet {name}", { value: multi ? t("Run") : t("Insert"), name: s.name }),
        section: t("Snippets"),
        hint: snippetHint(s),
        icon: IconCommand,
        run: () => {
          if (needsPanel) pushToast("info", t("Run snippets with parameters from the snippets panel"));
          else void (multi ? executeSnippet(s) : insertSnippet(s));
        },
      });
    }
    return { list, linkInsertAt };
  }, [
    backgroundAvailable,
    assets,
    snippets,
    hiddenIds,
    showHidden,
    layoutTemplates,
    sessions,
    setSessions,
    addTab,
    pushToast,
    onEditAsset,
    onShowHosts,
    themeMode,
    setThemeMode,
    workspaces,
    activeWorkspaceId,
    hideAsset,
    keyHint,
    qc,
    runClone,
    unhideAsset,
  ]);
  return useMemo<JumpCommand[]>(
    () => [...base.list.slice(0, base.linkInsertAt), ...linkCommands, ...base.list.slice(base.linkInsertAt)],
    [base, linkCommands],
  );
}
