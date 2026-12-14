import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { VoiceController, defaultVoiceDeps, type VoiceDeps, type VoiceState } from "./voiceSession";
import type { VoiceTarget } from "./voiceApi";

/** A voice controller owned by a component: cancelled when the component unmounts. */
export function useVoiceInput(target: VoiceTarget, deps: VoiceDeps = defaultVoiceDeps): { controller: VoiceController; state: VoiceState } {
  const [controller] = useState(() => new VoiceController(target, deps));
  const state = useSyncExternalStore(
    (listener) => controller.subscribe(listener),
    () => controller.state,
  );
  // Cancel, not dispose: a StrictMode remount keeps the same controller and its subscription.
  useEffect(() => () => controller.cancel(), [controller]);
  return { controller, state };
}

/** Calls onResult once for every recording that reaches done. */
export function useVoiceResult(state: VoiceState, onResult: (state: VoiceState) => void): void {
  const handled = useRef(state.resultId);
  const callback = useRef(onResult);
  callback.current = onResult;
  useEffect(() => {
    if (state.phase !== "done" || state.resultId === handled.current) return;
    handled.current = state.resultId;
    callback.current(state);
  }, [state]);
}
