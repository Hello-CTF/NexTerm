import { afterEach, describe, expect, it, vi } from "vitest";
import { VoiceCaptureError, type AudioCapture } from "../../../features/voice/audioCapture";
import { BrowserSpeechError, type BrowserRecognizer } from "../../../features/voice/browserSpeech";
import { defaultVoiceSettings, type VoiceApi, type VoiceSettings } from "../../../features/voice/voiceApi";
import {
  INITIAL_VOICE_STATE,
  pcmDbfs,
  VoiceController,
  voiceReducer,
  voiceText,
  type VoiceDeps,
  type VoicePhase,
} from "../../../features/voice/voiceSession";

const SETTINGS: VoiceSettings = {
  ...defaultVoiceSettings(),
  provider: "dashscope",
  apiKey: "",
  language: "zh",
  cleanup: "off",
  // The tiny sample values these tests push count as sound; the silence gate has tests of its own.
  silenceThresholdDb: -120,
};

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (cause: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const tick = () => new Promise((resolve) => setTimeout(resolve, 0));
async function settle(times = 5) {
  for (let i = 0; i < times; i++) await tick();
}

class FakeCapture implements AudioCapture {
  onChunk: ((pcm: Int16Array) => void) | null = null;
  stopped = 0;
  readonly opened = deferred<void>();
  start(onChunk: (pcm: Int16Array) => void) {
    this.onChunk = onChunk;
    return this.opened.promise;
  }
  stop() {
    this.stopped += 1;
  }
  push(samples: number[]) {
    this.onChunk?.(Int16Array.from(samples));
  }
}

function decode(audio: string): number[] {
  const bytes = Uint8Array.from(atob(audio), (c) => c.charCodeAt(0));
  return Array.from(new Int16Array(bytes.buffer));
}

function setup(settings: Partial<VoiceSettings> = {}, target: "chat" | "terminal" = "chat", more: Partial<VoiceDeps> = {}) {
  const capture = new FakeCapture();
  const started = deferred<{ sessionId: string; provider: string; streaming: boolean; maxSeconds?: number }>();
  const appends: { seq: number; samples: number[]; reply: ReturnType<typeof deferred<{ partial: string; limit: boolean }>> }[] = [];
  const api = {
    settings: vi.fn(async () => ({ ...SETTINGS, ...settings })),
    start: vi.fn(() => started.promise.then((value) => ({ maxSeconds: 0, ...value }))),
    append: vi.fn((_id: string, seq: number, audio: string) => {
      const reply = deferred<{ partial: string; limit: boolean }>();
      appends.push({ seq, samples: decode(audio), reply });
      return reply.promise;
    }),
    stop: vi.fn(async () => ({ text: "  hello world  " })),
    finalize: vi.fn(async (text: string) => ({ text: text.replace("cube cuttle", "kubectl") })),
    cancel: vi.fn(async () => ({ canceled: true })),
    cleanup: vi.fn(async () => ({ text: "Hello, world.", applied: true })),
  } satisfies VoiceApi;
  const recognizer: BrowserRecognizer = { start: vi.fn(), stop: vi.fn(async () => "browser text"), abort: vi.fn() };
  const deps: VoiceDeps = {
    api,
    capture: () => capture,
    browser: () => recognizer,
    microphoneAvailable: () => true,
    browserSpeechAvailable: () => false,
    defaultLanguage: () => "zh-CN",
    // The five-minute recording limit never fires during a test.
    setTimeout: (callback, ms) => globalThis.setTimeout(callback, ms > 1000 ? 2 ** 31 - 1 : ms),
    clearTimeout: (handle) => globalThis.clearTimeout(handle as ReturnType<typeof globalThis.setTimeout>),
    ...more,
  };
  const controller = new VoiceController(target, deps);
  const phases: VoicePhase[] = [];
  controller.subscribe((state) => {
    if (phases[phases.length - 1] !== state.phase) phases.push(state.phase);
  });
  controllers.push(controller);
  return { controller, capture, started, appends, api, recognizer, phases };
}

const controllers: VoiceController[] = [];
afterEach(() => {
  while (controllers.length) controllers.pop()!.dispose();
});

describe("voice state machine", () => {
  it("never falls back to the built-in engine in silence when no profile is chosen on this device", async () => {
    const profileNotChosen = vi.fn(async () => true);
    const { controller, recognizer } = setup({ provider: "browser" }, "terminal", { browserSpeechAvailable: () => true, profileNotChosen });
    await controller.start();
    expect(profileNotChosen).toHaveBeenCalledWith("terminal");
    expect(controller.state.phase).toBe("error");
    expect(controller.state.error?.kind).toBe("not-chosen");
    expect(recognizer.start).not.toHaveBeenCalled();
  });

  it("does not use the built-in engine when it cannot tell whether a profile is chosen", async () => {
    const { controller, recognizer } = setup({ provider: "browser" }, "chat", { browserSpeechAvailable: () => true, profileNotChosen: async () => { throw new Error("offline"); } });
    await controller.start();
    expect(controller.state.phase).toBe("error");
    expect(recognizer.start).not.toHaveBeenCalled();
  });

  it("goes idle -> starting -> recording -> transcribing -> done and keeps the raw text", async () => {
    const { controller, capture, started, appends, phases } = setup();
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    capture.push([1, 2]);
    await settle();
    appends[0].reply.resolve({ partial: "hel", limit: false });
    await settle();
    expect(controller.state.partial).toBe("hel");
    await controller.stop();
    expect(phases).toEqual(["starting", "recording", "transcribing", "done"]);
    expect(controller.state.raw).toBe("hello world");
    expect(voiceText(controller.state)).toBe("hello world");
    expect(capture.stopped).toBeGreaterThan(0);
  });

  it("keeps audio captured while the provider connects and sends it first, in order, one request at a time", async () => {
    const { controller, capture, started, appends } = setup();
    void controller.start();
    await settle();
    capture.opened.resolve();
    await settle();
    capture.push([1, 2]);
    capture.push([3]);
    expect(appends).toHaveLength(0);
    started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    expect(appends).toHaveLength(1);
    expect(appends[0]).toMatchObject({ seq: 0, samples: [1, 2, 3] });
    capture.push([4]);
    capture.push([5]);
    await settle();
    // The first append is still in flight, so the new audio waits and is merged.
    expect(appends).toHaveLength(1);
    appends[0].reply.resolve({ partial: "", limit: false });
    await settle();
    expect(appends).toHaveLength(2);
    expect(appends[1]).toMatchObject({ seq: 1, samples: [4, 5] });
    appends[1].reply.resolve({ partial: "", limit: false });
    await controller.stop();
    expect(controller.state.phase).toBe("done");
  });

  it("sends queued audio before stopping the session", async () => {
    const { controller, capture, started, appends, api } = setup();
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.resolve({ sessionId: "s1", provider: "openai", streaming: false });
    await settle();
    capture.push([1]);
    await settle();
    capture.push([2]);
    const stopping = controller.stop();
    await settle();
    expect(api.stop).not.toHaveBeenCalled();
    appends[0].reply.resolve({ partial: "", limit: false });
    await settle();
    appends[1].reply.resolve({ partial: "", limit: false });
    await stopping;
    expect(appends.map((a) => a.seq)).toEqual([0, 1]);
    expect(api.stop).toHaveBeenCalledWith("s1");
  });

  it("tidies automatically and switches between raw and tidied text", async () => {
    const { controller, capture, started, phases, api, appends } = setup({ cleanup: "auto" }, "terminal");
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    capture.push([3000, -3000]);
    await settle();
    for (const append of appends) append.reply.resolve({ partial: "", limit: false });
    await controller.stop();
    expect(phases).toEqual(["starting", "recording", "transcribing", "cleaning", "done"]);
    expect(api.cleanup).toHaveBeenCalledWith("hello world", "terminal", "prompt");
    expect(voiceText(controller.state)).toBe("Hello, world.");
    controller.show("raw");
    expect(voiceText(controller.state)).toBe("hello world");
    controller.show("cleaned");
    expect(voiceText(controller.state)).toBe("Hello, world.");
  });

  it("keeps the raw text and says why when the tidied answer is rejected", async () => {
    const { controller, capture, started, api, appends } = setup({ cleanup: "auto" });
    api.cleanup.mockResolvedValueOnce({ text: "", applied: false, reason: "added_content" } as never);
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    capture.push([3000, -3000]);
    await settle();
    for (const append of appends) append.reply.resolve({ partial: "", limit: false });
    await controller.stop();
    expect(controller.state.cleaned).toBeNull();
    expect(controller.state.cleanupNote).toBe("added_content");
    expect(voiceText(controller.state)).toBe("hello world");
  });

  it("tidies on request in ask mode", async () => {
    const { controller, capture, started, api, appends } = setup({ cleanup: "ask" });
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    capture.push([3000, -3000]);
    await settle();
    for (const append of appends) append.reply.resolve({ partial: "", limit: false });
    await controller.stop();
    expect(api.cleanup).not.toHaveBeenCalled();
    const first = controller.state.resultId;
    await controller.cleanupNow();
    expect(controller.state.cleaned).toBe("Hello, world.");
    expect(controller.state.resultId).toBe(first + 1);
  });

  it("reports a denied microphone and closes the session it opened", async () => {
    const { controller, capture, started, api } = setup();
    void controller.start();
    await settle();
    capture.opened.reject(new VoiceCaptureError("denied", "Permission denied"));
    started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    expect(controller.state.phase).toBe("error");
    expect(controller.state.error?.kind).toBe("denied");
    expect(api.cancel).toHaveBeenCalledWith("s1");
  });

  it("asks for a provider when none is configured and the browser has no recognizer", async () => {
    const { controller } = setup({ provider: "browser" });
    await controller.start();
    expect(controller.state.error?.kind).toBe("not-configured");
  });

  it("maps the backend's not-configured error", async () => {
    const { controller, capture, started } = setup();
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.reject({ code: "unsupported", message: "尚未配置语音识别服务" });
    await settle();
    expect(controller.state.error).toEqual({ kind: "not-configured", detail: "尚未配置语音识别服务" });
    expect(capture.stopped).toBeGreaterThan(0);
  });

  it("fails and cancels the session when an append fails", async () => {
    const { controller, capture, started, appends, api } = setup();
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    capture.push([1]);
    await settle();
    appends[0].reply.reject({ code: "io", message: "连接中断" });
    await settle();
    expect(controller.state.error).toEqual({ kind: "provider", detail: "连接中断" });
    expect(api.cancel).toHaveBeenCalledWith("s1");
  });

  it("stops by itself at the length limit", async () => {
    const { controller, capture, started, appends, api } = setup();
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    capture.push([1]);
    await settle();
    appends[0].reply.resolve({ partial: "", limit: true });
    await settle(10);
    expect(controller.state.limited).toBe(true);
    expect(controller.state.phase).toBe("done");
    expect(api.stop).toHaveBeenCalledWith("s1");
  });

  it("drops a cancelled recording, including results that arrive afterwards", async () => {
    const { controller, capture, started, appends, api } = setup();
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    capture.push([1]);
    await settle();
    controller.cancel();
    expect(controller.state.phase).toBe("idle");
    expect(api.cancel).toHaveBeenCalledWith("s1");
    appends[0].reply.resolve({ partial: "late", limit: false });
    await settle();
    expect(controller.state).toEqual({ ...INITIAL_VOICE_STATE, resultId: controller.state.resultId });
    expect(api.stop).not.toHaveBeenCalled();
  });

  it("reports an empty transcript of audible audio as empty", async () => {
    const { controller, capture, started, api, appends } = setup();
    api.stop.mockResolvedValueOnce({ text: "   " });
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    capture.push([3000, -3000]);
    await settle();
    for (const append of appends) append.reply.resolve({ partial: "", limit: false });
    await controller.stop();
    expect(controller.state.error?.kind).toBe("empty");
  });

  it("uses the browser recognizer for the browser provider", async () => {
    const { controller, recognizer } = setup({ provider: "browser" });
    (controller as unknown as { deps: VoiceDeps }).deps.browserSpeechAvailable = () => true;
    await controller.start();
    expect(recognizer.start).toHaveBeenCalledWith("zh", expect.any(Function), expect.any(Function), expect.any(Object));
    expect(controller.state.phase).toBe("recording");
    await controller.stop();
    expect(controller.state.raw).toBe("browser text");
  });
});

describe("voiceReducer", () => {
  it("ignores a second start while a recording is active", () => {
    const started = voiceReducer(INITIAL_VOICE_STATE, { type: "start", engine: "remote", style: "prompt" });
    expect(voiceReducer(started, { type: "start", engine: "browser", style: "plain" })).toBe(started);
  });
  it("does not offer a tidied version that does not exist", () => {
    const state = { ...INITIAL_VOICE_STATE, phase: "done" as const, raw: "x" };
    expect(voiceReducer(state, { type: "show", version: "cleaned" })).toBe(state);
  });
});

describe("silence gate", () => {
  const second = (value: number) => new Array<number>(16000).fill(value);
  async function recording(settings: Partial<VoiceSettings>) {
    const context = setup({ silenceThresholdDb: -50, ...settings });
    void context.controller.start();
    await settle();
    context.capture.opened.resolve();
    context.started.resolve({ sessionId: "s1", provider: "openai", streaming: false });
    await settle();
    return context;
  }

  it("measures RMS level in dBFS", () => {
    expect(pcmDbfs(new Int16Array(4))).toBe(-Infinity);
    expect(pcmDbfs(Int16Array.from([0x4000, -0x4000]))).toBeCloseTo(-6.02, 1);
    expect(pcmDbfs(new Int16Array(0))).toBe(-Infinity);
  });

  it("never sends a recording that stayed below the threshold", async () => {
    const { controller, capture, api, appends } = await recording({ silenceAutoStopSeconds: 0 });
    capture.push([5, -5, 3]);
    await settle();
    for (const append of appends) append.reply.resolve({ partial: "", limit: false });
    await controller.stop();
    expect(controller.state.phase).toBe("error");
    expect(controller.state.error?.kind).toBe("no-speech");
    expect(api.stop).not.toHaveBeenCalled();
    expect(api.cancel).toHaveBeenCalledWith("s1");
  });

  it("stops by itself when nothing is heard from the start", async () => {
    const { controller, capture, api } = await recording({ silenceAutoStopSeconds: 2 });
    capture.push(second(0));
    await settle();
    expect(controller.state.phase).toBe("recording");
    capture.push(second(0));
    await settle(10);
    expect(controller.state.error?.kind).toBe("no-speech");
    expect(controller.state.silenceStopped).toBe(true);
    expect(api.stop).not.toHaveBeenCalled();
  });

  it("stops after a long pause mid-recording and transcribes what was said", async () => {
    const { controller, capture, api, appends } = await recording({ silenceAutoStopSeconds: 1 });
    capture.push(second(8000));
    await settle();
    appends[0].reply.resolve({ partial: "", limit: false });
    await settle();
    capture.push(second(2));
    await settle();
    for (const append of appends) append.reply.resolve({ partial: "", limit: false });
    await settle(20);
    expect(api.stop).toHaveBeenCalledWith("s1");
    expect(controller.state.phase).toBe("done");
    expect(controller.state.silenceStopped).toBe(true);
    expect(controller.state.raw).toBe("hello world");
  });

  it("keeps recording through silence when the auto-stop is off", async () => {
    const { controller, capture, appends } = await recording({ silenceAutoStopSeconds: 0 });
    for (let i = 0; i < 10; i += 1) {
      capture.push(second(0));
      await settle();
      for (const append of appends) append.reply.resolve({ partial: "", limit: false });
    }
    expect(controller.state.phase).toBe("recording");
  });

  it("ends a browser recording when the transcript stops changing and reports no speech when nothing came", async () => {
    const { controller, recognizer } = setup({ provider: "browser", silenceAutoStopSeconds: 3 });
    const deps = (controller as unknown as { deps: VoiceDeps }).deps;
    deps.browserSpeechAvailable = () => true;
    const timers: { callback: () => void; ms: number }[] = [];
    deps.setTimeout = (callback, ms) => {
      timers.push({ callback, ms });
      return timers.length;
    };
    deps.clearTimeout = () => undefined;
    vi.mocked(recognizer.stop).mockResolvedValueOnce("");
    await controller.start();
    const silence = timers.find((timer) => timer.ms === 3000)!;
    silence.callback();
    await settle();
    expect(controller.state.silenceStopped).toBe(true);
    expect(controller.state.error?.kind).toBe("no-speech");
  });

  it("keeps a refused recognition service apart from a refused microphone", async () => {
    for (const [cause, expected] of [
      ["speech-service", "speech-service"],
      ["denied", "denied"],
    ] as const) {
      const { controller, recognizer } = setup({ provider: "browser" });
      (controller as unknown as { deps: VoiceDeps }).deps.browserSpeechAvailable = () => true;
      await controller.start();
      const onError = vi.mocked(recognizer.start).mock.calls[0][2];
      onError(new BrowserSpeechError(cause));
      await settle();
      expect(controller.state.error?.kind).toBe(expected);
    }
  });

  it("re-arms the browser silence timer on every partial and keeps an empty-but-heard result as empty", async () => {
    const { controller, recognizer } = setup({ provider: "browser", silenceAutoStopSeconds: 3 });
    const deps = (controller as unknown as { deps: VoiceDeps }).deps;
    deps.browserSpeechAvailable = () => true;
    let armed = 0;
    deps.setTimeout = (_callback, ms) => {
      if (ms === 3000) armed += 1;
      return armed;
    };
    deps.clearTimeout = () => undefined;
    vi.mocked(recognizer.stop).mockResolvedValueOnce("");
    await controller.start();
    const onPartial = vi.mocked(recognizer.start).mock.calls[0][1];
    onPartial("hi");
    onPartial("hi there");
    expect(armed).toBe(3);
    await controller.stop();
    expect(controller.state.error?.kind).toBe("empty");
  });
});

describe("recording length limit", () => {
  function clocked(settings: Partial<VoiceSettings> = {}) {
    const context = setup(settings);
    const deps = (context.controller as unknown as { deps: VoiceDeps }).deps;
    let now = 0;
    const timers: { at: number; callback: () => void; handle: number }[] = [];
    let next = 0;
    deps.now = () => now;
    deps.setTimeout = (callback, ms) => {
      next += 1;
      timers.push({ at: now + ms, callback, handle: next });
      return next;
    };
    deps.clearTimeout = (handle) => {
      const index = timers.findIndex((timer) => timer.handle === handle);
      if (index >= 0) timers.splice(index, 1);
    };
    // Runs every timer due by the target time, in order, as the clock reaches it.
    const advance = (ms: number) => {
      const target = now + ms;
      for (;;) {
        timers.sort((a, b) => a.at - b.at);
        const due = timers[0];
        if (!due || due.at > target) break;
        timers.shift();
        now = due.at;
        due.callback();
      }
      now = target;
    };
    return { ...context, advance };
  }

  it("counts down the last minute from the provider limit and stops at it, transcribing what was said", async () => {
    const { controller, capture, started, appends, api, advance } = clocked();
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.resolve({ sessionId: "s1", provider: "openai", streaming: false, maxSeconds: 90 });
    await settle();
    capture.push([3000, -3000]);
    await settle();
    for (const append of appends) append.reply.resolve({ partial: "", limit: false });
    advance(29_000);
    expect(controller.state.remaining).toBeNull();
    advance(1_000);
    expect(controller.state.remaining).toBe(60);
    advance(50_000);
    expect(controller.state.remaining).toBe(10);
    advance(10_000);
    await settle(10);
    expect(controller.state.limited).toBe(true);
    expect(api.stop).toHaveBeenCalledWith("s1");
    expect(controller.state.phase).toBe("done");
    expect(controller.state.remaining).toBeNull();
  });

  it("applies the user's cap to the browser engine", async () => {
    const { controller, recognizer, advance } = clocked({ provider: "browser", maxRecordingSeconds: 20, silenceAutoStopSeconds: 0 });
    (controller as unknown as { deps: VoiceDeps }).deps.browserSpeechAvailable = () => true;
    await controller.start();
    expect(controller.state.remaining).toBe(20);
    advance(20_000);
    await settle();
    expect(recognizer.stop).toHaveBeenCalled();
    expect(controller.state.limited).toBe(true);
  });
});

describe("chimes", () => {
  async function run(sounds: boolean) {
    const context = setup({ sounds });
    const chime = vi.fn();
    (context.controller as unknown as { deps: VoiceDeps }).deps.chime = chime;
    void context.controller.start();
    await settle();
    context.capture.opened.resolve();
    context.started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    context.capture.push([3000, -3000]);
    await settle();
    for (const append of context.appends) append.reply.resolve({ partial: "", limit: false });
    await context.controller.stop();
    void context.controller.start();
    await settle();
    context.controller.cancel();
    return chime;
  }

  it("plays start, stop and cancel tones when sounds are on", async () => {
    const chime = await run(true);
    expect(chime.mock.calls.map((call) => call[0])).toEqual(["start", "stop", "start", "cancel"]);
  });

  it("stays silent when sounds are off", async () => {
    expect(await run(false)).not.toHaveBeenCalled();
  });
});

describe("browser engine corrections", () => {
  it("applies the correction table to the browser's transcript through the backend", async () => {
    const { controller, recognizer, api } = setup({ provider: "browser", corrections: [{ from: "cube cuttle", to: "kubectl" }] });
    (controller as unknown as { deps: VoiceDeps }).deps.browserSpeechAvailable = () => true;
    vi.mocked(recognizer.stop).mockResolvedValueOnce("cube cuttle get pods");
    await controller.start();
    await controller.stop();
    expect(api.finalize).toHaveBeenCalledWith("cube cuttle get pods");
    expect(controller.state.raw).toBe("kubectl get pods");
  });

  it("keeps the transcript when there is nothing to correct or the call fails", async () => {
    const plain = setup({ provider: "browser" });
    (plain.controller as unknown as { deps: VoiceDeps }).deps.browserSpeechAvailable = () => true;
    await plain.controller.start();
    await plain.controller.stop();
    expect(plain.api.finalize).not.toHaveBeenCalled();
    const failing = setup({ provider: "browser", corrections: [{ from: "a", to: "b" }] });
    (failing.controller as unknown as { deps: VoiceDeps }).deps.browserSpeechAvailable = () => true;
    failing.api.finalize.mockRejectedValueOnce(new Error("offline"));
    await failing.controller.start();
    await failing.controller.stop();
    expect(failing.controller.state.raw).toBe("browser text");
  });
});

describe("scene", () => {
  it("reads the settings and starts the session with the controller's scene, so each scene uses its own profile", async () => {
    const terminal = setup({}, "terminal");
    void terminal.controller.start();
    await settle();
    expect(terminal.api.settings).toHaveBeenCalledWith("terminal");
    expect(terminal.api.start).toHaveBeenCalledWith({ target: "terminal" });
  });
});

describe("context", () => {
  async function record(settings: Partial<VoiceSettings>) {
    const context = setup({ cleanup: "auto", ...settings });
    context.controller.contextSource = vi.fn(() => "$ git status\nOn branch main");
    void context.controller.start();
    await settle();
    context.capture.opened.resolve();
    context.started.resolve({ sessionId: "s1", provider: "volcengine", streaming: true });
    await settle();
    context.capture.push([3000, -3000]);
    await settle();
    for (const append of context.appends) append.reply.resolve({ partial: "", limit: false });
    await context.controller.stop();
    return context;
  }

  it("sends recent output with the recording and the cleanup only when the settings allow it", async () => {
    const on = await record({ useContext: true });
    expect(on.api.settings).toHaveBeenCalledWith("chat");
    expect(on.api.start).toHaveBeenCalledWith({ target: "chat", context: "$ git status\nOn branch main" });
    expect(on.api.cleanup).toHaveBeenCalledWith("hello world", "chat", "prompt", "$ git status\nOn branch main");
    const off = await record({ useContext: false });
    expect(off.controller.contextSource).not.toHaveBeenCalled();
    expect(off.api.start).toHaveBeenCalledWith({ target: "chat" });
    expect(off.api.cleanup).toHaveBeenCalledWith("hello world", "chat", "prompt");
  });

  it("records without context when reading it fails", async () => {
    const context = setup({ useContext: true });
    context.controller.contextSource = () => {
      throw new Error("buffer gone");
    };
    void context.controller.start();
    await settle();
    expect(context.api.start).toHaveBeenCalledWith({ target: "chat" });
  });
});

describe("rule-based cleanup fallback", () => {
  it("uses the rule-based text and says the AI did not succeed", async () => {
    const { controller, capture, started, appends, api } = setup({ cleanup: "auto" });
    api.cleanup.mockResolvedValueOnce({ text: "hello world.", applied: true, reason: "failed", rules: true } as never);
    void controller.start();
    await settle();
    capture.opened.resolve();
    started.resolve({ sessionId: "s1", provider: "dashscope", streaming: true });
    await settle();
    capture.push([3000, -3000]);
    await settle();
    for (const append of appends) append.reply.resolve({ partial: "", limit: false });
    await controller.stop();
    expect(controller.state.cleaned).toBe("hello world.");
    expect(controller.state.cleanupNote).toBe("rules");
  });
});
