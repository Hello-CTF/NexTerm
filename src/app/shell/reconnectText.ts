import { t } from "../../i18n";
// Wording of the workspace connection bar while a session reconnects. Free of imports so the website demo can
// mirror it.

export interface ReconnectSchedule {
  attempt?: number;
  nextRetryAt?: string | number | null;
}

export const RETRY_NOW_LABEL = t("Retry now");
export const RETRY_DIALING_LABEL = t("Connecting");

function retryDeadline(session: Pick<ReconnectSchedule, "nextRetryAt"> | undefined): number | null {
  const value = session?.nextRetryAt;
  if (value === undefined || value === null || value === "") return null;
  const ms = typeof value === "number" ? value : Date.parse(value);
  return Number.isFinite(ms) && ms > 0 ? ms : null;
}

// reconnectDialing reports that the next attempt is running: its scheduled time has passed, or the user asked to
// retry now and no newer status has arrived.
export function reconnectDialing(session: Pick<ReconnectSchedule, "nextRetryAt"> | undefined, now: number, retrying: boolean): boolean {
  const deadline = retryDeadline(session);
  return retrying || (deadline !== null && deadline <= now);
}

// reconnectingText names the attempt and, once the backend has scheduled one, the seconds until the next try; while
// an attempt is dialing it says so instead of counting down to zero.
export function reconnectingText(session: ReconnectSchedule | undefined, now: number, retrying = false): string {
  const attempt = Math.max(1, Math.floor(session?.attempt ?? 0));
  const deadline = retryDeadline(session);
  if (reconnectDialing(session, now, retrying)) return t("Reconnecting (attempt {value} in progress…)", { value: attempt + (deadline === null ? 0 : 1) });
  if (deadline === null) return t("Reconnecting (attempt {attempt})", { attempt });
  const seconds = Math.max(0, Math.ceil((deadline - now) / 1000));
  return t("Reconnecting (attempt {attempt}, retrying in {seconds} seconds)", { attempt, seconds });
}
