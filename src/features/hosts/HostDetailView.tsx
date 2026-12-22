// Host detail page: one host's sessions, containers, databases and metrics on one page, for assets and fleet devices.
// It reads existing APIs only. Opening the page never connects; "Open workspace" opens or switches to the host's workspace
// without creating a terminal, like selecting the host in the asset tree.

import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { connectAsset, connectDevice, DB_KIND_LABEL, dbKindOf, useUi } from "../../app/store";
import { copyHostDeepLink } from "../../app/deepLink";
import { assetApi, type Asset } from "../../ipc/commands";
import { isTouchShell } from "../../app/shell";
import { WEB } from "../../ipc/env";
import type { FleetDevice } from "../../ipc/fleetApi";
import { describeError } from "../../ui/errorText";
import { IconActivity, IconBell, IconGlobe, IconInfo, IconMonitor, IconServer, IconTerminal } from "../../ui/icons";
import { useAssetProductionClassification } from "../production/productionSettings";
import { fleetClient } from "../fleet/clients";
import { DeviceAlertsCard } from "../fleet/DeviceAlertsCard";
import { DeviceDiagnosticsSection } from "../fleet/DeviceDiagnosticsSection";
import { deviceOpenBlockReason } from "../fleet/DeviceTreeSection";
import { formatTime, isOnline, relativeTime } from "../fleet/format";
import { MetricsPanel } from "../fleet/MetricsPanel";
import { useFleetAccount } from "../fleet/useFleetAccount";
import { showSettingsSection } from "../settings/settingsNavigation";
import {
  databaseRelation,
  DATABASE_RELATION_LABEL,
  deviceIdOfHost,
  hasJump,
  hostAddress,
  hostDetailTitle,
  hostWorkspaceOf,
  isHostAssetKind,
  openHostDetail,
  relatedDatabases,
  setHostDetailTitle,
  tunnelHostOf,
} from "./hostDetail";
import { HostDetailTabs } from "./HostOutputSearch";
import { PortsSection } from "./PortsSection";
import { ProcessesSection } from "./ProcessesSection";
import { ContainersSection, DatabasesSection, HostSection, SectionHint, SessionsSection, SshHealthSection } from "./HostSections";
import type { ListFocus } from "./listControls";
import { t } from "../../i18n";

const ASSET_KIND_LABEL: Record<string, string> = {
  ssh: "SSH",
  winrm: "WinRM",
  local: t("This computer"),
  device: t("Managed device"),
};

// Short cards share rows; the tables (metrics, ports, processes) follow at full width so their columns stay legible.
const SECTION_GRID = "grid grid-cols-[repeat(auto-fit,minmax(min(100%,20rem),1fr))] items-start gap-3";

// Overview stacks the summary cards two to a column, so short cards share a column instead of leaving empty space
// beside a taller neighbour. Columns wrap onto their own rows when the pane is narrow.
function Overview({ cards, wide }: { cards: ReactNode[]; wide: ReactNode }) {
  const present = cards.filter(Boolean);
  const columns: ReactNode[][] = [];
  for (let index = 0; index < present.length; index += 2) columns.push(present.slice(index, index + 2));
  return (
    <div className="flex flex-col gap-3">
      <div className={SECTION_GRID}>
        {columns.map((column, index) => (
          <div key={index} className="flex min-w-0 flex-col gap-3">
            {column}
          </div>
        ))}
      </div>
      {wide}
    </div>
  );
}

// useListLinks connects the ports and processes lists: a PID in the ports list opens its process, a port in the
// processes list opens it among the ports.
function useListLinks() {
  const nonce = useRef(0);
  const [portFocus, setPortFocus] = useState<ListFocus<number> | null>(null);
  const [processFocus, setProcessFocus] = useState<ListFocus<number> | null>(null);
  const showPort = useCallback((port: number) => setPortFocus({ value: port, nonce: ++nonce.current }), []);
  const showProcess = useCallback((pid: number) => setProcessFocus({ value: pid, nonce: ++nonce.current }), []);
  return { portFocus, processFocus, showPort, showProcess };
}

function Page({ children }: { children: ReactNode }) {
  return (
    <div className="nx-pane" data-testid="host-detail">
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex w-full max-w-[1440px] flex-col gap-3 px-3 py-3 sm:px-4">{children}</div>
      </div>
    </div>
  );
}

// Notice is the full-page state for a host that cannot be shown: loading, missing, no permission or an error.
function Notice({ title, hint, action }: { title: string; hint?: string; action?: ReactNode }) {
  return (
    <Page>
      <div className="flex flex-col items-center gap-2 px-4 py-10 text-center" role="status">
        <div className="nx-empty-icon">
          <IconServer size={18} />
        </div>
        <div className="max-w-full text-[13.5px] font-semibold text-neutral-100 [overflow-wrap:anywhere]">{title}</div>
        {hint && <div className="max-w-[420px] text-[12px] leading-relaxed text-neutral-500 [overflow-wrap:anywhere]">{hint}</div>}
        {action}
      </div>
    </Page>
  );
}

function Header({
  icon,
  name,
  badges,
  subtitle,
  actions,
}: {
  icon: ReactNode;
  name: string;
  badges?: ReactNode;
  subtitle?: ReactNode;
  actions: ReactNode;
}) {
  return (
    <header className="flex min-w-0 flex-col gap-2">
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <span className="shrink-0 text-neutral-400">{icon}</span>
        <h2 className="m-0 min-w-0 text-[15px] [overflow-wrap:anywhere] font-semibold text-neutral-100" data-testid="host-detail-name">
          {name}
        </h2>
        {badges}
      </div>
      {subtitle && <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-[12px] text-neutral-400">{subtitle}</div>}
      <div className="flex flex-wrap items-center gap-1.5">{actions}</div>
    </header>
  );
}

function CopyLinkButton({ assetId }: { assetId: string }) {
  // nexterm:// links open the desktop and mobile apps; a page in the browser cannot be opened by one.
  if (WEB) return null;
  return (
    <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => copyHostDeepLink(assetId)}>
      <IconGlobe size={11} />
      {t("Copy link")}
    </button>
  );
}

export function HostDetailView({ assetId, visible }: { assetId: string | undefined; visible: boolean }) {
  if (!assetId) return <Notice title={t("No host selected")} hint={isTouchShell() ? t("In a host workspace, tap \"Host details\" in the navigation bar, or choose \"Host details\" in the menu of a host in the asset tree.") : t("In a host workspace, click \"Host details\" in the left navigation bar, or right-click a host in the asset tree and choose \"Host details\".")} />;
  const deviceId = deviceIdOfHost(assetId);
  return deviceId ? (
    <DeviceDetail key={assetId} assetId={assetId} deviceId={deviceId} visible={visible} />
  ) : (
    <AssetDetail key={assetId} assetId={assetId} visible={visible} />
  );
}

function AssetDetail({ assetId, visible }: { assetId: string; visible: boolean }) {
  const assetsQuery = useQuery({ queryKey: ["assets"], queryFn: () => assetApi.list() });
  const assets = assetsQuery.data;
  const asset = assets?.find((item) => item.id === assetId && !item.deletedAt);
  if (!assets) {
    if (assetsQuery.isError) {
      return (
        <Notice
          title={t("Failed to load host information")}
          hint={describeError(assetsQuery.error)}
          action={
            <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => void assetsQuery.refetch()}>
              {t("Retry")}
            </button>
          }
        />
      );
    }
    return <Notice title={t("Loading host information…")} />;
  }
  if (!asset) return <Notice title={t("The asset does not exist or has been deleted")} hint={t("This asset may have been deleted, may not have synced to this machine yet, or the current account may not have access.")} />;
  if (dbKindOf(asset.kind)) return <DatabaseAssetDetail asset={asset} assets={assets} visible={visible} />;
  return <HostAssetDetail asset={asset} assets={assets} visible={visible} />;
}

function ProductionBadge({ assetId }: { assetId: string }) {
  const classification = useAssetProductionClassification(assetId);
  if (!classification?.production) return null;
  return (
    <span className="nx-badge nx-badge-amber shrink-0" title={t("Environment: {environment}", { environment: classification.environment })}>
      {t("Production")}
    </span>
  );
}

function HostAssetDetail({ asset, assets, visible }: { asset: Asset; assets: readonly Asset[]; visible: boolean }) {
  const workspace = useUi((state) => hostWorkspaceOf(state.workspaces, asset.id));
  const databases = useMemo(() => relatedDatabases(asset, assets), [asset, assets]);
  const relations = useMemo(() => {
    const labels: Record<string, string> = {};
    for (const database of databases) {
      const relation = databaseRelation(asset, database);
      if (relation) labels[database.id] = DATABASE_RELATION_LABEL[relation];
    }
    return labels;
  }, [asset, databases]);
  useEffect(() => setHostDetailTitle(asset.id, hostDetailTitle(asset.name, false)), [asset.id, asset.name]);
  const address = hostAddress(asset);
  const kindLabel = ASSET_KIND_LABEL[asset.kind] ?? asset.kind;
  const hostKind = isHostAssetKind(asset.kind);
  const dockerCapable = asset.kind === "ssh" || asset.kind === "local";
  const links = useListLinks();
  return (
    <Page>
      <Header
        icon={<IconServer size={16} />}
        name={asset.name}
        badges={
          <>
            <span className="nx-badge shrink-0">{kindLabel}</span>
            <ProductionBadge assetId={asset.id} />
          </>
        }
        subtitle={
          <>
            {address && <span className="min-w-0 font-mono [overflow-wrap:anywhere]">{address}</span>}
            {asset.note && <span className="min-w-0 [overflow-wrap:anywhere]">{asset.note}</span>}
          </>
        }
        actions={
          <>
            {hostKind && (
              <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" onClick={() => void connectAsset(asset)}>
                <IconTerminal size={11} />
                {workspace ? t("Switch to workspace") : t("Open workspace")}
              </button>
            )}
            <CopyLinkButton assetId={asset.id} />
          </>
        }
      />
      <HostDetailTabs
        assetId={asset.id}
        overview={
          <Overview
            cards={[
              <SessionsSection key="sessions" workspace={workspace} />,
              dockerCapable && <ContainersSection key="containers" workspace={workspace} visible={visible} />,
              <DatabasesSection
                key="databases"
                databases={databases}
                relations={relations}
                visible={visible}
                emptyHint={t("No database assets go through this host or point to its address.")}
              />,
              asset.kind === "ssh" ? (
                <SshHealthSection key="health" assetId={asset.id} workspace={workspace} viaJump={hasJump(asset)} />
              ) : (
                <HostSection key="metrics" title={t("Metrics")} icon={<IconActivity size={14} />} testId="host-metrics">
                  <SectionHint>{asset.kind === "local" ? t("Metrics are not collected on this device.") : t("Metrics are not collected for this type of host.")}</SectionHint>
                </HostSection>
              ),
            ]}
            wide={
              <>
                <PortsSection
                  workspace={workspace}
                  visible={visible}
                  hostName={asset.name}
                  focus={links.portFocus}
                  onShowProcess={links.showProcess}
                />
                <ProcessesSection
                  workspace={workspace}
                  visible={visible}
                  hostName={asset.name}
                  focus={links.processFocus}
                  onShowPort={links.showPort}
                />
              </>
            }
          />
        }
      />
    </Page>
  );
}

function DatabaseAssetDetail({ asset, assets, visible }: { asset: Asset; assets: readonly Asset[]; visible: boolean }) {
  const tunnel = tunnelHostOf(asset, assets);
  const dbKind = dbKindOf(asset.kind);
  const viaAssetId = typeof asset.options?.viaAssetId === "string" ? asset.options.viaAssetId : "";
  useEffect(() => setHostDetailTitle(asset.id, hostDetailTitle(asset.name, true)), [asset.id, asset.name]);
  return (
    <Page>
      <Header
        icon={<IconServer size={16} />}
        name={asset.name}
        badges={
          <>
            {dbKind && <span className="nx-badge shrink-0">{DB_KIND_LABEL[dbKind]}</span>}
            <ProductionBadge assetId={asset.id} />
          </>
        }
        subtitle={
          tunnel ? (
            <span>
              {t("via {value}", { value: " " })}
              <button type="button" className="nx-link" onClick={() => openHostDetail(tunnel.id)}>
                {tunnel.name}
              </button>{t("{value} connection", { value: " " })}
            </span>
          ) : viaAssetId ? (
            <span className="text-amber-300">{t("The host used as the route has been deleted")}</span>
          ) : undefined
        }
        actions={<CopyLinkButton assetId={asset.id} />}
      />
      <div className={SECTION_GRID}>
        <DatabasesSection databases={[asset]} visible={visible} emptyHint="" />
      </div>
    </Page>
  );
}

const PLATFORM_LABELS: Record<string, string> = { darwin: "macOS", linux: "Linux", windows: "Windows" };

function openAccountSyncSettings(): void {
  useUi.getState().addTab({ id: "settings", kind: "settings", title: t("Settings"), closable: true });
  showSettingsSection("settings-account");
}

function openDevicesTab(): void {
  useUi.getState().addTab({ id: "devices", kind: "devices", title: t("Devices"), closable: true });
}

function DeviceDetail({ assetId, deviceId, visible }: { assetId: string; deviceId: string; visible: boolean }) {
  const account = useFleetAccount();
  const userId = account.userId;
  // Same query as the asset tree's device rows, so both share one cache and refresh cadence.
  const devicesQuery = useQuery({
    queryKey: ["fleet-devices", userId],
    queryFn: () => fleetClient().devices(),
    enabled: Boolean(userId),
    refetchOnWindowFocus: false,
    refetchInterval: WEB ? 60_000 : 30_000,
  });
  if (account.loading) return <Notice title={t("Loading device information…")} />;
  if (!userId) {
    return (
      <Notice
        title={t("Sign in to a server account to view devices")}
        hint={t("Managed devices belong to a server account. Sign in under \"Settings > Account and sync\" to view this device.")}
        action={
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={openAccountSyncSettings}>
            {t("Go to \"Settings > Account and sync\" to sign in")}
          </button>
        }
      />
    );
  }
  if (devicesQuery.isError && !devicesQuery.data) {
    return (
      <Notice
        title={t("Failed to load device information")}
        hint={describeError(devicesQuery.error)}
        action={
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => void devicesQuery.refetch()}>
            {t("Retry")}
          </button>
        }
      />
    );
  }
  if (!devicesQuery.data) return <Notice title={t("Loading device information…")} />;
  const device = devicesQuery.data.devices.find((item) => item.id === deviceId);
  if (!device) {
    return <Notice title={t("Cannot view this device")} hint={t("The device does not exist or does not belong to the current account. Only the device owner and super administrators can view it.")} />;
  }
  return <DeviceHostDetail assetId={assetId} device={device} isAdmin={account.isAdmin} visible={visible} />;
}

function DeviceHostDetail({
  assetId,
  device,
  isAdmin,
  visible,
}: {
  assetId: string;
  device: FleetDevice;
  isAdmin: boolean;
  visible: boolean;
}) {
  const workspace = useUi((state) => hostWorkspaceOf(state.workspaces, assetId));
  const links = useListLinks();
  useEffect(() => setHostDetailTitle(assetId, hostDetailTitle(device.name, false)), [assetId, device.name]);
  const now = Date.now();
  const agent = device.agent;
  const revoked = device.revoked_at !== 0;
  const lastSeenAt = agent?.last_seen_at || device.last_seen_at;
  const online = !revoked && Boolean(agent) && isOnline(lastSeenAt, now);
  const blockReason = deviceOpenBlockReason(device, online);
  const status = revoked ? t("Enrollment revoked") : !agent ? t("Device agent not installed") : online ? t("Online") : t("Offline");
  const statusTone = revoked ? "text-red-300" : online ? "text-green-300" : "text-neutral-400";
  const subtitleParts: { key: string; text: string; className?: string; title?: string }[] = [];
  if (agent?.platform) subtitleParts.push({ key: "platform", text: PLATFORM_LABELS[agent.platform.toLowerCase()] ?? agent.platform });
  if (agent?.app_version) subtitleParts.push({ key: "version", text: `v${agent.app_version.replace(/^v/i, "")}` });
  if (revoked) subtitleParts.push({ key: "seen", text: t("Revoked on {value}", { value: formatTime(device.revoked_at) }), className: "text-red-300" });
  else if (lastSeenAt) subtitleParts.push({ key: "seen", text: t("Reported by {value}", { value: relativeTime(lastSeenAt, now) }), title: formatTime(lastSeenAt) });
  else subtitleParts.push({ key: "seen", text: t("Not reported yet") });
  if (agent) {
    subtitleParts.push({
      key: "terminal",
      text: agent.terminal_enabled ? t("Remote terminal on") : t("Remote terminal off"),
      className: agent.terminal_enabled ? undefined : "text-amber-300",
    });
  }
  return (
    <Page>
      <Header
        icon={<IconMonitor size={16} />}
        name={device.name}
        badges={
          <>
            <span className="nx-badge shrink-0">{ASSET_KIND_LABEL.device}</span>
            <span className={`inline-flex shrink-0 items-center gap-1.5 text-[12px] ${statusTone}`} data-testid="host-device-status">
              <span className="nx-dot" aria-hidden="true" />
              {status}
            </span>
            {isAdmin && device.owner && <span className="nx-badge nx-badge-blue min-w-0 max-w-full truncate" title={device.owner.username}>{device.owner.username}</span>}
          </>
        }
        subtitle={
          subtitleParts.map((part, index) => (
            <span key={part.key} className={part.className} title={part.title}>
              {index > 0 && "· "}
              {part.text}
            </span>
          ))
        }
        actions={
          <>
            <button
              type="button"
              className="nx-btn nx-btn-primary nx-btn-sm"
              disabled={blockReason !== null}
              title={blockReason ?? undefined}
              onClick={() => void connectDevice(device)}
            >
              <IconTerminal size={11} />
              {workspace ? t("Switch to workspace") : t("Open workspace")}
            </button>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={openDevicesTab}>
              <IconInfo size={11} />
              {t("Devices")}
            </button>
            <CopyLinkButton assetId={assetId} />
          </>
        }
      />
      {blockReason && !revoked && <p className="nx-hint m-0 text-[12px]" role="note">{blockReason}</p>}
      <HostDetailTabs
        assetId={assetId}
        overview={
          <Overview
            cards={[
              <SessionsSection key="sessions" workspace={workspace} />,
              <ContainersSection key="containers" workspace={workspace} visible={visible} />,
              <HostSection key="alerts" title={t("Alerts")} icon={<IconBell size={14} />} testId="host-alerts">
                {revoked ? <SectionHint>{t("The device's enrollment was revoked and alerts are no longer evaluated.")}</SectionHint> : <DeviceAlertsCard device={device} />}
              </HostSection>,
              // Browser mode always relays, so it has no connection path to diagnose.
              !WEB && !revoked && <DeviceDiagnosticsSection key="path" deviceId={device.id} visible={visible} />,
            ]}
            wide={
              <>
                <HostSection title={t("Metrics")} icon={<IconActivity size={14} />} testId="host-metrics">
                  {revoked ? (
                    <SectionHint>{t("The device's enrollment was revoked and it no longer reports metrics.")}</SectionHint>
                  ) : visible ? (
                    <MetricsPanel deviceId={device.id} online={online} />
                  ) : null}
                </HostSection>
                <PortsSection
                  workspace={workspace}
                  visible={visible}
                  hostName={device.name}
                  focus={links.portFocus}
                  onShowProcess={links.showProcess}
                />
                <ProcessesSection
                  workspace={workspace}
                  visible={visible}
                  hostName={device.name}
                  focus={links.processFocus}
                  onShowPort={links.showPort}
                />
              </>
            }
          />
        }
      />
    </Page>
  );
}
