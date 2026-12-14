// The voice input state machine shared by the AI composer and the terminal:
// idle -> starting -> recording -> transcribing -> (cleaning) -> done, or error from any active phase.
// Audio captured while the provider connects is kept and sent once the session exists, so the first words are not
// lost. One append is in flight at a time and captured audio is merged while it waits, so requests never reorder.

import { toAppError } from "../../ipc/commands";
import {
  createMicrophoneCapture,
  microphoneAvailable,
  pcmToBase64,
  VoiceCaptureError,
  VOICE_SAMPLE_RATE,
  type AudioCapture,
} from "./audioCapture";
import { browserSpeechAvailable, BrowserSpeechError, createBrowserRecognizer, type BrowserRecognizer } from "./browserSpeech";
import { isRemoteProvider, voiceApi, type VoiceApi, type VoiceSettings, type VoiceStyle, type VoiceTarget } from "./voiceApi";

export type VoicePhase = "idle" | "starting" | "recording" | "transcribing" | "cleaning" | "done" | "error";

export type VoiceErrorKind =
  | "denied"
  | "insecure"
  | "unsupported"
  | "no-device"
  | "busy"
  | "not-configured"
  | "network"
  | "empty"
  | "provider";

export interface VoiceError {
  kind: VoiceErrorKind;
  /** Provider or backend detail, already user-facing text. */
  detail?: string;
}

export interface VoiceState {
  phase: VoicePhase;
  /** Live transcript while recording (streaming providers and the browser engine). */
  partial: string;
  /** Input level 0..1 for the meter. */
  level: number;
  streaming: boolean;
  /** Engine of the current or last recording. */
  engine: "browser" | "remote" | null;
  raw: string;
  cleaned: string | null;
  /** Which version is shown and used. */
  showing: "raw" | "cleaned";
  style: VoiceStyle;
  /** Set when cleanup ran but its answer was rejected, or the call failed; the raw text stays in use. */
  cleanupNote: string | null;
  error: VoiceError | null;
  /** Recording reached its maximum length and stopped by itself. */
  limited: boolean;
  /** Increases every time a recording reaches done, so a consumer acts once per result. */
  resultId: number;
}

export const INITIAL_VOICE_STATE: VoiceState = {
  phase: "idle",
  partial: "",
  level: 0,
  streaming: false,
  engine: null,
  raw: "",
  cleaned: null,
  showing: "raw",
  style: "prompt",
  cleanupNote: null,
  error: null,
  limited: false,
  resultId: 0,
};

export type VoiceAction =
  | { type: "start"; engine: "browser" | "remote"; style: VoiceStyle }
  | { type: "recording"; streaming: boolean }
  | { type: "streaming"; streaming: boolean }
  | { type: "level"; level: number }
  | { type: "partial"; text: string }
  | { type: "limit" }
  | { type: "transcribing" }
  | { type: "cleaning"; raw: string }
  | { type: "done"; raw: string; cleaned: string | null; cleanupNote: string | null }
  | { type: "show"; version: "raw" | "cleaned" }
  | { type: "error"; error: VoiceError }
  | { type: "reset" };

const ACTIVE: ReadonlySet<VoicePhase> = new Set(["starting", "recording", "transcribing", "cleaning"]);

export function voiceActive(phase: VoicePhase): boolean {
  return ACTIVE.has(phase);
}

export function voiceReducer(state: VoiceState, action: VoiceAction): VoiceState {
  switch (action.type) {
    case "start":
      if (voiceActive(state.phase)) return state;
      return { ...INITIAL_VOICE_STATE, phase: "starting", engine: action.engine, style: action.style, resultId: state.resultId };
    case "recording":
      return state.phase === "starting" ? { ...state, phase: "recording", streaming: action.streaming } : state;
    case "streaming":
      return state.phase === "recording" || state.phase === "transcribing" ? { ...state, streaming: action.streaming } : state;
    case "level":
      return state.phase === "recording" ? { ...state, level: action.level } : state;
    case "partial":
      return state.phase === "recording" || state.phase === "starting" || state.phase === "transcribing"
        ? { ...state, partial: action.text }
        : state;
    case "limit":
      return { ...state, limited: true };
    case "transcribing":
      return state.phase === "recording" || state.phase === "starting" ? { ...state, phase: "transcribing", level: 0 } : state;
    case "cleaning":
      return state.phase === "transcribing" || state.phase === "done" ? { ...state, phase: "cleaning", raw: action.raw } : state;
    case "done":
      if (state.phase !== "transcribing" && state.phase !== "cleaning") return state;
      return {
        ...state,
        phase: "done",
        level: 0,
        raw: action.raw,
        cleaned: action.cleaned,
        showing: action.cleaned !== null ? "cleaned" : "raw",
        cleanupNote: action.cleanupNote,
        resultId: state.resultId + 1,
      };
    case "show":
      if (state.phase !== "done" || (action.version === "cleaned" && state.cleaned === null)) return state;
      return { ...state, showing: action.version };
    case "error":
      return { ...state, phase: "error", level: 0, error: action.error };
    case "reset":
      return { ...INITIAL_VOICE_STATE, resultId: state.resultId };
  }
}

/** The text a finished recording currently stands for. */
export function voiceText(state: VoiceState): string {
  if (state.showing === "cleaned" && state.cleaned !== null) return state.cleaned;
  return state.raw;
}

export interface VoiceDeps {
  api: VoiceApi;
  capture: () => AudioCapture;
  browser: () => BrowserRecognizer;
  microphoneAvailable: () => boolean;
  browserSpeechAvailable: () => boolean;
  /** Language for the browser engine when the settings name none. */
  defaultLanguage: () => string;
  setTimeout: (callback: () => void, ms: number) => unknown;
  clearTimeout: (handle: unknown) => void;
}

export const defaultVoiceDeps: VoiceDeps = {
  api: voiceApi,
  capture: createMicrophoneCapture,
  browser: createBrowserRecognizer,
  microphoneAvailable,
  browserSpeechAvailable,
  defaultLanguage: () => (typeof navigator !== "undefined" ? navigator.language : "zh-CN"),
  setTimeout: (callback, ms) => globalThis.setTimeout(callback, ms),
  clearTimeout: (handle) => globalThis.clearTimeout(handle as ReturnType<typeof globalThis.setTimeout>),
};

/** The longest recording, matched to the backend limit. */
export const MAX_RECORDING_MS = 5 * 60 * 1000;
/** Two seconds of audio, the backend's limit for one append. */
const MAX_APPEND_SAMPLES = 2 * VOICE_SAMPLE_RATE;
/** Audio kept while the provider connects: ten seconds. */
const MAX_EARLY_SAMPLES = 10 * VOICE_SAMPLE_RATE;

function styleFor(target: VoiceTarget, settings: VoiceSettings): VoiceStyle {
  const style = target === "terminal" ? settings.terminalStyle : settings.chatStyle;
  return style === "plain" || style === "command" ? style : "prompt";
}

function mergeChunks(chunks: Int16Array[], limit: number): { merged: Int16Array; rest: Int16Array[] } {
  let total = 0;
  for (const chunk of chunks) total += chunk.length;
  const size = Math.min(total, limit);
  const merged = new Int16Array(size);
  let offset = 0;
  const rest: Int16Array[] = [];
  for (const chunk of chunks) {
    if (offset >= size) {
      rest.push(chunk);
      continue;
    }
    const take = Math.min(chunk.length, size - offset);
    merged.set(chunk.subarray(0, take), offset);
    offset += take;
    if (take < chunk.length) rest.push(chunk.subarray(take));
  }
  return { merged, rest };
}

function captureKind(kind: string): VoiceErrorKind {
  switch (kind) {
    case "denied":
    case "insecure":
    case "unsupported":
    case "no-device":
    case "busy":
    case "network":
      return kind;
    case "no-speech":
      return "empty";
  }
  return "provider";
}

function remoteError(cause: unknown): VoiceError {
  const error = toAppError(cause);
  if (error.code === "unsupported") return { kind: "not-configured", detail: error.message };
  return { kind: "provider", detail: error.message };
}

export class VoiceController {
  private current: VoiceState = INITIAL_VOICE_STATE;
  private readonly listeners = new Set<(state: VoiceState) => void>();
  private settings: VoiceSettings | null = null;
  // Each recording has a generation; results of an older one are dropped.
  private generation = 0;
  private capture: AudioCapture | null = null;
  private recognizer: BrowserRecognizer | null = null;
  private sessionId: string | null = null;
  private seq = 0;
  private pending: Int16Array[] = [];
  private pendingSamples = 0;
  private pumping: Promise<void> | null = null;
  private failed = false;
  private limitTimer: unknown = null;

  constructor(
    readonly target: VoiceTarget,
    private readonly deps: VoiceDeps = defaultVoiceDeps,
  ) {}

  get state(): VoiceState {
    return this.current;
  }

  /** The settings the last recording used, for consumers that need terminalEnter. */
  get lastSettings(): VoiceSettings | null {
    return this.settings;
  }

  subscribe(listener: (state: VoiceState) => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  private dispatch(action: VoiceAction): void {
    const next = voiceReducer(this.current, action);
    if (next === this.current) return;
    this.current = next;
    for (const listener of this.listeners) listener(next);
  }

  private fail(generation: number, error: VoiceError): void {
    if (generation !== this.generation) return;
    this.release();
    this.failed = true;
    this.dispatch({ type: "error", error });
  }

  private release(): void {
    if (this.limitTimer !== null) this.deps.clearTimeout(this.limitTimer);
    this.limitTimer = null;
    this.capture?.stop();
    this.capture = null;
    this.recognizer?.abort();
    this.recognizer = null;
  }

  /** Starts a recording. Does nothing while one is active. */
  async start(): Promise<void> {
    if (voiceActive(this.current.phase)) return;
    const generation = ++this.generation;
    this.sessionId = null;
    this.seq = 0;
    this.pending = [];
    this.pendingSamples = 0;
    this.pumping = null;
    this.failed = false;
    let settings: VoiceSettings;
    try {
      settings = await this.deps.api.settings();
    } catch (cause) {
      this.dispatch({ type: "start", engine: "remote", style: "prompt" });
      this.fail(generation, remoteError(cause));
      return;
    }
    if (generation !== this.generation) return;
    this.settings = settings;
    const style = styleFor(this.target, settings);
    if (!isRemoteProvider(settings.provider)) {
      this.dispatch({ type: "start", engine: "browser", style });
      if (!this.deps.browserSpeechAvailable()) {
        this.fail(generation, { kind: "not-configured" });
        return;
      }
      this.startBrowser(generation, settings);
      return;
    }
    this.dispatch({ type: "start", engine: "remote", style });
    if (!this.deps.microphoneAvailable()) {
      this.fail(generation, { kind: typeof window !== "undefined" && window.isSecureContext === false ? "insecure" : "unsupported" });
      return;
    }
    await this.startRemote(generation);
  }

  private startBrowser(generation: number, settings: VoiceSettings): void {
    const recognizer = this.deps.browser();
    this.recognizer = recognizer;
    try {
      recognizer.start(
        settings.language || this.deps.defaultLanguage(),
        (text) => {
          if (generation === this.generation) this.dispatch({ type: "partial", text });
        },
        (error) => this.fail(generation, { kind: captureKind(error.kind) }),
      );
    } catch (cause) {
      this.fail(generation, { kind: cause instanceof BrowserSpeechError ? captureKind(cause.kind) : "provider" });
      return;
    }
    this.dispatch({ type: "recording", streaming: true });
    this.limitTimer = this.deps.setTimeout(() => this.onLimit(generation), MAX_RECORDING_MS);
  }

  private async startRemote(generation: number): Promise<void> {
    const capture = this.deps.capture();
    this.capture = capture;
    const session = this.deps.api.start().then(
      (started) => ({ ok: true as const, started }),
      (cause: unknown) => ({ ok: false as const, cause }),
    );
    try {
      await capture.start(
        (pcm) => this.onChunk(generation, pcm),
        (level) => {
          if (generation === this.generation) this.dispatch({ type: "level", level });
        },
      );
    } catch (cause) {
      const kind = captureKind(cause instanceof VoiceCaptureError ? cause.kind : "failed");
      this.fail(generation, { kind, detail: kind === "provider" && cause instanceof Error ? cause.message : undefined });
      void session.then((result) => {
        if (result.ok) void this.deps.api.cancel(result.started.sessionId).catch(() => undefined);
      });
      return;
    }
    if (generation !== this.generation || this.failed) {
      capture.stop();
      return;
    }
    if (this.current.phase === "starting") {
      this.dispatch({ type: "recording", streaming: false });
      this.limitTimer = this.deps.setTimeout(() => this.onLimit(generation), MAX_RECORDING_MS);
    } else {
      // Stopped while the microphone prompt was open: nothing more to capture.
      capture.stop();
    }
    const result = await session;
    if (generation !== this.generation || this.failed) {
      if (result.ok) void this.deps.api.cancel(result.started.sessionId).catch(() => undefined);
      return;
    }
    if (!result.ok) {
      this.fail(generation, remoteError(result.cause));
      return;
    }
    this.sessionId = result.started.sessionId;
    this.dispatch({ type: "streaming", streaming: result.started.streaming });
    this.pump(generation);
  }

  private onChunk(generation: number, pcm: Int16Array): void {
    if (generation !== this.generation || this.failed || pcm.length === 0) return;
    this.pending.push(pcm);
    this.pendingSamples += pcm.length;
    if (this.sessionId === null) {
      // Still connecting: keep the most recent audio only up to the early-capture bound.
      while (this.pendingSamples > MAX_EARLY_SAMPLES && this.pending.length > 1) {
        this.pendingSamples -= this.pending.shift()!.length;
      }
      return;
    }
    this.pump(generation);
  }

  private pump(generation: number): void {
    if (this.pumping || this.sessionId === null) return;
    this.pumping = (async () => {
      while (this.pending.length > 0 && generation === this.generation && !this.failed && this.sessionId !== null) {
        const { merged, rest } = mergeChunks(this.pending, MAX_APPEND_SAMPLES);
        this.pending = rest;
        this.pendingSamples -= merged.length;
        const seq = this.seq++;
        try {
          const reply = await this.deps.api.append(this.sessionId, seq, pcmToBase64(merged));
          if (generation !== this.generation) return;
          if (reply.partial) this.dispatch({ type: "partial", text: reply.partial });
          if (reply.limit) {
            this.dispatch({ type: "limit" });
            this.pending = [];
            this.pendingSamples = 0;
            void this.stop();
            return;
          }
        } catch (cause) {
          this.fail(generation, remoteError(cause));
          const id = this.sessionId;
          this.sessionId = null;
          if (id) void this.deps.api.cancel(id).catch(() => undefined);
          return;
        }
      }
    })().finally(() => {
      this.pumping = null;
    });
  }

  private onLimit(generation: number): void {
    if (generation !== this.generation || this.current.phase !== "recording") return;
    this.dispatch({ type: "limit" });
    void this.stop();
  }

  /** Ends the recording and produces the transcript, tidied when the settings say so. */
  async stop(): Promise<void> {
    const phase = this.current.phase;
    if (phase !== "recording" && phase !== "starting") return;
    const generation = this.generation;
    if (this.limitTimer !== null) this.deps.clearTimeout(this.limitTimer);
    this.limitTimer = null;
    this.dispatch({ type: "transcribing" });
    let raw = "";
    if (this.current.engine === "browser") {
      const recognizer = this.recognizer;
      this.recognizer = null;
      raw = recognizer ? await recognizer.stop() : "";
    } else {
      this.capture?.stop();
      this.capture = null;
      // Wait for the session (it may still be connecting) and for the audio queued behind the append in flight.
      while (generation === this.generation && !this.failed && this.sessionId === null && this.current.phase === "transcribing") {
        await new Promise((resolve) => this.deps.setTimeout(() => resolve(undefined), 50));
      }
      if (generation !== this.generation || this.failed) return;
      while (this.pumping || (this.pending.length > 0 && !this.failed)) {
        if (!this.pumping) this.pump(generation);
        await this.pumping;
      }
      const id = this.sessionId;
      if (generation !== this.generation || this.failed || id === null) return;
      try {
        raw = (await this.deps.api.stop(id)).text;
      } catch (cause) {
        this.fail(generation, remoteError(cause));
        return;
      } finally {
        if (this.sessionId === id) this.sessionId = null;
      }
    }
    if (generation !== this.generation || this.failed) return;
    raw = raw.trim();
    if (!raw) {
      this.fail(generation, { kind: "empty" });
      return;
    }
    if (this.settings?.cleanup === "auto") {
      await this.runCleanup(generation, raw);
      return;
    }
    this.dispatch({ type: "done", raw, cleaned: null, cleanupNote: null });
  }

  private async runCleanup(generation: number, raw: string): Promise<void> {
    this.dispatch({ type: "cleaning", raw });
    let cleaned: string | null = null;
    let note: string | null = null;
    try {
      const result = await this.deps.api.cleanup(raw, this.target, this.current.style);
      if (result.applied) cleaned = result.text;
      else note = result.reason ?? "rejected";
    } catch (cause) {
      note = toAppError(cause).message;
    }
    if (generation !== this.generation) return;
    this.dispatch({ type: "done", raw, cleaned, cleanupNote: note });
  }

  /** Tidies a finished transcript on request (the "ask" cleanup mode). */
  async cleanupNow(): Promise<void> {
    if (this.current.phase !== "done" || this.current.cleaned !== null) return;
    await this.runCleanup(this.generation, this.current.raw);
  }

  show(version: "raw" | "cleaned"): void {
    this.dispatch({ type: "show", version });
  }

  /** Stops everything and drops the result. */
  cancel(): void {
    const id = this.sessionId;
    this.generation += 1;
    this.sessionId = null;
    this.pending = [];
    this.pendingSamples = 0;
    this.release();
    if (id) void this.deps.api.cancel(id).catch(() => undefined);
    this.dispatch({ type: "reset" });
  }

  /** Clears a finished or failed state. */
  reset(): void {
    if (voiceActive(this.current.phase)) return;
    this.dispatch({ type: "reset" });
  }

  dispose(): void {
    this.cancel();
    this.listeners.clear();
  }
}
