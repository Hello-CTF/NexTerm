// Microphone capture as 16 kHz mono 16-bit PCM, the one format the backend accepts. A ScriptProcessorNode is used
// rather than an AudioWorklet: it runs in every webview the app ships in (WebKitGTK, WKWebView, WebView2, Android
// WebView) and needs no worklet module, which the browser-mode content security policy would have to allow.

export const VOICE_SAMPLE_RATE = 16000;

export interface AudioCapture {
  /** Asks for the microphone and starts delivering audio. Rejects with a VoiceCaptureError. */
  start(onChunk: (pcm: Int16Array) => void, onLevel: (level: number) => void): Promise<void>;
  /** Releases the microphone. Safe to call more than once. */
  stop(): void;
}

export type VoiceCaptureErrorKind = "unsupported" | "insecure" | "denied" | "no-device" | "busy" | "failed";

export class VoiceCaptureError extends Error {
  constructor(
    readonly kind: VoiceCaptureErrorKind,
    message: string,
  ) {
    super(message);
    this.name = "VoiceCaptureError";
  }
}

export function captureErrorKind(error: unknown): VoiceCaptureErrorKind {
  const name = error && typeof error === "object" && "name" in error ? String((error as { name: unknown }).name) : "";
  switch (name) {
    case "NotAllowedError":
    case "PermissionDeniedError":
    case "SecurityError":
      return "denied";
    case "NotFoundError":
    case "DevicesNotFoundError":
    case "OverconstrainedError":
      return "no-device";
    case "NotReadableError":
    case "TrackStartError":
    case "AbortError":
      return "busy";
  }
  return "failed";
}

/** Converts float samples at sourceRate to 16 kHz signed 16-bit, averaging the samples each output sample covers. */
export function downsampleToPcm16(input: Float32Array, sourceRate: number): Int16Array {
  const ratio = sourceRate / VOICE_SAMPLE_RATE;
  const length = Math.floor(input.length / ratio);
  const out = new Int16Array(length);
  for (let i = 0; i < length; i += 1) {
    let sample: number;
    if (ratio <= 1) {
      // A device slower than 16 kHz: repeat samples, which keeps the duration right.
      sample = input[Math.min(input.length - 1, Math.floor(i * ratio))];
    } else {
      const start = Math.floor(i * ratio);
      const end = Math.min(input.length, Math.floor((i + 1) * ratio));
      let sum = 0;
      for (let j = start; j < end; j += 1) sum += input[j];
      sample = end > start ? sum / (end - start) : 0;
    }
    const clamped = Math.max(-1, Math.min(1, sample));
    out[i] = clamped < 0 ? Math.round(clamped * 0x8000) : Math.round(clamped * 0x7fff);
  }
  return out;
}

/** Root mean square of a block, scaled to 0..1 for a level meter. */
export function levelOf(input: Float32Array): number {
  if (input.length === 0) return 0;
  let sum = 0;
  for (let i = 0; i < input.length; i += 1) sum += input[i] * input[i];
  return Math.min(1, Math.sqrt(sum / input.length) * 4);
}

type AudioContextConstructor = new (options?: AudioContextOptions) => AudioContext;

function audioContextConstructor(): AudioContextConstructor | null {
  const scope = globalThis as unknown as { AudioContext?: AudioContextConstructor; webkitAudioContext?: AudioContextConstructor };
  return scope.AudioContext ?? scope.webkitAudioContext ?? null;
}

export function microphoneAvailable(): boolean {
  return typeof navigator !== "undefined" && !!navigator.mediaDevices?.getUserMedia && audioContextConstructor() !== null;
}

export function createMicrophoneCapture(): AudioCapture {
  let stream: MediaStream | null = null;
  let context: AudioContext | null = null;
  let processor: ScriptProcessorNode | null = null;
  let source: MediaStreamAudioSourceNode | null = null;
  let stopped = false;

  const release = () => {
    processor?.disconnect();
    source?.disconnect();
    if (processor) processor.onaudioprocess = null;
    stream?.getTracks().forEach((track) => track.stop());
    void context?.close().catch(() => undefined);
    processor = null;
    source = null;
    stream = null;
    context = null;
  };

  return {
    async start(onChunk, onLevel) {
      if (typeof window !== "undefined" && window.isSecureContext === false) {
        throw new VoiceCaptureError("insecure", "insecure context");
      }
      const Context = audioContextConstructor();
      if (!navigator.mediaDevices?.getUserMedia || !Context) {
        throw new VoiceCaptureError("unsupported", "getUserMedia unavailable");
      }
      try {
        stream = await navigator.mediaDevices.getUserMedia({
          audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true },
        });
      } catch (error) {
        throw new VoiceCaptureError(captureErrorKind(error), error instanceof Error ? error.message : String(error));
      }
      if (stopped) {
        release();
        return;
      }
      try {
        // Asking for 16 kHz lets the browser resample; WebKit ignores the hint and runs at the device rate.
        try {
          context = new Context({ sampleRate: VOICE_SAMPLE_RATE });
        } catch {
          context = new Context();
        }
        if (context.state === "suspended") await context.resume();
        source = context.createMediaStreamSource(stream);
        processor = context.createScriptProcessor(4096, 1, 1);
        const rate = context.sampleRate;
        processor.onaudioprocess = (event) => {
          const input = event.inputBuffer.getChannelData(0);
          onLevel(levelOf(input));
          onChunk(downsampleToPcm16(input, rate));
        };
        source.connect(processor);
        // A processor only runs while connected to the destination; it writes silence there.
        processor.connect(context.destination);
      } catch (error) {
        release();
        throw new VoiceCaptureError("failed", error instanceof Error ? error.message : String(error));
      }
    },
    stop() {
      stopped = true;
      release();
    },
  };
}

/** Base64 of little-endian PCM bytes. */
export function pcmToBase64(pcm: Int16Array): string {
  const bytes = new Uint8Array(pcm.length * 2);
  const view = new DataView(bytes.buffer);
  for (let i = 0; i < pcm.length; i += 1) view.setInt16(i * 2, pcm[i], true);
  let binary = "";
  const step = 0x8000;
  for (let i = 0; i < bytes.length; i += step) {
    binary += String.fromCharCode(...bytes.subarray(i, i + step));
  }
  return btoa(binary);
}
