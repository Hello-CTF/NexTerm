// The browser's own speech recognition (Web Speech API). It needs no key, but it exists only in some engines
// (Chrome, Edge, Safari, and WebKit webviews such as the macOS app), and the browser vendor decides where the audio
// is processed: Chrome sends it to Google, WebKit uses Apple's speech recognition.

import type { VoiceCaptureErrorKind } from "./audioCapture";

interface SpeechAlternative {
  transcript: string;
}
interface SpeechResult {
  readonly isFinal: boolean;
  readonly length: number;
  [index: number]: SpeechAlternative;
}
interface SpeechResultEvent {
  readonly resultIndex: number;
  readonly results: { readonly length: number; [index: number]: SpeechResult };
}
interface SpeechErrorEvent {
  readonly error: string;
}
interface SpeechRecognitionLike {
  lang: string;
  continuous: boolean;
  interimResults: boolean;
  onresult: ((event: SpeechResultEvent) => void) | null;
  onerror: ((event: SpeechErrorEvent) => void) | null;
  onend: (() => void) | null;
  start(): void;
  stop(): void;
  abort(): void;
}
type SpeechRecognitionConstructor = new () => SpeechRecognitionLike;

function recognitionConstructor(): SpeechRecognitionConstructor | null {
  const scope = globalThis as unknown as { SpeechRecognition?: SpeechRecognitionConstructor; webkitSpeechRecognition?: SpeechRecognitionConstructor };
  return scope.SpeechRecognition ?? scope.webkitSpeechRecognition ?? null;
}

export function browserSpeechAvailable(): boolean {
  return recognitionConstructor() !== null;
}

export class BrowserSpeechError extends Error {
  constructor(readonly kind: VoiceCaptureErrorKind | "network" | "no-speech" | "speech-service") {
    super(kind);
    this.name = "BrowserSpeechError";
  }
}

export interface BrowserRecognizer {
  start(language: string, onPartial: (text: string) => void, onError: (error: BrowserSpeechError) => void): void;
  /** Stops listening and resolves with the transcript. */
  stop(): Promise<string>;
  abort(): void;
}

function speechErrorKind(code: string): BrowserSpeechError["kind"] {
  switch (code) {
    case "not-allowed":
      return "denied";
    // The engine refuses its recognition service itself: WebKit reports it when the app may not use Apple's speech
    // recognition, Chrome when the service is disabled. Microphone settings do not fix it.
    case "service-not-allowed":
      return "speech-service";
    case "audio-capture":
      return "no-device";
    case "network":
      return "network";
    case "no-speech":
      return "no-speech";
  }
  return "failed";
}

export function createBrowserRecognizer(): BrowserRecognizer {
  const Constructor = recognitionConstructor();
  let recognition: SpeechRecognitionLike | null = null;
  let finals: string[] = [];
  let interim = "";
  let ended: Promise<void> = Promise.resolve();
  // finals is indexed by result position and may be sparse.
  const text = () => [...finals, interim].map((part) => (part ?? "").trim()).filter(Boolean).join(" ");

  return {
    start(language, onPartial, onError) {
      if (!Constructor) throw new BrowserSpeechError("unsupported");
      finals = [];
      interim = "";
      const current = new Constructor();
      recognition = current;
      current.lang = language;
      current.continuous = true;
      current.interimResults = true;
      current.onresult = (event) => {
        interim = "";
        for (let i = event.resultIndex; i < event.results.length; i += 1) {
          const result = event.results[i];
          const transcript = result[0]?.transcript ?? "";
          if (result.isFinal) finals[i] = transcript;
          else interim += transcript;
        }
        onPartial(text());
      };
      current.onerror = (event) => {
        const kind = speechErrorKind(event.error);
        // Silence is not a failure: the transcript is simply empty.
        if (kind !== "no-speech") onError(new BrowserSpeechError(kind));
      };
      ended = new Promise<void>((resolve) => {
        current.onend = () => resolve();
      });
      current.start();
    },
    async stop() {
      if (!recognition) return "";
      recognition.stop();
      // Some engines never fire end after an error; do not wait forever.
      await Promise.race([ended, new Promise<void>((resolve) => setTimeout(resolve, 3000))]);
      recognition = null;
      return text();
    },
    abort() {
      recognition?.abort();
      recognition = null;
    },
  };
}
