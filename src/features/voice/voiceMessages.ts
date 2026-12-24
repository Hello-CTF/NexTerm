import { t, translateMessage } from "../../i18n";
import type { VoiceError } from "./voiceSession";
import type { TerminalVoiceBlock } from "./terminalInsert";

/** User-facing text for a voice error. */
export function voiceErrorMessage(error: VoiceError, mobile: boolean): string {
  switch (error.kind) {
    case "denied":
      return t("Microphone permission was denied. Allow NexTerm to use the microphone in system settings or the browser's site settings (on macOS, Microphone and Speech Recognition under System Settings > Privacy & Security), then try again.");
    case "insecure":
      return t("The browser only allows HTTPS pages to use the microphone. Access the NexTerm server over HTTPS.");
    case "unsupported":
      return mobile
        ? t("Recording is not supported in this environment. You can use the dictation (microphone) key on the system keyboard instead.")
        : t("Recording is not supported in this environment.");
    case "no-device":
      return t("No usable microphone was found.");
    case "busy":
      return t("The microphone is in use by another program or could not be started.");
    case "not-configured":
      return error.detail
        ? error.detail
        : mobile
          ? t("No speech recognition service is configured, and this environment has no built-in browser speech recognition. Choose a service in Settings, or use the dictation key on the system keyboard.")
          : t("No speech recognition service is configured, and this environment has no built-in browser speech recognition. Choose a speech recognition service in Settings.");
    case "not-chosen":
      return t("Voice input profiles arrived by sync, but none is chosen on this device yet. Set one as the default in the voice input settings.");
    case "network":
      if (error.detail) return error.detail;
      return t("The browser's built-in speech recognition is unavailable or cannot reach the network. You can switch to another speech recognition service in Settings.");
    case "speech-service":
      if (error.detail) return error.detail;
      return t("The built-in speech recognition is not allowed or not available in this environment. Choose another speech recognition service in Settings.");
    case "empty":
      return t("No speech was recognized.");
    case "no-speech":
      return t("No sound was heard, so the recording was not sent for recognition. Check your microphone, or lower the silence threshold in Settings.");
    case "provider":
      return error.detail ? t("Speech recognition failed: {detail}", { detail: error.detail }) : t("Speech recognition failed.");
  }
}

/** Whether an error is fixed in the voice settings, so the panel offers a link there. */
export function voiceErrorNeedsSettings(error: VoiceError): boolean {
  return error.kind === "not-configured" || error.kind === "not-chosen" || error.kind === "provider" || error.kind === "network" || error.kind === "speech-service";
}

export function terminalBlockMessage(block: TerminalVoiceBlock): string {
  switch (block) {
    case "detached":
      return t("The terminal cannot take input right now (disconnected or ended), so no text was inserted.");
    case "takeover":
      return t("AI is taking over this terminal, so no text was inserted.");
    case "copy-mode":
      return t("The terminal is in copy mode, so no text was inserted.");
    case "broadcast":
      return t("Command broadcast is on, and voice input is not written to several terminals at once. Turn off broadcast and try again, or copy the text.");
  }
}

export function cleanupNoteMessage(note: string): string {
  switch (note) {
    case "rules":
      return t("AI cleanup did not succeed, so rules were used to remove filler words, repetitions and self-corrections.");
    case "added_content":
      return t("The AI cleanup result added content that was not in what you said; the original text was kept.");
    case "dropped_content":
      return t("The AI cleanup result lost a lot of content; the original text was kept.");
    case "empty":
    case "markup":
    case "too_long":
    case "not_a_command":
    case "rejected":
      return t("The AI cleanup result is unusable; the original text was kept.");
  }
  return t("AI cleanup failed; the original text was kept: {note}", { note: translateMessage(note) });
}
