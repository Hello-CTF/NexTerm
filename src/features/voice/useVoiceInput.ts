import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { VoiceController, defaultVoiceDeps, voiceActive, type VoiceDeps, type VoiceState } from "./voiceSession";
import type { VoiceTarget } from "./voiceApi";
import { floatVoice } from "./voiceTargets";

export function useVoiceState(controller: VoiceController): VoiceState {
  return useSyncExternalStore(
    (listener) => controller.subscribe(listener),
    () => controller.state,
  );
}

/**
 * A voice controller owned by a component. It is cancelled when the component unmounts; with outlivesOwner, a
 * recording under way moves to the floating panel instead, so what was said is not lost.
 */
export function useVoiceInput(
  target: VoiceTarget,
  { deps = defaultVoiceDeps, outlivesOwner = false }: { deps?: VoiceDeps; outlivesOwner?: boolean } = {},
): {
  controller: VoiceController;
  state: VoiceState;
  /** Moves the current recording or result to the floating panel and starts over; false when there is no panel. */
  handOff: () => boolean;
} {
  const [controller, setController] = useState(() => new VoiceController(target, deps));
  const state = useVoiceState(controller);
  const handedOff = useRef<VoiceController | null>(null);
  // Cancel, not dispose: a StrictMode remount keeps the same controller and its subscription.
  useEffect(
    () => () => {
      if (handedOff.current === controller) return;
      if (outlivesOwner && voiceActive(controller.state.phase) && floatOrphan(controller)) return;
      controller.cancel();
    },
    [controller, outlivesOwner],
  );
  const handOff = () => {
    if (!floatOrphan(controller)) return false;
    handedOff.current = controller;
    setController(new VoiceController(target, deps));
    return true;
  };
  return { controller, state, handOff };
}

function floatOrphan(controller: VoiceController): boolean {
  if (!floatVoice(controller, { orphaned: true })) return false;
  controller.cleanupWithoutAsking = true;
  return true;
}

/**
 * Calls onResult once for every recording that reaches done. A result that was there at the first render belongs to
 * whoever showed it before, unless includeCurrent is set.
 */
export function useVoiceResult(state: VoiceState, onResult: (state: VoiceState) => void, includeCurrent = false): void {
  const handled = useRef<number | null>(includeCurrent ? null : state.resultId);
  const callback = useRef(onResult);
  callback.current = onResult;
  useEffect(() => {
    if (state.phase !== "done") {
      // Another controller counts its results from the start again.
      handled.current = null;
      return;
    }
    if (state.resultId === handled.current) return;
    handled.current = state.resultId;
    callback.current(state);
  }, [state]);
}
