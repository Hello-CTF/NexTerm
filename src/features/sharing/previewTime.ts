import { useEffect, useState } from "react";
import { formatDateTime, getLocale, t } from "../../i18n";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

// previewExpiry describes when a preview link expires: the time left, relative and in the interface language, and the
// absolute time for a tooltip. It returns null for a missing or invalid time.
export function previewExpiry(expiresAt: number, now: number): { remaining: string; absolute: string } | null {
  if (!Number.isFinite(expiresAt) || expiresAt <= 0) return null;
  const absolute = formatDateTime(expiresAt, { dateStyle: "medium", timeStyle: "short" });
  const left = expiresAt - now;
  if (left <= 0) return { remaining: t("Expired"), absolute };
  // Under a minute the time left is not counted down: the page refreshes it only every few seconds.
  if (left < MINUTE) return { remaining: t("Expires in less than a minute"), absolute };
  const format = new Intl.RelativeTimeFormat(getLocale(), { numeric: "always" });
  const when =
    left < 2 * HOUR
      ? format.format(Math.ceil(left / MINUTE), "minute")
      : left < 2 * DAY
        ? format.format(Math.round(left / HOUR), "hour")
        : format.format(Math.round(left / DAY), "day");
  return { remaining: t("Expires {when}", { when }), absolute };
}

// useNow is the current time, refreshed every intervalMs while active and the component is mounted.
export function useNow(intervalMs: number, active = true): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), intervalMs);
    return () => window.clearInterval(timer);
  }, [intervalMs, active]);
  return now;
}
