import { useEffect, useRef, type CSSProperties, type PointerEvent as ReactPointerEvent } from "react";
import { IconLoader } from "../../ui/icons";
import { t } from "../../i18n";
import { voiceActive, type VoiceController, type VoiceState } from "./voiceSession";
import { IconMic } from "./voiceIcon";
import { cancelsHold } from "./voiceKeys";
import "./voice.css";

/** A press held at least this long is push-to-talk: releasing it ends the recording. A shorter tap toggles. */
export const PUSH_TO_TALK_MS = 400;

/**
 * The microphone button. A tap starts recording and the next tap stops it; holding it records until release. The
 * press never takes focus, so the soft keyboard and the text field keep theirs.
 */
export function VoiceButton({
  controller,
  state,
  className = "nx-cbar-icon",
  shortcut,
  size = 14,
}: {
  controller: VoiceController;
  state: VoiceState;
  className?: string;
  shortcut?: string;
  size?: number;
}) {
  const press = useRef<{ at: number; started: boolean } | null>(null);
  // While the button is held to talk, pressing a key cancels the recording: the user turned to the keyboard.
  const holdKey = useRef<((event: KeyboardEvent) => void) | null>(null);
  const endHold = () => {
    if (holdKey.current) window.removeEventListener("keydown", holdKey.current, true);
    holdKey.current = null;
  };
  useEffect(() => endHold, []);
  const active = voiceActive(state.phase);
  const recording = state.phase === "recording" || state.phase === "starting";
  const busy = state.phase === "transcribing" || state.phase === "cleaning";

  const onPointerDown = (event: ReactPointerEvent<HTMLButtonElement>) => {
    if (event.button !== 0) return;
    event.preventDefault();
    if (busy) return;
    if (recording) {
      press.current = { at: Date.now(), started: false };
      return;
    }
    press.current = { at: Date.now(), started: true };
    endHold();
    holdKey.current = (keyEvent: KeyboardEvent) => {
      if (keyEvent.isComposing || !cancelsHold(keyEvent)) return;
      // The key cancels the recording and goes no further, so it does not also type into the focused terminal.
      keyEvent.preventDefault();
      keyEvent.stopPropagation();
      press.current = null;
      endHold();
      controller.cancel();
    };
    window.addEventListener("keydown", holdKey.current, true);
    void controller.start();
  };
  const onPointerUp = () => {
    endHold();
    const current = press.current;
    press.current = null;
    if (!current) return;
    // Held long enough: push-to-talk ends on release. A short tap that started recording keeps it running.
    if (!current.started || Date.now() - current.at >= PUSH_TO_TALK_MS) void controller.stop();
  };

  const label = recording ? t("Stop voice input") : busy ? t("Recognizing speech") : t("Voice input");
  const hint = recording
    ? t("Tap to stop recording; when holding to talk, release to stop")
    : shortcut
      ? t("Voice input: tap to start and tap again to stop; you can also hold to talk ({shortcut})", { shortcut })
      : t("Voice input: tap to start and tap again to stop; you can also hold to talk");
  return (
    <button
      type="button"
      className={`${className} nx-voice-btn ${recording ? "is-recording" : ""}`}
      style={recording ? ({ "--nx-voice-level": String(Math.round(state.level * 100) / 100) } as CSSProperties) : undefined}
      title={hint}
      aria-label={label}
      aria-pressed={recording}
      aria-keyshortcuts={shortcut}
      disabled={busy}
      onPointerDown={onPointerDown}
      onPointerUp={onPointerUp}
      onPointerCancel={onPointerUp}
      onContextMenu={(event) => event.preventDefault()}
      onClick={(event) => {
        // Pointer presses are handled above; a keyboard activation (detail 0) toggles.
        if (event.detail !== 0) return;
        if (active) void controller.stop();
        else void controller.start();
      }}
    >
      {busy ? <IconLoader size={size} className="animate-spin" /> : <IconMic size={size} />}
    </button>
  );
}
