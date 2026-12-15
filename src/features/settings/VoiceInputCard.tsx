import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { useUi } from "../../app/store";
import { DESKTOP, WEB } from "../../ipc/env";
import { modelApi, type ModelProfile } from "../../ipc/commands";
import { describeError } from "../../ui/errorText";
import { Select, type SelectOption } from "../../ui/Select";
import { t } from "../../i18n";
import { SyncScopeBadge } from "./SyncScopeBadge";
import { IconMic } from "../voice/voiceIcon";
import { IconClose } from "../../ui/icons";
import { browserSpeechAvailable } from "../voice/browserSpeech";
import { defaultVoiceSettings, detectsPauses, isRemoteProvider as isRemote, reusesProfileKey, publishVoiceSettings, voiceApi, VOICE_MASKED_KEY, type VoiceSettings } from "../voice/voiceApi";
import { voiceShortcutLabel } from "../voice/voiceShortcut";
import { VoiceTestControl } from "../voice/VoiceTest";

// The fields a test exercises; changing any of them makes the configuration untested again.
function testedConfig(settings: VoiceSettings): string {
  return JSON.stringify([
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
export function voiceAudioDestination(settings: VoiceSettings, profiles: ModelProfile[]): string {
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
const LOADING_SETTINGS: VoiceSettings = defaultVoiceSettings();

function Row({ label, setting, hint, children }: { label: string; setting: string; hint?: ReactNode; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-1">
      <span className="text-[12.5px] text-neutral-200" data-setting={setting}>
        {label}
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

// VoiceInputCard configures voice input for the AI composer and terminals: the recognition service, its key (or an AI
// model profile whose key it reuses), the language and the AI cleanup. The desktop keeps it on this device, the
// server per account; it does not sync, and the key is stored encrypted like AI model keys.
export function VoiceInputCard() {
  const pushToast = useUi((s) => s.pushToast);
  const accountEpoch = useUi((s) => s.accountEpoch);
  const [saved, setSaved] = useState<VoiceSettings | null>(null);
  const [loaded, setDraft] = useState<VoiceSettings | null>(null);
  const draft = loaded ?? LOADING_SETTINGS;
  const [profiles, setProfiles] = useState<ModelProfile[]>([]);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  // The token of the last successful test and the configuration it tested.
  const [verification, setVerification] = useState<{ token: string; config: string } | null>(null);

  const load = useCallback(() => {
    let cancelled = false;
    setLoadError(null);
    Promise.all([voiceApi.settings(), modelApi.overview().catch(() => ({ profiles: [], activeId: null }))])
      .then(([settings, overview]) => {
        if (cancelled) return;
        setSaved(settings);
        setDraft(settings);
        setProfiles(overview.profiles);
      })
      .catch((cause: unknown) => {
        if (!cancelled) setLoadError(describeError(cause));
      });
    return () => {
      cancelled = true;
    };
  }, []);
  useEffect(() => {
    setSaved(null);
    setDraft(null);
    return load();
  }, [accountEpoch, load]);

  const update = (patch: Partial<VoiceSettings>) => setDraft((current) => (current ? { ...current, ...patch } : current));
  // A test of the saved settings marks them verified at once; a test of unsaved ones waits for Save.
  const onVerified = (token: string, tested: VoiceSettings) => {
    setVerification({ token, config: testedConfig(tested) });
    if (!saved || JSON.stringify(tested) !== JSON.stringify(saved)) return;
    voiceApi
      .saveSettings({ ...saved, verifyToken: token })
      .then((next) => {
        setSaved(next);
        setDraft((current) => (current && JSON.stringify(current) === JSON.stringify(saved) ? next : current));
        setVerification(null);
      })
      .catch(() => undefined);
  };
  const changed = useMemo(() => !!loaded && !!saved && JSON.stringify(loaded) !== JSON.stringify(saved), [loaded, saved]);

  const verifyToken = loaded && verification?.config === testedConfig(loaded) ? verification.token : undefined;
  const verified = !!loaded && (!!verifyToken || (!!saved?.verified && testedConfig(saved) === testedConfig(loaded)));

  const save = () => {
    if (!loaded || saving) return;
    setSaving(true);
    voiceApi
      .saveSettings(verifyToken ? { ...loaded, verifyToken } : loaded)
      .then((next) => {
        setSaved(next);
        setDraft(next);
        setVerification(null);
        publishVoiceSettings(next);
        pushToast("success", t("Voice input settings saved"));
      })
      .catch((cause: unknown) => pushToast("error", t("Failed to save voice input settings: {value}", { value: describeError(cause) })))
      .finally(() => setSaving(false));
  };

  // DashScope's OpenAI-compatible mode has no /audio/transcriptions; its profiles are offered under DashScope instead.
  const openaiProfiles = profiles.filter((profile) => !profile.provider && !isDashScope(profile.baseUrl));
  const dashscopeProfiles = profiles.filter((profile) => isDashScope(profile.baseUrl));
  const reusable = draft.provider === "openai" ? openaiProfiles : draft.provider === "dashscope" ? dashscopeProfiles : [];
  const providerOptions: SelectOption[] = [
    {
      value: "browser",
      label: t("Built-in browser recognition (no key needed)"),
      description: browserSpeechAvailable() ? t("Processed by the browser vendor") : t("Unavailable in this environment"),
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
    ...profiles.map((profile) => ({ value: profile.id, label: profile.name })),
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

  const destination = voiceAudioDestination(draft, profiles);
  return (
    <section id="settings-voice" className="nx-card scroll-mt-12">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconMic size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Voice input")}</span>
        {DESKTOP && <SyncScopeBadge scope="local" />}
      </div>
      <p className="nx-hint mb-3.5">
        {t("Tap the microphone in the AI input box or a terminal to speak, or hold it to talk while held; desktop shortcut {shortcut}. In a terminal the recognized text is only inserted, never run automatically.", {
          shortcut: voiceShortcutLabel(),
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
          <Row label={t("Recognition service")} setting="voice-provider">
            <Select
              ariaLabel={t("Recognition service")}
              value={draft.provider}
              options={providerOptions}
              // A stored key and model name belong to their service; switching services starts without them (the backend
              // agrees about the key), and switching back to the saved service restores them.
              onChange={(provider) => {
                const same = saved !== null && provider === saved.provider;
                update({ provider, profileId: "", apiKey: same ? saved.apiKey : "", model: same ? saved.model : "" });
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
              <Row label={t("Attempts when an upload fails")} setting="voice-retry" hint={t("Retries automatically on timeouts, connection failures, rate limiting (429) or server errors (5xx); other errors are not retried.")}>
                <NumberField
                  label={t("Attempts when an upload fails")}
                  value={draft.retryAttempts}
                  min={1}
                  max={5}
                  onChange={(retryAttempts) => update({ retryAttempts })}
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
            <Row label={draft.provider === "volcengine" && draft.appId ? t("Access Token") : t("API Key")} setting="voice-api-key" hint={t("Stored encrypted and used only on this machine or the server; never sent to the browser.")}>
              <input
                className="nx-input nx-input-sm"
                type="password"
                autoComplete="off"
                aria-label={t("API Key")}
                value={draft.apiKey}
                placeholder={draft.provider === "openai" ? t("Can be left empty for a local service") : ""}
                onFocus={() => {
                  if (draft.apiKey === VOICE_MASKED_KEY) update({ apiKey: "" });
                }}
                onBlur={() => {
                  if (draft.apiKey === "" && saved?.apiKey === VOICE_MASKED_KEY && saved.provider === draft.provider) {
                    update({ apiKey: VOICE_MASKED_KEY });
                  }
                }}
                onChange={(event) => update({ apiKey: event.target.value })}
              />
              {saved?.apiKey === VOICE_MASKED_KEY && saved.provider === draft.provider && (
                <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs self-start" onClick={() => update({ apiKey: "" })}>
                  {t("Clear the saved key")}
                </button>
              )}
            </Row>
          )}

          <Row label={t("Recognition language")} setting="voice-language">
            <Select ariaLabel={t("Recognition language")} value={draft.language} options={languageOptions} onChange={(language) => update({ language })} />
          </Row>

          <div className="grid gap-3 border-t border-neutral-800/60 pt-3 sm:grid-cols-2">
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
                value={draft.hotwords.join("\n")}
                onChange={(event) => update({ hotwords: event.target.value.split("\n") })}
              />
            </Row>
            <Row label={t("Corrections")} setting="voice-corrections" hint={t("When the text on the left appears in the recognition result, it is replaced with the text on the right (English matches whole words, case-insensitive).")}>
              <CorrectionsEditor corrections={draft.corrections} onChange={(corrections) => update({ corrections })} />
            </Row>
          </div>

          <div className="grid gap-3 border-t border-neutral-800/60 pt-3 sm:grid-cols-2">
            <Row label={t("Silence threshold (dBFS)")} setting="voice-silence-threshold" hint={t("Volume below this value counts as silence; a recording that is silent throughout is not sent for recognition. Raise it in noisy environments.")}>
              <NumberField
                label={t("Silence threshold (dBFS)")}
                value={draft.silenceThresholdDb}
                min={-70}
                max={-20}
                onChange={(silenceThresholdDb) => update({ silenceThresholdDb })}
              />
            </Row>
            <Row
              label={t("Maximum recording length (seconds)")}
              setting="voice-max-recording"
              hint={t("0 uses the service's own limit: Zhipu GLM-ASR 30 seconds, other upload recognition 10 minutes, real-time recognition 60 minutes.")}
            >
              <NumberField
                label={t("Maximum recording length (seconds)")}
                value={draft.maxRecordingSeconds}
                min={0}
                max={3600}
                onChange={(maxRecordingSeconds) => update({ maxRecordingSeconds })}
              />
            </Row>
            {detectsPauses(draft.provider) && (
              <Row
                label={t("Sentence pause (ms)")}
                setting="voice-end-silence"
                hint={t("How long a pause in real-time recognition ends a sentence. Increase it if you pause often while speaking, decrease it for faster text. Range 300 to 5000, default 800.")}
              >
                <NumberField
                  label={t("Sentence pause (ms)")}
                  value={draft.endSilenceMs}
                  min={300}
                  max={5000}
                  onChange={(endSilenceMs) => update({ endSilenceMs })}
                />
              </Row>
            )}
            <Row label={t("Auto-stop on silence (seconds)")} setting="voice-silence-stop" hint={t("Recording ends automatically after this long without sound; 0 means never end automatically.")}>
              <NumberField
                label={t("Auto-stop on silence (seconds)")}
                value={draft.silenceAutoStopSeconds}
                min={0}
                max={60}
                onChange={(silenceAutoStopSeconds) => update({ silenceAutoStopSeconds })}
              />
            </Row>
          </div>

          <div className="grid gap-3 border-t border-neutral-800/60 pt-3 sm:grid-cols-2">
            <Row label={t("AI cleanup")} setting="voice-cleanup" hint={t("Removes filler words, repetitions and slips, adds punctuation, and keeps the meaning and language.")}>
              <Select ariaLabel={t("AI cleanup")} value={draft.cleanup} options={cleanupOptions} onChange={(cleanup) => update({ cleanup })} />
            </Row>
            <Row label={t("Model used for cleanup")} setting="voice-cleanup-model">
              <Select
                ariaLabel={t("Model used for cleanup")}
                value={draft.cleanupProfileId}
                options={cleanupProfileOptions}
                disabled={draft.cleanup === "off"}
                onChange={(cleanupProfileId) => update({ cleanupProfileId })}
              />
            </Row>
            <Row label={t("Cleanup mode for the AI input box")} setting="voice-chat-style">
              <Select ariaLabel={t("Cleanup mode for the AI input box")} value={draft.chatStyle} options={chatStyleOptions} onChange={(chatStyle) => update({ chatStyle })} />
            </Row>
            <Row label={t("Cleanup mode in terminals")} setting="voice-terminal-style">
              <Select
                ariaLabel={t("Cleanup mode in terminals")}
                value={draft.terminalStyle}
                options={terminalStyleOptions}
                onChange={(terminalStyle) => update({ terminalStyle })}
              />
            </Row>
          </div>

          <label className="flex cursor-pointer items-center gap-3 border-t border-neutral-800/60 pt-3">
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
              checked={draft.terminalEnter}
              onChange={(event) => update({ terminalEnter: event.target.checked })}
            />
          </label>

          <label className="flex cursor-pointer items-center gap-3 border-t border-neutral-800/60 pt-3">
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
              checked={draft.useContext}
              onChange={(event) => update({ useContext: event.target.checked })}
            />
          </label>

          <label className="flex cursor-pointer items-center gap-3 border-t border-neutral-800/60 pt-3">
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
              checked={draft.sounds}
              onChange={(event) => update({ sounds: event.target.checked })}
            />
          </label>

          <div className="nx-hint flex flex-col gap-1 border-t border-neutral-800/60 pt-3" data-setting="voice-privacy">
            <span>
              {draft.provider === "browser"
                ? t("Built-in browser recognition processes audio on the browser vendor's side (for example, Chrome sends it to Google). The embedded web views of the desktop and mobile apps usually do not provide it.")
                : WEB
                  ? t("While recording, the audio is relayed in real time through your NexTerm server to {destination}. It is not saved to disk or logs.", { destination })
                  : t("While recording, NexTerm sends the audio to {destination} in real time. It is not saved to disk or logs.", { destination })}
            </span>
            {draft.cleanup !== "off" && <span>{t("AI cleanup sends the recognized text (not the audio) to the selected AI model and applies your AI data masking settings.")}</span>}
            <span>{t("On phones and tablets, the dictation key of the system keyboard also works directly in the input box.")}</span>
          </div>

          <div className="flex flex-col gap-1.5 border-t border-neutral-800/60 pt-3">
            <span className="flex items-center gap-2 text-[12.5px] text-neutral-200">
              {t("Test microphone and recognition service")}
              {isRemote(draft.provider) && (
                <span className={verified ? "text-green-300" : "text-[var(--nx-fg-tertiary)]"} data-testid="voice-verified">
                  {verified ? t("Verified") : t("Not verified")}
                </span>
              )}
            </span>
            <VoiceTestControl draft={draft} disabled={!loaded} onVerified={onVerified} />
          </div>

          <div className="flex justify-end">
            <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={!changed || saving} onClick={save}>
              {saving ? t("Saving…") : t("Save")}
            </button>
          </div>
        </div>
      </fieldset>
    </section>
  );
}
