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

  // A click on a panel button opens the sidebar on that panel or switches to it. In a host workspace with a file tree,
  // a click on the panel already shown returns to the file tree; elsewhere it collapses the docked sidebar, as there
  // is no other view to return to. Mod+B and the pane header still collapse it everywhere.
  // The rail tooltip is the only place the name shows on hover, so every tip leads with it.
  const tip = (label: string, hint: string) => `${label} · ${hint}`;

  const openPanel = (key: "assets" | "credentials") => {
    if (!overlaySidebars && leftDockOpen && !homeOpen && !hostTools && railActive === key) {
      setLeftOpen(false);
      return;
    }
    leaveHomeForDockedPanel();
    if (showLeftPanel(key, leftDockOpen)) setLeftOpen(true);
  };
  const returnsToFiles = (key: string) => hostTools && railActive === key;

  const railPanels: {
    key: "assets" | "credentials";
    label: string;
    hint: string;
    icon: typeof IconServer;
  }[] = [
    {
      key: "assets",
      label: t("Assets"),
      hint: returnsToFiles("assets") ? t("Click again to return to the file tree") : t("Hosts and databases"),
      icon: IconServer,
    },
    {
      key: "credentials",
      label: t("Credentials"),
      hint: returnsToFiles("credentials") ? t("Click again to return to the file tree") : t("Passwords and private keys"),
      icon: IconKey,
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
      label: t("Terminal history"),
      hint: hasHost && workspace?.assetId ? t("Search this host's terminal output") : t("Search past terminal output"),
      icon: IconClock,
      onClick: openHistory,
    },
    {
      key: "ai-workbench",
      label: t("AI workbench"),
      hint: hasHost && workspace?.assetId ? t("AI conversations of this host") : t("All AI conversations"),
      icon: IconBot,
      onClick: openAiWorkbench,
    },
    ...(hasDbAssets
      ? [
          {
            key: "db",
            label: t("Databases"),
            hint: t("Query MySQL / PostgreSQL / Redis assets"),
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
      label: t("Background sessions"),
      hint: backgroundCount
        ? t("{backgroundCount} running on this host", { backgroundCount })
        : t("Take over this host's background sessions"),
      icon: IconActivity,
      onClick: openBackground,
      badge: backgroundCount ?? undefined,
    }] : []),
    ...(hasHostDetail
      ? [
          {
            key: "host-detail",
            label: t("Host details"),
            hint: t("Sessions, containers, ports, processes, metrics"),
            icon: IconInfo,
            onClick: () => openHostDetail(hostAssetId),
          },
        ]
      : []),
    ...(hostTools
      ? [
          {
            key: "docker",
            label: t("Containers"),
            hint: t("Status, logs and container terminals"),
            icon: IconBox,
            onClick: openDocker,
          },
        ]
      : []),
    ...(!hostTools || mountUnavailableReason()
      ? []
      : [{
          key: "mount",
          label: t("Disk mount"),
          hint: t("Mount a remote directory as a local disk"),
          icon: IconDrive,
          onClick: openMount,
        }]),
    ...(hostTools
      ? [
          {
            key: "forward",
            label: t("Port forwarding"),
            hint: t("Local, remote and SOCKS5 forwarding"),
            icon: IconNetwork,
            onClick: openForward,
          },
          {
            key: "logs",
            label: t("Logs"),
            hint: t("Tail log files, journalctl or container logs"),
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
      data-tip={tip(it.label, it.hint)}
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
    { key: "devices", label: t("Devices"), hint: t("Enrolled devices and remote terminals"), icon: IconMonitor, onClick: actions.openDevices },
    { key: "audit", label: t("Audit log"), hint: t("Records of user and AI actions"), icon: IconShieldCheck, onClick: actions.openAudit },
    { key: "settings", label: t("Settings"), hint: t("Appearance, shortcuts, AI, vault, sync"), icon: IconSettings, onClick: actions.openSettings },
  ];

  return (
    <nav className="nx-rail" aria-label={t("Main navigation")}>
      <div className="mb-2 flex items-center justify-center nx-rail-btn" data-tip="NexTerm">
        <Logo size={26} />
      </div>
      {railPanels.map((it) => (
        <button
          key={it.key}
          className={`nx-rail-btn ${railActive === it.key ? "is-active" : ""}`}
          data-tip={tip(it.label, it.hint)}
          aria-label={it.label}
          aria-current={railActive === it.key ? "true" : undefined}
          onClick={() => openPanel(it.key)}
        >
          <it.icon size={17} />
        </button>
      ))}
      <button
        className={`nx-rail-btn ${homeOpen ? "is-active" : ""}`}
        data-tip={tip(
          t("Terminal overview"),
          needsMe > 0 ? t("All terminals at a glance ({needsMe} need attention)", { needsMe }) : t("All terminals at a glance"),
        )}
        aria-label={t("Terminal overview")}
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
        data-tip={tip(
          t("AI assistant workspace"),
          aiWaiting > 0
            ? t("Run several AI assistants across hosts; {aiWaiting} waiting for you", { aiWaiting })
            : t("Run several AI assistants across hosts"),
        )}
        aria-label={t("AI assistant workspace")}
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
      {hostItems.length > 0 && <div className="nx-rail-sep" role="separator" aria-label={t("Current host")} />}
      {hostItems.map(renderItem)}
      <div className="nx-spacer" />
      <div className="nx-rail-sep" />
      {railBottom.map((it) => (
        <button
          key={it.key}
          className={`nx-rail-btn ${railActive === it.key ? "is-active" : ""}`}
          data-tip={tip(it.label, it.hint)}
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
