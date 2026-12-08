import { useUi, isHostWorkspace, openAiWorkspace, showLeftPanel, type Workspace } from "../store";
import { useAiNeedsInputCount } from "../../features/ai/aiNeedsInput";
import { resolveLeftView } from "./leftView";
import { useAwarenessStore } from "../sessionAwarenessStore";
import { hideMobileHome, showMobileHome, useMobileHome } from "./mobileHome";
import { useBackgroundSessionCount } from "../../features/terminal/backgroundSessionsAccess";
import { mountUnavailableReason } from "../capabilities";
import { deviceIdOfHost, isHostAssetKind, openHostDetail } from "../../features/hosts/hostDetail";
import { hostToolsSupported } from "../../features/explorer/assetKindFields";
import {
  IconActivity,
  IconBot,
  IconBox,
  IconClock,
  IconDashboard,
  IconDatabase,
  IconDrive,
  IconInfo,
  IconKey,
  IconList,
  IconMonitor,
  IconNetwork,
  IconServer,
  IconSettings,
  IconSparkles,
  IconShieldCheck,
  Logo,
} from "../../ui/icons";
import { type OverlayDock } from "./useOverlayDocks";
import { type WorkspaceActions } from "./useWorkspaceActions";
import { t } from "../../i18n";

export interface AppRailProps {
  overlaySidebars: boolean;
  setOverlayDock: (dock: OverlayDock) => void;
  setLeftOpen: (open: boolean) => void;
  leftDockOpen: boolean;
  backgroundAvailable: boolean;
  // workspace is the active workspace; the rail counts its background terminals itself, so a host status
  // change re-renders the rail rather than the whole app shell.
  workspace: Workspace | null | undefined;
  hasDbAssets: boolean;
  actions: WorkspaceActions;
}

export function AppRail({
  overlaySidebars,
  setOverlayDock,
  setLeftOpen,
  leftDockOpen,
  backgroundAvailable,
  workspace,
  hasDbAssets,
  actions,
}: AppRailProps) {
  const backgroundCount = useBackgroundSessionCount(workspace, backgroundAvailable);
  const homeOpen = useMobileHome((s) => s.open);
  const aiWaiting = useAiNeedsInputCount();
  // Sessions waiting on the user, counted from this client's own awareness so the badge works without the listing.
  const needsMe = useAwarenessStore((s) => {
    let count = 0;
    for (const awareness of s.byTabId.values()) if (awareness.state === "needs_me" && !awareness.muted) count += 1;
    return count;
  });
  const leftMode = useUi((s) => s.leftMode);
  const leftOverride = useUi((s) => s.leftOverride);
  // Host tools act on the active workspace's session; without one they cannot run, so they are not offered.
  const hasHost = isHostWorkspace(workspace);
  // A terminal-only host (Telnet) has no command channel for containers, mounts, forwarding or logs.
  const hostTools = hasHost && hostToolsSupported(workspace?.assetKind);
  // The sidebar shows the file tree in a host workspace, so neither panel button is highlighted there.
  const railActive = resolveLeftView(workspace, leftMode, leftOverride);
  const { openBackground, openHistory, openAiWorkbench, openDocker, openDatabase, openMount, openForward, openLogs } = actions;
  const hostAssetId = workspace?.assetId ?? "";
  const hasHostDetail = hasHost && hostAssetId !== "" &&
    (isHostAssetKind(workspace?.assetKind ?? "") || deviceIdOfHost(hostAssetId) !== null);

  // A docked panel sits beside the status wall, and what it opens lands in the workspaces under the wall, so choosing
  // one leaves the wall. An overlay drawer opens over the wall and keeps it as the page to return to.
  const leaveHomeForDockedPanel = () => {
    if (!overlaySidebars) hideMobileHome();
  };

  const railPanels: {
    key: string;
    label: string;
    hint: string;
    icon: typeof IconServer;
    onClick: () => void;
  }[] = [
    {
      key: "assets",
      label: t("资产"),
      hint: hasHost
        ? t("切换到资产树，再点一次回到文件树；双击收起左侧栏")
        : t("管理主机和数据库；双击收起左侧栏"),
      icon: IconServer,
      onClick: () => {
        leaveHomeForDockedPanel();
        if (showLeftPanel("assets", leftDockOpen)) setLeftOpen(true);
      },
    },
    {
      key: "credentials",
      label: t("凭据"),
      hint: t("管理密码和私钥；双击收起左侧栏"),
      icon: IconKey,
      onClick: () => {
        leaveHomeForDockedPanel();
        if (showLeftPanel("credentials", leftDockOpen)) setLeftOpen(true);
      },
    },
  ];

  type RailItem = {
    key: string;
    label: string;
    hint: string;
    icon: typeof IconServer;
    onClick: () => void;
    badge?: number;
  };

  // Always offered; history and the AI workbench default to the current host's records inside a host workspace.
  const globalItems: RailItem[] = [
    {
      key: "history",
      label: t("终端历史"),
      hint: hasHost && workspace?.assetId ? t("回看和搜索当前主机的终端历史输出") : t("回看和搜索终端的历史输出"),
      icon: IconClock,
      onClick: openHistory,
    },
    {
      key: "ai-workbench",
      label: t("AI 工作台"),
      hint: hasHost && workspace?.assetId ? t("查看当前主机的 AI 对话记录") : t("查看和筛选全部 AI 对话记录"),
      icon: IconBot,
      onClick: openAiWorkbench,
    },
    ...(hasDbAssets
      ? [
          {
            key: "db",
            label: t("数据库"),
            hint: t("查询 MySQL / PostgreSQL / Redis 资产"),
            icon: IconDatabase,
            onClick: () => void openDatabase(),
          },
        ]
      : []),
  ];

  // Tools that act on the active workspace's host; the group appears and disappears with the workspace.
  const hostItems: RailItem[] = [
    ...(backgroundAvailable ? [{
      key: "background",
      label: t("后台会话"),
      hint: backgroundCount
        ? t("该主机有 {backgroundCount} 个后台会话", { backgroundCount })
        : t("查看并接管该主机的后台会话"),
      icon: IconActivity,
      onClick: openBackground,
      badge: backgroundCount ?? undefined,
    }] : []),
    ...(hasHostDetail
      ? [
          {
            key: "host-detail",
            label: t("主机详情"),
            hint: t("当前主机的会话、容器、端口、进程和指标"),
            icon: IconInfo,
            onClick: () => openHostDetail(hostAssetId),
          },
        ]
      : []),
    ...(hostTools
      ? [
          {
            key: "docker",
            label: t("容器"),
            hint: t("查看容器状态与日志，进入容器终端"),
            icon: IconBox,
            onClick: openDocker,
          },
        ]
      : []),
    ...(!hostTools || mountUnavailableReason()
      ? []
      : [{
          key: "mount",
          label: t("磁盘挂载"),
          hint: t("将 SSH 资产的远程目录挂载到本地，作为本地磁盘访问"),
          icon: IconDrive,
          onClick: openMount,
        }]),
    ...(hostTools
      ? [
          {
            key: "forward",
            label: t("端口转发"),
            hint: t("本地转发、远程转发和 SOCKS5 代理"),
            icon: IconNetwork,
            onClick: openForward,
          },
          {
            key: "logs",
            label: t("日志"),
            hint: t("实时查看日志文件、journalctl 或容器日志"),
            icon: IconList,
            onClick: openLogs,
          },
        ]
      : []),
  ];

  const aiConsoleActive = workspace?.kind === "ai" && !homeOpen;

  const renderItem = (it: RailItem) => (
    <button
      key={it.key}
      className="nx-rail-btn"
      data-tip={it.hint}
      aria-label={it.label}
      onClick={() => {
        // Overlay drawers would otherwise stay on top of the page the rail item opens.
        if (overlaySidebars) setOverlayDock(null);
        it.onClick();
      }}
    >
      <it.icon size={17} />
      {it.badge ? <span className="nx-rail-count" aria-hidden>{it.badge > 99 ? "99+" : it.badge}</span> : null}
    </button>
  );

  const railBottom = [
    { key: "devices", label: t("设备管理"), hint: t("管理已接入的设备并打开远程终端"), icon: IconMonitor, onClick: actions.openDevices },
    { key: "audit", label: t("审计日志"), hint: t("查看用户和 AI 的操作记录"), icon: IconShieldCheck, onClick: actions.openAudit },
    { key: "settings", label: t("设置"), hint: t("外观、快捷键、AI、凭据库与账号同步"), icon: IconSettings, onClick: actions.openSettings },
  ];

  return (
    <nav className="nx-rail" aria-label={t("主导航")}>
      <div className="mb-2 flex items-center justify-center nx-rail-btn" data-tip="NexTerm">
        <Logo size={26} />
      </div>
      {railPanels.map((it) => (
        <button
          key={it.key}
          className={`nx-rail-btn ${railActive === it.key ? "is-active" : ""}`}
          data-tip={it.hint}
          aria-label={it.label}
          aria-current={railActive === it.key ? "true" : undefined}
          onClick={it.onClick}
          onDoubleClick={() => setLeftOpen(false)}
        >
          <it.icon size={17} />
        </button>
      ))}
      <button
        className={`nx-rail-btn ${homeOpen ? "is-active" : ""}`}
        data-tip={needsMe > 0 ? t("所有终端的状态一览（{needsMe} 个需要处理）", { needsMe }) : t("所有终端的状态一览")}
        aria-label={t("终端总览")}
        aria-pressed={homeOpen}
        onClick={() => {
          if (homeOpen) {
            hideMobileHome();
            return;
          }
          // An overlay drawer would otherwise stay on top of the wall it was asked to show.
          if (overlaySidebars) setOverlayDock(null);
          showMobileHome();
        }}
      >
        <IconDashboard size={17} />
        {needsMe > 0 ? <span className="nx-rail-count is-attention" aria-hidden>{needsMe > 99 ? "99+" : needsMe}</span> : null}
      </button>
      <button
        className={`nx-rail-btn ${aiConsoleActive ? "is-active" : ""}`}
        data-tip={aiWaiting > 0
          ? t("多个 AI 助手同时工作，可跨主机操作；{aiWaiting} 项等待你确认或回答", { aiWaiting })
          : t("多个 AI 助手同时工作，可跨主机操作")}
        aria-label={t("AI 助手工作区")}
        aria-current={aiConsoleActive ? "true" : undefined}
        onClick={() => {
          if (overlaySidebars) setOverlayDock(null);
          hideMobileHome();
          openAiWorkspace();
        }}
      >
        <IconSparkles size={17} />
        {aiWaiting > 0 ? <span className="nx-rail-count is-attention" aria-hidden>{aiWaiting > 99 ? "99+" : aiWaiting}</span> : null}
      </button>
      <div className="nx-rail-sep" />
      {globalItems.map(renderItem)}
      {hostItems.length > 0 && <div className="nx-rail-sep" role="separator" aria-label={t("当前主机")} />}
      {hostItems.map(renderItem)}
      <div className="nx-spacer" />
      <div className="nx-rail-sep" />
      {railBottom.map((it) => (
        <button
          key={it.key}
          className={`nx-rail-btn ${railActive === it.key ? "is-active" : ""}`}
          data-tip={it.hint}
          aria-label={it.label}
          onClick={() => {
            if (overlaySidebars) setOverlayDock(null);
            it.onClick();
          }}
        >
          <it.icon size={17} />
        </button>
      ))}
    </nav>
  );
}
