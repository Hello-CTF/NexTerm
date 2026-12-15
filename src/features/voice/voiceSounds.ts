// Short start, stop and cancel tones for voice input, synthesized with an oscillator so no audio files ship.

export type VoiceChime = "start" | "stop" | "cancel";

type AudioContextConstructor = new () => AudioContext;

// Each tone is a list of [frequency in Hz, start offset in s, length in s].
const TONES: Record<VoiceChime, [number, number, number][]> = {
  start: [
    [660, 0, 0.07],
    [880, 0.08, 0.09],
  ],
  stop: [
    [880, 0, 0.07],
    [660, 0.08, 0.09],
  ],
  cancel: [[330, 0, 0.14]],
};

const VOLUME = 0.08;
let shared: AudioContext | null = null;

function context(): AudioContext | null {
  if (shared) return shared;
  const scope = globalThis as unknown as { AudioContext?: AudioContextConstructor; webkitAudioContext?: AudioContextConstructor };
  const Constructor = scope.AudioContext ?? scope.webkitAudioContext;
  if (!Constructor) return null;
  try {
    shared = new Constructor();
  } catch {
    return null;
  }
  return shared;
}

/** Plays a chime. Failures are ignored: a missing sound never affects the recording. */
export function playVoiceChime(kind: VoiceChime): void {
  const audio = context();
  if (!audio) return;
  try {
    if (audio.state === "suspended") void audio.resume().catch(() => undefined);
    const begin = audio.currentTime;
    for (const [frequency, offset, length] of TONES[kind]) {
      const oscillator = audio.createOscillator();
      const gain = audio.createGain();
      oscillator.type = "sine";
      oscillator.frequency.value = frequency;
      const at = begin + offset;
      // A short ramp in and out avoids clicks.
      gain.gain.setValueAtTime(0, at);
      gain.gain.linearRampToValueAtTime(VOLUME, at + 0.01);
      gain.gain.linearRampToValueAtTime(0, at + length);
      oscillator.connect(gain);
      gain.connect(audio.destination);
      oscillator.start(at);
      oscillator.stop(at + length + 0.02);
    }
  } catch {
    // No sound rather than a failed recording.
  }
}

export function resetVoiceChimesForTest(): void {
  shared = null;
}
