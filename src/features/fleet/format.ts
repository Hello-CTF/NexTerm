import { t } from "../../i18n";
// Display formatting helpers for the device management view: bytes/duration/relative time.

export { formatTime, formatBytes } from "../../ui/format";

export function formatUptime(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return "—";
  const s = Math.floor(seconds % 60);
  const m = Math.floor((seconds / 60) % 60);
  const h = Math.floor((seconds / 3600) % 24);
  const d = Math.floor(seconds / 86400);
  if (d > 0) return t("{d}d {h}h", { d, h });
  if (h > 0) return t("{h} hr {m} min", { h, m });
  if (m > 0) return t("{m} min {s} sec", { m, s });
  return t("{s} sec", { s });
}

export function relativeTime(ms: number, now: number): string {
  if (!ms) return t("Never");
  const delta = Math.max(0, now - ms);
  if (delta < 10_000) return t("Just now");
  if (delta < 60_000) return t("{floor} sec ago", { floor: Math.floor(delta / 1000) });
  if (delta < 3_600_000) return t("{floor} min ago", { floor: Math.floor(delta / 60_000) });
  if (delta < 86_400_000) return t("{floor} hr ago", { floor: Math.floor(delta / 3_600_000) });
  return t("{floor} days ago", { floor: Math.floor(delta / 86_400_000) });
}

// Heartbeat threshold: the agent reports metrics every 60s by default; a heartbeat within 3 minutes counts as online.
export const ONLINE_THRESHOLD_MS = 180_000;

export function isOnline(lastSeenAt: number, now: number): boolean {
  return lastSeenAt > 0 && now - lastSeenAt <= ONLINE_THRESHOLD_MS;
}
