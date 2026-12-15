import type { FinderMatch, ServiceHostResult, ServiceUnit } from "../../ipc/servicesApi";
import { t } from "../../i18n";

export type ServiceStateFilter = "all" | "running" | "failed" | "inactive" | "other";

export const SERVICE_ACTION_LABELS: Record<string, string> = {
  status: t("Status"),
  start: t("Start"),
  stop: t("Stop"),
  restart: t("Restart"),
  reload: t("Reload"),
  enable: t("Enable"),
  disable: t("Disable"),
  "set-automatic": t("Set to automatic start"),
  "set-manual": t("Set to manual start"),
  "set-disabled": t("Disable startup"),
};

export const SYSTEMD_ROW_ACTIONS = ["status", "start", "stop", "restart", "reload", "enable", "disable"] as const;
export const WINDOWS_ROW_ACTIONS = ["status", "start", "stop", "restart", "set-automatic", "set-manual", "set-disabled"] as const;

const WINDOWS_STATE_LABELS: Record<string, string> = {
  Running: t("Running"),
  Stopped: t("Stopped"),
  Paused: t("Paused"),
  "Start Pending": t("Starting"),
  "Stop Pending": t("Stopping"),
  "Continue Pending": t("Resuming"),
  "Pause Pending": t("Pausing"),
};

const WINDOWS_START_MODE_LABELS: Record<string, string> = {
  Auto: t("Auto"),
  Delayed: t("Automatic (delayed)"),
  Manual: t("Manual"),
  Disabled: t("Disabled"),
  Boot: t("Boot"),
  System: t("System"),
};

export function isWindowsHost(host: Pick<ServiceHostResult, "platform">): boolean {
  return host.platform === "windows";
}

export function windowsStateLabel(state: string): string {
  return WINDOWS_STATE_LABELS[state] ?? state;
}

export function windowsStartModeLabel(mode: string | undefined): string {
  return mode ? (WINDOWS_START_MODE_LABELS[mode] ?? mode) : "";
}

export function windowsStateTone(state: string): string {
  if (state === "Running") return "text-green-300";
  if (state === "Stopped") return "text-neutral-400";
  return "text-amber-300";
}

/** Actions for the bulk selector: Windows ones when every selected host was listed as Windows. */
export function bulkActionsFor(
  selectedIds: readonly string[],
  listed: readonly Pick<ServiceHostResult, "platform" | "result">[] | undefined,
): readonly string[] {
  if (!listed || selectedIds.length === 0) return SYSTEMD_ROW_ACTIONS;
  const platforms = new Map(listed.map((host) => [host.result.sessionId, host.platform]));
  return selectedIds.every((id) => platforms.get(id) === "windows") ? WINDOWS_ROW_ACTIONS : SYSTEMD_ROW_ACTIONS;
}

export const EXEC_STATUS_LABELS: Record<string, string> = {
  success: t("Success"),
  exit_error: t("Non-zero exit"),
  transport_error: t("Transfer error"),
  timeout: t("Timed out"),
  canceled: t("Canceled"),
};

function windowsStateMatches(unit: ServiceUnit, state: ServiceStateFilter): boolean {
  switch (state) {
    case "running":
      return unit.active === "Running";
    case "failed":
      return false;
    case "inactive":
      return unit.active === "Stopped";
    case "other":
      return unit.active !== "Running" && unit.active !== "Stopped";
    default:
      return true;
  }
}

export function filterServiceUnits(
  units: readonly ServiceUnit[],
  query: string,
  state: ServiceStateFilter,
  windows = false,
): ServiceUnit[] {
  const needle = query.trim().toLowerCase();
  return units.filter((unit) => {
    const haystack = windows
      ? `${unit.name}\n${unit.description}\n${unit.active}\n${windowsStateLabel(unit.active)}\n${unit.startMode ?? ""}`
      : `${unit.name}\n${unit.description}\n${unit.load}\n${unit.active}\n${unit.sub}`;
    if (needle && !haystack.toLowerCase().includes(needle)) {
      return false;
    }
    if (windows) return windowsStateMatches(unit, state);
    switch (state) {
      case "running":
        return unit.active === "active" && unit.sub === "running";
      case "failed":
        return unit.active === "failed" || unit.sub === "failed" || unit.load === "not-found";
      case "inactive":
        return unit.active === "inactive" || unit.sub === "dead";
      case "other":
        return !(
          (unit.active === "active" && unit.sub === "running") ||
          unit.active === "failed" || unit.sub === "failed" || unit.load === "not-found" ||
          unit.active === "inactive" || unit.sub === "dead"
        );
      default:
        return true;
    }
  });
}

const WINDOWS_FAILURE_MESSAGES: Record<string, string> = {
  not_found: t("This host has no such service"),
  permission: t("Permission denied: connect as an administrator to manage this service"),
  powershell: t("PowerShell was not found on this host, so Windows services cannot be managed"),
  output: t("Cannot recognize the output of the Windows service list"),
};

export function serviceResultMessage(host: ServiceHostResult): string {
  if (isWindowsHost(host)) {
    const known = host.failureKind ? WINDOWS_FAILURE_MESSAGES[host.failureKind] : undefined;
    if (known) return known;
    const result = host.result;
    return result.error || result.stderr || result.stdout || EXEC_STATUS_LABELS[result.status] || t("Run failed");
  }
  if (host.systemd === "unsupported") return t("This host does not support systemd, or the system bus is currently inaccessible");
  if (host.failureKind === "sudo") return t("sudo is unavailable or requires a password; non-interactive run did not skip this host");
  const result = host.result;
  return result.error || result.stderr || result.stdout || EXEC_STATUS_LABELS[result.status] || t("Run failed");
}

export function matchPID(match: FinderMatch): number {
  return match.process?.pid ?? match.listener?.pid ?? 0;
}

export function matchCommand(match: FinderMatch): string {
  return match.process?.args || match.listener?.program || t("(no process information)");
}

export function listenerTargetHost(address: string): string {
  const normalized = address.trim().replace(/^\[|\]$/g, "");
  if (!normalized || normalized === "*" || normalized === "0.0.0.0" || normalized === "::" || normalized === "0:0:0:0:0:0:0:0") {
    return "127.0.0.1";
  }
  return normalized;
}

export function formatListenAddress(address: string, port: number): string {
  return `${address.includes(":") && !address.startsWith("[") ? `[${address}]` : address}:${port}`;
}

export function parseLocalListenPort(value: string): number | null {
  const port = Number(value.trim());
  return Number.isInteger(port) && port >= 1 && port <= 65535 ? port : null;
}
