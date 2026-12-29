import {
  BACKGROUND_CHUNK_BYTES,
  BACKGROUND_DRAIN_INTERVAL_MS,
  BACKGROUND_MAX_IN_FLIGHT_SLICES,
  BACKGROUND_MAX_WRITES_PER_DRAIN,
  BACKGROUND_MIN_SLICES_PER_PANE,
  BUSY_FOREGROUND_CHUNK_BYTES,
  BUSY_FOREGROUND_MAX_IN_FLIGHT_SLICES,
  BUSY_FOREGROUND_MAX_WRITES_PER_DRAIN,
  BUSY_FOREGROUND_MIN_SLICES_PER_PANE,
  FOREGROUND_ACTIVE_WINDOW_MS,
  FOREGROUND_HEAVY_OUTPUT_BYTES,
} from "./terminalBudget";

// App-wide terminal output scheduler. Visible (foreground) panes write straight
// into xterm. Hidden (background) panes queue their output here and drain in
// slices on a fixed timer cadence, round-robin across panes, so a flood in
// hidden tabs cannot starve the visible pane's parsing, rendering, and input
// echo. The drain is adaptive: hidden panes get the conservative tier only
// while the foreground is active (user input, its echo, or heavy visible
// output; see terminalBudget.ts); otherwise they drain fast enough not to
// throttle the programs producing the output. Both tiers keep a per-pane
// floor. When the whole document is hidden there is no foreground to
// protect, so every pane writes straight through.
//
// Work per drain is bounded by bytes, not by a wall-clock budget: term.write
// only appends to xterm's write buffer, which parses later in its own ~12 ms
// slices, so timing the write call would measure nothing. The parse cost
// feeds back through the in-flight gate instead: a pane gets its next slice
// only once xterm's write callback reports an earlier one parsed.
//
// The scheduler never drops, reorders, or duplicates bytes: a pane's units are
// written in FIFO order, and a unit's callback fires exactly once, from
// xterm's write callback for the unit's last byte (xterm parses writes in
// order, so that callback also covers every earlier slice). Bounding a hidden
// pane's backlog is the stream writer's job: queued bytes stay in flight from
// its point of view, so it pauses upstream at the high watermark and refuses
// whole chunks past the hard cap, which the server replays from the accepted
// offset.
//
// While hidden, frontend-side consumers of the output (bell, title, OSC 52
// and 133 events, and xterm's automatic DA/DSR/CPR replies) trail the
// backlog; they cannot run ahead of it without reordering the byte stream.

export type OutputData = string | Uint8Array;

export interface OutputTarget {
  write: (data: OutputData, callback?: () => void) => void;
}

export interface DrainTier {
  chunkBytes: number;
  maxWritesPerDrain: number;
  maxInFlightSlices: number;
  // A drain allows at least this many slices per hidden pane with a backlog.
  minSlicesPerPane: number;
}

export interface OutputSchedulerBudget {
  drainIntervalMs: number;
  foregroundActiveMs: number;
  foregroundHeavyOutputBytes: number;
  idle: DrainTier;
  busy: DrainTier;
}

export interface OutputSchedulerOptions {
  budget?: Partial<Omit<OutputSchedulerBudget, "idle" | "busy">> & {
    idle?: Partial<DrainTier>;
    busy?: Partial<DrainTier>;
  };
  now?: () => number;
  setTimer?: (callback: () => void, delayMs: number) => unknown;
  clearTimer?: (handle: unknown) => void;
  // Whether the whole document is hidden (window minimised or occluded).
  isDocumentHidden?: () => boolean;
  // Subscribes to document visibility changes; returns nothing (the
  // scheduler lives as long as the app).
  onDocumentVisibilityChange?: (listener: () => void) => void;
}

export interface ScheduledTerminalOutput extends OutputTarget {
  // Reveal drains this pane's backlog into xterm in order before any new data.
  setVisible: (visible: boolean) => void;
  // Bytes queued in the scheduler and not yet handed to xterm.
  queuedBytes: () => number;
  // Drops the queue; callbacks for bytes never handed to xterm do not fire.
  dispose: () => void;
}

export interface OutputSchedulerStats {
  panes: number;
  backgroundBacklogPanes: number;
  queuedBytes: number;
  drainScheduled: boolean;
  foregroundActive: boolean;
}

export interface OutputScheduler {
  register: (target: OutputTarget, options?: { visible?: boolean }) => ScheduledTerminalOutput;
  // Records user input in a visible pane: the primary foreground signal.
  noteForegroundActivity: () => void;
  stats: () => OutputSchedulerStats;
}

interface QueuedUnit {
  data: OutputData;
  offset: number;
  callback?: () => void;
}

interface Pane {
  target: OutputTarget;
  visible: boolean;
  disposed: boolean;
  queue: QueuedUnit[];
  queuedBytes: number;
  inFlightSlices: number;
}

// A string slice can split a UTF-16 surrogate pair (only Uint8Array reaches
// the scheduler today); xterm carries a split pair or UTF-8 sequence over to
// the next write either way.
const sliceOf = (data: OutputData, start: number, end: number): OutputData =>
  typeof data === "string" ? data.slice(start, end) : data.subarray(start, end);

const defaultNow = () => (typeof performance !== "undefined" ? performance.now() : Date.now());

const defaultIsDocumentHidden = () => typeof document !== "undefined" && document.visibilityState === "hidden";

const defaultOnDocumentVisibilityChange = (listener: () => void) => {
  if (typeof document !== "undefined") document.addEventListener("visibilitychange", listener);
};

const validTier = (tier: DrainTier) =>
  tier.chunkBytes >= 1 && tier.maxWritesPerDrain >= 1 && tier.maxInFlightSlices >= 1 && tier.minSlicesPerPane >= 0;

export function createOutputScheduler(options: OutputSchedulerOptions = {}): OutputScheduler {
  const budget: OutputSchedulerBudget = {
    drainIntervalMs: options.budget?.drainIntervalMs ?? BACKGROUND_DRAIN_INTERVAL_MS,
    foregroundActiveMs: options.budget?.foregroundActiveMs ?? FOREGROUND_ACTIVE_WINDOW_MS,
    foregroundHeavyOutputBytes: options.budget?.foregroundHeavyOutputBytes ?? FOREGROUND_HEAVY_OUTPUT_BYTES,
    idle: {
      chunkBytes: BACKGROUND_CHUNK_BYTES,
      maxWritesPerDrain: BACKGROUND_MAX_WRITES_PER_DRAIN,
      maxInFlightSlices: BACKGROUND_MAX_IN_FLIGHT_SLICES,
      minSlicesPerPane: BACKGROUND_MIN_SLICES_PER_PANE,
      ...options.budget?.idle,
    },
    busy: {
      chunkBytes: BUSY_FOREGROUND_CHUNK_BYTES,
      maxWritesPerDrain: BUSY_FOREGROUND_MAX_WRITES_PER_DRAIN,
      maxInFlightSlices: BUSY_FOREGROUND_MAX_IN_FLIGHT_SLICES,
      minSlicesPerPane: BUSY_FOREGROUND_MIN_SLICES_PER_PANE,
      ...options.budget?.busy,
    },
  };
  if (
    !validTier(budget.idle) ||
    !validTier(budget.busy) ||
    !(budget.drainIntervalMs >= 0) ||
    !(budget.foregroundActiveMs >= 0) ||
    !(budget.foregroundHeavyOutputBytes >= 1)
  ) {
    throw new RangeError("output scheduler budget must allow at least one write per drain");
  }
  const now = options.now ?? defaultNow;
  const setTimer = options.setTimer ?? ((callback, delayMs) => setTimeout(callback, delayMs));
  const clearTimer = options.clearTimer ?? ((handle) => clearTimeout(handle as ReturnType<typeof setTimeout>));
  const isDocumentHidden = options.isDocumentHidden ?? defaultIsDocumentHidden;

  const panes = new Set<Pane>();
  // Background panes with queued bytes, in round-robin order: a pane that
  // was just served moves to the end.
  const backlog = new Set<Pane>();
  let timer: unknown = null;
  let lastDrainAt = Number.NEGATIVE_INFINITY;
  let lastForegroundAt = Number.NEGATIVE_INFINITY;
  let lastInputAt = Number.NEGATIVE_INFINITY;
  // Visible output bytes in the current activity window.
  let visibleWindowStart = Number.NEGATIVE_INFINITY;
  let visibleWindowBytes = 0;

  const foregroundActive = () => now() - lastForegroundAt < budget.foregroundActiveMs;

  // Visible output marks the foreground active only when it is input echo or
  // real parse load; a low-rate trickle (spinner, progress bar) does not.
  const noteVisibleOutput = (bytes: number) => {
    const at = now();
    if (at - visibleWindowStart >= budget.foregroundActiveMs) {
      visibleWindowStart = at;
      visibleWindowBytes = 0;
    }
    visibleWindowBytes += bytes;
    if (at - lastInputAt < budget.foregroundActiveMs || visibleWindowBytes >= budget.foregroundHeavyOutputBytes) {
      lastForegroundAt = at;
    }
  };
  const currentTier = () => (foregroundActive() ? budget.busy : budget.idle);

  // Drains keep a fixed cadence measured from the previous drain's start, so
  // xterm's parse latency before a write callback does not stretch the cycle.
  const scheduleDrain = () => {
    if (timer !== null || backlog.size === 0) return;
    timer = setTimer(drain, Math.max(0, lastDrainAt + budget.drainIntervalMs - now()));
  };

  const cancelDrain = () => {
    if (timer === null) return;
    clearTimer(timer);
    timer = null;
  };

  // Hands the next slice of a background pane's head unit to xterm.
  const writeSlice = (pane: Pane, tier: DrainTier) => {
    const unit = pane.queue[0];
    const end = Math.min(unit.data.length, unit.offset + tier.chunkBytes);
    const slice = sliceOf(unit.data, unit.offset, end);
    const last = end >= unit.data.length;
    pane.queuedBytes -= end - unit.offset;
    unit.offset = end;
    if (last) pane.queue.shift();
    if (pane.queue.length === 0) backlog.delete(pane);
    pane.inFlightSlices += 1;
    pane.target.write(slice, () => {
      if (pane.disposed) return;
      pane.inFlightSlices -= 1;
      if (last) unit.callback?.();
      // The pane may have room for another slice now.
      if (backlog.has(pane)) scheduleDrain();
    });
  };

  const drain = () => {
    timer = null;
    lastDrainAt = now();
    // A missed or late visibilitychange must not leave a backlog draining on
    // a hidden page's throttled timers (as slow as one per minute) while its
    // program sits blocked behind the high watermark.
    if (isDocumentHidden()) {
      flushAll();
      return;
    }
    const tier = currentTier();
    const eligible = (pane: Pane) => pane.inFlightSlices < tier.maxInFlightSlices;
    const maxWrites = Math.max(tier.maxWritesPerDrain, tier.minSlicesPerPane * backlog.size);
    let writes = 0;
    while (writes < maxWrites) {
      let next: Pane | null = null;
      for (const pane of backlog) {
        if (eligible(pane)) {
          next = pane;
          break;
        }
      }
      if (!next) break;
      // Rotate before writing so the pane rejoins the end of the round.
      backlog.delete(next);
      backlog.add(next);
      writeSlice(next, tier);
      writes += 1;
    }
    // Panes still waiting on an in-flight slice reschedule from its callback.
    for (const pane of backlog) {
      if (eligible(pane)) {
        scheduleDrain();
        break;
      }
    }
  };

  // Writes the pane's whole backlog into xterm, in order, ahead of new data.
  // The handoff is at most about the stream writer's high watermark (4 MiB);
  // xterm parses it in its own ~12 ms slices, so the main thread never blocks
  // on it. On reveal the refit happens on the next animation frame, so bytes
  // produced for the old size may parse after the resize and briefly garble a
  // full-screen program until its SIGWINCH redraw.
  const flush = (pane: Pane, coalesce = false) => {
    backlog.delete(pane);
    const queue = pane.queue;
    pane.queue = [];
    pane.queuedBytes = 0;
    if (coalesce && queue.length > 1) {
      let i = 0;
      while (i < queue.length) {
        const first = queue[i];
        if (typeof first.data === "string") {
          const data = first.offset === 0 ? first.data : first.data.slice(first.offset);
          pane.target.write(data, first.callback);
          i += 1;
          continue;
        }
        let j = i;
        let total = 0;
        while (j < queue.length && typeof queue[j].data !== "string") {
          total += queue[j].data.length - queue[j].offset;
          j += 1;
        }
        if (j - i === 1) {
          const data = first.offset === 0 ? first.data : first.data.subarray(first.offset);
          pane.target.write(data, first.callback);
        } else {
          const merged = new Uint8Array(total);
          const callbacks: (() => void)[] = [];
          let pos = 0;
          for (let k = i; k < j; k += 1) {
            const unit = queue[k];
            const chunk = unit.offset === 0 ? (unit.data as Uint8Array) : (unit.data as Uint8Array).subarray(unit.offset);
            merged.set(chunk, pos);
            pos += chunk.length;
            if (unit.callback) callbacks.push(unit.callback);
          }
          const callback = callbacks.length > 0
            ? () => {
                for (const cb of callbacks) cb();
              }
            : undefined;
          pane.target.write(merged, callback);
        }
        i = j;
      }
    } else {
      for (const unit of queue) {
        const data = unit.offset === 0 ? unit.data : sliceOf(unit.data, unit.offset, unit.data.length);
        pane.target.write(data, unit.callback);
      }
    }
    if (backlog.size === 0) cancelDrain();
  };

  function flushAll() {
    for (const pane of [...backlog]) flush(pane, true);
  }

  // A hidden document has no foreground to protect: release every backlog.
  (options.onDocumentVisibilityChange ?? defaultOnDocumentVisibilityChange)(() => {
    if (isDocumentHidden()) flushAll();
  });

  const register = (target: OutputTarget, registerOptions: { visible?: boolean } = {}): ScheduledTerminalOutput => {
    const pane: Pane = {
      target,
      visible: registerOptions.visible !== false,
      disposed: false,
      queue: [],
      queuedBytes: 0,
      inFlightSlices: 0,
    };
    panes.add(pane);
    return {
      write: (data, callback) => {
        if (pane.disposed) return;
        if (pane.visible) {
          noteVisibleOutput(data.length);
          pane.target.write(data, callback);
          return;
        }
        if (isDocumentHidden()) {
          if (pane.queue.length > 0) flush(pane, true);
          pane.target.write(data, callback);
          return;
        }
        pane.queue.push({ data, offset: 0, callback });
        pane.queuedBytes += data.length;
        backlog.add(pane);
        scheduleDrain();
      },
      setVisible: (visible) => {
        if (pane.disposed || pane.visible === visible) return;
        pane.visible = visible;
        if (visible) flush(pane);
      },
      queuedBytes: () => pane.queuedBytes,
      dispose: () => {
        if (pane.disposed) return;
        pane.disposed = true;
        pane.queue = [];
        pane.queuedBytes = 0;
        panes.delete(pane);
        backlog.delete(pane);
        if (backlog.size === 0) cancelDrain();
      },
    };
  };

  const noteForegroundActivity = () => {
    lastInputAt = now();
    lastForegroundAt = lastInputAt;
  };

  const stats = (): OutputSchedulerStats => {
    let queuedBytes = 0;
    for (const pane of panes) queuedBytes += pane.queuedBytes;
    return {
      panes: panes.size,
      backgroundBacklogPanes: backlog.size,
      queuedBytes,
      drainScheduled: timer !== null,
      foregroundActive: foregroundActive(),
    };
  };

  return { register, noteForegroundActivity, stats };
}

export const terminalOutputScheduler = createOutputScheduler();
