import type { VoiceCaptureErrorKind } from "./audioCapture";

// What the voice session needs from a recognizer that records by itself: the Web Speech API (browserSpeech.ts) or the
// speech recognition of Android (androidSpeech.ts).

export class BrowserSpeechError extends Error {
  constructor(
    readonly kind: VoiceCaptureErrorKind | "network" | "no-speech" | "speech-service" | "not-configured",
    /** User-facing text that says more than the kind. */
    readonly detail?: string,
  ) {
    super(kind);
    this.name = "BrowserSpeechError";
  }
}

export interface RecognizerHooks {
  /** The engine ended the recording by itself; what was heard so far can still be read with stop(). */
  onEnd?: () => void;
  /** Names the service that receives the audio, or null while recognition stays on the device. */
  onDestination?: (service: string | null) => void;
}

export interface BrowserRecognizer {
  /** Asks for whatever the engine needs before the recording counts as started; rejects with a BrowserSpeechError. */
  prepare?: () => Promise<void>;
  start(language: string, onPartial: (text: string) => void, onError: (error: BrowserSpeechError) => void, hooks?: RecognizerHooks): void;
  /** Stops listening and resolves with the transcript. */
  stop(): Promise<string>;
  abort(): void;
}
