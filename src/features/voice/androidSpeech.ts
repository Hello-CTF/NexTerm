// The speech recognition of Android, reached through the app shell (build/android WailsSpeech.java): its WebView has no
// Web Speech API. The system recognizer handles one utterance at a time, so a recording is a chain of them, and this
// file decides when the chain goes on, falls back or fails.

import { listenWailsEvent } from "../../ipc/wails";
import { t } from "../../i18n";
import { BrowserSpeechError, type BrowserRecognizer, type RecognizerHooks } from "./speechEngine";

export interface AndroidSpeechStatus {
  /** The device has a recognition service that may use the network. */
  available: boolean;
  /** The device can recognize without sending audio anywhere (Android 12 and later, for installed languages). */
  onDevice: boolean;
  /** Name of the recognition service, "" when the system does not tell. */
  service: string;
}

export interface AndroidSpeechHost {
  speechStatus: () => Promise<AndroidSpeechStatus | null>;
  /** True when the microphone may be used; otherwise the answer follows as a "permission" event of the session. */
  requestSpeechPermission: (session: string) => Promise<boolean>;
  startSpeech: (session: string, language: string, onDevice: boolean) => Promise<boolean>;
  stopSpeech: (session: string) => Promise<unknown>;
  cancelSpeech: () => Promise<unknown>;
}

export const ANDROID_SPEECH_EVENT = "common:speech";

interface SpeechEvent {
  session?: string;
  type?: "permission" | "partial" | "result" | "error" | "interrupted";
  text?: string;
  granted?: boolean;
  /** A SpeechRecognizer.ERROR_* value. */
  code?: number;
}

const ERROR_NETWORK_TIMEOUT = 1;
const ERROR_NETWORK = 2;
const ERROR_AUDIO = 3;
const ERROR_SPEECH_TIMEOUT = 6;
const ERROR_NO_MATCH = 7;
const ERROR_RECOGNIZER_BUSY = 8;
const ERROR_INSUFFICIENT_PERMISSIONS = 9;
const ERROR_LANGUAGE_NOT_SUPPORTED = 12;
const ERROR_LANGUAGE_UNAVAILABLE = 13;

const BUSY_RETRIES = 3;
const BUSY_RETRY_MS = 300;
// A recognizer that ends at once again and again would otherwise be restarted forever.
const QUICK_END_MS = 500;
const MAX_QUICK_ENDS = 5;
const STOP_TIMEOUT_MS = 3000;

/** The Android shell's recognizer, or null anywhere else. */
export function androidSpeechHost(): AndroidSpeechHost | null {
  if (typeof window === "undefined") return null;
  const host = (window as unknown as { wails?: Partial<AndroidSpeechHost> }).wails;
  return typeof host?.startSpeech === "function" ? (host as AndroidSpeechHost) : null;
}

export function speechServiceName(service: string): string {
  return service || t("the speech recognition service of the system");
}

export function missingSpeechServiceText(): string {
  return t("This device has no speech recognition service. Install or enable one, for example Speech Services by Google, or choose another recognition service in Settings.");
}

const DEFAULT_REGIONS: Record<string, string> = { zh: "zh-CN", en: "en-US", yue: "yue-Hant-HK", ja: "ja-JP", ko: "ko-KR" };

/** The recognizer wants a region: the one the user reads the language in, else the most common one. */
export function speechLocale(language: string, preferred: readonly string[] = navigator.languages ?? []): string {
  if (language.includes("-")) return language;
  return preferred.find((tag) => tag.toLowerCase().startsWith(`${language.toLowerCase()}-`)) ?? DEFAULT_REGIONS[language] ?? language;
}

function speechError(code: number | undefined): BrowserSpeechError {
  switch (code) {
    case ERROR_NETWORK_TIMEOUT:
    case ERROR_NETWORK:
      return new BrowserSpeechError("network", t("The system's speech recognition cannot reach the network. Check the connection, or choose another recognition service in Settings."));
    case ERROR_AUDIO:
    case ERROR_RECOGNIZER_BUSY:
      return new BrowserSpeechError("busy");
    case ERROR_INSUFFICIENT_PERMISSIONS:
      return new BrowserSpeechError("denied");
    case ERROR_LANGUAGE_NOT_SUPPORTED:
    case ERROR_LANGUAGE_UNAVAILABLE:
      return new BrowserSpeechError("speech-service", t("The system's speech recognition does not have this language. Install it in the system's speech settings, or choose another language or recognition service in Settings."));
  }
  return new BrowserSpeechError("speech-service", t("The system's speech recognition failed (code {code}). Try again, or choose another recognition service in Settings.", { code: code ?? 0 }));
}

let sessions = 0;

export function createAndroidRecognizer(host: AndroidSpeechHost): BrowserRecognizer {
  sessions += 1;
  const run = `s${sessions}`;
  let status: AndroidSpeechStatus | null = null;
  let segment = 0;
  let segmentStartedAt = 0;
  let onDevice = false;
  let language = "";
  const finals: string[] = [];
  let interim = "";
  let quickEnds = 0;
  let busy = 0;
  let listening = false;
  let stopping = false;
  let closed = false;
  let retry: ReturnType<typeof setTimeout> | null = null;
  let off: (() => void) | null = null;
  let subscribed: Promise<void> | null = null;
  let answerPermission: ((granted: boolean) => void) | null = null;
  let finished: (() => void) | null = null;
  let partial: (text: string) => void = () => {};
  let report: (error: BrowserSpeechError) => void = () => {};
  let hooks: RecognizerHooks = {};

  const text = () => [...finals, interim].map((part) => part.trim()).filter(Boolean).join(" ");
  const session = () => `${run}-${segment}`;

  const close = () => {
    if (closed) return;
    closed = true;
    listening = false;
    if (retry !== null) clearTimeout(retry);
    off?.();
    off = null;
    // Frees the microphone and the recognizer.
    void host.cancelSpeech().catch(() => undefined);
    answerPermission?.(false);
    finished?.();
  };
  const fail = (error: BrowserSpeechError) => {
    if (closed) return;
    close();
    report(error);
  };

  const listen = async () => {
    subscribed ??= listenWailsEvent<SpeechEvent>(ANDROID_SPEECH_EVENT, onEvent).then((unlisten) => {
      if (closed) unlisten();
      else off = unlisten;
    });
    await subscribed;
  };

  const next = (delay = 0) => {
    listening = false;
    if (closed) return;
    if (stopping) {
      finished?.();
      return;
    }
    if (delay > 0) retry = setTimeout(() => void begin(), delay);
    else void begin();
  };

  const begin = async () => {
    retry = null;
    segment += 1;
    interim = "";
    segmentStartedAt = Date.now();
    listening = true;
    hooks.onDestination?.(onDevice ? null : speechServiceName(status?.service ?? ""));
    const started = await host.startSpeech(session(), speechLocale(language), onDevice).catch(() => false);
    if (!started) fail(speechError(undefined));
  };

  function onEvent(event: SpeechEvent) {
    if (closed || !event || typeof event !== "object") return;
    if (event.type === "permission" && event.session === run) {
      answerPermission?.(event.granted === true);
      return;
    }
    if (event.session !== session() || !listening) return;
    switch (event.type) {
      case "partial":
        // An empty update carries nothing and would drop what is already on screen.
        if (!event.text) return;
        interim = event.text;
        partial(text());
        return;
      case "result":
        if (event.text) interim = event.text;
        ended();
        return;
      case "error":
        onFailure(event.code);
        return;
      case "interrupted":
        keepInterim();
        listening = false;
        finished?.();
        if (!stopping) hooks.onEnd?.();
    }
  }

  const keepInterim = () => {
    if (!interim.trim()) return false;
    finals.push(interim);
    interim = "";
    return true;
  };

  // One utterance is complete, or a pause ended it without words.
  const ended = () => {
    const heard = keepInterim();
    if (heard) {
      busy = 0;
      partial(text());
    }
    quickEnds = !heard && Date.now() - segmentStartedAt < QUICK_END_MS ? quickEnds + 1 : 0;
    if (quickEnds >= MAX_QUICK_ENDS && !stopping) fail(speechError(undefined));
    else next();
  };

  const onFailure = (code: number | undefined) => {
    if (code === ERROR_NO_MATCH || code === ERROR_SPEECH_TIMEOUT) {
      ended();
      return;
    }
    if (stopping) {
      keepInterim();
      if (text()) next();
      else fail(speechError(code));
      return;
    }
    if ((code === ERROR_LANGUAGE_NOT_SUPPORTED || code === ERROR_LANGUAGE_UNAVAILABLE) && onDevice && status?.available) {
      // The language is not installed on the device; onDestination tells the user where the audio goes instead.
      onDevice = false;
      next();
      return;
    }
    if (code === ERROR_RECOGNIZER_BUSY && busy < BUSY_RETRIES) {
      busy += 1;
      next(BUSY_RETRY_MS);
      return;
    }
    fail(speechError(code));
  };

  return {
    async prepare() {
      status = await host.speechStatus();
      if (!status || (!status.available && !status.onDevice)) {
        close();
        throw new BrowserSpeechError("not-configured", missingSpeechServiceText());
      }
      onDevice = status.onDevice;
      await listen();
      const answer = new Promise<boolean>((resolve) => {
        answerPermission = resolve;
      });
      const granted = closed || (await host.requestSpeechPermission(run)) || (await answer);
      answerPermission = null;
      if (!granted && !closed) {
        close();
        throw new BrowserSpeechError("denied");
      }
    },
    start(chosen, onPartial, onError, chosenHooks = {}) {
      language = chosen;
      partial = onPartial;
      report = onError;
      hooks = chosenHooks;
      void listen().then(() => {
        if (!closed && !stopping) void begin();
      });
    },
    async stop() {
      if (closed) return text();
      stopping = true;
      if (retry !== null) clearTimeout(retry);
      if (listening) {
        const end = new Promise<void>((resolve) => {
          finished = resolve;
        });
        void host.stopSpeech(session()).catch(() => finished?.());
        let timer: ReturnType<typeof setTimeout> | undefined;
        await Promise.race([end, new Promise<void>((resolve) => (timer = setTimeout(resolve, STOP_TIMEOUT_MS)))]);
        clearTimeout(timer);
      }
      const heard = text();
      close();
      return heard;
    },
    abort: close,
  };
}
