import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const call = vi.hoisted(() => vi.fn());
vi.mock("../../../ipc/commands", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../ipc/commands")>()),
  call,
}));

import {
  captureErrorKind,
  createMicrophoneCapture,
  microphoneAvailable,
  VoiceCaptureError,
} from "../../../features/voice/audioCapture";
import { browserSpeechAvailable, BrowserSpeechError, createBrowserRecognizer } from "../../../features/voice/browserSpeech";
import { emptyVoiceProfile, isRemoteProvider, voiceApi, voiceConfigApi, type VoiceSettings } from "../../../features/voice/voiceApi";

const scope = globalThis as Record<string, unknown>;

describe("voiceApi", () => {
  beforeEach(() => call.mockReset().mockResolvedValue({}));

  it("maps each method to its IPC command and arguments", async () => {
    await voiceApi.settings();
    await voiceApi.settings("terminal");
    await voiceApi.start();
    await voiceApi.start({ target: "chat", language: "zh" });
    await voiceApi.append("s1", 3, "AAA=");
    await voiceApi.stop("s1");
    await voiceApi.finalize("t");
    await voiceApi.finalize("t", { provider: "browser" } as VoiceSettings);
    await voiceApi.cancel("s1");
    await voiceApi.cleanup("hi", "chat");
    await voiceApi.cleanup("ls", "terminal", "command");
    expect(call.mock.calls).toEqual([
      ["voice_settings_get", {}],
      ["voice_settings_get", { target: "terminal" }],
      ["voice_start", {}],
      ["voice_start", { target: "chat", language: "zh" }],
      ["voice_append", { sessionId: "s1", seq: 3, audio: "AAA=" }],
      ["voice_stop", { sessionId: "s1" }],
      ["voice_finalize", { text: "t" }],
      ["voice_finalize", { text: "t", test: { provider: "browser" } }],
      ["voice_cancel", { sessionId: "s1" }],
      ["voice_cleanup", { text: "hi", target: "chat" }],
      ["voice_cleanup", { text: "ls", target: "terminal", style: "command" }],
    ]);
  });

  it("tells remote services from the browser engine", () => {
    expect(["openai", "dashscope", "volcengine"].every(isRemoteProvider)).toBe(true);
    expect(isRemoteProvider("browser")).toBe(false);
    expect(isRemoteProvider("")).toBe(false);
  });

  it("maps the settings card calls to their IPC commands", async () => {
    const profile = { ...emptyVoiceProfile(), id: "p1", provider: "deepgram" };
    const preferences = { hotwords: [], corrections: [], cleanup: "ask", cleanupProfileId: "", chatStyle: "prompt", terminalStyle: "prompt", terminalEnter: false, useContext: false, retryAttempts: 3 };
    const device = { defaultProfileId: "p1", chatProfileId: "", terminalProfileId: "", silenceThresholdDb: -50, silenceAutoStopSeconds: 6, maxRecordingSeconds: 0, endSilenceMs: 800, sounds: false };
    await voiceConfigApi.get();
    await voiceConfigApi.saveProfile(profile);
    await voiceConfigApi.saveProfile(profile, "tok");
    await voiceConfigApi.deleteProfile("p1");
    await voiceConfigApi.saveOptions(preferences, device);
    expect(call.mock.calls).toEqual([
      ["voice_config_get", {}],
      ["voice_profile_save", { profile }],
      ["voice_profile_save", { profile, verifyToken: "tok" }],
      ["voice_profile_delete", { id: "p1" }],
      ["voice_options_set", { preferences, device }],
    ]);
  });
});

type Handler<T> = ((event: T) => void) | null;
class FakeRecognition {
  static last: FakeRecognition | null = null;
  lang = "";
  continuous = false;
  interimResults = false;
  onresult: Handler<unknown> = null;
  onerror: Handler<{ error: string }> = null;
  onend: (() => void) | null = null;
  started = 0;
  stopped = 0;
  aborted = 0;
  endOnStop = true;
  constructor() {
    FakeRecognition.last = this;
  }
  start() {
    this.started += 1;
  }
  stop() {
    this.stopped += 1;
    if (this.endOnStop) this.onend?.();
  }
  abort() {
    this.aborted += 1;
  }
  emit(resultIndex: number, results: [string, boolean][]) {
    const list = results.map(([transcript, isFinal]) => Object.assign([{ transcript }], { isFinal }));
    this.onresult?.({ resultIndex, results: list });
  }
}

describe("browser speech engine", () => {
  afterEach(() => {
    delete scope.SpeechRecognition;
    delete scope.webkitSpeechRecognition;
    vi.useRealTimers();
  });

  it("is unavailable without SpeechRecognition and refuses to start", () => {
    expect(browserSpeechAvailable()).toBe(false);
    const recognizer = createBrowserRecognizer();
    expect(() => recognizer.start("en", vi.fn(), vi.fn())).toThrow(BrowserSpeechError);
  });

  it("streams interim text and returns the final transcript", async () => {
    scope.webkitSpeechRecognition = FakeRecognition;
    expect(browserSpeechAvailable()).toBe(true);
    const recognizer = createBrowserRecognizer();
    const partials: string[] = [];
    recognizer.start("zh-CN", (text) => partials.push(text), vi.fn());
    const engine = FakeRecognition.last!;
    expect(engine).toMatchObject({ lang: "zh-CN", continuous: true, interimResults: true, started: 1 });
    engine.emit(0, [["hello", false]]);
    engine.emit(0, [["hello there", true], ["how", false]]);
    engine.emit(1, [["hello there", true], ["how are you", true]]);
    expect(partials).toEqual(["hello", "hello there how", "hello there how are you"]);
    await expect(recognizer.stop()).resolves.toBe("hello there how are you");
    expect(engine.stopped).toBe(1);
    await expect(recognizer.stop()).resolves.toBe("");
  });

  it("maps engine errors and treats silence as an empty result", () => {
    scope.SpeechRecognition = FakeRecognition;
    const errors: string[] = [];
    const recognizer = createBrowserRecognizer();
    recognizer.start("en", vi.fn(), (error) => errors.push(error.kind));
    for (const code of ["not-allowed", "service-not-allowed", "audio-capture", "network", "no-speech", "aborted"]) {
      FakeRecognition.last!.onerror?.({ error: code });
    }
    expect(errors).toEqual(["denied", "speech-service", "no-device", "network", "failed"]);
    recognizer.abort();
    expect(FakeRecognition.last!.aborted).toBe(1);
  });

  it("does not wait forever for an engine that never ends", async () => {
    vi.useFakeTimers();
    scope.SpeechRecognition = FakeRecognition;
    const recognizer = createBrowserRecognizer();
    recognizer.start("en", vi.fn(), vi.fn());
    FakeRecognition.last!.endOnStop = false;
    FakeRecognition.last!.emit(0, [["partial words", false]]);
    const stopped = recognizer.stop();
    await vi.advanceTimersByTimeAsync(3000);
    await expect(stopped).resolves.toBe("partial words");
  });
});

class FakeAudioContext {
  static instances: FakeAudioContext[] = [];
  static rejectRate = false;
  sampleRate: number;
  state = "suspended";
  destination = {};
  resumed = 0;
  closed = 0;
  processor = {
    onaudioprocess: null as ((event: { inputBuffer: { getChannelData: () => Float32Array } }) => void) | null,
    connect: vi.fn(),
    disconnect: vi.fn(),
  };
  source = { connect: vi.fn(), disconnect: vi.fn() };
  constructor(options?: { sampleRate?: number }) {
    if (options?.sampleRate && FakeAudioContext.rejectRate) throw new Error("rate not supported");
    this.sampleRate = options?.sampleRate ?? 48000;
    FakeAudioContext.instances.push(this);
  }
  async resume() {
    this.resumed += 1;
    this.state = "running";
  }
  async close() {
    this.closed += 1;
  }
  createMediaStreamSource() {
    return this.source;
  }
  createScriptProcessor() {
    return this.processor;
  }
}

describe("microphone capture", () => {
  let track: { stop: ReturnType<typeof vi.fn> };
  let getUserMedia: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    FakeAudioContext.instances = [];
    FakeAudioContext.rejectRate = false;
    track = { stop: vi.fn() };
    getUserMedia = vi.fn(async () => ({ getTracks: () => [track] }));
    vi.stubGlobal("navigator", { mediaDevices: { getUserMedia } });
    vi.stubGlobal("window", { isSecureContext: true });
    vi.stubGlobal("AudioContext", FakeAudioContext);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("reports availability from getUserMedia and AudioContext", () => {
    expect(microphoneAvailable()).toBe(true);
    vi.stubGlobal("AudioContext", undefined);
    expect(microphoneAvailable()).toBe(false);
  });

  it("delivers 16 kHz PCM and a level, resampling a device that ignores the rate hint", async () => {
    FakeAudioContext.rejectRate = true;
    const chunks: Int16Array[] = [];
    const levels: number[] = [];
    const capture = createMicrophoneCapture();
    await capture.start((pcm) => chunks.push(pcm), (level) => levels.push(level));
    expect(getUserMedia).toHaveBeenCalledWith({ audio: expect.objectContaining({ channelCount: 1, echoCancellation: true }) });
    const context = FakeAudioContext.instances[0];
    expect(context.sampleRate).toBe(48000);
    expect(context.resumed).toBe(1);
    expect(context.processor.connect).toHaveBeenCalledWith(context.destination);
    context.processor.onaudioprocess!({ inputBuffer: { getChannelData: () => new Float32Array(4800).fill(0.5) } });
    expect(chunks[0]).toHaveLength(1600);
    expect(chunks[0][0]).toBe(16384);
    expect(levels[0]).toBe(1);

    capture.stop();
    capture.stop();
    expect(track.stop).toHaveBeenCalledTimes(1);
    expect(context.processor.disconnect).toHaveBeenCalled();
    expect(context.processor.onaudioprocess).toBeNull();
  });

  it("refuses an insecure page and a missing API before asking for the microphone", async () => {
    vi.stubGlobal("window", { isSecureContext: false });
    await expect(createMicrophoneCapture().start(vi.fn(), vi.fn())).rejects.toMatchObject({ kind: "insecure" });
    vi.stubGlobal("window", { isSecureContext: true });
    vi.stubGlobal("navigator", {});
    await expect(createMicrophoneCapture().start(vi.fn(), vi.fn())).rejects.toMatchObject({ kind: "unsupported" });
    expect(getUserMedia).not.toHaveBeenCalled();
  });

  it("turns a refused microphone into a typed error", async () => {
    getUserMedia.mockRejectedValueOnce(Object.assign(new Error("Permission denied"), { name: "NotAllowedError" }));
    const error = await createMicrophoneCapture().start(vi.fn(), vi.fn()).catch((cause: unknown) => cause);
    expect(error).toBeInstanceOf(VoiceCaptureError);
    expect(error).toMatchObject({ kind: "denied", message: "Permission denied" });
  });

  it("releases a microphone granted after the capture was stopped", async () => {
    const capture = createMicrophoneCapture();
    const starting = capture.start(vi.fn(), vi.fn());
    capture.stop();
    await starting;
    expect(track.stop).toHaveBeenCalledTimes(1);
    expect(FakeAudioContext.instances).toHaveLength(0);
  });

  it("releases the microphone when the audio graph cannot be built", async () => {
    vi.stubGlobal(
      "AudioContext",
      class extends FakeAudioContext {
        createScriptProcessor(): never {
          throw new Error("no processor");
        }
      },
    );
    await expect(createMicrophoneCapture().start(vi.fn(), vi.fn())).rejects.toMatchObject({ kind: "failed", message: "no processor" });
    expect(track.stop).toHaveBeenCalledTimes(1);
  });

  it("classifies getUserMedia failures", () => {
    const named = (name: string) => ({ name });
    expect(captureErrorKind(named("PermissionDeniedError"))).toBe("denied");
    expect(captureErrorKind(named("SecurityError"))).toBe("denied");
    expect(captureErrorKind(named("NotFoundError"))).toBe("no-device");
    expect(captureErrorKind(named("OverconstrainedError"))).toBe("no-device");
    expect(captureErrorKind(named("NotReadableError"))).toBe("busy");
    expect(captureErrorKind(named("AbortError"))).toBe("busy");
    expect(captureErrorKind(named("TypeError"))).toBe("failed");
    expect(captureErrorKind("boom")).toBe("failed");
  });
});
