import { useEffect, useRef } from "react";

export interface PollingOptions {
  intervalMs: number;
  // Optional slower delay while the page is visible but the window is not focused. Off by default: webviews can report
  // no focus while the user is still looking at them, so only callers that tolerate staleness should opt in.
  blurredIntervalMs?: number;
  // Run once right away on start. Callers that already loaded their data pass false.
  immediate?: boolean;
  // Minimum gap before a window focus event refreshes again (desktop windows regain focus often without going hidden).
  focusMinGapMs?: number;
  // Minimum gap before becoming visible again refreshes; heavy runs pass their interval so tab switches do not rerun them.
  resumeMinGapMs?: number;
}

// Becoming visible again polls at once unless a run just happened; mere window focus waits longer.
const RESUME_MIN_GAP_MS = 1000;
export const FOCUS_MIN_GAP_MS = 15_000;

// startPolling runs `run` repeatedly: the next run is due one interval after the previous one finished (no stacking),
// nothing runs while document.hidden, and becoming visible or focused again refreshes. Returns a stop function.
export function startPolling(run: () => unknown, options: PollingOptions): () => void {
  const {
    intervalMs,
    blurredIntervalMs,
    immediate = true,
    focusMinGapMs = FOCUS_MIN_GAP_MS,
    resumeMinGapMs = RESUME_MIN_GAP_MS,
  } = options;
  let stopped = false;
  let running = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let lastRunAt = Number.NEGATIVE_INFINITY;

  const clear = () => {
    if (timer !== undefined) clearTimeout(timer);
    timer = undefined;
  };
  const delay = () =>
    blurredIntervalMs !== undefined && !document.hasFocus() ? blurredIntervalMs : intervalMs;
  const schedule = () => {
    clear();
    if (stopped || running || document.hidden) return;
    timer = setTimeout(() => void tick(), delay());
  };
  const tick = async () => {
    clear();
    if (stopped || running || document.hidden) return;
    running = true;
    lastRunAt = Date.now();
    try {
      await run();
    } catch {
      // A failed refresh is retried on the next tick.
    } finally {
      running = false;
      schedule();
    }
  };
  const resume = (minGapMs: number) => () => {
    if (document.hidden) {
      clear();
      return;
    }
    if (Date.now() - lastRunAt >= minGapMs) void tick();
    else schedule();
  };
  const onVisibility = resume(resumeMinGapMs);
  const onFocus = resume(focusMinGapMs);

  document.addEventListener("visibilitychange", onVisibility);
  window.addEventListener("focus", onFocus);
  window.addEventListener("blur", schedule);
  if (immediate) void tick();
  else schedule();

  return () => {
    stopped = true;
    clear();
    document.removeEventListener("visibilitychange", onVisibility);
    window.removeEventListener("focus", onFocus);
    window.removeEventListener("blur", schedule);
  };
}

// usePolling is the hook form: it follows `enabled` and always calls the latest `run`.
export function usePolling(
  run: () => unknown,
  options: PollingOptions & { enabled?: boolean },
): void {
  const runRef = useRef(run);
  runRef.current = run;
  const { enabled = true, intervalMs, blurredIntervalMs, immediate, focusMinGapMs, resumeMinGapMs } = options;
  useEffect(() => {
    if (!enabled) return;
    return startPolling(() => runRef.current(), {
      intervalMs, blurredIntervalMs, immediate, focusMinGapMs, resumeMinGapMs,
    });
  }, [enabled, intervalMs, blurredIntervalMs, immediate, focusMinGapMs, resumeMinGapMs]);
}
