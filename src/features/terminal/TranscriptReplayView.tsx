import { useCallback, useEffect, useRef, useState } from "react";
import { Terminal } from "@xterm/xterm";
import "@xterm/xterm/css/xterm.css";
import { activateUnicode11 } from "./xtermAddons";

import { transcriptApi } from "../../ipc/commands";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { IconAlert, IconPlay } from "../../ui/icons";
import { KeyframeBuilder } from "./transcriptKeyframes";
import { loadCachedKeyframes, saveCachedKeyframes, transcriptFingerprint } from "./transcriptKeyframeCache";
import {
  formatReplayClock,
  REPLAY_IDLE_CAP_MS,
  REPLAY_SPEEDS as SPEEDS,
  REPLAY_THEME,
  REPLAY_TICK_MS as TICK_MS,
  toReplayChunk,
  TranscriptReplay,
  type ReplayChunk,
  type ReplaySink,
} from "./transcriptReplay";
import { t } from "../../i18n";

// Small pages keep each JSON parse short; a 4 MiB page is a 5+ MB payload that blocks the UI thread for a noticeable time.
const READ_PAGE_BYTES = 1024 * 1024;
// A seek that lands beyond the indexed range replays from the start, so dragging waits for a pause before starting one.
const UNINDEXED_SEEK_DEBOUNCE_MS = 250;
// Short seeks finish before this and never flash the busy overlay.
const SEEK_BUSY_DELAY_MS = 150;
// The recorded window can be larger than the viewer; the screen shrinks to fit but never below this readable floor.
const MIN_FIT_SCALE = 0.3;

interface FitState {
  scale: number;
  width: number;
  height: number;
}

const NO_FIT: FitState = { scale: 1, width: 0, height: 0 };

// ReplaySource is where the view reads a recording: the local transcript store by default, or a shared replay
// decrypted in the browser (PublicReplayApp).
export interface ReplaySource {
  // Seek keyframes recorded with the transcript; empty when there are none.
  keyframes(): Promise<{ nextSeq: number; cols: number; rows: number; state: string }[]>;
  read(afterSeq: number, maxBytes: number): Promise<{ chunks: ReplayChunk[]; nextSeq: number; done: boolean }>;
  // Whether keyframes built here may be cached in this browser.
  cacheKeyframes: boolean;
}

function transcriptSource(transcriptId: string): ReplaySource {
  return {
    keyframes: () => transcriptApi.keyframes(transcriptId),
    read: async (afterSeq, maxBytes) => {
      const result = await transcriptApi.read(transcriptId, afterSeq, maxBytes);
      return { chunks: result.chunks.map(toReplayChunk), nextSeq: result.nextSeq, done: result.done };
    },
    cacheKeyframes: true,
  };
}

// Skipping idle time is a per-viewer preference, kept in this browser only.
const SKIP_IDLE_KEY = "nexterm.replay.skipIdle";

function loadSkipIdle(): boolean {
  try {
    return localStorage.getItem(SKIP_IDLE_KEY) !== "0";
  } catch {
    return true;
  }
}

function saveSkipIdle(value: boolean): void {
  try {
    localStorage.setItem(SKIP_IDLE_KEY, value ? "1" : "0");
  } catch {
    // Without storage the choice lasts until the view closes.
  }
}

const idleCap = (skipIdle: boolean) => (skipIdle ? REPLAY_IDLE_CAP_MS : Infinity);

// Phone-width viewports (<= 560px) use a smaller font so a recorded 80-column screen needs less horizontal scrolling.
const NARROW_VIEWPORT_PX = 560;

function terminalSink(terminal: Terminal): ReplaySink {
  return {
    reset: () => terminal.reset(),
    write: (data, callback) => terminal.write(data, callback),
    resize: (cols, rows) => terminal.resize(cols, rows),
    restore: (frame, callback) => {
      terminal.resize(frame.cols, frame.rows);
      terminal.write(frame.state, callback);
    },
  };
}

export function TranscriptReplayView({
  transcriptId,
  contentOmitted = false,
  initialTs,
  source,
}: {
  transcriptId: string;
  contentOmitted?: boolean;
  // Reads the recording from here instead of the transcript store; keep the object stable across renders.
  source?: ReplaySource;
  // Absolute millisecond timestamp to land on once the recording is ready; playback stays paused.
  initialTs?: number;
}) {
  const [loadPhase, setLoadPhase] = useState<"loading" | "ready">("loading");
  const [hasChunks, setHasChunks] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [playing, setPlaying] = useState(false);
  const [speed, setSpeed] = useState(1);
  const [position, setPosition] = useState(0);
  const [duration, setDuration] = useState(0);
  const [indexPercent, setIndexPercent] = useState<number | null>(null);
  const [seekBusy, setSeekBusy] = useState(false);
  const [skipIdle, setSkipIdle] = useState(loadSkipIdle);
  const skipIdleRef = useRef(skipIdle);

  const containerRef = useRef<HTMLDivElement | null>(null);
  const viewportRef = useRef<HTMLDivElement | null>(null);
  const [fit, setFit] = useState<FitState>(NO_FIT);
  const terminalRef = useRef<Terminal | null>(null);
  const engineRef = useRef<TranscriptReplay | null>(null);
  const positionRef = useRef(0);
  const speedRef = useRef(1);
  const seekTimerRef = useRef<number | null>(null);
  const busyTimerRef = useRef<number | null>(null);
  const appliedInitialRef = useRef<{ transcriptId: string; ts: number } | null>(null);

  useEffect(() => {
    const container = containerRef.current;
    if (!container) return;
    const terminal = new Terminal({
      disableStdin: true,
      allowProposedApi: true,
      scrollback: 5000,
      fontSize: window.innerWidth <= NARROW_VIEWPORT_PX ? 11 : 12,
      theme: REPLAY_THEME,
    });
    activateUnicode11(terminal);
    terminal.open(container);
    terminalRef.current = terminal;
    return () => {
      terminal.dispose();
      terminalRef.current = null;
    };
  }, []);

  // The terminal keeps the recorded cols x rows, so a recording from a larger window overflows a small viewer. Scale
  // the whole screen down to the viewport instead of scrolling; a smaller recording stays at its natural size.
  const refit = useCallback(() => {
    const viewport = viewportRef.current;
    const container = containerRef.current;
    if (!viewport || !container) return;
    const width = container.offsetWidth;
    const height = container.offsetHeight;
    if (!width || !height || !viewport.clientWidth || !viewport.clientHeight) {
      setFit((current) => (current === NO_FIT ? current : NO_FIT));
      return;
    }
    const scale = Math.max(
      MIN_FIT_SCALE,
      Math.min(1, viewport.clientWidth / width, viewport.clientHeight / height),
    );
    setFit((current) =>
      current.scale === scale && current.width === width && current.height === height
        ? current
        : { scale, width, height },
    );
  }, []);

  useEffect(() => {
    const viewport = viewportRef.current;
    const container = containerRef.current;
    if (!viewport || !container || typeof ResizeObserver === "undefined") return;
    // The container's own size follows the recorded window size; the viewport follows the layout.
    const observer = new ResizeObserver(() => refit());
    observer.observe(viewport);
    observer.observe(container);
    return () => observer.disconnect();
  }, [refit]);

  const clearBusy = useCallback(() => {
    if (busyTimerRef.current !== null) window.clearTimeout(busyTimerRef.current);
    busyTimerRef.current = null;
    setSeekBusy(false);
  }, []);

  useEffect(() => {
    let cancelled = false;
    setLoadPhase("loading");
    setHasChunks(false);
    setLoadError(null);
    setPlaying(false);
    setPosition(0);
    setDuration(0);
    setIndexPercent(null);
    positionRef.current = 0;
    const engine = new TranscriptReplay([], { idleCapMs: idleCap(skipIdleRef.current) });
    engineRef.current = engine;
    engine.onSettled = clearBusy;
    const builder = new KeyframeBuilder({
      onFrames: (frames) => {
        engine.addKeyframes(frames);
        const total = engine.chunkCount();
        if (total > 0) setIndexPercent(Math.min(99, Math.floor((builder.processedChunks() / total) * 100)));
      },
    });
    if (contentOmitted) {
      builder.dispose();
      setLoadPhase("ready");
      return () => {
        if (engineRef.current === engine) engineRef.current = null;
        engine.dispose();
      };
    }
    const reader = source ?? transcriptSource(transcriptId);
    void (async () => {
      try {
        // Keyframes built while the transcript was recorded make the index ready at once; older or synced
        // transcripts have none and are indexed here as before.
        const serverFrames = await reader.keyframes().catch(() => []);
        if (cancelled) return;
        const buildFromStart = serverFrames.length === 0;
        let afterSeq = 0;
        let lastSeq = 0;
        for (;;) {
          const result = await reader.read(afterSeq, READ_PAGE_BYTES);
          if (cancelled) return;
          const page = result.chunks;
          if (page.length > 0) {
            const first = engine.chunkCount() === 0;
            engine.append(page);
            if (buildFromStart) builder.feed(page);
            lastSeq = page[page.length - 1].seq;
            setDuration(engine.durationMs());
            if (first) {
              setHasChunks(true);
              const terminal = terminalRef.current;
              if (terminal) positionRef.current = engine.seek(terminalSink(terminal), 0);
              setPosition(positionRef.current);
            }
          }
          if (result.done || result.chunks.length === 0) break;
          afterSeq = result.nextSeq;
          // Let input and rendering run between pages.
          await new Promise<void>((resolve) => setTimeout(resolve, 0));
        }
        setLoadPhase("ready");
        const count = engine.chunkCount();
        if (count === 0) {
          builder.dispose();
          return;
        }
        const fingerprint = transcriptFingerprint({
          chunkCount: count,
          lastSeq,
          firstTs: engine.firstTs(),
          lastTs: engine.firstTs() + engine.durationMs(),
        });
        engine.addKeyframes(
          serverFrames.map((frame) => ({
            nextIndex: engine.indexOfSeq(frame.nextSeq),
            positionMs: 0,
            cols: frame.cols,
            rows: frame.rows,
            state: frame.state,
          })),
        );
        const cached = reader.cacheKeyframes ? await loadCachedKeyframes(transcriptId, fingerprint) : null;
        if (cancelled) return;
        if (cached) {
          builder.dispose();
          engine.addKeyframes(cached);
          setIndexPercent(null);
          return;
        }
        if (!buildFromStart) {
          // Only the output after the last server keyframe is left to index.
          const frames = engine.keyframeList();
          const last = frames[frames.length - 1];
          const before = last ? engine.chunkAt(last.nextIndex - 1) : undefined;
          if (!last || !before || last.nextIndex >= count) {
            builder.dispose();
            setIndexPercent(null);
            return;
          }
          builder.startFrom(last, before.ts);
          const tail: ReplayChunk[] = [];
          for (let index = last.nextIndex; index < count; index++) tail.push(engine.chunkAt(index)!);
          builder.feed(tail);
        }
        setIndexPercent(Math.floor((builder.processedChunks() / count) * 100));
        builder.finish();
        await builder.whenIdle();
        if (cancelled) return;
        setIndexPercent(null);
        if (reader.cacheKeyframes) void saveCachedKeyframes(transcriptId, fingerprint, engine.keyframeList());
      } catch (error) {
        if (!cancelled) setLoadError(describeError(error));
      }
    })();
    return () => {
      cancelled = true;
      builder.dispose();
      if (engineRef.current === engine) engineRef.current = null;
      engine.dispose();
      if (seekTimerRef.current !== null) window.clearTimeout(seekTimerRef.current);
      seekTimerRef.current = null;
      clearBusy();
    };
  }, [transcriptId, contentOmitted, clearBusy, source]);

  useEffect(() => {
    if (!playing) return;
    let previous = performance.now();
    const timer = window.setInterval(() => {
      const engine = engineRef.current;
      const terminal = terminalRef.current;
      if (!engine || !terminal) return;
      const now = performance.now();
      const elapsed = now - previous;
      previous = now;
      const next = engine.playStep(
        terminalSink(terminal),
        positionRef.current + elapsed * speedRef.current,
      );
      positionRef.current = next;
      setPosition(next);
      if (next >= engine.durationMs() && loadPhase === "ready") {
        setPlaying(false);
      }
    }, TICK_MS);
    return () => window.clearInterval(timer);
  }, [playing, loadPhase]);

  const commitSeek = useCallback((value: number) => {
    const engine = engineRef.current;
    const terminal = terminalRef.current;
    if (!engine || !terminal) return;
    if (busyTimerRef.current === null) {
      busyTimerRef.current = window.setTimeout(() => setSeekBusy(true), SEEK_BUSY_DELAY_MS);
    }
    positionRef.current = engine.seek(terminalSink(terminal), value);
    setPosition(positionRef.current);
  }, []);

  // Dragging only moves the clock while the target needs a replay from the start; a seek inside the indexed range
  // restores the nearest keyframe and replays at most a minute, so it runs straight away.
  const seekTo = useCallback(
    (value: number) => {
      const engine = engineRef.current;
      if (!engine) return;
      if (seekTimerRef.current !== null) window.clearTimeout(seekTimerRef.current);
      seekTimerRef.current = null;
      if (value <= engine.indexedThroughMs() || value === 0) {
        commitSeek(value);
        return;
      }
      positionRef.current = engine.clampPosition(value);
      setPosition(positionRef.current);
      seekTimerRef.current = window.setTimeout(() => {
        seekTimerRef.current = null;
        commitSeek(positionRef.current);
      }, UNINDEXED_SEEK_DEBOUNCE_MS);
    },
    [commitSeek],
  );

  useEffect(() => {
    if (initialTs === undefined || loadPhase !== "ready") return;
    const applied = appliedInitialRef.current;
    if (applied && applied.transcriptId === transcriptId && applied.ts === initialTs) return;
    const engine = engineRef.current;
    const terminal = terminalRef.current;
    if (!engine || !terminal || engine.chunkCount() === 0) return;
    appliedInitialRef.current = { transcriptId, ts: initialTs };
    setPlaying(false);
    positionRef.current = engine.seek(terminalSink(terminal), engine.positionOfTs(initialTs));
    setPosition(positionRef.current);
  }, [initialTs, loadPhase, transcriptId]);

  const togglePlay = () => {
    const engine = engineRef.current;
    if (!engine || engine.durationMs() <= 0) return;
    if (!playing && positionRef.current >= engine.durationMs()) {
      commitSeek(0);
    }
    setPlaying(!playing);
  };

  const changeSpeed = (value: number) => {
    speedRef.current = value;
    setSpeed(value);
  };

  const changeSkipIdle = (value: boolean) => {
    skipIdleRef.current = value;
    setSkipIdle(value);
    saveSkipIdle(value);
    const engine = engineRef.current;
    if (!engine) return;
    positionRef.current = engine.setIdleCap(idleCap(value), positionRef.current);
    setPosition(positionRef.current);
    setDuration(engine.durationMs());
  };

  const interactive = hasChunks || loadPhase === "ready";
  const emptyRecording = loadPhase === "ready" && !hasChunks;
  const status =
    loadPhase === "loading" && hasChunks
      ? t("Loading...")
      : indexPercent !== null
        ? t("Building quick-jump index {indexPercent}%", { indexPercent })
        : null;

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-testid="transcript-replay">
      <div className="flex shrink-0 flex-wrap items-center gap-x-2 gap-y-1 border-b border-neutral-800/60 px-3 py-2">
        <button
          className="nx-btn nx-btn-ghost nx-btn-sm pointer-coarse:min-h-11 pointer-coarse:px-4"
          disabled={!interactive || loadError !== null || duration <= 0}
          onClick={togglePlay}
          aria-label={playing ? t("Pause playback") : t("Start replay")}
        >
          {playing ? null : <IconPlay size={12} />}
          {playing ? t("Pause") : t("Play")}
        </button>
        <Select
          className="w-[76px] shrink-0"
          triggerClassName="nx-input nx-select-trigger nx-select-ghost"
          ariaLabel={t("Replay speed")}
          value={String(speed)}
          disabled={!interactive || loadError !== null}
          onChange={(value) => changeSpeed(Number(value))}
          options={SPEEDS.map((value) => ({ value: String(value), label: `${value}x` }))}
        />
        <label
          className="flex shrink-0 cursor-pointer items-center gap-1.5 whitespace-nowrap text-[11px] text-neutral-400"
          title={t("Pauses longer than {seconds} s play as {seconds} s", { seconds: REPLAY_IDLE_CAP_MS / 1000 })}
        >
          <input
            type="checkbox"
            className="h-3.5 w-3.5"
            data-testid="replay-skip-idle"
            checked={skipIdle}
            disabled={!interactive || loadError !== null}
            onChange={(event) => changeSkipIdle(event.target.checked)}
          />
          {t("Skip idle")}
        </label>
        <input
          type="range"
          // The thumb owns horizontal drags; vertical pans still scroll the page. On phones the slider gets its own full-width row.
          className="h-6 min-w-[120px] flex-1 touch-pan-y pointer-coarse:h-11 max-[560px]:order-last max-[560px]:basis-full"
          data-testid="replay-seek"
          aria-label={t("Replay progress")}
          min={0}
          max={Math.max(1, duration)}
          step={100}
          value={Math.min(position, Math.max(1, duration))}
          disabled={!interactive || loadError !== null || duration <= 0}
          onChange={(event) => seekTo(Number(event.target.value))}
        />
        <span className="shrink-0 whitespace-nowrap font-mono text-[11px] tabular-nums text-neutral-500 max-[560px]:ml-auto" data-testid="replay-clock">
          {formatReplayClock(position)} / {formatReplayClock(duration)}
          {loadPhase === "loading" && hasChunks ? "+" : ""}
        </span>
        {status && (
          <span className="shrink-0 whitespace-nowrap text-[11px] text-neutral-500" data-testid="replay-status" role="status">
            {status}
          </span>
        )}
      </div>
      <div
        ref={viewportRef}
        className="relative min-h-0 flex-1 overflow-auto overscroll-contain"
        style={{ background: REPLAY_THEME.background }}
      >
        <div
          style={fit.width ? { width: fit.width * fit.scale, height: fit.height * fit.scale } : undefined}
          data-testid="replay-fit"
        >
          <div
            ref={containerRef}
            className="w-max px-2 py-1"
            style={fit.scale < 1 ? { transform: `scale(${fit.scale})`, transformOrigin: "0 0" } : undefined}
          />
        </div>
        {!interactive && !loadError && (
          <div className="absolute inset-0 flex items-center justify-center bg-neutral-900/80 text-[12px] text-neutral-500">
            {t("Loading replay data...")}
          </div>
        )}
        {seekBusy && !loadError && (
          <div
            className="absolute inset-0 flex items-center justify-center bg-neutral-900/60 text-[12px] text-neutral-400"
            data-testid="replay-seek-busy"
          >
            {t("Jumping…")}
          </div>
        )}
        {loadError && (
          <div className="absolute inset-0 flex items-center justify-center gap-2 bg-neutral-900/80 text-[12px] text-red-300">
            <IconAlert size={13} />
            {t("Could not load replay data: {loadError}", { loadError })}
          </div>
        )}
        {emptyRecording && !loadError && (
          <div className="absolute inset-0 flex items-center justify-center bg-neutral-900/80 text-[12px] text-neutral-500">
            {contentOmitted ? t("Metadata only") : t("This record has nothing to replay")}
          </div>
        )}
      </div>
    </div>
  );
}
