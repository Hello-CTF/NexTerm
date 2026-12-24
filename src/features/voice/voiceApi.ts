import { call } from "../../ipc/commands";
import type {
  VoiceAppendDTO,
  VoiceCleanupDTO,
  VoiceConfigDTO,
  VoiceDeviceDTO,
  VoiceFinalizeDTO,
  VoicePreferencesDTO,
  VoiceProfileDTO,
  VoiceProfileSaveDTO,
  VoiceSettingsDTO,
  VoiceStartDTO,
  VoiceStopDTO,
} from "../../ipc/generated/types";

/** The effective settings of one recording: a profile, the synced preferences and this device's options together. */
export type VoiceSettings = VoiceSettingsDTO;
/** One recognition service configuration; it syncs with the account, its key encrypted. */
export type VoiceProfile = VoiceProfileDTO;
/** Options shared by every profile; they sync with the account. */
export type VoicePreferences = VoicePreferencesDTO;
/** Options kept on this device: the profile of each scene and the recording levels. */
export type VoiceDevice = VoiceDeviceDTO;
export type VoiceConfig = VoiceConfigDTO;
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

/** A new profile before the user fills anything in. */
export function emptyVoiceProfile(): VoiceProfile {
  return { id: "", name: "", provider: "browser", profileId: "", baseUrl: "", apiKey: "", appId: "", model: "", region: "", resourceId: "", language: "", verified: false };
}

/** The effective settings a profile records with under the given options, as a test sends them. */
export function voiceSettingsOf(profile: VoiceProfile, preferences: VoicePreferences, device: VoiceDevice): VoiceSettings {
  const { id, verified } = profile;
  return {
    provider: profile.provider,
    profileId: profile.profileId,
    baseUrl: profile.baseUrl,
    apiKey: profile.apiKey,
    appId: profile.appId,
    model: profile.model,
    region: profile.region,
    resourceId: profile.resourceId,
    language: profile.language,
    ...preferences,
    silenceThresholdDb: device.silenceThresholdDb,
    silenceAutoStopSeconds: device.silenceAutoStopSeconds,
    maxRecordingSeconds: device.maxRecordingSeconds,
    endSilenceMs: device.endSilenceMs,
    sounds: device.sounds,
    verified,
    ...(id ? { voiceProfileId: id } : {}),
  };
}

/** The backend shows a stored key as this mask; sending it back keeps the key. */
export const VOICE_MASKED_KEY = "••••••••••••";

export interface VoiceApi {
  /** The effective settings of a scene; without a target, of the default profile. */
  settings: (target?: VoiceTarget) => Promise<VoiceSettings>;
  /** Starts a session with the target's profile; test runs it with unsaved settings from the settings card. */
  start: (options?: { target?: VoiceTarget; language?: string; test?: VoiceSettings; context?: string }) => Promise<VoiceStartDTO>;
  append: (sessionId: string, seq: number, audio: string) => Promise<VoiceAppendDTO>;
  stop: (sessionId: string) => Promise<VoiceStopDTO>;
  /** Applies the correction table to a transcript of the browser's own recognizer; test uses unsaved settings. */
  finalize: (text: string, test?: VoiceSettings) => Promise<VoiceFinalizeDTO>;
  cancel: (sessionId: string) => Promise<unknown>;
  /** context is recent terminal output or conversation; the backend uses it only when the settings turn it on. */
  cleanup: (text: string, target: VoiceTarget, style?: VoiceStyle, context?: string) => Promise<VoiceCleanupDTO>;
}

export const voiceApi: VoiceApi = {
  settings: (target) => call("voice_settings_get", target ? { target } : {}),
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

/** Whether there are profiles but none that this scene would use, because nobody chose one on this device yet. */
export function noVoiceProfileChosen({ profiles, device }: VoiceConfig, target?: VoiceTarget): boolean {
  const scene = target === "chat" ? device.chatProfileId : target === "terminal" ? device.terminalProfileId : "";
  return profiles.length > 0 && !profiles.some(({ id }) => id === device.defaultProfileId || id === scene);
}

export async function voiceProfileNotChosen(target: VoiceTarget): Promise<boolean> {
  return noVoiceProfileChosen(await voiceConfigApi.get(), target);
}

/** The settings card's calls: profiles, synced preferences and device options. */
export const voiceConfigApi = {
  get: (): Promise<VoiceConfig> => call("voice_config_get", {}),
  saveProfile: (profile: VoiceProfile, verifyToken?: string): Promise<VoiceProfileSaveDTO> =>
    call("voice_profile_save", verifyToken ? { profile, verifyToken } : { profile }),
  deleteProfile: (id: string): Promise<VoiceConfig> => call("voice_profile_delete", { id }),
  saveOptions: (preferences: VoicePreferences, device: VoiceDevice): Promise<VoiceConfig> => call("voice_options_set", { preferences, device }),
};
