import { call } from "../../ipc/commands";
import type {
  VoiceAppendDTO,
  VoiceCleanupDTO,
  VoiceFinalizeDTO,
  VoiceSettingsDTO,
  VoiceStartDTO,
  VoiceStopDTO,
} from "../../ipc/generated/types";

export type VoiceSettings = VoiceSettingsDTO;
export type VoiceProvider = "browser" | "openai" | "dashscope" | "volcengine" | "deepgram" | "assemblyai";
export type VoiceCleanupMode = "off" | "auto" | "ask";
export type VoiceStyle = "prompt" | "plain" | "command";
export type VoiceTarget = "chat" | "terminal";

/** The settings before the user chooses anything, matching the backend's defaults. */
export function defaultVoiceSettings(): VoiceSettings {
  return {
    provider: "browser",
    profileId: "",
    baseUrl: "",
    apiKey: "",
    appId: "",
    model: "",
    region: "",
    resourceId: "",
    language: "",
    cleanup: "ask",
    cleanupProfileId: "",
    chatStyle: "prompt",
    terminalStyle: "prompt",
    terminalEnter: false,
    retryAttempts: 3,
    silenceThresholdDb: -50,
    silenceAutoStopSeconds: 6,
    maxRecordingSeconds: 0,
    endSilenceMs: 800,
    sounds: false,
    verified: false,
    hotwords: [],
    corrections: [],
    useContext: false,
  };
}

/** The backend shows a stored key as this mask; sending it back keeps the key. */
export const VOICE_MASKED_KEY = "••••••••••••";

export interface VoiceApi {
  settings: () => Promise<VoiceSettings>;
  saveSettings: (settings: VoiceSettings) => Promise<VoiceSettings>;
  /** Starts a session; test runs it with unsaved settings from the settings card. */
  start: (options?: { language?: string; test?: VoiceSettings; context?: string }) => Promise<VoiceStartDTO>;
  append: (sessionId: string, seq: number, audio: string) => Promise<VoiceAppendDTO>;
  stop: (sessionId: string) => Promise<VoiceStopDTO>;
  /** Applies the correction table to a transcript of the browser's own recognizer; test uses unsaved settings. */
  finalize: (text: string, test?: VoiceSettings) => Promise<VoiceFinalizeDTO>;
  cancel: (sessionId: string) => Promise<unknown>;
  /** context is recent terminal output or conversation; the backend uses it only when the settings turn it on. */
  cleanup: (text: string, target: VoiceTarget, style?: VoiceStyle, context?: string) => Promise<VoiceCleanupDTO>;
}

export const voiceApi: VoiceApi = {
  settings: () => call("voice_settings_get", {}),
  saveSettings: (settings) => call("voice_settings_set", { ...settings }),
  start: (options = {}) => call("voice_start", { ...options }),
  append: (sessionId, seq, audio) => call("voice_append", { sessionId, seq, audio }),
  stop: (sessionId) => call("voice_stop", { sessionId }),
  finalize: (text, test) => call("voice_finalize", test ? { text, test } : { text }),
  cancel: (sessionId) => call("voice_cancel", { sessionId }),
  cleanup: (text, target, style, context) =>
    call("voice_cleanup", { text, target, ...(style ? { style } : {}), ...(context ? { context } : {}) }),
};

/** Whether the provider detects the end of an utterance while streaming, so the pause setting applies to it. */
export function detectsPauses(provider: string): boolean {
  return provider === "dashscope" || provider === "volcengine" || provider === "deepgram" || provider === "assemblyai";
}

/** Whether the provider can borrow the key of an AI model profile instead of a key of its own. */
export function reusesProfileKey(provider: string): boolean {
  return provider === "openai" || provider === "dashscope";
}

export function isRemoteProvider(provider: string): boolean {
  return provider === "openai" || detectsPauses(provider);
}

// Settings are read at the start of every recording, so an edit in the settings card applies to the next one. The
// card publishes its saved value here so open composers and terminals pick it up without a reload.
type SettingsListener = (settings: VoiceSettings) => void;
const settingsListeners = new Set<SettingsListener>();

export function publishVoiceSettings(settings: VoiceSettings): void {
  for (const listener of settingsListeners) listener(settings);
}

export function onVoiceSettings(listener: SettingsListener): () => void {
  settingsListeners.add(listener);
  return () => {
    settingsListeners.delete(listener);
  };
}
