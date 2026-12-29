import { useQuery } from "@tanstack/react-query";
import { fleetAlertsClient, type FleetAlert, type FleetAlertEvent, type FleetAlerts } from "../../ipc/fleetAlertsApi";
import { fleetClient } from "./clients";
import { useFleetAccount } from "./useFleetAccount";
import { t } from "../../i18n";

export const ALERTS_REFETCH_MS = 120_000;

export function alertsQueryKey(userId: string | null) {
  return ["fleet-alerts", userId] as const;
}

// useFleetAlerts polls the owner's alerts every two minutes. It stays idle until the account is signed in, and a
// failure is left to the callers (no toast): the next poll retries.
export function useFleetAlerts() {
  const { userId } = useFleetAccount();
  return useQuery<FleetAlerts>({
    queryKey: alertsQueryKey(userId),
    queryFn: () => fleetAlertsClient().list(),
    enabled: Boolean(userId),
    staleTime: 15_000,
    refetchInterval: ALERTS_REFETCH_MS,
    refetchOnWindowFocus: false,
    retry: false,
  });
}

const RULE_NAMES: Record<string, string> = { disk: t("Disk"), mem: t("RAM"), cpu: "CPU", offline: t("Offline") };
const RULE_METRIC_NAMES: Record<string, string> = { disk: t("Disk utilization"), mem: t("Memory utilization"), cpu: t("CPU usage") };
// Fixed sustain windows, mirroring the server rules.
export const RULE_SUSTAIN_MINUTES: Record<string, number> = { disk: 10, mem: 10, cpu: 15 };

export function ruleName(rule: string): string {
  return RULE_NAMES[rule] ?? rule;
}

function percent(value: number): string {
  return `${Math.round(value * 10) / 10}%`;
}

function minutesOf(durationMs: number): number {
  return Math.max(1, Math.round(durationMs / 60_000));
}

export function alertEventText(event: FleetAlertEvent): string {
  if (event.rule === "offline") {
    const minutes = minutesOf(event.duration_ms);
    if (event.kind === "fired") return t("Offline for {minutes} minutes", { minutes });
    return event.muted ? t("Offline for {minutes} minutes during quiet hours, recovered", { minutes }) : t("Recovered after {minutes} minutes offline", { minutes });
  }
  if (event.kind !== "fired") return t("Recovered");
  const metric = RULE_METRIC_NAMES[event.rule] ?? ruleName(event.rule);
  const sustain = RULE_SUSTAIN_MINUTES[event.rule];
  const reading = event.value !== undefined ? `${metric} ${percent(event.value)}` : metric;
  const text = event.threshold !== undefined ? t("{reading}, over {threshold}", { reading, threshold: percent(event.threshold) }) : reading;
  return sustain ? t("{join} for {sustain} minutes", { join: text, sustain }) : text;
}

export function alertEventTitle(deviceName: string, event: FleetAlertEvent): string {
  const rule = ruleName(event.rule);
  return event.kind === "fired" ? t("{deviceName} · {rule} alert", { deviceName, rule }) : t("{deviceName} · {rule} recovered", { deviceName, rule });
}

export function activeAlertCounts(alerts: FleetAlerts | undefined): Map<string, number> {
  const counts = new Map<string, number>();
  for (const alert of alerts?.active ?? []) counts.set(alert.device_id, (counts.get(alert.device_id) ?? 0) + 1);
  return counts;
}

export function deviceActiveAlerts(alerts: FleetAlerts | undefined, deviceId: string): FleetAlert[] {
  return (alerts?.active ?? []).filter((alert) => alert.device_id === deviceId);
}

// The server lists unacknowledged events only; muted ones are the quiet-hours offline records.
export function visibleAlertEvents(alerts: FleetAlerts | undefined): FleetAlertEvent[] {
  return (alerts?.events ?? []).filter((event) => !event.muted);
}

// bellAlertCount: the server acknowledges a fired event when its rule resolves, so an unacknowledged unmuted
// fired event is an alert that has not recovered. Resolved events stay listed but do not count.
export function bellAlertCount(alerts: FleetAlerts | undefined): number {
  return visibleAlertEvents(alerts).filter((event) => event.kind === "fired").length;
}

// clockSkewText: empty without a skew; positive skew means the device clock runs ahead of the server.
export function clockSkewText(skewMs: number | undefined): string {
  if (!skewMs) return "";
  const abs = Math.abs(skewMs);
  let amount: string;
  if (abs < 60_000) amount = t("{max} sec", { max: Math.max(1, Math.round(abs / 1000)) });
  else if (abs < 3_600_000) amount = t("{round} min", { round: Math.round(abs / 60_000) });
  else amount = t("{round} hr", { round: Math.round(abs / 3_600_000) });
  return skewMs > 0
    ? t("The device clock is about {amount} ahead; metrics are recorded by the time the server received them", { amount })
    : t("The device clock is about {amount} behind; metrics are recorded by the time the server received them", { amount });
}

export function mutedAlertEvents(alerts: FleetAlerts | undefined): FleetAlertEvent[] {
  return (alerts?.events ?? []).filter((event) => event.muted);
}

// useDeviceNames observes the shared device list cache without fetching it; names fall back to the caller.
export function useDeviceNames(userId: string | null): (deviceId: string) => string | undefined {
  const query = useQuery({
    queryKey: ["fleet-devices", userId],
    queryFn: () => fleetClient().devices(),
    enabled: false,
  });
  const devices = query.data?.devices;
  return (deviceId) => devices?.find((d) => d.id === deviceId)?.name;
}
