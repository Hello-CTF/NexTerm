import type { ReactNode } from "react";
import { useUi } from "../../app/store";
import { IconAlert, IconClose, IconLoader } from "../../ui/icons";
import { t } from "../../i18n";
import { showSettingsSection } from "../settings/settingsNavigation";
import { voiceErrorMessage, voiceErrorNeedsSettings } from "./voiceMessages";
import type { VoiceController, VoiceState } from "./voiceSession";
import "./voice.css";

export const VOICE_SETTINGS_SECTION = "settings-voice";

export function openVoiceSettings(): void {
  useUi.getState().addTab({ id: "settings", kind: "settings", title: t("Settings"), closable: true });
  showSettingsSection(VOICE_SETTINGS_SECTION);
}

/**
 * The live status of a recording: level, partial transcript and the controls to finish or cancel it. The finished
 * result is shown by the consumer through `done`, because the chat composer and the terminal act on it differently.
 */
export function VoicePanel({
  controller,
  state,
  mobile,
  done,
  className = "",
}: {
  controller: VoiceController;
  state: VoiceState;
  mobile: boolean;
  done?: ReactNode;
  className?: string;
}) {
  if (state.phase === "idle") return null;
  if (state.phase === "done") {
    return done ? <div className={`nx-voice-panel ${className}`}>{done}</div> : null;
  }
  if (state.phase === "error" && state.error) {
    const error = state.error;
    return (
      <div className={`nx-voice-panel is-error ${className}`} role="alert">
        <IconAlert size={12} className="mt-0.5 shrink-0 text-red-300" />
        <span className="min-w-0 flex-1 break-words">{voiceErrorMessage(error, mobile)}</span>
        {voiceErrorNeedsSettings(error) && (
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs shrink-0" onClick={openVoiceSettings}>
            {t("Voice settings")}
          </button>
        )}
        <button type="button" className="nx-icon-btn nx-icon-btn-sm shrink-0" aria-label={t("Close")} onClick={() => controller.reset()}>
          <IconClose size={11} />
        </button>
      </div>
    );
  }
  const recording = state.phase === "recording";
  const status =
    state.phase === "starting"
      ? t("Opening the microphone…")
      : state.phase === "transcribing"
        ? t("Recognizing…")
        : state.phase === "cleaning"
          ? t("AI is cleaning up the text…")
          : state.streaming || state.engine === "browser"
            ? t("Listening…")
            : t("Recording; recognizes when it ends");
  const text = state.phase === "cleaning" ? state.raw : state.partial;
  return (
    <div className={`nx-voice-panel ${className}`} role="status" aria-live="polite">
      {recording ? (
        <span className="nx-voice-meter" aria-hidden="true">
          <span style={{ transform: `scaleY(${Math.max(0.15, state.level)})` }} />
        </span>
      ) : (
        <IconLoader size={12} className="mt-0.5 shrink-0 animate-spin text-[var(--nx-fg-tertiary)]" />
      )}
      <span className="min-w-0 flex-1">
        {text ? <span className="nx-voice-partial">{text}</span> : <span className="text-[var(--nx-fg-tertiary)]">{status}</span>}
        {recording && state.destination !== null && (
          <span className="block text-[var(--nx-fg-tertiary)]">{t("Audio goes to {service}.", { service: state.destination })}</span>
        )}
        {state.limited && <span className="block text-amber-300">{t("The single-recording time limit was reached and recording ended automatically.")}</span>}
        {recording && state.remaining !== null && (
          <span className={`block ${state.remaining <= 10 ? "text-red-300" : "text-amber-300"}`}>
            {t("{seconds} seconds left before the maximum recording length; recording will then end and be recognized automatically.", { seconds: state.remaining })}
          </span>
        )}
        {state.silenceStopped && <span className="block text-amber-300">{t("No sound for a long time, so recording ended automatically.")}</span>}
      </span>
      {(recording || state.phase === "starting") && (
        <button type="button" className="nx-btn nx-btn-primary nx-btn-xs shrink-0" onPointerDown={(event) => event.preventDefault()} onClick={() => void controller.stop()}>
          {t("Done")}
        </button>
      )}
      <button
        type="button"
        className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
        onPointerDown={(event) => event.preventDefault()}
        onClick={() => controller.cancel()}
      >
        {t("Cancel")}
      </button>
    </div>
  );
}
