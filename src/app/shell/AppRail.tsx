import { useRef, useState, type MouseEvent as ReactMouseEvent } from "react";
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
  IconLayers,
  IconList,
  IconMonitor,
  IconMore,
  IconNetwork,
  IconServer,
  IconSearch,
  IconSettings,
  IconSparkles,
  IconShieldCheck,
  Logo,
} from "../../ui/icons";
import { ContextMenu, type ContextMenuState } from "../../ui/ContextMenu";
import { useRailFit } from "./railFit";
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
  // Sync waits for a sign-in. The rail says so as well, because the status bar is hidden on a phone in landscape.
  syncSignIn?: boolean;
  // What the header offers, set while landscape fullscreen hides it: the rail then carries these entries as well.
  headerActions?: {
    onOpenPalette: () => void;
    onOpenWorkspaceSwitcher: (anchor: HTMLElement) => void;
    onOpenAi: () => void;
  };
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
  syncSignIn = false,
  headerActions,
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
  const navRef = useRef<HTMLElement>(null);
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
    badge?: number | "!";
    // attention marks a badge that counts things waiting for the user.
    attention?: boolean;
    active?: boolean;
    aria?: { "aria-current"?: "true"; "aria-pressed"?: boolean; "aria-label"?: string };
    // keepsDrawer leaves the overlay drawer alone: the item opens a drawer itself, or only closes the overview.
    keepsDrawer?: boolean;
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

  const railBottom: RailItem[] = [
    { key: "devices", label: t("Devices"), hint: t("Enrolled devices and remote terminals"), icon: IconMonitor, onClick: actions.openDevices },
    { key: "audit", label: t("Audit log"), hint: t("Records of user and AI actions"), icon: IconShieldCheck, onClick: actions.openAudit },
    { key: "settings", label: t("Settings"), hint: t("Appearance, shortcuts, AI, vault, sync"), icon: IconSettings, onClick: actions.openSettings,
      ...(syncSignIn ? { hint: t("Sync stopped · Sign in again"), badge: "!" as const, attention: true, aria: { "aria-label": `${t("Settings")} · ${t("Sync stopped · Sign in again")}` }, onClick: actions.openSyncSettings } : {}) },
  ];

  const headerItems: RailItem[] = headerActions
    ? [
        {
          key: "palette",
          label: t("Jump palette"),
          hint: t("Search sessions, hosts or commands"),
          icon: IconSearch,
          onClick: headerActions.onOpenPalette,
        },
        {
          key: "workspaces",
          label: t("Switch workspace"),
          hint: workspace?.title ?? t("Workspace"),
          icon: IconLayers,
          onClick: () => {
            if (navRef.current) headerActions.onOpenWorkspaceSwitcher(navRef.current);
          },
        },
        ...(workspace?.kind === "ai"
          ? []
          : [{
              key: "assistant",
              label: t("AI assistant"),
              hint: aiWaiting > 0
                ? t("AI assistant: {count} items awaiting your confirmation or reply", { count: aiWaiting })
                : t("AI assistant"),
              icon: IconSparkles,
              badge: aiWaiting,
              attention: true,
              onClick: headerActions.onOpenAi,
            }]),
      ]
    : [];

  const mainItems: RailItem[] = [
    ...headerItems,
    ...railPanels.map((panel) => ({
      ...panel,
      active: railActive === panel.key,
      aria: { "aria-current": railActive === panel.key ? ("true" as const) : undefined },
      keepsDrawer: true,
      onClick: () => openPanel(panel.key),
    })),
    {
      key: "home",
      label: t("Terminal overview"),
      hint: needsMe > 0 ? t("All terminals at a glance ({needsMe} need attention)", { needsMe }) : t("All terminals at a glance"),
      icon: IconDashboard,
      active: homeOpen,
      aria: { "aria-pressed": homeOpen },
      keepsDrawer: homeOpen,
      badge: needsMe,
      attention: true,
      onClick: () => (homeOpen ? hideMobileHome() : showMobileHome()),
    },
    {
      key: "ai-console",
      label: t("AI assistant workspace"),
      hint: aiWaiting > 0
        ? t("Run several AI assistants across hosts; {aiWaiting} waiting for you", { aiWaiting })
        : t("Run several AI assistants across hosts"),
      icon: IconSparkles,
      active: aiConsoleActive,
      aria: { "aria-current": aiConsoleActive ? "true" : undefined },
      badge: aiWaiting,
      attention: true,
      onClick: () => {
        hideMobileHome();
        openAiWorkspace();
      },
    },
  ];

  const allItems = [...mainItems, ...globalItems, ...hostItems, ...railBottom];
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const fit = useRailFit(navRef, allItems.map((it) => it.key), hostItems.length > 0 ? 3 : 2);
  const hidden = allItems.filter((it) => fit.overflow.has(it.key));

  const activate = (it: RailItem) => {
    // Overlay drawers would otherwise stay on top of the page the rail item opens.
    if (overlaySidebars && !it.keepsDrawer) setOverlayDock(null);
    it.onClick();
  };

  const renderItem = (it: RailItem) => fit.overflow.has(it.key) ? null : (
    <button
      key={it.key}
      className={`nx-rail-btn ${it.active ? "is-active" : ""}`}
      data-tip={tip(it.label, it.hint)}
      aria-label={it.label}
      {...it.aria}
      onClick={() => activate(it)}
    >
      <it.icon size={17} />
      {it.badge ? <span className={`nx-rail-count ${it.attention ? "is-attention" : ""}`} aria-hidden>{typeof it.badge === "number" && it.badge > 99 ? "99+" : it.badge}</span> : null}
    </button>
  );

  const openMore = (event: ReactMouseEvent<HTMLElement>) => {
    const rect = event.currentTarget.getBoundingClientRect();
    setMenu({
      x: rect.right,
      y: rect.top,
      title: t("More"),
      items: hidden.map((it) => ({
        kind: "item",
        label: it.label,
        icon: <it.icon size={15} />,
        accel: it.badge ? String(it.badge) : undefined,
        onSelect: () => activate(it),
      })),
    });
  };

  return (
    <nav ref={navRef} className="nx-rail" data-density={fit.density} aria-label={t("Main navigation")}>
      <div className="mb-2 flex items-center justify-center nx-rail-btn" data-tip="NexTerm">
        <Logo size={26} />
      </div>
      {mainItems.map(renderItem)}
      <div className="nx-rail-sep" />
      {globalItems.map(renderItem)}
      {hostItems.length > 0 && <div className="nx-rail-sep" role="separator" aria-label={t("Current host")} />}
      {hostItems.map(renderItem)}
      <div className="nx-spacer" />
      <div className="nx-rail-sep" />
      {railBottom.slice(0, -1).map(renderItem)}
      {hidden.length > 0 && (
        <button
          type="button"
          className="nx-rail-btn"
          data-tip={t("More")}
          aria-label={t("More")}
          aria-haspopup="menu"
          onClick={openMore}
        >
          <IconMore size={17} />
        </button>
      )}
      {railBottom.slice(-1).map(renderItem)}
      <ContextMenu state={menu} onClose={() => setMenu(null)} />
    </nav>
  );
}
