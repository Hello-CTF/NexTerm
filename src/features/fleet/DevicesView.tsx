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
import { rich } from "../../ui/richText";


function enrollCommand(baseUrl: string, insecure: boolean, code: string): string {
  return `nexterm-agent enroll --server ${shellQuote(baseUrl)} --code ${shellQuote(code)}${insecure ? " --insecure" : ""}`;
}

function installCommand(): string {
  return `nexterm-agent install`;
}

function copyText(text: string, pushToast: (kind: "info" | "error" | "success", text: string) => void, what: string): void {
  void copyToClipboard(text)
    .then(() => pushToast("success", t("{what} copied", { what })))
    .catch(() => pushToast("error", t("Copy failed. Copy it manually.")));
}

function FleetUnsupported() {
  return (
    <div className="nx-pane">
      <div className="nx-toolbar flex-wrap">
        <IconMonitor size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{t("Devices")}</span>
      </div>
      <div className="flex min-h-0 flex-1 items-center justify-center px-6">
        <div className="flex w-full max-w-[340px] flex-col items-center gap-3 rounded-xl border border-neutral-800/70 bg-neutral-950/45 px-6 py-7 text-center">
          <div className="nx-empty-icon">
            <IconMonitor size={18} />
          </div>
          <div>
            <div className="text-[13.5px] font-semibold tracking-tight text-neutral-100">
              {t("Available after signing in to a server account")}
            </div>
            <div className="mt-1 text-[11.5px] leading-relaxed text-neutral-500">{t("Sign in to a server account to manage devices.")}</div>
          </div>
          <button
            type="button"
            className="nx-btn nx-btn-outline nx-btn-sm"
            onClick={() => openAccountSyncSettings()}
          >
            {t("Open Account and sync")}
          </button>
        </div>
      </div>
    </div>
  );
}

// openAccountSyncSettings opens the settings tab on the "account sync" section.
function openAccountSyncSettings(): void {
  useUi.getState().addTab({ id: "settings", kind: "settings", title: t("Settings"), closable: true });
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
// with "Automatic upgrade to ", or "自动升级到 " from agents released before English became the source language,
// joined with "; ") from the service error itself.
const UPGRADE_MARKERS = ["Automatic upgrade to ", "自动升级到 "];

export function splitServiceError(text: string | undefined | null): { service: string; upgrade: string } {
  const value = text ?? "";
  if (UPGRADE_MARKERS.some((marker) => value.startsWith(marker))) return { service: "", upgrade: value };
  const indexes = UPGRADE_MARKERS.map((marker) => value.indexOf("; " + marker)).filter((index) => index >= 0);
  if (indexes.length === 0) return { service: value, upgrade: "" };
  const index = Math.min(...indexes);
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
  const [diskAccessOpen, setDiskAccessOpen] = useState(false);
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
      t("Revoke enrollment of the device \"{name}\"?\n\nOnce revoked, the device's sign-in credentials become invalid immediately and remote connections are disconnected. This cannot be undone. Files and programs on the device are not deleted. To use it again, generate a new enrollment code and enroll it.", { name: device.name }),
      { title: t("Revoke enrollment"), kind: "warning" },
    );
    if (!ok) return;
    setBusy(true);
    try {
      await fleetClient().revoke(device.id);
      pushToast("success", t("Revoked enrollment of \"{name}\"", { name: device.name }));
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
    setBusy(true);
    try {
      const r = await fleetClient().setAutostart(device.id, desired);
      onPatch(device.id, { agent: { ...agent, desired_autostart: r.desired_autostart } });
      pushToast(
        "success",
        online
          ? r.desired_autostart
            ? t("Start at sign-in turned on for \"{name}\"", { name: device.name })
            : t("Start at sign-in turned off for \"{name}\"", { name: device.name })
          : r.desired_autostart
            ? t("Start at sign-in turned on for \"{name}\" (applies when online)", { name: device.name })
            : t("Start at sign-in turned off for \"{name}\" (applies when online)", { name: device.name }),
      );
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
        t("Turn off the remote terminal for \"{name}\"?\n\nOnce off, the device rejects new remote terminal, file and forwarding connections. Existing connections are kept, and you can turn it back on at any time. {value}", { name: device.name, value: online ? "" : t("\n\nThe device is currently offline. This takes effect the next time it connects to the server.") }),
        { title: t("Turn off remote terminal"), kind: "warning" },
      );
      if (!ok) return;
    }
    setBusy(true);
    try {
      const r = await fleetClient().setTerminalAccess(device.id, enabled);
      onPatch(device.id, { agent: { ...agent, terminal_enabled: r.terminal_enabled } });
      pushToast(
        "success",
        online
          ? r.terminal_enabled
            ? t("Remote terminal turned on for \"{name}\"", { name: device.name })
            : t("Remote terminal turned off for \"{name}\"", { name: device.name })
          : r.terminal_enabled
            ? t("Remote terminal turned on for \"{name}\" (applies when online)", { name: device.name })
            : t("Remote terminal turned off for \"{name}\" (applies when online)", { name: device.name }),
      );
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
  const runningText = !hasServiceReport ? t("Not reported") : serviceState?.active ? t("Running") : t("Not running");
  // A desktop exposing its local terminals runs inside the desktop app and has no autostart service.
  const localHelper = device.kind === "local-helper";
  const autostartDrift = Boolean(agent && hasServiceReport && agent.desired_autostart !== autostartActual && !revoked && !localHelper);
  const { service: serviceError, upgrade: upgradeError } = splitServiceError(serviceState?.last_error);

  const diskAccessMissing = Boolean(!revoked && serviceState?.full_disk_access === "denied" && serviceState.executable);
  const permissionPath = serviceState?.executable ?? "";

  const openMenu = (e: ReactMouseEvent<HTMLButtonElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    const items: MenuItem[] = [];
    items.push({ kind: "item", label: t("Host details"), hint: t("Sessions, containers and metrics"), onSelect: () => openHostDetail(deviceAssetId(device.id)) });
    items.push({ kind: "item", label: t("Copy device name"), onSelect: () => copyText(device.name, pushToast, t("Device name")) });
    if (agent?.current_url) {
      const url = agent.current_url;
      items.push({ kind: "item", label: t("Copy enrollment address"), onSelect: () => copyText(url, pushToast, t("Enrollment address")) });
    }
    items.push({ kind: "separator" });
    items.push({ kind: "item", label: t("Revoke enrollment…"), icon: <IconTrash size={12} />, danger: true, disabled: busy, onSelect: () => void revoke() });
    setMenu({ x: rect.left, y: rect.bottom + 4, items, title: device.name });
  };

  const statusLabel = revoked ? t("Enrollment revoked") : agent ? (online ? t("Online") : t("Offline")) : t("Device agent not installed");
  const statusTone = revoked ? "text-red-300" : online ? "text-green-300" : "text-neutral-300";
  const statusTitle = !agent || revoked
    ? undefined
    : online
      ? heartbeatOnline ? t("Contacted the server within the last 3 minutes") : t("Stay connected to the server")
      : t("Last report: {value}", { value: lastSeenAt ? formatTime(lastSeenAt) : t("Never") });

  const lastSeenText = lastSeenAt ? (
    <time dateTime={new Date(lastSeenAt).toISOString()} title={formatTime(lastSeenAt)}>
      {t("Reported by {value}", { value: relativeTime(lastSeenAt, now) })}
    </time>
  ) : (
    <span>{t("Not reported yet")}</span>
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
            {t("{alertCount} alerts", { alertCount })}
          </span>
        )}
        {isAdmin && device.owner && (
          <span className="nx-badge nx-badge-blue shrink-0" title={t("Owner {username}", { username: device.owner.username })}>
            {device.owner.username}
          </span>
        )}
        <div className="nx-spacer" />
        {!revoked && agent && online && agent.terminal_enabled && (
          <button
            type="button"
            className="nx-btn nx-btn-primary nx-btn-sm shrink-0"
            title={t("Open a workspace on this device")}
            onClick={() => void connectDevice(device)}
          >
            <IconTerminal size={11} />
            {t("Open workspace")}
          </button>
        )}
        {!revoked && agent && !online && (
          <button
            type="button"
            className="nx-btn nx-btn-outline nx-btn-sm shrink-0"
            aria-expanded={reasonOpen}
            onClick={() => setReasonOpen(!reasonOpen)}
          >
            {t("Offline reason")}
          </button>
        )}
        {!revoked && (
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
            aria-label={t("More actions")}
            aria-haspopup="menu"
            onClick={openMenu}
          >
            <IconMoreDots size={14} />
          </button>
        )}
      </div>

      <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[12px] text-neutral-400">
        {revoked ? (
          <span className="text-red-300">{t("Revoked on {value}", { value: formatTime(device.revoked_at) })}</span>
        ) : agent ? (
          <>
            {lastSeenText}
            {agent.app_version && <span>· v{agent.app_version.replace(/^v/i, "")}</span>}
            <span className={agent.terminal_enabled ? "" : "text-amber-300"}>
              {agent.terminal_enabled ? t("· remote terminal on") : t("· remote terminal off")}
            </span>
            {sharedHelper && (
              <span title={t("These two devices share one persistent terminal component, so their terminals are listed once; each keeps its own settings.")}>· {sharedHelper}</span>
            )}
          </>
        ) : (
          <span>{t("{value} · created {value2}", { value: device.kind === "browser" ? t("Browser device") : device.kind === "local-helper" ? t("Desktop local terminal") : device.kind, value2: formatTime(device.created_at) })}</span>
        )}
      </div>

      {versionBehind && (
        <div className="nx-hint mt-1 text-[11px]" role="note">
          {t("The device agent is too old (device {agentRelease}, server {serverRelease}). Device agents from v1.4.6 on upgrade automatically to the server's stable version after connecting. If it stays on the old version (an earlier device agent, an RC server, or a failed automatic upgrade), run nexterm-agent update --version {serverRelease} on the device (1.2.x must be reinstalled once with the install script).", { agentRelease, serverRelease })}
        </div>
      )}

      {!revoked && agent && !online && reasonOpen && (
        <div className="nx-alert nx-alert-info mt-2 text-[12px]">
          <div>
            {lastSeenAt
              ? t("The device has not contacted the server since {time}. Common causes: the device is powered off or offline, or the device agent service is not running.", { time: formatTime(lastSeenAt) })
              : t("The device has not contacted the server yet. Common causes: the device is powered off or offline, or the device agent service is not running.")}
          </div>
          <div className="mt-1 text-neutral-400">
            {rich(t("First make sure the device is powered on and online. If the device agent service is not running, run {command} on the device again. If it still cannot recover, use \"Enroll new device\" in the top right of the page to enroll it again."), {
              command: <code className="nx-code font-mono">nexterm-agent install</code>,
            })}
          </div>
        </div>
      )}

      {!revoked && autostartDrift && (
        <div className="mt-2 flex flex-wrap items-center gap-2 text-[12px] text-amber-300" role="status">
          <span>
            {agent?.desired_autostart
              ? t("Start at user sign-in is set, but it is not in effect right now")
              : t("Autostart is off, but the device agent service still starts at sign-in")}
          </span>
          {!online && <span className="nx-hint">{t("Device offline; takes effect once it is online")}</span>}
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
            onClick={() => setDetailsOpen(true)}
          >
            {t("View details")}
          </button>
        </div>
      )}
      {diskAccessMissing && (
        <div className="mt-2 text-[12px]" role="note">
          <div className="flex flex-wrap items-center gap-2 text-amber-300">
            <span>{t("This Mac has not given {name} Full Disk Access, so terminals can freeze on a permission prompt", { name: permissionPath.split("/").pop() ?? "" })}</span>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs shrink-0" onClick={() => setDiskAccessOpen(!diskAccessOpen)} aria-expanded={diskAccessOpen}>
              {t("How to fix")}
            </button>
          </div>
          {diskAccessOpen && (
            <div className="nx-alert nx-alert-info mt-2">
              <div>{t("When a terminal on this Mac opens Desktop, Documents, Downloads or another protected folder, macOS asks on the Mac's own screen and the terminal waits until someone answers there.")}</div>
              <div className="mt-1">
                {rich(t("On the Mac, open System Settings → Privacy & Security → Full Disk Access, add {path} and turn it on; press Cmd+Shift+G in the file dialog to paste the path. If it is already in the list, remove it and add it again."), {
                  path: <code className="nx-code break-all font-mono">{permissionPath}</code>,
                })}
              </div>
              <div className="mt-1">{t("If a prompt names nexterm-helper, add that program too. If this notice stays, sign out of the Mac and back in; this can end terminals running on it.")}</div>
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs mt-1" onClick={() => copyText(permissionPath, pushToast, t("Path"))}>
                {t("Copy path")}
              </button>
            </div>
          )}
        </div>
      )}
      {!revoked && serviceError && (
        <div className="mt-1 min-w-0 break-all text-[12px] text-red-300" title={serviceError}>
          {t("Device agent service error: {serviceError}", { serviceError })}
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
            {t("Details")}
          </button>
        </div>
      )}

      {!revoked && agent && detailsOpen && (
        <dl className="m-0 mt-2 flex flex-col gap-1.5">
          <DetailRow label={t("Created")}>{formatTime(device.created_at)}</DetailRow>
          <DetailRow label={t("Device agent version")}>{agent.app_version ? `v${agent.app_version.replace(/^v/i, "")}` : t("Not reported")}</DetailRow>
          {agent.platform && <DetailRow label={t("Platform")}>{platformLabel(agent.platform)}</DetailRow>}
          <DetailRow label={t("Enrollment address")}>
            {agent.current_url ? (
              <span className="flex flex-wrap items-center gap-2">
                <code className="nx-code min-w-0 break-all font-mono text-[11.5px]">{agent.current_url}</code>
                <button
                  type="button"
                  className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
                  aria-label={t("Copy enrollment address")}
                  onClick={() => copyText(agent.current_url, pushToast, t("Enrollment address"))}
                >
                  <IconCopy size={11} />
                  {t("Copy")}
                </button>
              </span>
            ) : (
              <span className="nx-hint">{t("Not reported")}</span>
            )}
          </DetailRow>
          <DetailRow label={t("Remote terminal")}>
            <label className="flex flex-wrap items-center gap-1.5">
              <input
                type="checkbox"
                aria-label={t("Remote terminal")}
                checked={agent.terminal_enabled}
                disabled={busy}
                onChange={() => void toggleTerminal()}
              />
              <span>{agent.terminal_enabled ? t("On") : t("Off")}</span>
              <span className="nx-hint">· {agent.terminal_enabled ? t("Allow new terminals, files and port forwarding connections") : t("Refuse new remote connections; connections that are already open are not affected")}</span>
            </label>
            {!online && <div className="nx-hint mt-0.5 text-[11px]">{t("Device offline: the server handles connection requests with the new settings right away, and the device syncs once it is online")}</div>}
          </DetailRow>
          {!localHelper && <DetailRow label={t("Start automatically at sign-in")}>
            <label className="flex flex-wrap items-center gap-1.5">
              <input
                type="checkbox"
                aria-label={t("Start automatically at sign-in")}
                checked={agent.desired_autostart}
                disabled={busy}
                onChange={() => void toggleAutostart()}
              />
              <span>{agent.desired_autostart ? t("Autostart set") : t("Auto-start not set")}</span>
              <span className="nx-hint">
                {hasServiceReport ? (autostartActual ? t("· currently in effect") : t("· currently not in effect")) : t("· not reported yet")}
              </span>
            </label>
            {!online && <div className="nx-hint mt-0.5 text-[11px]">{t("Device offline: settings saved; they take effect once the device is online")}</div>}
          </DetailRow>}
          <DetailRow label={t("Device agent service")}>{runningText}</DetailRow>
        </dl>
      )}

      {!revoked && agent && detailsOpen && (
        <div className="mt-2 border-t border-neutral-800/60 pt-2">
          <MetricsPanel deviceId={device.id} online={online} />
        </div>
      )}

      {!agent && !revoked && (
        <div className="nx-hint mt-2 border-t border-neutral-800/60 pt-2 text-[11px]">
          {t("The device agent is not installed on this device, so there is no status or metrics.")}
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
          <span className="nx-toolbar-title">{t("Devices")}</span>
          <span className="nx-hint">{t("Reading account status…")}</span>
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
          <span className="nx-toolbar-title">{t("Devices")}</span>
        </div>
        <div className="flex min-h-0 flex-1 items-center justify-center px-6">
          <div className="flex w-full max-w-[320px] flex-col items-center gap-3 rounded-xl border border-neutral-800/70 bg-neutral-950/45 px-6 py-7 text-center">
            <div className="nx-empty-icon">
              <IconMonitor size={18} />
            </div>
            <div>
              <div className="text-[13px] text-neutral-300">
                {authOff ? t("Accounts are turned off on this server, so device management is unavailable.") : t("Sign in to view and manage devices.")}
              </div>
              {!authOff && <div className="mt-1 text-[11.5px] text-neutral-500">{t("Sign in from the \"Account\" card under \"Settings > Account and sync\".")}</div>}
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
    document.querySelector<HTMLInputElement>(`input[aria-label="${CSS.escape(t("New enrollment address"))}"]`)?.focus({ preventScroll: true });
  };

  const manualRows = (code: string) => ({
    enroll: baseUrls.map((entry) => ({
      key: `enroll:${entry.url}`,
      label: baseUrls.length > 1 ? t("Enroll: {url}", { url: entry.url }) : t("Enroll"),
      what: t("Enrollment command for {url}", { url: entry.url }),
      command: enrollCommand(entry.url, Boolean(entry.insecure), code),
    })),
    install: { key: "install", label: t("Install device agent service"), what: t("Install command"), command: installCommand() },
  });
  const outdatedNote = (d: FleetDevice): string | null => {
    const agentRelease = releaseVersion(d.agent?.app_version);
    const serverRelease = releaseVersion(listServerVersion ?? serverVersion);
    if (!agentRelease || !serverRelease || !olderRelease(agentRelease, serverRelease)) return null;
    return t("The device agent is outdated (v{agentRelease}; the server is v{serverRelease}). Device agents from v1.4.6 on upgrade automatically to the server's stable version after connecting. If it stays on the old version (an earlier device agent, an RC server, or a failed automatic upgrade), run nexterm-agent update --version {serverRelease} on the device; version 1.2.x needs the install command run once more.", { agentRelease, serverRelease });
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
        <span className="nx-toolbar-title">{t("Devices")}</span>
        <span className="nx-hint">
          {error && devices === null ? t("Failed to load device list") : devices === null ? t("Loading…") : t("{length} in total", { length: devices.length })}
        </span>
        {error && devices !== null && <span className="nx-hint text-red-300">{t("Could not refresh the device list: {error}", { error })}</span>}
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
          {t("Enroll a new device")}
        </button>
        <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={load} disabled={loading}>
          <IconRefresh size={13} className={loading ? "animate-spin" : ""} />
          {t("Refresh")}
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
              aria-label={t("Search devices")}
              placeholder={t("Search by name, platform or address")}
              onChange={(e) => setDeviceQuery(e.target.value)}
            />
            <Select
              className="w-[132px] shrink-0"
              value={deviceFilter}
              ariaLabel={t("Device status filter")}
              onChange={(value) => setDeviceFilter(value as typeof deviceFilter)}
              options={[
                { value: "all", label: t("All") },
                { value: "online", label: t("Online") },
                { value: "offline", label: t("Offline") },
                { value: "revoked", label: t("Enrollment revoked") },
              ]}
            />
            {(deviceQuery.trim() !== "" || deviceFilter !== "all") && (
              <span className="nx-hint text-[11px]">
                {t("Showing {value} / {length} hosts", { value: visibleDevices?.length ?? 0, length: devices.length })}
              </span>
            )}
            {deviceFilter !== "revoked" && hiddenRevokedCount > 0 && (
              <span className="nx-hint text-[11px]">{t("{hiddenRevokedCount} devices with revoked enrollment are hidden (choose the \"Revoked\" filter to see them)", { hiddenRevokedCount })}</span>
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
            <span className="min-w-0 flex-1 break-words">{t("Could not load the device list: {error}", { error })}</span>
            <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={load} disabled={loading}>
              <IconRefresh size={12} />
              {t("Retry")}
            </button>
          </div>
        )}

        {devices !== null && devices.length === 0 && !error && (
          <div className="flex flex-col items-center gap-2 py-4 text-center">
            <div className="nx-hint text-[12px]">{t("No enrolled devices yet. Choose \"Enroll new device\" to get started.")}</div>
            {!enrollOpen && (
              <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" onClick={() => setEnrollOpen(true)}>
                <IconPlus size={12} />
                {t("Enroll a new device")}
              </button>
            )}
          </div>
        )}
        {devices !== null && devices.length > 0 && visibleDevices?.length === 0 && (
          <div className="nx-hint py-2 text-center text-[12px]">{t("No devices match the current search or filter.")}</div>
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
          {t("Regular users can only see the devices they enrolled. Super administrators can see all devices.")}
        </span>
      </div>
    </div>
  );
}
