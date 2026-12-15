import { t } from "../i18n";
import { appError } from "../ui/errorText";
// Terminal input that fails must not vanish: the first failure in a window is reported through a handler the app
// installs (a toast), and a failure that means the link or tab is gone also asks the app to probe and reconnect.

export interface InputFailure {
  tabId: string;
  error: unknown;
  // The error says the connection or the terminal tab is gone, so a reconnect probe is worth running.
  connectionLost: boolean;
}

export const INPUT_FAILURE_THROTTLE_MS = 5000;

let handler: ((failure: InputFailure) => void) | null = null;
let lastReported = Number.NEGATIVE_INFINITY;
let lastLostProbe = Number.NEGATIVE_INFINITY;
let lastOverflow = Number.NEGATIVE_INFINITY;

export function setInputFailureHandler(next: ((failure: InputFailure) => void) | null): void {
  handler = next;
  lastReported = Number.NEGATIVE_INFINITY;
  lastLostProbe = Number.NEGATIVE_INFINITY;
  lastOverflow = Number.NEGATIVE_INFINITY;
}

export const INPUT_MAX_PENDING_BYTES = 4 * 1024 * 1024;

/** The error reported when queued terminal input exceeds the cap and part of it is discarded. */
export function inputOverflowError(): { code: string; message: string } {
  return appError("input_overflow", t("Terminal input backlog exceeded 4 MiB and some input was discarded"));
}

export function isConnectionLostError(error: unknown): boolean {
  if (!error || typeof error !== "object") return false;
  const { code, message } = error as { code?: unknown; message?: unknown };
  if (code === "disconnected" || code === "tab_closed" || code === "not_found") return true;
  return typeof message === "string" && /tab (?:is|has been) closed|disconnected|标签页已关闭|已断开/i.test(message);
}

// reportInputFailure is throttled: a burst of failed keystrokes yields one report, and a connection-lost error
// is delivered at most once per window even when ordinary failures were reported just before.
export function reportInputFailure(tabId: string, error: unknown): void {
  if (!handler) return;
  const now = Date.now();
  const connectionLost = isConnectionLostError(error);
  if (connectionLost) {
    if (now - lastLostProbe < INPUT_FAILURE_THROTTLE_MS) return;
    lastLostProbe = now;
    lastReported = now;
  } else {
    if (now - lastReported < INPUT_FAILURE_THROTTLE_MS) return;
    lastReported = now;
  }
  try {
    handler({ tabId, error, connectionLost });
  } catch {
    // A failing reporter must not break the input path.
  }
}

// Overflow keeps its own window, so it is neither swallowed by a recent ordinary failure nor takes their throttle.
export function reportInputOverflow(tabId: string): void {
  if (!handler) return;
  const now = Date.now();
  if (now - lastOverflow < INPUT_FAILURE_THROTTLE_MS) return;
  lastOverflow = now;
  try {
    handler({ tabId, error: inputOverflowError(), connectionLost: false });
  } catch {
    // A failing reporter must not break the input path.
  }
}
