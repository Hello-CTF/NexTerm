import { formatDateTime, t } from "../../i18n";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

function midnight(ms: number): number {
  const d = new Date(ms);
  return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
}

// auditTime is how an audit row shows when it happened: relative while recent ("3 min ago", "Yesterday 14:02"),
// the weekday within a week, then the date; title is the full local time for a tooltip.
export function auditTime(ts: number, now: number): { text: string; title: string } {
  const title = formatDateTime(ts, { dateStyle: "medium", timeStyle: "medium" });
  const delta = now - ts;
  const clock = formatDateTime(ts, { hour: "2-digit", minute: "2-digit" });
  // A row from the future (clock skew) or older than a week keeps the absolute time.
  if (delta < -MINUTE || delta >= 7 * DAY) return { text: formatDateTime(ts, { dateStyle: "medium", timeStyle: "short" }), title };
  if (delta < MINUTE) return { text: t("Just now"), title };
  if (delta < HOUR) return { text: t("{floor} min ago", { floor: Math.floor(delta / MINUTE) }), title };
  // Rounded, so a day that a DST change makes 23 or 25 hours long still counts as one.
  const days = Math.round((midnight(now) - midnight(ts)) / DAY);
  if (days <= 0) return { text: t("{floor} hr ago", { floor: Math.floor(delta / HOUR) }), title };
  if (days === 1) return { text: t("Yesterday {time}", { time: clock }), title };
  return { text: formatDateTime(ts, { weekday: "short", hour: "2-digit", minute: "2-digit" }), title };
}

// formatDuration keeps milliseconds below a second and switches to seconds, minutes and hours above.
export function formatDuration(ms: number): string {
  if (ms < 1000) return `${ms}ms`;
  if (ms < MINUTE) return `${(ms / 1000).toFixed(ms < 10_000 ? 1 : 0)}s`;
  if (ms < HOUR) {
    const m = Math.floor(ms / MINUTE);
    const s = Math.floor((ms % MINUTE) / 1000);
    return s === 0 ? `${m}m` : `${m}m ${s}s`;
  }
  const h = Math.floor(ms / HOUR);
  const m = Math.floor((ms % HOUR) / MINUTE);
  return m === 0 ? `${h}h` : `${h}h ${m}m`;
}
