// The voice input state machine shared by the AI composer and the terminal:
// idle -> starting -> recording -> transcribing -> (cleaning) -> done, or error from any active phase.
// Audio captured while the provider connects is kept and sent once the session exists, so the first words are not
// lost. One append is in flight at a time and captured audio is merged while it waits, so requests never reorder.

import { toAppError } from "../../ipc/commands";
import { messageText } from "../../ui/errorText";
import {
  createMicrophoneCapture,
  microphoneAvailable,
  pcmToBase64,
  VoiceCaptureError,
  VOICE_SAMPLE_RATE,
  type AudioCapture,
} from "./audioCapture";
import { browserSpeechAvailable, BrowserSpeechError, createBrowserRecognizer, type BrowserRecognizer } from "./browserSpeech";
import { playVoiceChime, type VoiceChime } from "./voiceSounds";
import { isRemoteProvider, voiceApi, voiceProfileNotChosen, type VoiceApi, type VoiceSettings, type VoiceStyle, type VoiceTarget } from "./voiceApi";

export type VoicePhase = "idle" | "starting" | "recording" | "transcribing" | "cleaning" | "done" | "error";

export type VoiceErrorKind =
  | "denied"
  | "insecure"
  | "unsupported"
  | "no-device"
  | "busy"
  | "not-configured"
  | "not-chosen"
  | "network"
  | "speech-service"
  | "empty"
  | "no-speech"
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
  /** The system service that receives the audio of the built-in engine, when it is not recognized on the device. */
  destination: string | null;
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
  /** Recording stopped by itself after a long silence. */
  silenceStopped: boolean;
  /** Seconds left before the length limit, set during the last minute of a recording. */
  remaining: number | null;
  /** Increases every time a recording reaches done, so a consumer acts once per result. */
  resultId: number;
}

export const INITIAL_VOICE_STATE: VoiceState = {
  phase: "idle",
  partial: "",
  level: 0,
  streaming: false,
  engine: null,
  destination: null,
  raw: "",
  cleaned: null,
  showing: "raw",
  style: "prompt",
  cleanupNote: null,
  error: null,
  limited: false,
  silenceStopped: false,
  remaining: null,
  resultId: 0,
};

export type VoiceAction =
  | { type: "start"; engine: "browser" | "remote"; style: VoiceStyle }
  | { type: "recording"; streaming: boolean }
  | { type: "streaming"; streaming: boolean }
  | { type: "level"; level: number }
  | { type: "partial"; text: string }
  | { type: "destination"; service: string | null }
  | { type: "limit" }
  | { type: "silence" }
  | { type: "countdown"; remaining: number }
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
    case "destination":
      return state.destination === action.service ? state : { ...state, destination: action.service };
    case "limit":
      return { ...state, limited: true };
    case "silence":
      return { ...state, silenceStopped: true };
    case "countdown":
      return state.phase === "recording" ? { ...state, remaining: action.remaining } : state;
    case "transcribing":
      return state.phase === "recording" || state.phase === "starting" ? { ...state, phase: "transcribing", level: 0, remaining: null } : state;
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
  /** Profiles arrived by sync, but none is in use on this device, so the settings fall back to the built-in engine. */
  profileNotChosen?: (target: VoiceTarget) => Promise<boolean>;
  setTimeout: (callback: () => void, ms: number) => unknown;
  clearTimeout: (handle: unknown) => void;
  /** Milliseconds clock for the recording-length countdown; Date.now when absent. */
  now?: () => number;
  /** Plays a start, stop or cancel tone when the settings turn sounds on. */
  chime?: (kind: VoiceChime) => void;
}

export const defaultVoiceDeps: VoiceDeps = {
  api: voiceApi,
  capture: createMicrophoneCapture,
  browser: createBrowserRecognizer,
  microphoneAvailable,
  browserSpeechAvailable,
  defaultLanguage: () => (typeof navigator !== "undefined" ? navigator.language : "zh-CN"),
  profileNotChosen: voiceProfileNotChosen,
  setTimeout: (callback, ms) => globalThis.setTimeout(callback, ms),
  clearTimeout: (handle) => globalThis.clearTimeout(handle as ReturnType<typeof globalThis.setTimeout>),
  now: () => Date.now(),
  chime: playVoiceChime,
};

/** The longest browser-engine recording when the user set no cap. */
export const BROWSER_RECORDING_MS = 5 * 60 * 1000;
/** The limit assumed for a remote recording until the backend reports the provider's own. */
const PROVISIONAL_REMOTE_MS = 10 * 60 * 1000;
/** The countdown shows during the last minute; it warns again in the last ten seconds. */
export const COUNTDOWN_MS = 60 * 1000;
/** Two seconds of audio, the backend's limit for one append. */
const MAX_APPEND_SAMPLES = 2 * VOICE_SAMPLE_RATE;
/** Audio kept while the provider connects: ten seconds. */
const MAX_EARLY_SAMPLES = 10 * VOICE_SAMPLE_RATE;
export const DEFAULT_SILENCE_THRESHOLD_DB = -50;
export const DEFAULT_SILENCE_AUTO_STOP_SECONDS = 6;

/** Root mean square level of 16-bit PCM in dBFS; digital silence is -Infinity. */
export function pcmDbfs(pcm: Int16Array): number {
  if (pcm.length === 0) return -Infinity;
  let sum = 0;
  for (let i = 0; i < pcm.length; i += 1) {
    const sample = pcm[i] / 0x8000;
    sum += sample * sample;
  }
  return 10 * Math.log10(sum / pcm.length);
}

function silenceThreshold(settings: VoiceSettings | null): number {
  const value = settings?.silenceThresholdDb;
  return typeof value === "number" && value < 0 ? value : DEFAULT_SILENCE_THRESHOLD_DB;
}

/** Seconds of silence that end a recording; 0 is off. A missing value (older settings) is the default. */
function silenceAutoStop(settings: VoiceSettings | null): number {
  const value = settings?.silenceAutoStopSeconds;
  return typeof value === "number" && value >= 0 ? value : DEFAULT_SILENCE_AUTO_STOP_SECONDS;
}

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
    case "speech-service":
    case "not-configured":
      return kind;
    case "no-speech":
      return "no-speech";
  }
  return "provider";
}

// voiceRemoteError reads a failed speech recognition call. The detail is the backend's message in the interface
// language where a catalog knows it; the panel shows it after its own "Speech recognition failed" label.
export function voiceRemoteError(cause: unknown): VoiceError {
  const error = toAppError(cause);
  const detail = messageText(error);
  if (error.code === "unsupported") return { kind: "not-configured", detail };
  return { kind: "provider", detail };
}

// The controller that holds the microphone, from its start() until its recording ends. There is one at a time in the
// whole app: a microphone button, the terminal menu, the shortcut and the settings test all go through start().
let recorder: VoiceController | null = null;

/** The controller that is recording or about to, if any. */
export function recordingVoice(): VoiceController | null {
  return recorder;
}

function holdRecorder(controller: VoiceController): void {
  if (recorder && recorder !== controller) void recorder.stop();
  recorder = controller;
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
  // Energy gate: whether any captured audio rose above the silence threshold, and the samples since it last did.
  private heard = false;
  private silentSamples = 0;
  // The browser engine reports no audio: its silence is measured as time since the transcript last changed.
  private browserSilenceTimer: unknown = null;
  // Recording length: when it began and how long it may run.
  private recordingStartedAt = 0;
  private limitMs = 0;
  // Recent terminal output or conversation captured at the start of the recording, when the settings allow it.
  private context = "";
  /** Supplies recent terminal output or conversation; read only when the settings turn context on. */
  contextSource: (() => string) | null = null;
  /** Cleanup style used in place of the target's setting. */
  styleOverride: VoiceStyle | null = null;
  /** Tidies at once when the setting is to ask first, for a result that is not put anywhere the user edits it. */
  cleanupWithoutAsking = false;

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

  private chime(kind: VoiceChime): void {
    if (this.settings?.sounds) this.deps.chime?.(kind);
  }

  private dispatch(action: VoiceAction): void {
    const next = voiceReducer(this.current, action);
    if (next === this.current) return;
    this.current = next;
    if (next.phase === "starting" || next.phase === "recording") holdRecorder(this);
    else if (recorder === this) recorder = null;
    for (const listener of this.listeners) listener(next);
  }

  private fail(generation: number, error: VoiceError): void {
    if (generation !== this.generation) return;
    this.release();
    this.failed = true;
    this.dispatch({ type: "error", error });
  }

  private clearTimers(): void {
    if (this.limitTimer !== null) this.deps.clearTimeout(this.limitTimer);
    this.limitTimer = null;
    if (this.browserSilenceTimer !== null) this.deps.clearTimeout(this.browserSilenceTimer);
    this.browserSilenceTimer = null;
  }

  private release(): void {
    this.clearTimers();
    this.capture?.stop();
    this.capture = null;
    this.recognizer?.abort();
    this.recognizer = null;
  }

  /** Starts a recording. Does nothing while this controller is active; ends the recording of another one. */
  async start(): Promise<void> {
    if (voiceActive(this.current.phase)) return;
    holdRecorder(this);
    const generation = ++this.generation;
    this.sessionId = null;
    this.seq = 0;
    this.pending = [];
    this.pendingSamples = 0;
    this.pumping = null;
    this.failed = false;
    this.heard = false;
    this.silentSamples = 0;
    let settings: VoiceSettings;
    try {
      settings = await this.deps.api.settings(this.target);
    } catch (cause) {
      // Cancelled meanwhile: starting now would leave a recording nobody ends.
      if (generation !== this.generation) return;
      this.dispatch({ type: "start", engine: "remote", style: "prompt" });
      this.fail(generation, voiceRemoteError(cause));
      return;
    }
    if (generation !== this.generation) return;
    this.settings = settings;
    this.context = "";
    if (settings.useContext && this.contextSource) {
      try {
        this.context = this.contextSource();
      } catch {
        this.context = "";
      }
    }
    const style = this.styleOverride ?? styleFor(this.target, settings);
    if (!isRemoteProvider(settings.provider)) {
      // Falling back in silence would send the speech to another service than the one the user set up.
      let refused: VoiceError | null = null;
      try {
        if (await this.deps.profileNotChosen?.(this.target)) refused = { kind: "not-chosen" };
      } catch (cause) {
        refused = voiceRemoteError(cause);
      }
      if (generation !== this.generation) return;
      this.dispatch({ type: "start", engine: "browser", style });
      if (refused) {
        this.fail(generation, refused);
        return;
      }
      if (!this.deps.browserSpeechAvailable()) {
        this.fail(generation, { kind: "not-configured" });
        return;
      }
      await this.startBrowser(generation, settings);
      return;
    }
    this.dispatch({ type: "start", engine: "remote", style });
    if (!this.deps.microphoneAvailable()) {
      this.fail(generation, { kind: typeof window !== "undefined" && window.isSecureContext === false ? "insecure" : "unsupported" });
      return;
    }
    await this.startRemote(generation);
  }

  private async startBrowser(generation: number, settings: VoiceSettings): Promise<void> {
    const recognizer = this.deps.browser();
    this.recognizer = recognizer;
    try {
      if (recognizer.prepare) {
        await recognizer.prepare();
        // Canceled or finished while the permission prompt was open.
        if (generation !== this.generation || this.current.phase !== "starting") return;
      }
      recognizer.start(
        settings.language || this.deps.defaultLanguage(),
        (text) => {
          if (generation !== this.generation) return;
          if (text.trim()) this.heard = true;
          this.dispatch({ type: "partial", text });
          this.armBrowserSilence(generation);
        },
        (error) => this.fail(generation, { kind: captureKind(error.kind), detail: error.detail }),
        {
          onEnd: () => {
            if (generation === this.generation && this.current.phase === "recording") void this.stop();
          },
          onDestination: (service) => {
            if (generation === this.generation) this.dispatch({ type: "destination", service });
          },
        },
      );
    } catch (cause) {
      this.fail(generation, cause instanceof BrowserSpeechError ? { kind: captureKind(cause.kind), detail: cause.detail } : { kind: "provider" });
      return;
    }
    this.dispatch({ type: "recording", streaming: true });
    this.chime("start");
    const cap = settings.maxRecordingSeconds ?? 0;
    this.beginLimit(generation, cap > 0 ? cap * 1000 : BROWSER_RECORDING_MS);
    this.armBrowserSilence(generation);
  }

  private armBrowserSilence(generation: number): void {
    if (this.browserSilenceTimer !== null) this.deps.clearTimeout(this.browserSilenceTimer);
    this.browserSilenceTimer = null;
    const seconds = silenceAutoStop(this.settings);
    if (seconds <= 0 || this.current.phase !== "recording") return;
    this.browserSilenceTimer = this.deps.setTimeout(() => this.onSilence(generation), seconds * 1000);
  }

  private onSilence(generation: number): void {
    if (generation !== this.generation || this.current.phase !== "recording") return;
    this.dispatch({ type: "silence" });
    void this.stop();
  }

  private async startRemote(generation: number): Promise<void> {
    const capture = this.deps.capture();
    this.capture = capture;
    const session = this.deps.api.start(this.context ? { target: this.target, context: this.context } : { target: this.target }).then(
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
      this.chime("start");
      const cap = this.settings?.maxRecordingSeconds ?? 0;
      this.beginLimit(generation, cap > 0 ? Math.min(cap * 1000, PROVISIONAL_REMOTE_MS) : PROVISIONAL_REMOTE_MS);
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
      this.fail(generation, voiceRemoteError(result.cause));
      return;
    }
    this.sessionId = result.started.sessionId;
    this.dispatch({ type: "streaming", streaming: result.started.streaming });
    // The backend knows the provider's limit; recording time already spent counts against it.
    if (result.started.maxSeconds > 0 && this.current.phase === "recording") {
      this.limitMs = result.started.maxSeconds * 1000;
      this.scheduleLimit(generation);
    }
    this.pump(generation);
  }

  private onChunk(generation: number, pcm: Int16Array): void {
    if (generation !== this.generation || this.failed || pcm.length === 0) return;
    this.gate(generation, pcm);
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

  /** Tracks whether sound was heard, and stops after the configured stretch of silence, counted in audio time. */
  private gate(generation: number, pcm: Int16Array): void {
    if (pcmDbfs(pcm) > silenceThreshold(this.settings)) {
      this.heard = true;
      this.silentSamples = 0;
      return;
    }
    this.silentSamples += pcm.length;
    const seconds = silenceAutoStop(this.settings);
    if (seconds > 0 && this.silentSamples >= seconds * VOICE_SAMPLE_RATE) this.onSilence(generation);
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
          this.fail(generation, voiceRemoteError(cause));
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

  private now(): number {
    return (this.deps.now ?? Date.now)();
  }

  private beginLimit(generation: number, limitMs: number): void {
    this.recordingStartedAt = this.now();
    this.limitMs = limitMs;
    this.scheduleLimit(generation);
  }

  /** Waits until the last minute, then counts down each second and stops the recording at the limit. */
  private scheduleLimit(generation: number): void {
    if (this.limitTimer !== null) this.deps.clearTimeout(this.limitTimer);
    this.limitTimer = null;
    const left = this.limitMs - (this.now() - this.recordingStartedAt);
    if (left > COUNTDOWN_MS) {
      this.limitTimer = this.deps.setTimeout(() => this.tickLimit(generation), left - COUNTDOWN_MS);
      return;
    }
    this.tickLimit(generation);
  }

  private tickLimit(generation: number): void {
    this.limitTimer = null;
    if (generation !== this.generation || this.current.phase !== "recording") return;
    const left = this.limitMs - (this.now() - this.recordingStartedAt);
    if (left <= 0) {
      this.onLimit(generation);
      return;
    }
    this.dispatch({ type: "countdown", remaining: Math.ceil(left / 1000) });
    this.limitTimer = this.deps.setTimeout(() => this.tickLimit(generation), Math.min(1000, left));
  }

  private onLimit(generation: number): void {
    if (generation !== this.generation || this.current.phase !== "recording") return;
    this.dispatch({ type: "limit" });
    void this.stop();
  }

  /** Ends the recording and produces the transcript, tidied when the settings say so. */
  async stop(): Promise<void> {
    const phase = this.current.phase;
    if (phase !== "recording" && phase !== "starting") {
      // Still reading the settings: nothing was recorded, so there is nothing to recognize.
      if (recorder === this) this.cancel();
      return;
    }
    const generation = this.generation;
    this.clearTimers();
    if (phase === "recording") this.chime("stop");
    this.dispatch({ type: "transcribing" });
    let raw = "";
    if (this.current.engine === "browser") {
      const recognizer = this.recognizer;
      this.recognizer = null;
      raw = recognizer ? await recognizer.stop() : "";
      // The browser's transcript never passes through a backend session, so the corrections are applied here.
      if (raw.trim() && (this.settings?.corrections?.length ?? 0) > 0) {
        raw = await this.deps.api.finalize(raw).then(
          (result) => result.text,
          () => raw,
        );
      }
    } else {
      this.capture?.stop();
      this.capture = null;
      if (!this.heard) {
        // Nothing rose above the silence threshold: sending it would only invite a made-up transcript.
        this.discardSilent(generation);
        return;
      }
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
        this.fail(generation, voiceRemoteError(cause));
        return;
      } finally {
        if (this.sessionId === id) this.sessionId = null;
      }
    }
    if (generation !== this.generation || this.failed) return;
    raw = raw.trim();
    if (!raw) {
      this.fail(generation, { kind: this.current.engine === "browser" && !this.heard ? "no-speech" : "empty" });
      return;
    }
    if (this.settings?.cleanup === "auto" || (this.cleanupWithoutAsking && this.settings?.cleanup === "ask")) {
      await this.runCleanup(generation, raw);
      return;
    }
    this.dispatch({ type: "done", raw, cleaned: null, cleanupNote: null });
  }

  private discardSilent(generation: number): void {
    const id = this.sessionId;
    this.sessionId = null;
    this.pending = [];
    this.pendingSamples = 0;
    this.fail(generation, { kind: "no-speech" });
    if (id) void this.deps.api.cancel(id).catch(() => undefined);
    // A session still connecting is cancelled when it arrives, because the recording has failed.
  }

  private async runCleanup(generation: number, raw: string): Promise<void> {
    this.dispatch({ type: "cleaning", raw });
    let cleaned: string | null = null;
    let note: string | null = null;
    try {
      const result = this.context
        ? await this.deps.api.cleanup(raw, this.target, this.current.style, this.context)
        : await this.deps.api.cleanup(raw, this.target, this.current.style);
      if (result.applied) cleaned = result.text;
      else note = result.reason ?? "rejected";
      // The model failed or was rejected and the rule-based cleanup stood in.
      if (result.rules) note = "rules";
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
    if (voiceActive(this.current.phase)) this.chime("cancel");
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
