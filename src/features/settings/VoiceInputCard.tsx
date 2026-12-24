import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { useUi } from "../../app/store";
import { useSyncedRefresh } from "../../app/syncedRefresh";
import { DESKTOP, WEB } from "../../ipc/env";
import { modelApi, type ModelProfile, type ModelProfilesView } from "../../ipc/commands";
import { needsModelChoice, ReceivedModel } from "../ai/ChooseModel";
import { describeError } from "../../ui/errorText";
import { Select, type SelectOption } from "../../ui/Select";
import { SecretInput } from "../../ui/SecretInput";
import { t } from "../../i18n";
import { SyncScopeBadge } from "./SyncScopeBadge";
import { AdvancedSettings } from "./AdvancedSettings";
import { IconMic } from "../voice/voiceIcon";
import { IconClose } from "../../ui/icons";
import { useBuiltinSpeech } from "../voice/builtinSpeech";
import {
  defaultVoiceSettings,
  detectsPauses,
  emptyVoiceProfile,
  isRemoteProvider as isRemote,
  noVoiceProfileChosen,
  reusesProfileKey,
  voiceConfigApi,
  voiceSettingsOf,
  VOICE_MASKED_KEY,
  type VoiceConfig,
  type VoiceDevice,
  type VoicePreferences,
  type VoiceProfile,
  type VoiceSettings,
} from "../voice/voiceApi";
import { formatBinding, useKeybindings } from "../../app/keybindings";
import { VoiceTestControl } from "../voice/VoiceTest";

type ServiceFields = Pick<VoiceProfile, "provider" | "profileId" | "baseUrl" | "model" | "region" | "resourceId" | "appId" | "apiKey">;

// The fields a test exercises, with the profile they belong to; changing any of them makes the profile untested again.
function testedConfig(profileId: string, settings: ServiceFields): string {
  return JSON.stringify([
    profileId,
    settings.provider,
    settings.profileId,
    settings.baseUrl,
    settings.model,
    settings.region,
    settings.resourceId,
    settings.appId,
    settings.apiKey,
  ]);
}

// OpenAI-compatible transcription endpoints the card can fill in. Any other base URL works too.
const OPENAI_PRESETS: { id: string; label: string; baseUrl: string; model: string }[] = [
  { id: "openai", label: "OpenAI", baseUrl: "https://api.openai.com/v1", model: "gpt-4o-mini-transcribe" },
  { id: "groq", label: "Groq", baseUrl: "https://api.groq.com/openai/v1", model: "whisper-large-v3-turbo" },
  { id: "siliconflow", label: t("SiliconFlow"), baseUrl: "https://api.siliconflow.cn/v1", model: "FunAudioLLM/SenseVoiceSmall" },
  { id: "zhipu", label: t("Zhipu GLM-ASR"), baseUrl: "https://open.bigmodel.cn/api/paas/v4", model: "glm-asr-2512" },
  { id: "local", label: t("Local Whisper service"), baseUrl: "http://127.0.0.1:8000/v1", model: "Systran/faster-whisper-large-v3" },
];

const VOLCENGINE_RESOURCES = [
  "volc.seedasr.sauc.duration",
  "volc.seedasr.sauc.concurrent",
  "volc.bigasr.sauc.duration",
  "volc.bigasr.sauc.concurrent",
];

function isDashScope(baseUrl: string): boolean {
  try {
    const host = new URL(baseUrl).hostname.toLowerCase();
    return host === "dashscope.aliyuncs.com" || host === "dashscope-intl.aliyuncs.com";
  } catch {
    return false;
  }
}

/** Where the audio goes with these settings, for the privacy note. */
export function voiceAudioDestination(settings: Pick<VoiceProfile, "provider" | "profileId" | "baseUrl" | "region">, profiles: ModelProfile[]): string {
  const profile = profiles.find((item) => item.id === settings.profileId);
  switch (settings.provider) {
    case "openai": {
      const base = settings.profileId && profile ? profile.baseUrl : settings.baseUrl || "https://api.openai.com/v1";
      try {
        return new URL(base).host;
      } catch {
        return base;
      }
    }
    case "dashscope": {
      const intl = settings.profileId && profile ? profile.baseUrl.includes("dashscope-intl") : settings.region === "intl";
      return intl ? "dashscope-intl.aliyuncs.com" : "dashscope.aliyuncs.com";
    }
    case "volcengine":
      return "openspeech.bytedance.com";
    case "deepgram":
      return "api.deepgram.com";
    case "assemblyai":
      return "streaming.assemblyai.com";
  }
  return "";
}

// Shown, disabled, until the stored settings load, so the card keeps its layout and search anchors.
const LOADING_PROFILE: VoiceProfile = emptyVoiceProfile();
const LOADING_OPTIONS: VoiceOptions = {
  preferences: { hotwords: [], corrections: [], cleanup: "ask", cleanupProfileId: "", chatStyle: "prompt", terminalStyle: "prompt", terminalEnter: false, useContext: false, retryAttempts: 3 },
  device: { defaultProfileId: "", chatProfileId: "", terminalProfileId: "", silenceThresholdDb: -50, silenceAutoStopSeconds: 6, maxRecordingSeconds: 0, endSilenceMs: 800, sounds: false },
};

interface VoiceOptions {
  preferences: VoicePreferences;
  device: VoiceDevice;
}

function optionsOf(config: VoiceConfig): VoiceOptions {
  return { preferences: config.preferences, device: config.device };
}

function sameJSON(a: unknown, b: unknown): boolean {
  return JSON.stringify(a) === JSON.stringify(b);
}

// The options in the advanced panel that differ from their defaults.
function voiceAdvancedChanged({ preferences, device }: VoiceOptions): number {
  const defaults = defaultVoiceSettings();
  return [
    preferences.retryAttempts !== defaults.retryAttempts,
    device.silenceThresholdDb !== defaults.silenceThresholdDb,
    device.maxRecordingSeconds !== defaults.maxRecordingSeconds,
    device.endSilenceMs !== defaults.endSilenceMs,
    device.silenceAutoStopSeconds !== defaults.silenceAutoStopSeconds,
    device.sounds !== defaults.sounds,
  ].filter(Boolean).length;
}

function providerName(provider: string): string {
  switch (provider) {
    case "openai":
      return t("OpenAI-compatible");
    case "dashscope":
      return t("Alibaba Cloud Model Studio");
    case "volcengine":
      return t("Volcano Engine");
    case "deepgram":
      return "Deepgram";
    case "assemblyai":
      return "AssemblyAI";
  }
  return t("Browser recognition");
}

function SectionTitle({ title, scope }: { title: string; scope: "sync" | "local" | null }) {
  return (
    <div className="flex flex-wrap items-center gap-2 border-t border-neutral-800/60 pt-3">
      <span className="text-[12.5px] font-medium text-neutral-100">{title}</span>
      {scope && <SyncScopeBadge scope={scope} />}
    </div>
  );
}

function Row({
  label,
  setting,
  hint,
  scope,
  children,
}: {
  label: string;
  setting: string;
  hint?: ReactNode;
  scope?: "sync" | "local";
  children: ReactNode;
}) {
  return (
    <div className="flex flex-col gap-1">
      <span className="flex flex-wrap items-center gap-2 text-[12.5px] text-neutral-200" data-setting={setting}>
        {label}
        {scope && <SyncScopeBadge scope={scope} />}
      </span>
      {children}
      {hint && <p className="nx-hint">{hint}</p>}
    </div>
  );
}

// A whole-number field that accepts partial input while typing and clamps to its range when it loses focus.
function NumberField({
  label,
  value,
  min,
  max,
  onChange,
}: {
  label: string;
  value: number;
  min: number;
  max: number;
  onChange: (value: number) => void;
}) {
  const [text, setText] = useState(String(value));
  useEffect(() => setText(String(value)), [value]);
  const commit = (raw: string) => {
    const parsed = Number.parseInt(raw, 10);
    const next = Number.isFinite(parsed) ? Math.max(min, Math.min(max, parsed)) : value;
    setText(String(next));
    if (next !== value) onChange(next);
  };
  return (
    <input
      className="nx-input nx-input-sm w-28"
      type="number"
      inputMode="numeric"
      aria-label={label}
      min={min}
      max={max}
      step={1}
      value={text}
      onChange={(event) => {
        setText(event.target.value);
        const parsed = Number.parseInt(event.target.value, 10);
        if (Number.isFinite(parsed) && parsed >= min && parsed <= max && parsed !== value) onChange(parsed);
      }}
      onBlur={(event) => commit(event.target.value)}
    />
  );
}

function CorrectionsEditor({
  corrections,
  onChange,
}: {
  corrections: VoiceSettings["corrections"];
  onChange: (corrections: VoiceSettings["corrections"]) => void;
}) {
  const edit = (index: number, patch: Partial<VoiceSettings["corrections"][number]>) =>
    onChange(corrections.map((item, i) => (i === index ? { ...item, ...patch } : item)));
  return (
    <div className="flex flex-col gap-1">
      {corrections.map((item, index) => (
        <span key={index} className="flex items-center gap-1">
          <input
            className="nx-input nx-input-sm min-w-0 flex-1"
            aria-label={t("Correction {n}: recognized as", { n: index + 1 })}
            placeholder={t("Recognized as")}
            spellCheck={false}
            value={item.from}
            onChange={(event) => edit(index, { from: event.target.value })}
          />
          <span aria-hidden="true">→</span>
          <input
            className="nx-input nx-input-sm min-w-0 flex-1"
            aria-label={t("Correction {n}: change to", { n: index + 1 })}
            placeholder={t("Change to")}
            spellCheck={false}
            value={item.to}
            onChange={(event) => edit(index, { to: event.target.value })}
          />
          <button
            type="button"
            className="nx-icon-btn nx-icon-btn-sm shrink-0"
            aria-label={t("Delete correction {n}", { n: index + 1 })}
            onClick={() => onChange(corrections.filter((_, i) => i !== index))}
          >
            <IconClose size={11} />
          </button>
        </span>
      ))}
      <button
        type="button"
        className="nx-btn nx-btn-ghost nx-btn-xs self-start"
        disabled={corrections.length >= 100}
        onClick={() => onChange([...corrections, { from: "", to: "" }])}
      >
        {t("Add correction")}
      </button>
    </div>
  );
}

// VoiceInputCard configures voice input for the AI composer and terminals, laid out like the AI model profiles:
// recognition profiles (service, key or reused AI model profile, language), a default profile and an optional
// profile per scene, then the options shared by every profile. Profiles and the shared options sync with the
// account, keys encrypted like AI model keys; the profile choices and recording levels stay on this device.
export function VoiceInputCard() {
  const shortcut = useKeybindings().voiceInput;
  const pushToast = useUi((s) => s.pushToast);
  const accountEpoch = useUi((s) => s.accountEpoch);
  const [config, setConfig] = useState<VoiceConfig | null>(null);
  const [selectedId, setSelectedId] = useState("");
  const [loadedProfile, setProfileDraft] = useState<VoiceProfile | null>(null);
  const [loadedOptions, setOptionsDraft] = useState<VoiceOptions | null>(null);
  const [aiProfiles, setAiProfiles] = useState<ModelProfile[]>([]);
  const [chooseModel, setChooseModel] = useState(false);
  const [activeModel, setActiveModel] = useState<string | null>(null);
  const showModels = (overview: ModelProfilesView) => {
    setAiProfiles(overview.profiles);
    setActiveModel(overview.activeId);
    setChooseModel(needsModelChoice(overview));
  };
  const refreshModels = () => void modelApi.overview().then(showModels, () => undefined);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [savingProfile, setSavingProfile] = useState(false);
  const [savingOptions, setSavingOptions] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState<string | null>(null);
  // The token of the last successful test and the configuration it tested.
  const [verification, setVerification] = useState<{ token: string; config: string } | null>(null);
  const draft = loadedProfile ?? LOADING_PROFILE;
  const options = loadedOptions ?? LOADING_OPTIONS;
  const loaded = !!config && !!loadedProfile && !!loadedOptions;
  const savedProfile = config?.profiles.find((profile) => profile.id === selectedId) ?? null;

  // The latest values, for apply: it runs from promise callbacks after other edits.
  const editing = !!config && !!loadedProfile && !sameJSON(loadedProfile, savedProfile ?? emptyVoiceProfile());
  const latest = useRef({ config, options: loadedOptions, selectedId, profileChanged: editing });
  latest.current = { config, options: loadedOptions, selectedId, profileChanged: editing };
  // apply shows a configuration returned by the backend. Unsaved option edits survive a profile save; select picks the
  // profile to edit ("" for a new one), defaulting to the current choice while it still exists.
  const apply = useCallback((next: VoiceConfig, select?: string) => {
    const { config: previous, options: current, selectedId: currentId } = latest.current;
    if (!current || !previous || sameJSON(current, optionsOf(previous))) setOptionsDraft(optionsOf(next));
    const wanted = select ?? currentId;
    const id = next.profiles.some((profile) => profile.id === wanted) ? wanted : select === "" ? "" : next.device.defaultProfileId;
    setConfig(next);
    setSelectedId(id);
    setProfileDraft(next.profiles.find((profile) => profile.id === id) ?? emptyVoiceProfile());
  }, []);

  const load = useCallback(() => {
    let cancelled = false;
    setLoadError(null);
    Promise.all([voiceConfigApi.get(), modelApi.overview().catch(() => ({ profiles: [], activeId: null }))])
      .then(([next, overview]) => {
        if (cancelled) return;
        showModels(overview);
        latest.current = { config: null, options: null, selectedId: "", profileChanged: false };
        apply(next, next.device.defaultProfileId);
      })
      .catch((cause: unknown) => {
        if (!cancelled) setLoadError(describeError(cause));
      });
    return () => {
      cancelled = true;
    };
  }, [apply]);
  useEffect(() => {
    setConfig(null);
    setProfileDraft(null);
    setOptionsDraft(null);
    return load();
  }, [accountEpoch, load]);

  const update = (patch: Partial<VoiceProfile>) => setProfileDraft((current) => (current ? { ...current, ...patch } : current));
  const updatePreferences = (patch: Partial<VoicePreferences>) =>
    setOptionsDraft((current) => (current ? { ...current, preferences: { ...current.preferences, ...patch } } : current));
  const updateDevice = (patch: Partial<VoiceDevice>) =>
    setOptionsDraft((current) => (current ? { ...current, device: { ...current.device, ...patch } } : current));

  const profileChanged = loaded && editing;
  const optionsChanged = loaded && !!config && !sameJSON(options, optionsOf(config));
  // A profile being edited stays in the form when a sync round brings other changes.
  useSyncedRefresh(() => {
    voiceConfigApi
      .get()
      .then((next) => {
        if (!latest.current.config) return;
        if (!latest.current.profileChanged) apply(next);
        else {
          if (sameJSON(latest.current.options, optionsOf(latest.current.config))) setOptionsDraft(optionsOf(next));
          setConfig(next);
        }
      })
      .catch(() => undefined);
  });
  const verifyToken = loaded && verification?.config === testedConfig(selectedId, draft) ? verification.token : undefined;
  const verified = loaded && (!!verifyToken || (!!savedProfile?.verified && testedConfig(selectedId, savedProfile) === testedConfig(selectedId, draft)));

  const saveProfile = (profile: VoiceProfile, token?: string, quiet = false) => {
    setSavingProfile(true);
    return voiceConfigApi
      .saveProfile(profile, token)
      .then((result) => {
        apply(result.config, result.id);
        setVerification(null);
        if (!quiet) pushToast("success", t("Voice input profile saved"));
      })
      .catch((cause: unknown) => {
        if (!quiet) pushToast("error", t("Failed to save the voice input profile: {value}", { value: describeError(cause) }));
      })
      .finally(() => setSavingProfile(false));
  };
  // A test of the saved profile marks it verified at once; a test of unsaved values waits for Save.
  const onVerified = (token: string, tested: VoiceSettings) => {
    const testedId = tested.voiceProfileId ?? "";
    setVerification({ token, config: testedConfig(testedId, tested) });
    if (!savedProfile || testedId !== savedProfile.id || testedConfig(testedId, tested) !== testedConfig(savedProfile.id, savedProfile)) return;
    void saveProfile(savedProfile, token, true);
  };
  // saveOptions stores next; keepEdits carries unsaved option edits over, taking only the new default from the result.
  const saveOptions = (next: VoiceOptions, message: string, keepEdits = false) => {
    setSavingOptions(true);
    voiceConfigApi
      .saveOptions(next.preferences, next.device)
      .then((result) => {
        setConfig(result);
        setOptionsDraft((current) =>
          keepEdits && current ? { ...current, device: { ...current.device, defaultProfileId: result.device.defaultProfileId } } : optionsOf(result),
        );
        pushToast("success", message);
      })
      .catch((cause: unknown) => pushToast("error", t("Failed to save voice input settings: {value}", { value: describeError(cause) })))
      .finally(() => setSavingOptions(false));
  };
  const makeDefault = (id: string) => {
    if (!config) return;
    // Only the default changes: the stored options go with it, and unsaved edits stay in the form.
    saveOptions({ preferences: config.preferences, device: { ...config.device, defaultProfileId: id } }, t("Default voice input profile changed"), optionsChanged);
  };
  const deleteProfile = (id: string) => {
    setConfirmDelete(null);
    voiceConfigApi
      .deleteProfile(id)
      .then((next) => {
        apply(next, id === selectedId ? next.device.defaultProfileId : undefined);
        pushToast("success", t("Voice input profile deleted"));
      })
      .catch((cause: unknown) => pushToast("error", t("Failed to delete the voice input profile: {value}", { value: describeError(cause) })));
  };
  const select = (id: string) => {
    setSelectedId(id);
    setProfileDraft(config?.profiles.find((profile) => profile.id === id) ?? emptyVoiceProfile());
    setVerification(null);
  };

  // DashScope's OpenAI-compatible mode has no /audio/transcriptions; its profiles are offered under DashScope instead.
  const openaiProfiles = aiProfiles.filter((profile) => !profile.provider && !isDashScope(profile.baseUrl));
  const dashscopeProfiles = aiProfiles.filter((profile) => isDashScope(profile.baseUrl));
  const reusable = draft.provider === "openai" ? openaiProfiles : draft.provider === "dashscope" ? dashscopeProfiles : [];
  const builtin = useBuiltinSpeech();
  const providerOptions: SelectOption[] = [
    {
      value: "browser",
      label: builtin.label,
      description: builtin.description,
    },
    { value: "openai", label: t("OpenAI-compatible transcription API"), description: t("OpenAI, Groq, SiliconFlow, Zhipu or local Whisper; recognizes after you finish speaking") },
    { value: "dashscope", label: t("Alibaba Cloud Model Studio Qwen3-ASR"), description: t("Real-time recognition; text appears as you speak") },
    { value: "volcengine", label: t("Volcano Engine Doubao speech recognition"), description: t("Real-time recognition; text appears as you speak") },
    { value: "deepgram", label: "Deepgram", description: t("Real-time recognition; text appears as you speak") },
    { value: "assemblyai", label: "AssemblyAI", description: t("Real-time recognition; text appears as you speak") },
  ];
  const keySourceOptions: SelectOption[] = [
    { value: "", label: t("Enter a key separately") },
    ...reusable.map((profile) => ({ value: profile.id, label: t("Reuse AI model profile \"{name}\"", { name: profile.name }) })),
  ];
  const languageOptions: SelectOption[] = [
    { value: "", label: t("Auto-detect") },
    { value: "zh", label: t("Chinese") },
    { value: "en", label: "English" },
    { value: "yue", label: t("Cantonese") },
    { value: "ja", label: "日本語" },
    { value: "ko", label: "한국어" },
  ];
  const cleanupOptions: SelectOption[] = [
    { value: "ask", label: t("On demand"), description: t("After recognition, clean up with AI in one click") },
    { value: "auto", label: t("Automatic"), description: t("AI cleans up the text automatically after recognition; you can switch back to the original") },
    { value: "off", label: t("Close"), description: t("Use only the recognized text") },
  ];
  const cleanupProfileOptions: SelectOption[] = [
    { value: "", label: t("Currently enabled model") },
    ...aiProfiles.map((profile) => ({ value: profile.id, label: profile.name })),
  ];
  const chatStyleOptions: SelectOption[] = [
    { value: "prompt", label: t("Prompt"), description: t("Good for asking AI questions; keeps paths, commands and code as they are") },
    { value: "plain", label: t("Plain dictation"), description: t("Only removes filler words and adds punctuation") },
  ];
  const terminalStyleOptions: SelectOption[] = [
    { value: "prompt", label: t("Prompt"), description: t("Good for talking to coding assistants such as Claude Code and Codex") },
    { value: "plain", label: t("Plain dictation"), description: t("Only removes filler words and adds punctuation") },
    { value: "command", label: t("Generate command"), description: t("Turn what you say into a command; it is not run automatically after insertion") },
  ];
  const sceneOptions: SelectOption[] = [
    { value: "", label: t("Use the default profile") },
    ...(config?.profiles ?? []).map((profile) => ({ value: profile.id, label: profile.name })),
  ];
  const profiles = config?.profiles ?? [];
  const defaultId = config?.device.defaultProfileId ?? "";

  const destination = voiceAudioDestination(draft, aiProfiles);
  return (
    <section id="settings-voice" className="nx-card scroll-mt-12">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconMic size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Voice input")}</span>
      </div>
      <p className="nx-hint mb-3.5">
        {t("Tap the microphone in the AI input box or a terminal to speak, or hold it to talk while held. The shortcut ({shortcut}, changed under Shortcuts) works anywhere in the window: the text goes into the focused terminal, AI input box or text field, and to the clipboard when none is focused. In a terminal the recognized text is only inserted, never run automatically.", {
          shortcut: formatBinding(shortcut),
        })}
      </p>
      {loadError && (
        <div role="alert" className="nx-alert nx-alert-danger mb-2 flex flex-wrap items-center gap-2">
          <span className="min-w-0 flex-1 break-words">{t("Failed to load voice input settings: {loadError}", { loadError })}</span>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => load()}>
            {t("Retry")}
          </button>
        </div>
      )}
      <fieldset className="m-0 min-w-0 border-0 p-0" disabled={!loaded}>
        <div className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-[12.5px] font-medium text-neutral-100" data-setting="voice-profiles">
              {t("Recognition profiles")}
            </span>
            <SyncScopeBadge scope="sync" />
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs ml-auto" onClick={() => select("")}>
              {t("Add profile")}
            </button>
          </div>
          {config && noVoiceProfileChosen(config) && <p className="text-[12px] text-amber-300">{t("None of these profiles is used on this device yet, because profiles that arrive by sync wait for your choice. Check one and choose \"Set as default\". The service of the profile hears what you say.")}</p>}
          {profiles.length === 0 ? (
            <p className="nx-hint">{t("No profile yet: voice input uses the browser's built-in recognition until you save one.")}</p>
          ) : (
            <ul className="m-0 flex list-none flex-col gap-1 p-0" aria-label={t("Recognition profiles")}>
              {profiles.map((profile) => (
                <li
                  key={profile.id}
                  data-voice-profile={profile.id}
                  className={`flex flex-wrap items-center gap-2 rounded px-2 py-1.5 ${profile.id === selectedId ? "bg-neutral-800/60" : ""}`}
                >
                  <button type="button" className="min-w-0 flex-1 truncate text-left text-[12.5px] text-neutral-200" onClick={() => select(profile.id)}>
                    {profile.name}
                    <span className="nx-hint ml-2">{providerName(profile.provider)}</span>
                  </button>
                  {profile.id === defaultId && <span className="nx-badge">{t("Default")}</span>}
                  {profile.id === config?.device.chatProfileId && <span className="nx-badge">{t("AI input box")}</span>}
                  {profile.id === config?.device.terminalProfileId && <span className="nx-badge">{t("Terminal")}</span>}
                  {isRemote(profile.provider) && profile.verified && <span className="text-[11.5px] text-green-300">{t("Verified")}</span>}
                  {profile.id !== defaultId && (
                    <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={savingOptions} onClick={() => makeDefault(profile.id)}>
                      {t("Set as default")}
                    </button>
                  )}
                  {confirmDelete === profile.id ? (
                    <button type="button" className="nx-btn nx-btn-danger nx-btn-xs" onClick={() => deleteProfile(profile.id)}>
                      {t("Confirm delete")}
                    </button>
                  ) : (
                    <button
                      type="button"
                      className="nx-btn nx-btn-ghost nx-btn-xs"
                      aria-label={t("Delete profile {name}", { name: profile.name })}
                      onClick={() => setConfirmDelete(profile.id)}
                    >
                      {t("Delete")}
                    </button>
                  )}
                </li>
              ))}
            </ul>
          )}

          <div className="flex flex-col gap-3 rounded border border-neutral-800/60 p-3" data-voice-editor={selectedId || "new"}>
            <span className="text-[12.5px] text-neutral-300">
              {selectedId ? t("Edit profile \"{name}\"", { name: savedProfile?.name ?? "" }) : t("New profile")}
            </span>
            <Row label={t("Profile name")} setting="voice-profile-name">
              <input
                className="nx-input nx-input-sm"
                aria-label={t("Profile name")}
                placeholder={providerName(draft.provider)}
                value={draft.name}
                maxLength={80}
                onChange={(event) => update({ name: event.target.value })}
              />
            </Row>
            <Row label={t("Recognition service")} setting="voice-provider">
              <Select
                ariaLabel={t("Recognition service")}
                value={draft.provider}
                options={providerOptions}
                // A stored key and model name belong to their service; switching services starts without them (the backend
                // agrees about the key), and switching back to the saved service restores them.
                onChange={(provider) => {
                  const same = savedProfile !== null && provider === savedProfile.provider;
                  update({ provider, profileId: "", apiKey: same ? savedProfile.apiKey : "", model: same ? savedProfile.model : "" });
                }}
              />
            </Row>

            {reusesProfileKey(draft.provider) && (
              <Row
                label={t("Key source")}
                setting="voice-key-source"
                hint={
                  reusable.length === 0
                    ? draft.provider === "openai"
                      ? t("There is no OpenAI-compatible model profile to reuse; just enter the details separately.")
                      : t("There is no model profile whose endpoint is Alibaba Cloud Model Studio (DashScope); just enter the details separately.")
                    : t("Reusing a profile uses its endpoint URL, API Key and proxy, so you do not need to enter them again.")
                }
              >
                <Select ariaLabel={t("Key source")} value={draft.profileId} options={keySourceOptions} onChange={(profileId) => update({ profileId })} />
              </Row>
            )}

            {draft.provider === "openai" && (
              <>
                {!draft.profileId && (
                  <Row label={t("Endpoint URL")} setting="voice-base-url" hint={t("Must support /audio/transcriptions. A local Whisper service does not need a key.")}>
                    <input
                      className="nx-input nx-input-sm"
                      aria-label={t("Endpoint URL")}
                      placeholder="https://api.openai.com/v1"
                      value={draft.baseUrl}
                      spellCheck={false}
                      autoCapitalize="none"
                      onChange={(event) => update({ baseUrl: event.target.value })}
                    />
                    <span className="flex flex-wrap gap-1">
                      {OPENAI_PRESETS.map((preset) => (
                        <button
                          key={preset.id}
                          type="button"
                          className="nx-btn nx-btn-ghost nx-btn-xs"
                          onClick={() => update({ baseUrl: preset.baseUrl, model: preset.model })}
                        >
                          {preset.label}
                        </button>
                      ))}
                    </span>
                  </Row>
                )}
                <Row label={t("Transcription model")} setting="voice-model" hint={t("Leave empty to use whisper-1.")}>
                  <input
                    className="nx-input nx-input-sm"
                    aria-label={t("Transcription model")}
                    placeholder="whisper-1"
                    value={draft.model}
                    spellCheck={false}
                    autoCapitalize="none"
                    onChange={(event) => update({ model: event.target.value })}
                  />
                </Row>
              </>
            )}

            {draft.provider === "dashscope" && !draft.profileId && (
              <Row label={t("Region")} setting="voice-region" hint={t("The key must match the region.")}>
                <Select
                  ariaLabel={t("Region")}
                  value={draft.region}
                  options={[
                    { value: "", label: t("North China 2 (Beijing)") },
                    { value: "intl", label: t("Singapore (international)") },
                  ]}
                  onChange={(region) => update({ region })}
                />
              </Row>
            )}

            {draft.provider === "volcengine" && (
              <>
                <Row label={t("Resource")} setting="voice-resource" hint={t("Must match the streaming speech recognition resource enabled in the console.")}>
                  <Select
                    ariaLabel={t("Resource")}
                    value={draft.resourceId || VOLCENGINE_RESOURCES[0]}
                    options={VOLCENGINE_RESOURCES.map((value) => ({ value, label: value }))}
                    onChange={(resourceId) => update({ resourceId })}
                  />
                </Row>
                <Row label={t("App ID (legacy console)")} setting="voice-app-id" hint={t("An API Key from the new console does not need an App ID. For the legacy console, enter the App ID and the Access Token below.")}>
                  <input
                    className="nx-input nx-input-sm"
                    aria-label={t("App ID")}
                    value={draft.appId}
                    spellCheck={false}
                    autoCapitalize="none"
                    onChange={(event) => update({ appId: event.target.value })}
                  />
                </Row>
              </>
            )}

            {draft.provider === "deepgram" && (
              <Row label={t("Recognition model")} setting="voice-deepgram-model" hint={t("When empty, nova-3 is used; nova-3 supports hotword hints, and detects multiple languages automatically when no recognition language is selected.")}>
                <input
                  className="nx-input nx-input-sm"
                  aria-label={t("Recognition model")}
                  placeholder="nova-3"
                  value={draft.model}
                  spellCheck={false}
                  autoCapitalize="none"
                  onChange={(event) => update({ model: event.target.value })}
                />
              </Row>
            )}

            {draft.provider === "assemblyai" && (
              <Row
                label={t("Recognition model")}
                setting="voice-assemblyai-model"
                hint={t("When empty, AssemblyAI's default real-time model is used. The recognition language set above is not sent to AssemblyAI.")}
              >
                <input
                  className="nx-input nx-input-sm"
                  aria-label={t("Recognition model")}
                  placeholder="universal-3-6-pro"
                  value={draft.model}
                  spellCheck={false}
                  autoCapitalize="none"
                  onChange={(event) => update({ model: event.target.value })}
                />
              </Row>
            )}

            {draft.provider !== "browser" && !(draft.profileId && reusesProfileKey(draft.provider)) && (
              <Row
                label={draft.provider === "volcengine" && draft.appId ? t("Access Token") : t("API Key")}
                setting="voice-api-key"
                hint={t("Stored encrypted; recording never sends it to the browser. With voice input sync on, it is included in the account's encrypted sync data, which in browser mode the browser encrypts before uploading.")}
              >
                <SecretInput
                  className="nx-input-sm"
                  aria-label={t("API Key")}
                  value={draft.apiKey}
                  placeholder={draft.provider === "openai" ? t("Can be left empty for a local service") : ""}
                  onChange={(apiKey) => update({ apiKey })}
                />
                {draft.apiKey === VOICE_MASKED_KEY && savedProfile?.apiKey === VOICE_MASKED_KEY && savedProfile.provider === draft.provider && (
                  <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs self-start" onClick={() => update({ apiKey: "" })}>
                    {t("Clear the saved key")}
                  </button>
                )}
              </Row>
            )}

            <Row label={t("Recognition language")} setting="voice-language">
              <Select ariaLabel={t("Recognition language")} value={draft.language} options={languageOptions} onChange={(language) => update({ language })} />
            </Row>

            <div className="nx-hint flex flex-col gap-1" data-setting="voice-privacy">
              <span>
                {draft.provider === "browser"
                  ? builtin.privacy
                  : WEB
                    ? t("While recording, the audio is relayed in real time through your NexTerm server to {destination}. It is not saved to disk or logs.", { destination })
                    : t("While recording, NexTerm sends the audio to {destination} in real time. It is not saved to disk or logs.", { destination })}
              </span>
              {options.preferences.cleanup !== "off" && <span>{t("AI cleanup sends the recognized text (not the audio) to the selected AI model and applies your AI data masking settings.")}</span>}
              <span>{t("On phones and tablets, the dictation key of the system keyboard also works directly in the input box.")}</span>
            </div>

            <div className="flex flex-col gap-1.5">
              <span className="flex items-center gap-2 text-[12.5px] text-neutral-200">
                {t("Test microphone and recognition service")}
                {isRemote(draft.provider) && (
                  <span className={verified ? "text-green-300" : "text-[var(--nx-fg-tertiary)]"} data-testid="voice-verified">
                    {verified ? t("Verified") : t("Not verified")}
                  </span>
                )}
              </span>
              <VoiceTestControl draft={voiceSettingsOf({ ...draft, id: selectedId }, options.preferences, options.device)} disabled={!loaded} onVerified={onVerified} />
            </div>

            <div className="flex justify-end gap-2">
              {selectedId === "" && profiles.length > 0 && (
                <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => select(defaultId)}>
                  {t("Cancel")}
                </button>
              )}
              <button
                type="button"
                className="nx-btn nx-btn-outline nx-btn-sm"
                data-action="save-voice-profile"
                disabled={(!profileChanged && selectedId !== "") || savingProfile}
                onClick={() => void saveProfile({ ...draft, id: selectedId }, verifyToken)}
              >
                {savingProfile ? t("Saving…") : selectedId ? t("Save profile") : t("Add profile")}
              </button>
            </div>
          </div>

          <SectionTitle title={t("Profile for each scene")} scope={DESKTOP ? "local" : null} />
          <div className="grid gap-3 sm:grid-cols-2">
            <Row label={t("Profile for the AI input box")} setting="voice-chat-profile">
              <Select ariaLabel={t("Profile for the AI input box")} value={options.device.chatProfileId} options={sceneOptions} onChange={(chatProfileId) => updateDevice({ chatProfileId })} />
            </Row>
            <Row label={t("Profile for terminals")} setting="voice-terminal-profile">
              <Select ariaLabel={t("Profile for terminals")} value={options.device.terminalProfileId} options={sceneOptions} onChange={(terminalProfileId) => updateDevice({ terminalProfileId })} />
            </Row>
          </div>

          <SectionTitle title={t("Shared options")} scope="sync" />
          <div className="grid gap-3 sm:grid-cols-2">
            <Row
              label={t("Hotwords")}
              setting="voice-hotwords"
              hint={t("One proper noun, command or name per line (up to 64). The recognition service and AI cleanup will spell them as written here.")}
            >
              <textarea
                className="nx-input nx-input-sm min-h-[84px] font-mono"
                aria-label={t("Hotwords")}
                spellCheck={false}
                autoCapitalize="none"
                placeholder={"NexTerm\nkubectl\nClaude Code"}
                value={options.preferences.hotwords.join("\n")}
                onChange={(event) => updatePreferences({ hotwords: event.target.value.split("\n") })}
              />
            </Row>
            <Row label={t("Corrections")} setting="voice-corrections" hint={t("When the text on the left appears in the recognition result, it is replaced with the text on the right (English matches whole words, case-insensitive).")}>
              <CorrectionsEditor corrections={options.preferences.corrections} onChange={(corrections) => updatePreferences({ corrections })} />
            </Row>
            <Row label={t("AI cleanup")} setting="voice-cleanup" hint={t("Removes filler words, repetitions and slips, adds punctuation, and keeps the meaning and language.")}>
              <Select ariaLabel={t("AI cleanup")} value={options.preferences.cleanup} options={cleanupOptions} onChange={(cleanup) => updatePreferences({ cleanup })} />
            </Row>
            <Row label={t("Model used for cleanup")} setting="voice-cleanup-model">
              <Select
                ariaLabel={t("Model used for cleanup")}
                value={options.preferences.cleanupProfileId}
                options={cleanupProfileOptions}
                disabled={options.preferences.cleanup === "off"}
                onChange={(cleanupProfileId) => updatePreferences({ cleanupProfileId })}
              />
              {chooseModel && options.preferences.cleanup !== "off" && !options.preferences.cleanupProfileId && <p className="nx-hint mt-1 text-amber-300">{t("A model has to be chosen on this device: the ones here came from your encrypted account. Until then nothing can be tidied. Choose one here, or a default in the AI model settings.")}</p>}
              {options.preferences.cleanup !== "off" && <ReceivedModel profile={aiProfiles.find(({ id }) => id === options.preferences.cleanupProfileId)} activeId={activeModel} onAllowed={refreshModels} />}
            </Row>
            <Row label={t("Cleanup mode for the AI input box")} setting="voice-chat-style">
              <Select ariaLabel={t("Cleanup mode for the AI input box")} value={options.preferences.chatStyle} options={chatStyleOptions} onChange={(chatStyle) => updatePreferences({ chatStyle })} />
            </Row>
            <Row label={t("Cleanup mode in terminals")} setting="voice-terminal-style">
              <Select
                ariaLabel={t("Cleanup mode in terminals")}
                value={options.preferences.terminalStyle}
                options={terminalStyleOptions}
                onChange={(terminalStyle) => updatePreferences({ terminalStyle })}
              />
            </Row>
          </div>

          <label className="flex cursor-pointer items-center gap-3">
            <div className="min-w-0 flex-1">
              <div className="text-[12.5px] text-neutral-200" data-setting="voice-terminal-enter">
                {t("Press Enter after inserting")}
              </div>
              <p className="nx-hint mt-0.5">
                {t("When on, recognized text inserted into a terminal is submitted immediately, so a misheard phrase is also run or sent. Generated commands never press Enter automatically.")}
              </p>
            </div>
            <input
              type="checkbox"
              className="h-4 w-4 shrink-0"
              aria-label={t("Press Enter after inserting")}
              checked={options.preferences.terminalEnter}
              onChange={(event) => updatePreferences({ terminalEnter: event.target.checked })}
            />
          </label>

          <label className="flex cursor-pointer items-center gap-3">
            <div className="min-w-0 flex-1">
              <div className="text-[12.5px] text-neutral-200" data-setting="voice-context">
                {t("Use context")}
              </div>
              <p className="nx-hint mt-0.5">
                {t("When on, the terminal's recent output or the last few turns of the AI conversation are sent to the speech recognition service (currently used only by Volcengine) and to the AI model used for cleanup, to help recognize commands, paths and names. Common secrets are removed before sending, and AI data masking settings apply.")}
              </p>
            </div>
            <input
              type="checkbox"
              className="h-4 w-4 shrink-0"
              aria-label={t("Use context")}
              checked={options.preferences.useContext}
              onChange={(event) => updatePreferences({ useContext: event.target.checked })}
            />
          </label>

          <AdvancedSettings panel="voice-advanced" className="border-t border-neutral-800/60 pt-3" changed={loaded ? voiceAdvancedChanged(options) : undefined}>
            <div className="mt-3 flex flex-col gap-3">
              <div className="grid gap-3 sm:grid-cols-2">
                <Row
                  label={t("Attempts when an upload fails")}
                  setting="voice-retry"
                  scope="sync"
                  hint={t("For OpenAI-compatible transcription. Retries automatically on timeouts, connection failures, rate limiting (429) or server errors (5xx); other errors are not retried.")}
                >
                  <NumberField
                    label={t("Attempts when an upload fails")}
                    value={options.preferences.retryAttempts}
                    min={1}
                    max={5}
                    onChange={(retryAttempts) => updatePreferences({ retryAttempts })}
                  />
                </Row>
              </div>
              <SectionTitle title={t("Recording on this device")} scope={DESKTOP ? "local" : null} />
              <div className="grid gap-3 sm:grid-cols-2">
                <Row label={t("Silence threshold (dBFS)")} setting="voice-silence-threshold" hint={t("Volume below this value counts as silence; a recording that is silent throughout is not sent for recognition. Raise it in noisy environments.")}>
                  <NumberField
                    label={t("Silence threshold (dBFS)")}
                    value={options.device.silenceThresholdDb}
                    min={-70}
                    max={-20}
                    onChange={(silenceThresholdDb) => updateDevice({ silenceThresholdDb })}
                  />
                </Row>
                <Row
                  label={t("Maximum recording length (seconds)")}
                  setting="voice-max-recording"
                  hint={t("0 uses the service's own limit: Zhipu GLM-ASR 30 seconds, other upload recognition 10 minutes, real-time recognition 60 minutes.")}
                >
                  <NumberField
                    label={t("Maximum recording length (seconds)")}
                    value={options.device.maxRecordingSeconds}
                    min={0}
                    max={3600}
                    onChange={(maxRecordingSeconds) => updateDevice({ maxRecordingSeconds })}
                  />
                </Row>
                <Row
                  label={t("Sentence pause (ms)")}
                  setting="voice-end-silence"
                  hint={
                    detectsPauses(draft.provider)
                      ? t("How long a pause in real-time recognition ends a sentence. Increase it if you pause often while speaking, decrease it for faster text. Range 300 to 5000, default 800.")
                      : t("Applies to real-time recognition services only.")
                  }
                >
                  <NumberField
                    label={t("Sentence pause (ms)")}
                    value={options.device.endSilenceMs}
                    min={300}
                    max={5000}
                    onChange={(endSilenceMs) => updateDevice({ endSilenceMs })}
                  />
                </Row>
                <Row label={t("Auto-stop on silence (seconds)")} setting="voice-silence-stop" hint={t("Recording ends automatically after this long without sound; 0 means never end automatically.")}>
                  <NumberField
                    label={t("Auto-stop on silence (seconds)")}
                    value={options.device.silenceAutoStopSeconds}
                    min={0}
                    max={60}
                    onChange={(silenceAutoStopSeconds) => updateDevice({ silenceAutoStopSeconds })}
                  />
                </Row>
              </div>

              <label className="flex cursor-pointer items-center gap-3">
                <div className="min-w-0 flex-1">
                  <div className="text-[12.5px] text-neutral-200" data-setting="voice-sounds">
                    {t("Cue sounds")}
                  </div>
                  <p className="nx-hint mt-0.5">{t("Plays a short sound when recording starts, ends or is canceled. Press Esc while recording to cancel.")}</p>
                </div>
                <input
                  type="checkbox"
                  className="h-4 w-4 shrink-0"
                  aria-label={t("Cue sounds")}
                  checked={options.device.sounds}
                  onChange={(event) => updateDevice({ sounds: event.target.checked })}
                />
              </label>
            </div>
          </AdvancedSettings>

          <div className="flex justify-end">
            <button
              type="button"
              className="nx-btn nx-btn-outline nx-btn-sm"
              data-action="save-voice-options"
              disabled={!optionsChanged || savingOptions}
              onClick={() => saveOptions(options, t("Voice input settings saved"))}
            >
              {savingOptions ? t("Saving…") : t("Save")}
            </button>
          </div>
        </div>
      </fieldset>
    </section>
  );
}
