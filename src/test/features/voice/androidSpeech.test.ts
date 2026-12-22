// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ emit: null as ((event: unknown) => void) | null }));
vi.mock("../../../ipc/wails", () => ({
  listenWailsEvent: vi.fn(async (_event: string, handler: (event: unknown) => void) => {
    mocks.emit = handler;
    return () => {
      mocks.emit = null;
    };
  }),
}));

import { createAndroidRecognizer, speechLocale, type AndroidSpeechHost } from "../../../features/voice/androidSpeech";
import { browserSpeechAvailable, createBrowserRecognizer, type BrowserSpeechError } from "../../../features/voice/browserSpeech";
import { voiceErrorMessage } from "../../../features/voice/voiceMessages";
import { VoiceController, voiceReducer, type VoiceDeps } from "../../../features/voice/voiceSession";
import { defaultVoiceSettings, type VoiceApi } from "../../../features/voice/voiceApi";

const flush = () => vi.advanceTimersByTimeAsync(0);

function setup(status: Partial<Awaited<ReturnType<AndroidSpeechHost["speechStatus"]>>> = {}, granted = true) {
  const started: { session: string; language: string; onDevice: boolean }[] = [];
  const host = {
    speechStatus: vi.fn(async () => ({ available: true, onDevice: false, service: "Speech Services", ...status })),
    requestSpeechPermission: vi.fn(async (_session: string) => granted),
    startSpeech: vi.fn(async (session: string, language: string, onDevice: boolean) => {
      started.push({ session, language, onDevice });
      return true;
    }),
    stopSpeech: vi.fn(async (_session: string) => true),
    cancelSpeech: vi.fn(async () => true),
  } satisfies AndroidSpeechHost;
  const send = (event: Record<string, unknown>) => mocks.emit?.({ session: started[started.length - 1]?.session, ...event });
  return { host, started, send };
}

async function recording(parts: ReturnType<typeof setup>, language = "zh-CN") {
  const recognizer = createAndroidRecognizer(parts.host);
  const partials: string[] = [];
  const errors: BrowserSpeechError[] = [];
  const onEnd = vi.fn();
  const destinations: (string | null)[] = [];
  await recognizer.prepare!();
  recognizer.start(language, (text) => partials.push(text), (error) => errors.push(error), { onEnd, onDestination: (service) => destinations.push(service) });
  await flush();
  return { recognizer, partials, errors, onEnd, destinations };
}

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
  vi.useRealTimers();
  delete (window as unknown as { wails?: unknown }).wails;
});

describe("the recognizer of the Android app", () => {
  it("chains utterances until it is stopped", async () => {
    const parts = setup();
    const { recognizer, partials, errors, destinations } = await recording(parts);
    parts.send({ type: "partial", text: "hello" });
    parts.send({ type: "partial", text: "" });
    parts.send({ type: "result", text: "hello there" });
    await flush();
    expect(parts.started.map((start) => start.language)).toEqual(["zh-CN", "zh-CN"]);
    parts.send({ type: "partial", text: "how" });
    // A late event of the first utterance is not mixed in.
    mocks.emit!({ session: parts.started[0].session, type: "partial", text: "stale" });
    expect(partials).toEqual(["hello", "hello there", "hello there how"]);

    const stopped = recognizer.stop();
    expect(parts.host.stopSpeech).toHaveBeenCalledWith(parts.started[1].session);
    parts.send({ type: "result", text: "how are you" });
    await expect(stopped).resolves.toBe("hello there how are you");
    expect(parts.started).toHaveLength(2);
    expect(parts.host.cancelSpeech).toHaveBeenCalled();
    expect(mocks.emit).toBeNull();
    expect(errors).toEqual([]);
    expect(destinations[0]).toBe("Speech Services");
  });

  it("goes on after a pause without words, but not forever", async () => {
    const parts = setup();
    const { errors } = await recording(parts);
    await vi.advanceTimersByTimeAsync(5000);
    parts.send({ type: "error", code: 7 });
    await flush();
    expect(parts.started).toHaveLength(2);
    expect(errors).toEqual([]);
    for (let i = 0; i < 10; i += 1) {
      parts.send({ type: "error", code: 6 });
      await flush();
    }
    expect(errors.map((error) => error.kind)).toEqual(["speech-service"]);
    expect(parts.started.length).toBeLessThan(8);
  });

  it("prefers the device and names the service when the language is missing there", async () => {
    const parts = setup({ onDevice: true });
    const { errors, destinations } = await recording(parts, "ko");
    expect(destinations).toEqual([null]);
    parts.send({ type: "error", code: 13 });
    await flush();
    expect(parts.started.map((start) => start.onDevice)).toEqual([true, false]);
    expect(destinations).toEqual([null, "Speech Services"]);
    parts.send({ type: "error", code: 12 });
    expect(errors[0]).toMatchObject({ kind: "speech-service", detail: expect.stringContaining("language") });
  });

  it("does not leave the device when it has no other service", async () => {
    const parts = setup({ available: false, onDevice: true });
    const { errors } = await recording(parts);
    parts.send({ type: "error", code: 13 });
    await flush();
    expect(parts.started).toHaveLength(1);
    expect(errors).toHaveLength(1);
  });

  it.each([[2, "network"], [3, "busy"], [9, "denied"], [4, "speech-service"], [99, "speech-service"]])("reports error %i as %s", async (code, kind) => {
    const parts = setup();
    const { errors } = await recording(parts);
    parts.send({ type: "error", code });
    parts.send({ type: "error", code });
    expect(errors.map((error) => error.kind)).toEqual([kind]);
    expect(parts.host.cancelSpeech).toHaveBeenCalledTimes(1);
  });

  it("retries a busy recognizer a few times", async () => {
    const parts = setup();
    const { errors } = await recording(parts);
    for (let i = 0; i < 4; i += 1) {
      parts.send({ type: "error", code: 8 });
      await vi.advanceTimersByTimeAsync(400);
    }
    expect(parts.started).toHaveLength(4);
    expect(errors.map((error) => error.kind)).toEqual(["busy"]);
  });

  it("keeps what was heard when the app leaves the screen", async () => {
    const parts = setup();
    const { recognizer, onEnd } = await recording(parts);
    parts.send({ type: "partial", text: "half a sentence" });
    parts.send({ type: "interrupted" });
    expect(onEnd).toHaveBeenCalledTimes(1);
    await expect(recognizer.stop()).resolves.toBe("half a sentence");
  });

  it("does not wait forever for the last result", async () => {
    const parts = setup();
    const { recognizer } = await recording(parts);
    parts.send({ type: "partial", text: "some words" });
    const stopped = recognizer.stop();
    await vi.advanceTimersByTimeAsync(3000);
    await expect(stopped).resolves.toBe("some words");
  });

  it("keeps the text when stopping ends in an error, and reports it when there is none", async () => {
    const parts = setup();
    const first = await recording(parts);
    parts.send({ type: "partial", text: "words" });
    let stopped = first.recognizer.stop();
    parts.send({ type: "error", code: 2 });
    await expect(stopped).resolves.toBe("words");
    expect(first.errors).toEqual([]);

    const second = await recording(parts);
    stopped = second.recognizer.stop();
    parts.send({ type: "error", code: 2 });
    await expect(stopped).resolves.toBe("");
    expect(second.errors.map((error) => error.kind)).toEqual(["network"]);
  });

  it("explains a missing service and a refused microphone", async () => {
    await expect(createAndroidRecognizer(setup({ available: false }).host).prepare!()).rejects.toMatchObject({
      kind: "not-configured",
      detail: expect.stringContaining("no speech recognition service"),
    });
    for (const granted of [true, false]) {
      const { host } = setup({}, false);
      const prepared = createAndroidRecognizer(host).prepare!();
      const outcome = expect(prepared)[granted ? "resolves" : "rejects"];
      const checked = granted ? outcome.toBeUndefined() : outcome.toMatchObject({ kind: "denied" });
      await flush();
      mocks.emit!({ session: host.requestSpeechPermission.mock.calls[0][0], type: "permission", granted });
      await checked;
    }
  });

  it("asks for the region the user reads the language in", () => {
    expect(speechLocale("zh", ["en-US", "zh-TW"])).toBe("zh-TW");
    expect(speechLocale("zh", ["en-US"])).toBe("zh-CN");
    expect(speechLocale("yue", [])).toBe("yue-Hant-HK");
    expect(speechLocale("de-AT", ["de-DE"])).toBe("de-AT");
    expect(speechLocale("sv", [])).toBe("sv");
  });
});

describe("the voice session on Android", () => {
  function controllerFor(parts: ReturnType<typeof setup>) {
    (window as unknown as { wails?: unknown }).wails = parts.host;
    const deps = {
      api: { settings: async () => ({ ...defaultVoiceSettings(), cleanup: "off", language: "en" }) } as unknown as VoiceApi,
      capture: vi.fn(),
      browser: createBrowserRecognizer,
      microphoneAvailable: () => true,
      browserSpeechAvailable,
      defaultLanguage: () => "en-US",
      setTimeout: (callback: () => void, ms: number) => globalThis.setTimeout(callback, ms),
      clearTimeout: (handle: unknown) => globalThis.clearTimeout(handle as ReturnType<typeof setTimeout>),
    } satisfies VoiceDeps;
    return new VoiceController("chat", deps);
  }

  it("does not count as recording while the permission prompt is open", async () => {
    const parts = setup({}, false);
    const controller = controllerFor(parts);
    void controller.start();
    await vi.advanceTimersByTimeAsync(30_000);
    expect(controller.state.phase).toBe("starting");
    mocks.emit!({ session: parts.host.requestSpeechPermission.mock.calls[0][0], type: "permission", granted: true });
    await flush();
    expect(controller.state).toMatchObject({ phase: "recording", destination: "Speech Services" });
    parts.send({ type: "partial", text: "list files" });
    parts.send({ type: "interrupted" });
    await flush();
    expect(controller.state).toMatchObject({ phase: "done", raw: "list files" });
    // A recording with another service does not claim that the audio goes to this one.
    expect(voiceReducer(controller.state, { type: "start", engine: "remote", style: "prompt" }).destination).toBeNull();
    controller.dispose();
  });

  it("shows why it cannot start and stops a canceled start", async () => {
    const missing = controllerFor(setup({ available: false }));
    await missing.start();
    expect(missing.state).toMatchObject({ phase: "error", error: { kind: "not-configured", detail: expect.stringContaining("Speech Services by Google") } });
    expect(voiceErrorMessage(missing.state.error!, true)).toContain("no speech recognition service");

    const parts = setup({}, false);
    const canceled = controllerFor(parts);
    void canceled.start();
    await flush();
    canceled.cancel();
    await flush();
    expect(canceled.state.phase).toBe("idle");
    expect(parts.started).toEqual([]);
    expect(parts.host.cancelSpeech).toHaveBeenCalled();
  });
});
