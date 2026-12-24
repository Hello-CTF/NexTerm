import { formatDateTime, t } from "../i18n";

// The times of the interface, all in its language: formatTime shows date and time, formatTimestamp adds the seconds,
// formatClock is the time of day alone.
export function formatTime(ms: number): string {
  return ms ? formatDateTime(ms, { dateStyle: "medium", timeStyle: "short" }) : t("Never");
}

export function formatTimestamp(ms: number): string {
  return formatDateTime(ms, { dateStyle: "medium", timeStyle: "medium" });
}

export function formatClock(ms: number): string {
  return formatDateTime(ms, { timeStyle: "medium" });
}

// Sizes count in steps of 1024 everywhere; only the Docker views use Docker's own steps of 1000 (docker/diskFormat.ts).
export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "—";
  if (bytes < 1024) return `${bytes} B`;
  const units = ["KiB", "MiB", "GiB", "TiB", "PiB"];
  let value = bytes / 1024;
  let unit = units[0];
  for (let i = 1; i < units.length && value >= 1024; i++) {
    value /= 1024;
    unit = units[i];
  }
  return `${value >= 100 ? Math.round(value) : value.toFixed(1)} ${unit}`;
}
