import { afterEach, describe, expect, it, vi } from "vitest";
import { playVoiceChime, resetVoiceChimesForTest } from "../../../features/voice/voiceSounds";

class FakeParam {
  setValueAtTime = vi.fn();
  linearRampToValueAtTime = vi.fn();
}
const oscillators: { frequency: { value: number }; start: ReturnType<typeof vi.fn>; stop: ReturnType<typeof vi.fn> }[] = [];
class FakeAudioContext {
  state = "suspended";
  currentTime = 2;
  destination = {};
  resume = vi.fn(async () => undefined);
  createOscillator() {
    const oscillator = { type: "", frequency: { value: 0 }, connect: vi.fn(), start: vi.fn(), stop: vi.fn() };
    oscillators.push(oscillator);
    return oscillator;
  }
  createGain() {
    return { gain: new FakeParam(), connect: vi.fn() };
  }
}

afterEach(() => {
  resetVoiceChimesForTest();
  oscillators.length = 0;
  vi.unstubAllGlobals();
});

describe("voice chimes", () => {
  it("synthesizes rising, falling and low tones without audio files", () => {
    vi.stubGlobal("AudioContext", FakeAudioContext);
    playVoiceChime("start");
    expect(oscillators.map((o) => o.frequency.value)).toEqual([660, 880]);
    expect(oscillators[0].start).toHaveBeenCalledWith(2);
    oscillators.length = 0;
    playVoiceChime("stop");
    expect(oscillators.map((o) => o.frequency.value)).toEqual([880, 660]);
    oscillators.length = 0;
    playVoiceChime("cancel");
    expect(oscillators.map((o) => o.frequency.value)).toEqual([330]);
  });

  it("does nothing where Web Audio is missing or fails", () => {
    vi.stubGlobal("AudioContext", undefined);
    vi.stubGlobal("webkitAudioContext", undefined);
    expect(() => playVoiceChime("start")).not.toThrow();
    resetVoiceChimesForTest();
    vi.stubGlobal(
      "AudioContext",
      class {
        constructor() {
          throw new Error("blocked");
        }
      },
    );
    expect(() => playVoiceChime("stop")).not.toThrow();
  });
});
