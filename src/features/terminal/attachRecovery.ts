// Attach failures a terminal pane recovers from on its own while the host session is connected: the terminal may
// still run on the host (a helper still starting, a stream that dropped, a host that just reconnected and lists
// nothing yet), so the pane retries the same terminal id instead of declaring it gone. Other codes need the user
// (an upgrade, a refused terminal) and keep the reason in the terminal.
const RECOVERABLE_ATTACH_CODES = new Set([
  "not_found",
  "disconnected",
  "timeout",
  "local_helper_unavailable",
  "internal",
  "recovery_overrun",
]);

export function isRecoverableAttachCode(code: string | undefined): boolean {
  return code !== undefined && RECOVERABLE_ATTACH_CODES.has(code);
}

// Delays before each automatic attempt to restore a terminal whose host is connected: about a minute in all, started
// again whenever the host reconnects.
export const ATTACH_RETRY_DELAYS_MS = [1000, 2000, 4000, 8000, 15000, 30000];

// A terminal the host does not list is asked about once more after this delay before it counts as ended.
export const ATTACH_CONFIRM_DELAY_MS = 1500;
