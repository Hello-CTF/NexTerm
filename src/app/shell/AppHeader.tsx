import { type ReactNode } from "react";
import {
  useUi,
  sessionStatusText,
  isSessionSuspect,
  useSessionLiveness,
  useSessionStatus,
  type AppTab,
  type Workspace,
} from "../store";
import { type SessionInfo } from "../../ipc/commands";
import { wailsDragRegionStyle, wailsNoDragRegionStyle } from "../platform";
import { formatBinding, useKeybindings } from "../keybindings";
import { isTouchShell } from "./shellMode";
import { useShell } from "./useShell";
import { useAssetProductionClassification } from "../../features/production/productionSettings";
import { InboxButton } from "../../features/inbox/InboxButton";
import { useAiNeedsInputCount } from "../../features/ai/aiNeedsInput";
import {
  IconCheckCircle,
  IconChevronDown,
  IconCommand,
  IconDatabase,
  IconInfo,
  IconLayers,
  IconLoader,
  IconSearch,
  IconSettings,
  IconSparkles,
  IconXCircle,
  assetIcon,
} from "../../ui/icons";
import { t } from "../../i18n";

export function workspaceIcon(w: Workspace) {
  if (w.kind === "db") return w.dbKind === "redis" ? IconLayers : IconDatabase;
  if (w.kind === "tools") return IconSettings;
  if (w.kind === "ai") return IconSparkles;
  return assetIcon(w.assetKind ?? "ssh");
}

function WorkspaceStatusGlyph({ status, liveness }: { status: SessionInfo["status"] | undefined; liveness: string | null | undefined }) {
  if (status === undefined) return null;
  const suspect = isSessionSuspect(status, liveness);
  const tone =
    status === "connected" && !suspect ? "is-ok" : status === "failed" ? "is-bad" : "is-warn";
  return (
    <span className={`nx-ws-status ${tone}`} role="img" aria-label={sessionStatusText(status, liveness)} title={sessionStatusText(status, liveness)}>
      {suspect ? (
        <IconInfo size={11} />
      ) : status === "connected" ? (
        <IconCheckCircle size={11} />
      ) : status === "failed" ? (
        <IconXCircle size={11} />
      ) : status === "disconnected" ? (
        <IconInfo size={11} />
      ) : (
        <IconLoader size={11} className="animate-spin" />
      )}
    </span>
  );
}

function HeaderProductionMarker({ tab }: { tab: AppTab | null }) {
  const sessionId = tab?.kind === "terminal" ? tab.sessionId : undefined;
  const assetId = useUi((s) => (sessionId ? s.sessions.find((x) => x.id === sessionId)?.assetId : undefined));
  const classification = useAssetProductionClassification(assetId);
  if (!classification?.production) return null;
  const label = t("Production environment: {environment}", { environment: classification.environment });
  return (
    <span className="nx-badge nx-badge-red shrink-0" title={label} aria-label={label} role="img">
      {t("Production environment")}
    </span>
  );
}

// bindingKeys splits a formatted binding such as "Ctrl+Shift+K" into its keys, keeping a literal "+" key.
function bindingKeys(binding: string | null): string[] {
  if (!binding) return [];
  return formatBinding(binding).split(/\+(?!$)/).filter(Boolean);
}

export interface AppHeaderProps {
  ws: Workspace | null | undefined;
  activeTab: AppTab | null;
  rightDockOpen: boolean;
  commandPaletteLabel: string;
  onOpenWorkspaceSwitcher: (anchor: HTMLElement) => void;
  onToggleRight: () => void;
  onOpenPalette: () => void;
  // leadingWindowControls is the macOS traffic-light group placed to the left of the NexTerm title.
  leadingWindowControls?: ReactNode;
  // windowControls is the Windows/Linux minimise/maximise/close group on the right; the mobile shell has none.
  windowControls?: ReactNode;
}

export function AppHeader({
  ws,
  activeTab,
  rightDockOpen,
  commandPaletteLabel,
  onOpenWorkspaceSwitcher,
  onToggleRight,
  onOpenPalette,
  leadingWindowControls,
  windowControls,
}: AppHeaderProps) {
  const ActiveWsIcon = ws ? workspaceIcon(ws) : null;
  const wsStatus = useSessionStatus(ws?.sessionId);
  const wsLiveness = useSessionLiveness(ws?.sessionId);
  const mobile = useShell() === "mobile";
  const paletteKeys = bindingKeys(useKeybindings().commandPalette);
  const paletteLabel = t("Jump palette ({commandPaletteLabel})", { commandPaletteLabel });
  // An approval or question waiting in the AI panel is shown on its button, which matters most while the panel is closed.
  const aiWaiting = useAiNeedsInputCount();
  const aiLabel = aiWaiting > 0 ? t("AI assistant: {count} items awaiting your confirmation or reply", { count: aiWaiting }) : t("AI assistant");
  return (
    <header
      className="nx-app-header flex h-[36px] shrink-0 items-center gap-2 border-b border-neutral-800/60 bg-neutral-950 pl-2.5 pr-2.5"
      data-wails-drag-region style={wailsDragRegionStyle}
    >
      {leadingWindowControls}
      <span
        className="nx-app-name text-[12.5px] font-semibold tracking-tight text-neutral-100"
        data-wails-drag-region style={wailsDragRegionStyle}
      >
        NexTerm
      </span>
      {ws ? (
        <>
          <button
            type="button"
            className="nx-ws-switch"
            style={wailsNoDragRegionStyle}
            aria-haspopup="menu"
            aria-label={t("Switch workspace, current: {title}", { title: ws.title })}
            title={t("Switch workspace")}
            onClick={(event) => onOpenWorkspaceSwitcher(event.currentTarget)}
          >
            {ActiveWsIcon ? <ActiveWsIcon size={13} /> : null}
            <span className="truncate">{ws.title}</span>
            <WorkspaceStatusGlyph status={wsStatus} liveness={wsLiveness} />
            <IconChevronDown size={12} />
          </button>
          <span
            className="nx-header-crumb flex min-w-0 items-center gap-1.5 text-xs text-neutral-500"
            data-wails-drag-region style={wailsDragRegionStyle}
          >
            <span className="text-neutral-600" data-wails-drag-region style={wailsDragRegionStyle}>
              /
            </span>
            <span
              className="truncate font-medium text-neutral-300"
              data-wails-drag-region style={wailsDragRegionStyle}
            >
              {activeTab?.title ?? t("Workspace")}
            </span>
            <HeaderProductionMarker tab={activeTab} />
          </span>
        </>
      ) : (
        <span
          className="nx-header-hint text-xs text-neutral-500"
          data-wails-drag-region style={wailsDragRegionStyle}
        >
          {isTouchShell()
            ? t("No workspaces yet. Open the asset list and double-tap an asset to connect to a host.")
            : t("No workspaces yet. Double-click an asset on the left to connect to a host.")}
        </span>
      )}
      <div className="nx-spacer" data-wails-drag-region style={wailsDragRegionStyle} />
      {!mobile && (
        <button
          type="button"
          className="nx-header-search"
          style={wailsNoDragRegionStyle}
          title={paletteLabel}
          aria-label={paletteLabel}
          onClick={onOpenPalette}
        >
          <IconSearch size={13} className="shrink-0" />
          <span className="nx-header-search-text">{t("Search sessions, hosts or commands")}</span>
          {paletteKeys.length > 0 && (
            <span className="nx-header-search-keys" aria-hidden="true">
              {paletteKeys.map((key, index) => (
                <kbd key={index} className="nx-kbd">{key}</kbd>
              ))}
            </span>
          )}
        </button>
      )}
      <InboxButton />
      {ws?.kind !== "ai" && (
      <button
        className={`nx-icon-btn relative ${rightDockOpen ? "is-active" : ""}`} style={wailsNoDragRegionStyle}
        title={aiLabel}
        aria-label={aiLabel}
        aria-pressed={rightDockOpen}
        onClick={onToggleRight}
      >
        <IconSparkles size={15} />
        {aiWaiting > 0 && (
          <span
            className="absolute -right-0.5 -top-0.5 min-w-[14px] rounded-full bg-amber-400 px-[3px] text-center text-[9.5px] font-semibold leading-[14px] text-neutral-950"
            data-ai-needs-input={aiWaiting}
            aria-hidden="true"
            style={wailsNoDragRegionStyle}
          >
            {aiWaiting > 99 ? "99+" : aiWaiting}
          </span>
        )}
      </button>
      )}
      {mobile && (
        <button
          className="nx-icon-btn" style={wailsNoDragRegionStyle}
          title={paletteLabel}
          aria-label={paletteLabel}
          onClick={onOpenPalette}
        >
          <IconCommand size={15} />
        </button>
      )}
      {windowControls}
    </header>
  );
}
