/** @vitest-environment jsdom */
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { flush, mount, type MountedView } from "../reactTestUtils";
import { VoiceTestControl, voiceTestSettings } from "../../../features/voice/VoiceTest";
import { defaultVoiceSettings, type VoiceApi, type VoiceSettings } from "../../../features/voice/voiceApi";
import { defaultVoiceDeps, type VoiceDeps } from "../../../features/voice/voiceSession";
import type { AudioCapture } from "../../../features/voice/audioCapture";

const DRAFT: VoiceSettings = { ...defaultVoiceSettings(), provider: "openai", baseUrl: "https://api.groq.com/openai/v1", apiKey: "gsk-typed", cleanup: "auto" };

let mounted: MountedView | undefined;
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function harness(overrides: Partial<VoiceApi> = {}) {
  let onChunk: ((pcm: Int16Array) => void) | null = null;
  const capture: AudioCapture = {
    start: async (chunk) => {
      onChunk = chunk;
    },
    stop: vi.fn(),
  };
  const api: VoiceApi = {
    settings: vi.fn(async () => ({ ...defaultVoiceSettings() })),
    saveSettings: vi.fn(),
    start: vi.fn(async () => ({ sessionId: "t1", provider: "openai", streaming: false, maxSeconds: 5 })),
    append: vi.fn(async () => ({ partial: "", limit: false })),
    stop: vi.fn(async () => ({ text: "测试一下", verifyToken: "tok-1" })),
    cancel: vi.fn(async () => ({ canceled: true })),
    cleanup: vi.fn(),
    finalize: vi.fn(async (text: string) => ({ text })),
    ...overrides,
  };
  const deps: VoiceDeps = {
    ...defaultVoiceDeps,
    api,
    capture: () => capture,
    microphoneAvailable: () => true,
    chime: () => undefined,
    setTimeout: (callback, ms) => globalThis.setTimeout(callback, ms > 1000 ? 2 ** 31 - 1 : ms),
  };
  const onVerified = vi.fn();
  mounted = mount(createElement(VoiceTestControl, { draft: DRAFT, onVerified, api, deps }));
  const button = (label: string) => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent?.includes(label))!;
  return { api, onVerified, button, speak: () => onChunk?.(Int16Array.from([6000, -6000, 6000])) };
}

describe("voice settings test", () => {
  it("records with the unsaved form values, shows the result and reports the verification token", async () => {
    const { api, onVerified, button, speak } = harness();
    await act(async () => button("Test").click());
    await flush();
    expect(api.start).toHaveBeenCalledWith({ test: expect.objectContaining({ provider: "openai", apiKey: "gsk-typed", cleanup: "off", maxRecordingSeconds: 5 }) });
    expect(mounted!.container.querySelector(".nx-voice-meter")).not.toBeNull();
    act(() => speak());
    await flush();
    await act(async () => button("Done").click());
    await flush();
    expect(mounted!.container.textContent).toContain("Test succeeded, recognition result:");
    expect(mounted!.container.textContent).toContain("测试一下");
    expect(onVerified).toHaveBeenCalledWith("tok-1", DRAFT);
    expect(api.cleanup).not.toHaveBeenCalled();
  });

  it("shows a provider error through the voice messages", async () => {
    const { button } = harness({ start: vi.fn(async () => Promise.reject(new Error("The speech recognition service rejected the key (HTTP 401)"))) });
    await act(async () => button("Test").click());
    await flush();
    expect(mounted!.container.querySelector('[role="alert"]')?.textContent).toContain("Speech recognition failed: The speech recognition service rejected the key");
  });

  it("caps the test length and turns cleanup off", () => {
    expect(voiceTestSettings({ ...DRAFT, maxRecordingSeconds: 0 }).maxRecordingSeconds).toBe(5);
    expect(voiceTestSettings({ ...DRAFT, maxRecordingSeconds: 3 }).maxRecordingSeconds).toBe(3);
    expect(voiceTestSettings(DRAFT).cleanup).toBe("off");
  });
});
