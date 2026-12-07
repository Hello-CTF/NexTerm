// Device management view (FLEET149): the real device management UI in account mode.
// All data comes from the real /fleet/* HTTP contracts (see internal/fleet/server/http.go):
// the server filters the device list by role (superadmins see all + owner, regular users only their own);
// the desktop proxies the same contracts (remote_fleet_*) through the "account sync" link server session;
// logged out, a "log in to a server account to use this" guide view points to "Settings -> Account sync", and no request is issued.
// The metrics panel lives in ./MetricsPanel (with the CPU 24h trend line in ./MetricsChart), reused directly here;
// no separate chart logic is implemented.

import { useCallback, useEffect, useLayoutEffect, useRef, useState, type MouseEvent as ReactMouseEvent, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { useQueryClient } from "@tanstack/react-query";
import { useVirtualizer } from "@tanstack/react-virtual";
import { type FleetBaseURLEntry, type FleetDevice } from "../../ipc/fleetApi";
import { useAuth } from "../auth/store";
import { usePolling } from "../../app/usePolling";
import { connectDevice, deviceAssetId, useUi } from "../../app/store";
import { openHostDetail } from "../hosts/hostDetail";
import { WEB } from "../../ipc/env";
import { fleetClient } from "./clients";
import { useFleetAccount } from "./useFleetAccount";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { copyText as copyToClipboard } from "../../ui/clipboard";
import { EVENTS, listenEvent, type DeviceStatusEvent } from "../../ipc/events";
import { onEventsResync } from "../../ipc/webTransport";
import { ContextMenu, type ContextMenuState, type MenuItem } from "../../ui/ContextMenu";
import { Select } from "../../ui/Select";
import {
  IconCheckCircle,
  IconChevronDown,
  IconChevronUp,
  IconCopy,
  IconMonitor,
  IconPlus,
  IconRefresh,
  IconTerminal,
  IconTrash,
  IconXCircle,
} from "../../ui/icons";
import { formatTime, isOnline, ONLINE_THRESHOLD_MS, relativeTime } from "./format";
import { activeAlertCounts, useFleetAlerts } from "./deviceAlerts";
import { sharedHelperLabel, sharedHelperPeers } from "./sharedHelper";
import { BaseUrlsSection } from "./BaseUrlsSection";
import { MetricsPanel } from "./MetricsPanel";
import { EnrollPanel, ENROLL_TTL_OPTIONS, type IssuedEnrollCode } from "./EnrollPanel";
import { releaseOrNull, shellQuote } from "./installCommand";
import { showSettingsSection } from "../settings/settingsNavigation";
import { t, translateMessage } from "../../i18n";


function enrollCommand(baseUrl: string, insecure: boolean, code: string): string {
  return `nexterm-agent enroll --server ${shellQuote(baseUrl)} --code ${shellQuote(code)}${insecure ? " --insecure" : ""}`;
}

function installCommand(): string {
  return `nexterm-agent install`;
}

function copyText(text: string, pushToast: (kind: "info" | "error" | "success", text: string) => void, what: string): void {
  void copyToClipboard(text)
    .then(() => pushToast("success", t("{what}已复制", { what })))
    .catch(() => pushToast("error", t("复制失败，请手动复制")));
}

function FleetUnsupported() {
  return (
    <div className="nx-pane">
      <div className="nx-toolbar flex-wrap">
        <IconMonitor size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{t("设备管理")}</span>
      </div>
      <div className="flex min-h-0 flex-1 items-center justify-center px-6">
        <div className="flex w-full max-w-[340px] flex-col items-center gap-3 rounded-xl border border-neutral-800/70 bg-neutral-950/45 px-6 py-7 text-center">
          <div className="nx-empty-icon">
            <IconMonitor size={18} />
          </div>
          <div>
            <div className="text-[13.5px] font-semibold tracking-tight text-neutral-100">
              {t("登录服务端账号后可用")}
            </div>
            <div className="mt-1 text-[11.5px] leading-relaxed text-neutral-500">{t("登录服务端账号后可管理设备。")}</div>
          </div>
          <button
            type="button"
            className="nx-btn nx-btn-outline nx-btn-sm"
            onClick={() => openAccountSyncSettings()}
          >
            {t("前往「设置 → 账号与同步」登录")}
          </button>
        </div>
      </div>
    </div>
  );
}

// openAccountSyncSettings opens the settings tab on the "account sync" section.
function openAccountSyncSettings(): void {
  useUi.getState().addTab({ id: "settings", kind: "settings", title: t("设置"), closable: true });
  showSettingsSection("settings-account");
}

const PLATFORM_LABELS: Record<string, string> = { darwin: "macOS", linux: "Linux", windows: "Windows" };

function platformLabel(platform: string): string {
  return PLATFORM_LABELS[platform.toLowerCase()] ?? platform;
}

function IconMoreDots({ size = 14 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
      <circle cx="3" cy="8" r="1.3" />
      <circle cx="8" cy="8" r="1.3" />
      <circle cx="13" cy="8" r="1.3" />
    </svg>
  );
}

function DetailRow({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid grid-cols-[7.5rem_minmax(0,1fr)] items-start gap-x-3 gap-y-0.5 text-[12px]">
      <dt className="nx-hint">{label}</dt>
      <dd className="m-0 min-w-0 break-words text-neutral-200">{children}</dd>
    </div>
  );
}

// A version is comparable only when it looks like a release (x.y.z); "dev", "0.0.0" and empty values are not.
// splitServiceError separates the automatic upgrade failures an agent appends to its service error (each starts
// with "自动升级到 ", joined with "; ") from the service error itself.
export function splitServiceError(text: string | undefined | null): { service: string; upgrade: string } {
  const value = text ?? "";
  const marker = "自动升级到 ";
  if (value.startsWith(marker)) return { service: "", upgrade: value };
  const index = value.indexOf("; " + marker);
  if (index < 0) return { service: value, upgrade: "" };
  return { service: value.slice(0, index), upgrade: value.slice(index + 2) };
}

function releaseVersion(raw: string | undefined | null): string | null {
  const v = (raw ?? "").trim().replace(/^v/i, "");
  if (!/^\d+\.\d+\.\d+/.test(v) || /^0\.0\.0(?![\d.])/.test(v)) return null;
  return v;
}

// olderRelease reports whether release version a is older than b (numeric x.y.z comparison).
function olderRelease(a: string, b: string): boolean {
  const pa = a.split(/[.+-]/).slice(0, 3).map((n) => Number.parseInt(n, 10) || 0);
  const pb = b.split(/[.+-]/).slice(0, 3).map((n) => Number.parseInt(n, 10) || 0);
  for (let i = 0; i < 3; i++) {
    if (pa[i] !== pb[i]) return pa[i] < pb[i];
  }
  return false;
}

interface DeviceCardProps {
  device: FleetDevice;
  serverVersion: string | null;
  now: number;
  online: boolean;
  isAdmin: boolean;
  onPatch: (id: string, patch: Partial<FleetDevice>) => void;
  onRevoked: (id: string) => void;
  sharedHelper?: string | null;
}

function DeviceCard({ device, serverVersion: listServerVersion, now, online, isAdmin, onPatch, onRevoked, sharedHelper }: DeviceCardProps) {
  const pushToast = useUi((s) => s.pushToast);
  const [detailsOpen, setDetailsOpen] = useState(false);
  const [reasonOpen, setReasonOpen] = useState(false);
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const [busy, setBusy] = useState(false);
  const revoked = device.revoked_at !== 0;
  const agent = device.agent;
  const alertCount = activeAlertCounts(useFleetAlerts().data).get(device.id) ?? 0;
  const lastSeenAt = agent?.last_seen_at || device.last_seen_at;
  // Heartbeat-determined online state feeds the status hint: event-driven online state defers to the control channel.
  const heartbeatOnline = agent ? isOnline(lastSeenAt, now) : false;

  const revoke = async () => {
    const ok = await ask(
      t("确定要撤销设备「{name}」的接入吗？\n\n撤销后，该设备的登录凭据将立即失效，远程连接将断开，且无法恢复。设备上的文件和程序不会被删除；如需再次使用，请重新生成接入码并接入。", { name: device.name }),
      { title: t("撤销接入"), kind: "warning" },
    );
    if (!ok) return;
    setBusy(true);
    try {
      await fleetClient().revoke(device.id);
      pushToast("success", t("已撤销「{name}」的接入", { name: device.name }));
      onRevoked(device.id);
    } catch (e) {
      pushToast("error", describeError(e));
    } finally {
      setBusy(false);
    }
  };

  const toggleAutostart = async () => {
    if (!agent) return;
    const desired = !agent.desired_autostart;
    if (!online) {
      const ok = await ask(
        t("设备「{name}」当前离线。\n\n设置已保存，设备下次连接服务端后生效。", { name: device.name }),
        { title: t("设备离线"), kind: "info" },
      );
      if (!ok) return;
    }
    setBusy(true);
    try {
      const r = await fleetClient().setAutostart(device.id, desired);
      onPatch(device.id, { agent: { ...agent, desired_autostart: r.desired_autostart } });
      pushToast("success", t("已{value}「{name}」的随登录自动启动", { value: r.desired_autostart ? t("开启") : t("关闭"), name: device.name }));
    } catch (e) {
      pushToast("error", describeError(e));
    } finally {
      setBusy(false);
    }
  };

  const toggleTerminal = async () => {
    if (!agent) return;
    const enabled = !agent.terminal_enabled;
    if (!enabled) {
      const ok = await ask(
        t("确定要关闭「{name}」的远程终端吗？\n\n关闭后设备拒绝新的远程终端、文件和转发连接，已有连接保留，可随时重新开启。{value}", { name: device.name, value: online ? "" : t("\n\n设备当前离线，将在下次连接服务端后生效。") }),
        { title: t("关闭远程终端"), kind: "warning" },
      );
      if (!ok) return;
    } else if (!online) {
      const ok = await ask(
        t("设备「{name}」当前离线。\n\n此次修改会先保存在服务端，设备下次连接服务端后生效。", { name: device.name }),
        { title: t("设备离线"), kind: "info" },
      );
      if (!ok) return;
    }
    setBusy(true);
    try {
      const r = await fleetClient().setTerminalAccess(device.id, enabled);
      onPatch(device.id, { agent: { ...agent, terminal_enabled: r.terminal_enabled } });
      pushToast("success", t("已{value}「{name}」的远程终端", { value: r.terminal_enabled ? t("开启") : t("关闭"), name: device.name }));
    } catch (e) {
      pushToast("error", describeError(e));
    } finally {
      setBusy(false);
    }
  };

  // Agents from v1.4.6 follow the server's later stable release once they connect (and every agent upgrades when the
  // control protocol is incompatible); the hint covers older agents, an RC server and a failed automatic upgrade.
  // A newer agent needs no action.
  const agentRelease = releaseVersion(agent?.app_version);
  const serverRelease = releaseVersion(listServerVersion);
  const versionBehind = Boolean(!revoked && agent && online && agentRelease && serverRelease && olderRelease(agentRelease, serverRelease));

  // reconcile semantics (internal/fleet/agent/runtime.go): desired=true aligns with installed&&enabled,
  // active is only whether the process is running right now, shown separately and not part of drift judgment.
  const serviceState = agent?.service_state;
  const hasServiceReport = Boolean(serviceState && (serviceState.installed || serviceState.enabled || serviceState.active || serviceState.last_reconcile_at));
  const autostartActual = Boolean(serviceState?.installed && serviceState?.enabled);
  const runningText = !hasServiceReport ? t("未上报") : serviceState?.active ? t("运行中") : t("未运行");
  // A desktop exposing its local terminals runs inside the desktop app and has no autostart service.
  const localHelper = device.kind === "local-helper";
  const autostartDrift = Boolean(agent && hasServiceReport && agent.desired_autostart !== autostartActual && !revoked && !localHelper);
  const { service: serviceError, upgrade: upgradeError } = splitServiceError(serviceState?.last_error);

  const openMenu = (e: ReactMouseEvent<HTMLButtonElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    const items: MenuItem[] = [];
    items.push({ kind: "item", label: t("主机详情"), hint: t("会话、容器和指标"), onSelect: () => openHostDetail(deviceAssetId(device.id)) });
    items.push({ kind: "item", label: t("复制设备名称"), onSelect: () => copyText(device.name, pushToast, t("设备名称")) });
    if (agent?.current_url) {
      const url = agent.current_url;
      items.push({ kind: "item", label: t("复制接入地址"), onSelect: () => copyText(url, pushToast, t("接入地址")) });
    }
    items.push({ kind: "separator" });
    items.push({ kind: "item", label: t("撤销接入…"), icon: <IconTrash size={12} />, danger: true, disabled: busy, onSelect: () => void revoke() });
    setMenu({ x: rect.left, y: rect.bottom + 4, items, title: device.name });
  };

  const statusLabel = revoked ? t("已撤销接入") : agent ? (online ? t("在线") : t("离线")) : t("未安装设备代理");
  const statusTone = revoked ? "text-red-300" : online ? "text-green-300" : "text-neutral-300";
  const statusTitle = !agent || revoked
    ? undefined
    : online
      ? heartbeatOnline ? t("最近 3 分钟内与服务端有联系") : t("与服务端保持连接")
      : t("最近一次上报：{value}", { value: lastSeenAt ? formatTime(lastSeenAt) : t("从未") });

  const lastSeenText = lastSeenAt ? (
    <time dateTime={new Date(lastSeenAt).toISOString()} title={formatTime(lastSeenAt)}>
      {t("{value}上报", { value: relativeTime(lastSeenAt, now) })}
    </time>
  ) : (
    <span>{t("尚未上报")}</span>
  );

  return (
    <section className={`nx-card ${revoked ? "opacity-60" : ""}`}>
      <div className="flex flex-wrap items-center gap-2">
        <IconMonitor size={15} className="text-neutral-400" />
        <span className="nx-card-title min-w-0 break-all">{device.name}</span>
        <span className={`inline-flex shrink-0 items-center gap-1.5 text-[12px] ${statusTone}`} title={statusTitle}>
          <span className="nx-dot" aria-hidden="true" />
          {statusLabel}
        </span>
        {agent?.platform && <span className="nx-hint shrink-0">{platformLabel(agent.platform)}</span>}
        {!revoked && alertCount > 0 && (
          <span className="nx-badge nx-badge-amber shrink-0" data-testid="device-alert-badge">
            {t("{alertCount} 条告警", { alertCount })}
          </span>
        )}
        {isAdmin && device.owner && (
          <span className="nx-badge nx-badge-blue shrink-0" title={t("所有者 {username}", { username: device.owner.username })}>
            {device.owner.username}
          </span>
        )}
        <div className="nx-spacer" />
        {!revoked && agent && online && agent.terminal_enabled && (
          <button
            type="button"
            className="nx-btn nx-btn-primary nx-btn-sm shrink-0"
            title={t("在该设备上打开工作区")}
            onClick={() => void connectDevice(device)}
          >
            <IconTerminal size={11} />
            {t("打开工作区")}
          </button>
        )}
        {!revoked && agent && !online && (
          <button
            type="button"
            className="nx-btn nx-btn-outline nx-btn-sm shrink-0"
            aria-expanded={reasonOpen}
            onClick={() => setReasonOpen(!reasonOpen)}
          >
            {t("离线原因")}
          </button>
        )}
        {!revoked && (
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
            aria-label={t("更多操作")}
            aria-haspopup="menu"
            onClick={openMenu}
          >
            <IconMoreDots size={14} />
          </button>
        )}
      </div>

      <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[12px] text-neutral-400">
        {revoked ? (
          <span className="text-red-300">{t("撤销于 {value}", { value: formatTime(device.revoked_at) })}</span>
        ) : agent ? (
          <>
            {lastSeenText}
            {agent.app_version && <span>· v{agent.app_version.replace(/^v/i, "")}</span>}
            <span className={agent.terminal_enabled ? "" : "text-amber-300"}>
              {t("· 远程终端{value}", { value: agent.terminal_enabled ? t("已开启") : t("已关闭") })}
            </span>
            {sharedHelper && (
              <span title={t("这两台设备共用同一个持久终端组件，终端只列出一次；各自的设置互不影响。")}>· {sharedHelper}</span>
            )}
          </>
        ) : (
          <span>{t("{value} · 创建于 {value2}", { value: device.kind === "browser" ? t("浏览器设备") : device.kind === "local-helper" ? t("桌面本机终端") : device.kind, value2: formatTime(device.created_at) })}</span>
        )}
      </div>

      {versionBehind && (
        <div className="nx-hint mt-1 text-[11px]" role="note">
          {t("设备代理版本过旧（设备 {agentRelease}，服务端 {serverRelease}）。v1.4.6 起的设备代理连上服务端后会自动升级到服务端的正式版本；若一直停留在旧版本（更早的设备代理、服务端为 RC 版本或自动升级失败），可在设备上运行 nexterm-agent update --version {serverRelease}（1.2.x 需使用安装脚本重新安装一次）。", { agentRelease, serverRelease })}
        </div>
      )}

      {!revoked && agent && !online && reasonOpen && (
        <div className="nx-alert nx-alert-info mt-2 text-[12px]">
          <div>
            {t("设备{value}。常见原因：设备关机或断网，或设备代理服务未运行。", { value: lastSeenAt ? t("自 {value} 起未再联系服务端", { value: formatTime(lastSeenAt) }) : t("尚未联系过服务端") })}
          </div>
          <div className="mt-1 text-neutral-400">
            {t("请先确认设备已开机并联网；若设备代理服务未运行，可在设备上重新执行")} <code className="nx-code font-mono">nexterm-agent install</code>{t("。仍无法恢复时，请通过页面右上角的「接入新设备」重新接入。")}
          </div>
        </div>
      )}

      {!revoked && autostartDrift && (
        <div className="mt-2 flex flex-wrap items-center gap-2 text-[12px] text-amber-300" role="status">
          <span>
            {agent?.desired_autostart
              ? t("已设置随用户登录自动启动，但当前未生效")
              : t("已设置不自动启动，但设备代理服务当前仍会随登录启动")}
          </span>
          {!online && <span className="nx-hint">{t("设备离线，上线后生效")}</span>}
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
            onClick={() => setDetailsOpen(true)}
          >
            {t("查看详情")}
          </button>
        </div>
      )}
      {!revoked && serviceError && (
        <div className="mt-1 min-w-0 break-all text-[12px] text-red-300" title={serviceError}>
          {t("设备代理服务出错：{serviceError}", { serviceError })}
        </div>
      )}
      {!revoked && upgradeError && (
        <div className="mt-1 min-w-0 break-all text-[12px] text-amber-300" title={upgradeError}>
          {translateMessage(upgradeError)}
        </div>
      )}

      {!revoked && agent && (
        <div className="mt-2 flex flex-wrap items-center gap-1 border-t border-neutral-800/60 pt-2">
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
            onClick={() => setDetailsOpen(!detailsOpen)}
            aria-expanded={detailsOpen}
          >
            {detailsOpen ? <IconChevronUp size={11} /> : <IconChevronDown size={11} />}
            {t("详情")}
          </button>
        </div>
      )}

      {!revoked && agent && detailsOpen && (
        <dl className="m-0 mt-2 flex flex-col gap-1.5">
          <DetailRow label={t("创建时间")}>{formatTime(device.created_at)}</DetailRow>
          <DetailRow label={t("设备代理版本")}>{agent.app_version ? `v${agent.app_version.replace(/^v/i, "")}` : t("未上报")}</DetailRow>
          {agent.platform && <DetailRow label={t("系统平台")}>{platformLabel(agent.platform)}</DetailRow>}
          <DetailRow label={t("接入地址")}>
            {agent.current_url ? (
              <span className="flex flex-wrap items-center gap-2">
                <code className="nx-code min-w-0 break-all font-mono text-[11.5px]">{agent.current_url}</code>
                <button
                  type="button"
                  className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
                  aria-label={t("复制接入地址")}
                  onClick={() => copyText(agent.current_url, pushToast, t("接入地址"))}
                >
                  <IconCopy size={11} />
                  {t("复制")}
                </button>
              </span>
            ) : (
              <span className="nx-hint">{t("未上报")}</span>
            )}
          </DetailRow>
          <DetailRow label={t("远程终端")}>
            <label className="flex flex-wrap items-center gap-1.5">
              <input
                type="checkbox"
                aria-label={t("远程终端")}
                checked={agent.terminal_enabled}
                disabled={busy}
                onChange={() => void toggleTerminal()}
              />
              <span>{agent.terminal_enabled ? t("已开启") : t("已关闭")}</span>
              <span className="nx-hint">· {agent.terminal_enabled ? t("允许新建终端、文件和端口转发连接") : t("拒绝新建远程连接，已打开的连接不受影响")}</span>
            </label>
            {!online && <div className="nx-hint mt-0.5 text-[11px]">{t("设备离线：服务端立即按新设置处理连接请求，设备上线后同步")}</div>}
          </DetailRow>
          {!localHelper && <DetailRow label={t("随登录自动启动")}>
            <label className="flex flex-wrap items-center gap-1.5">
              <input
                type="checkbox"
                aria-label={t("随登录自动启动")}
                checked={agent.desired_autostart}
                disabled={busy}
                onChange={() => void toggleAutostart()}
              />
              <span>{agent.desired_autostart ? t("已设置自动启动") : t("未设置自动启动")}</span>
              <span className="nx-hint">
                {t("· 当前{value}", { value: hasServiceReport ? (autostartActual ? t("已生效") : t("未生效")) : t("未上报") })}
              </span>
            </label>
            {!online && <div className="nx-hint mt-0.5 text-[11px]">{t("设备离线：设置已保存，设备上线后生效")}</div>}
          </DetailRow>}
          <DetailRow label={t("设备代理服务")}>{runningText}</DetailRow>
        </dl>
      )}

      {!revoked && agent && detailsOpen && (
        <div className="mt-2 border-t border-neutral-800/60 pt-2">
          <MetricsPanel deviceId={device.id} online={online} />
        </div>
      )}

      {!agent && !revoked && (
        <div className="nx-hint mt-2 border-t border-neutral-800/60 pt-2 text-[11px]">
          {t("该设备未安装设备代理，无运行状态和指标。")}
        </div>
      )}
      {createPortal(<ContextMenu state={menu} onClose={() => setMenu(null)} />, document.body)}
    </section>
  );
}

export function DevicesView({ visible = true }: { visible?: boolean }) {
  const qc = useQueryClient();
  const account = useFleetAccount();
  const authStatus = useAuth((s) => s.status);
  const [devices, setDevices] = useState<FleetDevice[] | null>(null);
  const [listServerVersion, setListServerVersion] = useState<string | null>(null);
  const [deviceQuery, setDeviceQuery] = useState("");
  const [deviceFilter, setDeviceFilter] = useState<"all" | "online" | "offline" | "revoked">("all");
  const [baseUrls, setBaseUrls] = useState<FleetBaseURLEntry[]>([]);
  const [baseUrlsStatus, setBaseUrlsStatus] = useState<"loading" | "error" | "ready">("loading");
  const [baseUrlsError, setBaseUrlsError] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const [enrollOpen, setEnrollOpen] = useState(false);
  const [ttlMs, setTtlMs] = useState(ENROLL_TTL_OPTIONS[1].ms);
  const [issued, setIssued] = useState<IssuedEnrollCode | null>(null);
  const [issueError, setIssueError] = useState<string | null>(null);
  const [issuing, setIssuing] = useState(false);
  // serverVersion is the real server version from /healthz (used for one-click install --version);
  // null means unavailable, and the whole one-click install section hides - never fabricate a version.
  const [serverVersion, setServerVersion] = useState<string | null>(null);
  // presence is the realtime signal from device://status events (device ID -> online state + receive time).
  // Past the heartbeat threshold it falls back to the heartbeat determination (polling fallback), consistent with existing display semantics.
  const [presence, setPresence] = useState<Record<string, { online: boolean; at: number }>>({});
  const loadSeq = useRef(0);
  const devicesRef = useRef<FleetDevice[] | null>(null);
  const waitingRef = useRef(false);
  const pollRef = useRef<() => void>(() => {});
  const enrollButtonRef = useRef<HTMLButtonElement>(null);
  const baseUrlsSeq = useRef(0);
  const versionSeq = useRef(0);
  // accountEpoch bumps only on account switch (manual refresh leaves it alone), isolating in-flight issuance
  // then/catch/finally: late completions from an old account never write into the new account's view.
  const accountEpoch = useRef(0);
  const deviceScrollRef = useRef<HTMLDivElement>(null);
  const deviceListRef = useRef<HTMLDivElement>(null);
  const [deviceListScrollMargin, setDeviceListScrollMargin] = useState(0);

  const isAdmin = account.isAdmin;
  const userId = account.userId;

  // Account-scope isolation: when user.id changes, reset all account state (devices/base URLs/one-time enroll codes) during render,
  // and bump loadSeq to invalidate late responses from the old account; AuthGate is only an overlay, so logout/login does not unmount this pane.
  const [scopedUserId, setScopedUserId] = useState(userId);
  if (scopedUserId !== userId) {
    setScopedUserId(userId);
    loadSeq.current += 1;
    baseUrlsSeq.current += 1;
    accountEpoch.current += 1;
    versionSeq.current += 1;
    setDevices(null);
    setListServerVersion(null);
    setDeviceQuery("");
    setDeviceFilter("all");
    setBaseUrls([]);
    setBaseUrlsStatus("loading");
    setBaseUrlsError(null);
    setError(null);
    setEnrollOpen(false);
    setIssued(null);
    setIssueError(null);
    setIssuing(false);
    setLoading(false);
    setServerVersion(null);
    setPresence({});
  }

  const loadBaseUrls = useCallback(() => {
    const seq = ++baseUrlsSeq.current;
    setBaseUrlsStatus("loading");
    setBaseUrlsError(null);
    void fleetClient()
      .baseUrls()
      .then((r) => {
        if (seq !== baseUrlsSeq.current) return;
        setBaseUrls(r.base_urls);
        setBaseUrlsStatus("ready");
      })
      .catch((e: unknown) => {
        if (seq !== baseUrlsSeq.current) return;
        setBaseUrlsError(describeError(e));
        setBaseUrlsStatus("error");
      });
  }, []);

  const load = useCallback(() => {
    const seq = ++loadSeq.current;
    setLoading(true);
    setError(null);
    loadBaseUrls();
    fleetClient()
      .devices()
      .then((r) => {
        if (seq === loadSeq.current) {
          setDevices(r.devices);
          setListServerVersion(r.server_version || null);
          qc.setQueryData(["fleet-devices", userId], r);
        }
      })
      .catch((e: unknown) => {
        if (seq === loadSeq.current) setError(describeError(e));
      })
      .finally(() => {
        if (seq === loadSeq.current) setLoading(false);
      });
  }, [loadBaseUrls, qc, userId]);

  useEffect(() => {
    if (!userId) return;
    load();
  }, [userId, load]);

  // Polling fallback: WEB stays realtime via the event stream and silently refreshes every 60s to converge losses/disconnects;
  // the desktop has no /ws/events channel, so online state relies on polling alone, tightened to 30 seconds.
  // Silent refreshes do not touch the loading state, avoiding periodic UI disturbance.
  const poll = useCallback(() => {
    const seq = ++loadSeq.current;
    fleetClient()
      .devices()
      .then((r) => {
        if (seq === loadSeq.current) {
          setDevices(r.devices);
          setListServerVersion(r.server_version || null);
          qc.setQueryData(["fleet-devices", userId], r);
        }
      })
      .catch(() => {});
  }, [qc, userId]);

  useEffect(() => {
    devicesRef.current = devices;
    waitingRef.current = enrollOpen && issued !== null;
    pollRef.current = poll;
  });

  // The poll runs only while this tab is shown and the page is visible (panels stay mounted in background tabs); a tab
  // shown again refreshes at once. It writes the shared ["fleet-devices"] cache like every other device list reader.
  usePolling(poll, { enabled: Boolean(userId) && visible, intervalMs: WEB ? 60_000 : 30_000, immediate: false });
  const wasVisible = useRef(visible);
  useEffect(() => {
    const shownAgain = visible && !wasVisible.current;
    wasVisible.current = visible;
    if (shownAgain && userId) poll();
  }, [visible, userId, poll]);

  // device://status realtime online/offline: only writes presence; badges and terminal buttons update on render;
  // IDs not in the current account's device list (other users' devices) are never rendered and are naturally ignored.
  // Only WEB has this event channel; the desktop relies on the polling above.
  useEffect(() => {
    if (!WEB || !userId) return;
    let cancelled = false;
    let unlisten: (() => void) | undefined;
    void listenEvent<DeviceStatusEvent>(EVENTS.deviceStatus, (p) => {
      if (!p || typeof p.deviceId !== "string" || typeof p.online !== "boolean") return;
      setPresence((prev) => ({ ...prev, [p.deviceId]: { online: p.online, at: Date.now() } }));
      // A status event from a device not in the list may be the one that is being enrolled: refresh right away.
      if (waitingRef.current && !devicesRef.current?.some((d) => d.id === p.deviceId)) pollRef.current();
    }).then((off) => {
      if (cancelled) off();
      else unlisten = off;
    });
    return () => {
      cancelled = true;
      unlisten?.();
    };
  }, [userId]);

  // Refresh immediately when the event WS reconnects and may have missed events (resync), without waiting for the next poll round.
  useEffect(() => {
    if (!WEB || !userId) return;
    return onEventsResync(() => load());
  }, [userId, load]);

  // Effective online = realtime event first (within the heartbeat threshold), otherwise fall back to the heartbeat determination; non-agent devices are always offline.
  const onlineOf = (d: FleetDevice): boolean => {
    if (!d.agent) return false;
    const p = presence[d.id];
    if (p && now - p.at <= ONLINE_THRESHOLD_MS) return p.online;
    return isOnline(d.agent.last_seen_at || d.last_seen_at, now);
  };

  const issueEnrollCode = async () => {
    if (!userId || baseUrlsStatus !== "ready" || issuing) return;
    const epoch = accountEpoch.current;
    const baselineIds = (devicesRef.current ?? devices ?? []).map((d) => d.id);
    setIssuing(true);
    setIssueError(null);
    try {
      const r = await fleetClient().issueEnrollCode(ttlMs);
      if (epoch !== accountEpoch.current) return;
      setIssued({ code: r.code, expiresAt: r.expires_at, baselineIds });
    } catch (e) {
      if (epoch !== accountEpoch.current) return;
      setIssueError(describeError(e));
    } finally {
      if (epoch === accountEpoch.current) setIssuing(false);
    }
  };

  // Opening the panel issues a code right away so the command is ready to copy; a failed attempt is not retried
  // automatically (the panel offers a retry button), and no code is issued while no base URL is configured.
  const autoIssue = enrollOpen && Boolean(userId) && baseUrlsStatus === "ready" && baseUrls.length > 0 && issued === null && !issuing && issueError === null;
  useEffect(() => {
    if (autoIssue) void issueEnrollCode();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [autoIssue]);

  // Read the real server version from /healthz when opening the enroll panel (for one-click install --version);
  // failure or an empty string both map to null: the one-click install section hides entirely, never fabricating a version.
  useEffect(() => {
    if (!enrollOpen || !userId) return;
    const seq = ++versionSeq.current;
    fleetClient()
      .serverVersion()
      .then((v) => {
        if (seq === versionSeq.current) setServerVersion(releaseOrNull(v));
      })
      .catch(() => {
        if (seq === versionSeq.current) setServerVersion(null);
      });
  }, [enrollOpen, userId]);

  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 30_000);
    return () => clearInterval(timer);
  }, []);

  const normalizedDeviceQuery = deviceQuery.trim().toLowerCase();
  const matchesDeviceQuery = (d: FleetDevice) => {
    if (!normalizedDeviceQuery) return true;
    return [d.name, d.id, d.kind, d.owner?.username, d.agent?.platform, d.agent?.current_url]
      .map((value) => value?.toLowerCase() ?? "")
      .some((value) => value.includes(normalizedDeviceQuery));
  };
  const visibleDevices = devices?.filter((d) => {
    const revoked = d.revoked_at !== 0;
    if (deviceFilter === "revoked") return revoked && matchesDeviceQuery(d);
    if (revoked) return false;
    if (deviceFilter === "online" && !onlineOf(d)) return false;
    if (deviceFilter === "offline" && onlineOf(d)) return false;
    return matchesDeviceQuery(d);
  });
  const devicesVirtualized = (visibleDevices?.length ?? 0) > 40;
  const deviceVirtualizer = useVirtualizer({
    count: visibleDevices?.length ?? 0,
    getScrollElement: () => deviceScrollRef.current,
    estimateSize: () => 152,
    overscan: 4,
    gap: 12,
    enabled: devicesVirtualized,
    getItemKey: (index) => visibleDevices?.[index]?.id ?? index,
    scrollMargin: deviceListScrollMargin,
    initialRect: { width: 800, height: 600 },
  });

  const measureDeviceListScrollMargin = useCallback(() => {
    const list = deviceListRef.current;
    const scroller = deviceScrollRef.current;
    if (!list || !scroller) return;
    const next = list.getBoundingClientRect().top - scroller.getBoundingClientRect().top + scroller.scrollTop;
    setDeviceListScrollMargin((current) => (Math.abs(current - next) < 1 ? current : next));
  }, []);

  // The list only renders once the asynchronous device response arrives, so a mount-only
  // effect misses it; and any state rendered above the list (the enrollment panel and its
  // issued-code content, filter hints) moves the list without remounting it or resizing the
  // window. Measure via a callback ref at mount, after every render, and on window resizes;
  // the setter no-ops when the offset is unchanged, so renders without layout changes are free.
  const deviceListCallbackRef = useCallback(
    (node: HTMLDivElement | null) => {
      deviceListRef.current = node;
      if (node) measureDeviceListScrollMargin();
    },
    [measureDeviceListScrollMargin],
  );

  useLayoutEffect(() => {
    measureDeviceListScrollMargin();
  });

  useEffect(() => {
    window.addEventListener("resize", measureDeviceListScrollMargin);
    return () => window.removeEventListener("resize", measureDeviceListScrollMargin);
  }, [measureDeviceListScrollMargin]);

  // The enrollment panel's native advanced <details> changes the list's offset without a
  // React render or window resize. Its toggle event fires after the open state applies, so
  // measuring here reads the settled layout (getBoundingClientRect forces reflow).
  const handleAdvancedDetailsToggle = useCallback(() => {
    measureDeviceListScrollMargin();
  }, [measureDeviceListScrollMargin]);

  if (account.loading) {
    return (
      <div className="nx-pane">
        <div className="nx-toolbar flex-wrap">
          <IconMonitor size={14} className="text-neutral-500" />
          <span className="nx-toolbar-title">{t("设备管理")}</span>
          <span className="nx-hint">{t("正在读取账号状态…")}</span>
        </div>
      </div>
    );
  }

  if (!userId && !WEB) {
    return <FleetUnsupported />;
  }

  if (!userId) {
    const authOff = authStatus?.auth === "off";
    return (
      <div className="nx-pane">
        <div className="nx-toolbar flex-wrap">
          <IconMonitor size={14} className="text-neutral-500" />
          <span className="nx-toolbar-title">{t("设备管理")}</span>
        </div>
        <div className="flex min-h-0 flex-1 items-center justify-center px-6">
          <div className="flex w-full max-w-[320px] flex-col items-center gap-3 rounded-xl border border-neutral-800/70 bg-neutral-950/45 px-6 py-7 text-center">
            <div className="nx-empty-icon">
              <IconMonitor size={18} />
            </div>
            <div>
              <div className="text-[13px] text-neutral-300">
                {authOff ? t("该服务端已关闭账号功能，设备管理不可用。") : t("登录后方可查看与管理设备。")}
              </div>
              {!authOff && <div className="mt-1 text-[11.5px] text-neutral-500">{t("登录入口位于「设置 → 账号与同步」的「账号」卡片。")}</div>}
            </div>
          </div>
        </div>
      </div>
    );
  }

  const patchDevice = (id: string, patch: Partial<FleetDevice>) => {
    setDevices((prev) => (prev === null ? prev : prev.map((d) => (d.id === id ? { ...d, ...patch } : d))));
  };

  const jumpToBaseUrls = () => {
    document.getElementById("fleet-base-urls")?.scrollIntoView({ behavior: "smooth", block: "start" });
    document.querySelector<HTMLInputElement>(`input[aria-label="${CSS.escape(t("新接入地址"))}"]`)?.focus({ preventScroll: true });
  };

  const manualRows = (code: string) => ({
    enroll: baseUrls.map((entry) => ({
      key: `enroll:${entry.url}`,
      label: baseUrls.length > 1 ? t("接入：{url}", { url: entry.url }) : t("接入"),
      what: t("{url} 的接入命令", { url: entry.url }),
      command: enrollCommand(entry.url, Boolean(entry.insecure), code),
    })),
    install: { key: "install", label: t("安装设备代理服务"), what: t("安装命令"), command: installCommand() },
  });
  const outdatedNote = (d: FleetDevice): string | null => {
    const agentRelease = releaseVersion(d.agent?.app_version);
    const serverRelease = releaseVersion(listServerVersion ?? serverVersion);
    if (!agentRelease || !serverRelease || !olderRelease(agentRelease, serverRelease)) return null;
    return t("设备代理版本较旧（v{agentRelease}，服务端为 v{serverRelease}）。v1.4.6 起的设备代理连上服务端后会自动升级到服务端的正式版本；若一直停留在旧版本（更早的设备代理、服务端为 RC 版本或自动升级失败），可在设备上运行 nexterm-agent update --version {serverRelease}；1.2.x 版本需重新运行一次安装命令。", { agentRelease, serverRelease });
  };
  const closeEnroll = () => {
    setEnrollOpen(false);
    enrollButtonRef.current?.focus();
  };
  const hiddenRevokedCount = devices?.filter((d) => d.revoked_at !== 0).length ?? 0;
  const helperPeers = sharedHelperPeers(devices);
  const renderDeviceCard = (d: FleetDevice) => (
    <DeviceCard
      key={d.id}
      sharedHelper={sharedHelperLabel(helperPeers.get(d.id))}
      device={d}
      serverVersion={listServerVersion}
      now={now}
      online={onlineOf(d)}
      isAdmin={Boolean(isAdmin)}
      onPatch={patchDevice}
      onRevoked={(id) => {
        patchDevice(id, { revoked_at: Date.now() });
        void load();
      }}
    />
  );

  return (
    <div className="nx-pane">
      <div className="nx-toolbar flex-wrap">
        <IconMonitor size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{t("设备管理")}</span>
        <span className="nx-hint">
          {error && devices === null ? t("未能加载设备列表") : devices === null ? t("正在加载…") : t("共 {length} 台", { length: devices.length })}
        </span>
        {error && devices !== null && <span className="nx-hint text-red-300">{t("未能刷新设备列表：{error}", { error })}</span>}
        <div className="nx-spacer" />
        <button
          ref={enrollButtonRef}
          className={`nx-btn nx-btn-sm ${devices !== null && devices.length === 0 ? "nx-btn-primary" : "nx-btn-outline"}`}
          onClick={() => {
            setEnrollOpen(!enrollOpen);
          }}
          aria-expanded={enrollOpen}
        >
          <IconPlus size={12} />
          {t("接入新设备")}
        </button>
        <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={load} disabled={loading}>
          <IconRefresh size={13} className={loading ? "animate-spin" : ""} />
          {t("刷新")}
        </button>
      </div>

      <div ref={deviceScrollRef} className="flex min-h-0 flex-1 flex-col gap-3 overflow-auto p-3">
        {devices !== null && devices.length > 0 && (
          <div className="flex flex-wrap items-center gap-2">
            <input
              type="search"
              className="nx-input min-w-[180px] flex-1"
              style={{ maxWidth: 360 }}
              value={deviceQuery}
              aria-label={t("搜索设备")}
              placeholder={t("按名称、平台或地址搜索")}
              onChange={(e) => setDeviceQuery(e.target.value)}
            />
            <Select
              className="w-[132px] shrink-0"
              value={deviceFilter}
              ariaLabel={t("设备状态过滤")}
              onChange={(value) => setDeviceFilter(value as typeof deviceFilter)}
              options={[
                { value: "all", label: t("全部") },
                { value: "online", label: t("在线") },
                { value: "offline", label: t("离线") },
                { value: "revoked", label: t("已撤销接入") },
              ]}
            />
            {(deviceQuery.trim() !== "" || deviceFilter !== "all") && (
              <span className="nx-hint text-[11px]">
                {t("显示 {value} / {length} 台", { value: visibleDevices?.length ?? 0, length: devices.length })}
              </span>
            )}
            {deviceFilter !== "revoked" && hiddenRevokedCount > 0 && (
              <span className="nx-hint text-[11px]">{t("已隐藏 {hiddenRevokedCount} 台已撤销接入的设备（选择「已撤销接入」过滤项可查看）", { hiddenRevokedCount })}</span>
            )}
          </div>
        )}

        {enrollOpen && (
          <EnrollPanel
            baseUrls={baseUrls}
            baseUrlsStatus={baseUrlsStatus}
            isAdmin={Boolean(isAdmin)}
            serverVersion={serverVersion}
            devices={devices}
            issued={issued}
            issuing={issuing}
            issueError={issueError}
            ttlMs={ttlMs}
            onTtlChange={setTtlMs}
            onIssue={() => void issueEnrollCode()}
            onClose={closeEnroll}
            onPoll={poll}
            onOpenWorkspace={(d) => void connectDevice(d)}
            onJumpBaseUrls={jumpToBaseUrls}
            onLayoutChange={handleAdvancedDetailsToggle}
            isOnline={onlineOf}
            outdatedNote={outdatedNote}
            manualRows={manualRows}
          />
        )}

        {error && devices === null && (
          <div className="nx-alert nx-alert-danger flex items-start gap-2">
            <IconXCircle size={13} className="mt-0.5 shrink-0" />
            <span className="min-w-0 flex-1 break-words">{t("未能加载设备列表：{error}", { error })}</span>
            <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={load} disabled={loading}>
              <IconRefresh size={12} />
              {t("重试")}
            </button>
          </div>
        )}

        {devices !== null && devices.length === 0 && !error && (
          <div className="flex flex-col items-center gap-2 py-4 text-center">
            <div className="nx-hint text-[12px]">{t("暂无已接入的设备。选择「接入新设备」开始接入。")}</div>
            {!enrollOpen && (
              <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" onClick={() => setEnrollOpen(true)}>
                <IconPlus size={12} />
                {t("接入新设备")}
              </button>
            )}
          </div>
        )}
        {devices !== null && devices.length > 0 && visibleDevices?.length === 0 && (
          <div className="nx-hint py-2 text-center text-[12px]">{t("无符合当前搜索或过滤条件的设备。")}</div>
        )}

        {visibleDevices && visibleDevices.length > 0 && (devicesVirtualized ? (
          <div
            ref={deviceListCallbackRef}
            className="relative shrink-0"
            style={{ height: deviceVirtualizer.getTotalSize() }}
          >
            {deviceVirtualizer.getVirtualItems().map((virtualItem) => (
              <div
                key={virtualItem.key}
                ref={deviceVirtualizer.measureElement}
                data-index={virtualItem.index}
                className="absolute left-0 right-0 top-0"
                style={{ transform: `translateY(${virtualItem.start - deviceListScrollMargin}px)` }}
              >
                {renderDeviceCard(visibleDevices[virtualItem.index])}
              </div>
            ))}
          </div>
        ) : (
          visibleDevices.map(renderDeviceCard)
        ))}

        <div id="fleet-base-urls">
          <BaseUrlsSection
            entries={baseUrls}
            isAdmin={Boolean(isAdmin)}
            status={baseUrlsStatus}
            loadError={baseUrlsError}
            onRetry={loadBaseUrls}
            onSaved={(entries) => {
              setBaseUrls(entries);
              setBaseUrlsStatus("ready");
              setBaseUrlsError(null);
            }}
          />
        </div>
      </div>

      <div className="flex shrink-0 items-center gap-3 border-t border-neutral-800/60 bg-neutral-950/40 px-3 py-1.5 text-[11px] text-neutral-500">
        <span>
          <IconCheckCircle size={11} className="mr-1 inline align-[-1px]" />
          {t("普通用户仅可查看自己接入的设备；超级管理员可查看所有设备。")}
        </span>
      </div>
    </div>
  );
}
