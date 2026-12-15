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
  { id: "siliconflow", label: t("硅基流动"), baseUrl: "https://api.siliconflow.cn/v1", model: "FunAudioLLM/SenseVoiceSmall" },
  { id: "zhipu", label: t("智谱 GLM-ASR"), baseUrl: "https://open.bigmodel.cn/api/paas/v4", model: "glm-asr-2512" },
  { id: "local", label: t("本地 Whisper 服务"), baseUrl: "http://127.0.0.1:8000/v1", model: "Systran/faster-whisper-large-v3" },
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
            aria-label={t("纠错 {n}：识别为", { n: index + 1 })}
            placeholder={t("识别为")}
            spellCheck={false}
            value={item.from}
            onChange={(event) => edit(index, { from: event.target.value })}
          />
          <span aria-hidden="true">→</span>
          <input
            className="nx-input nx-input-sm min-w-0 flex-1"
            aria-label={t("纠错 {n}：改为", { n: index + 1 })}
            placeholder={t("改为")}
            spellCheck={false}
            value={item.to}
            onChange={(event) => edit(index, { to: event.target.value })}
          />
          <button
            type="button"
            className="nx-icon-btn nx-icon-btn-sm shrink-0"
            aria-label={t("删除纠错 {n}", { n: index + 1 })}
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
        {t("添加纠错")}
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
        pushToast("success", t("已保存语音输入设置"));
      })
      .catch((cause: unknown) => pushToast("error", t("保存语音输入设置失败：{value}", { value: describeError(cause) })))
      .finally(() => setSaving(false));
  };

  // DashScope's OpenAI-compatible mode has no /audio/transcriptions; its profiles are offered under DashScope instead.
  const openaiProfiles = profiles.filter((profile) => !profile.provider && !isDashScope(profile.baseUrl));
  const dashscopeProfiles = profiles.filter((profile) => isDashScope(profile.baseUrl));
  const reusable = draft.provider === "openai" ? openaiProfiles : draft.provider === "dashscope" ? dashscopeProfiles : [];
  const providerOptions: SelectOption[] = [
    {
      value: "browser",
      label: t("浏览器自带识别（免密钥）"),
      description: browserSpeechAvailable() ? t("由浏览器厂商处理") : t("当前环境不可用"),
    },
    { value: "openai", label: t("OpenAI 兼容转写接口"), description: t("OpenAI、Groq、硅基流动、智谱或本地 Whisper；说完后识别") },
    { value: "dashscope", label: t("阿里云百炼 Qwen3-ASR"), description: t("实时识别，边说边出字") },
    { value: "volcengine", label: t("火山引擎豆包语音识别"), description: t("实时识别，边说边出字") },
    { value: "deepgram", label: "Deepgram", description: t("实时识别，边说边出字") },
    { value: "assemblyai", label: "AssemblyAI", description: t("实时识别，边说边出字") },
  ];
  const keySourceOptions: SelectOption[] = [
    { value: "", label: t("单独填写密钥") },
    ...reusable.map((profile) => ({ value: profile.id, label: t("复用 AI 模型档案「{name}」", { name: profile.name }) })),
  ];
  const languageOptions: SelectOption[] = [
    { value: "", label: t("自动检测") },
    { value: "zh", label: t("中文") },
    { value: "en", label: "English" },
    { value: "yue", label: t("粤语") },
    { value: "ja", label: "日本語" },
    { value: "ko", label: "한국어" },
  ];
  const cleanupOptions: SelectOption[] = [
    { value: "ask", label: t("按需整理"), description: t("识别后可一键用 AI 整理") },
    { value: "auto", label: t("自动整理"), description: t("识别后自动用 AI 整理，可切回原文") },
    { value: "off", label: t("关闭"), description: t("只用识别原文") },
  ];
  const cleanupProfileOptions: SelectOption[] = [
    { value: "", label: t("当前启用的模型") },
    ...profiles.map((profile) => ({ value: profile.id, label: profile.name })),
  ];
  const chatStyleOptions: SelectOption[] = [
    { value: "prompt", label: t("指令"), description: t("适合向 AI 提问，保留路径、命令和代码原样") },
    { value: "plain", label: t("普通听写"), description: t("只去掉口头语并补全标点") },
  ];
  const terminalStyleOptions: SelectOption[] = [
    { value: "prompt", label: t("指令"), description: t("适合对 Claude Code、Codex 等编码助手说话") },
    { value: "plain", label: t("普通听写"), description: t("只去掉口头语并补全标点") },
    { value: "command", label: t("生成命令"), description: t("把说的话变成一条命令，插入后不会自动执行") },
  ];

  const destination = voiceAudioDestination(draft, profiles);
  return (
    <section id="settings-voice" className="nx-card scroll-mt-12">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconMic size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("语音输入")}</span>
        {DESKTOP && <SyncScopeBadge scope="local" />}
      </div>
      <p className="nx-hint mb-3.5">
        {t("在 AI 输入框和终端里点按麦克风说话，按住即按住说话；桌面端快捷键 {shortcut}。识别结果在终端里只插入、不会自动执行。", {
          shortcut: voiceShortcutLabel(),
        })}
      </p>
      {loadError && (
        <div role="alert" className="nx-alert nx-alert-danger mb-2 flex flex-wrap items-center gap-2">
          <span className="min-w-0 flex-1 break-words">{t("读取语音输入设置失败：{loadError}", { loadError })}</span>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => load()}>
            {t("重试")}
          </button>
        </div>
      )}
      <fieldset className="m-0 min-w-0 border-0 p-0" disabled={!loaded}>
        <div className="flex flex-col gap-3">
          <Row label={t("识别服务")} setting="voice-provider">
            <Select
              ariaLabel={t("识别服务")}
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
              label={t("密钥来源")}
              setting="voice-key-source"
              hint={
                reusable.length === 0
                  ? draft.provider === "openai"
                    ? t("没有可复用的 OpenAI 兼容模型档案；单独填写即可。")
                    : t("没有接口地址为阿里云百炼（DashScope）的模型档案；单独填写即可。")
                  : t("复用档案时使用它的接口地址、API Key 和代理，不必再次填写。")
              }
            >
              <Select ariaLabel={t("密钥来源")} value={draft.profileId} options={keySourceOptions} onChange={(profileId) => update({ profileId })} />
            </Row>
          )}

          {draft.provider === "openai" && (
            <>
              {!draft.profileId && (
                <Row label={t("接口地址")} setting="voice-base-url" hint={t("需支持 /audio/transcriptions。本地 Whisper 服务可以不填密钥。")}>
                  <input
                    className="nx-input nx-input-sm"
                    aria-label={t("接口地址")}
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
              <Row label={t("转写模型")} setting="voice-model" hint={t("留空时使用 whisper-1。")}>
                <input
                  className="nx-input nx-input-sm"
                  aria-label={t("转写模型")}
                  placeholder="whisper-1"
                  value={draft.model}
                  spellCheck={false}
                  autoCapitalize="none"
                  onChange={(event) => update({ model: event.target.value })}
                />
              </Row>
              <Row label={t("上传失败时的尝试次数")} setting="voice-retry" hint={t("超时、连接失败、限流（429）或服务端错误（5xx）时自动重试，其他错误不重试。")}>
                <NumberField
                  label={t("上传失败时的尝试次数")}
                  value={draft.retryAttempts}
                  min={1}
                  max={5}
                  onChange={(retryAttempts) => update({ retryAttempts })}
                />
              </Row>
            </>
          )}

          {draft.provider === "dashscope" && !draft.profileId && (
            <Row label={t("地域")} setting="voice-region" hint={t("密钥需与地域一致。")}>
              <Select
                ariaLabel={t("地域")}
                value={draft.region}
                options={[
                  { value: "", label: t("华北 2（北京）") },
                  { value: "intl", label: t("新加坡（国际）") },
                ]}
                onChange={(region) => update({ region })}
              />
            </Row>
          )}

          {draft.provider === "volcengine" && (
            <>
              <Row label={t("资源")} setting="voice-resource" hint={t("与控制台开通的流式语音识别资源一致。")}>
                <Select
                  ariaLabel={t("资源")}
                  value={draft.resourceId || VOLCENGINE_RESOURCES[0]}
                  options={VOLCENGINE_RESOURCES.map((value) => ({ value, label: value }))}
                  onChange={(resourceId) => update({ resourceId })}
                />
              </Row>
              <Row label={t("App ID（旧版控制台）")} setting="voice-app-id" hint={t("新版控制台的 API Key 不需要 App ID；旧版请填 App ID，并在下面填 Access Token。")}>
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
            <Row label={t("识别模型")} setting="voice-deepgram-model" hint={t("留空时使用 nova-3；nova-3 支持热词提示，未选识别语言时自动识别多语种。")}>
              <input
                className="nx-input nx-input-sm"
                aria-label={t("识别模型")}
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
              label={t("识别模型")}
              setting="voice-assemblyai-model"
              hint={t("留空时使用 AssemblyAI 的默认实时模型。上面的识别语言设置不会发送给 AssemblyAI。")}
            >
              <input
                className="nx-input nx-input-sm"
                aria-label={t("识别模型")}
                placeholder="universal-3-6-pro"
                value={draft.model}
                spellCheck={false}
                autoCapitalize="none"
                onChange={(event) => update({ model: event.target.value })}
              />
            </Row>
          )}

          {draft.provider !== "browser" && !(draft.profileId && reusesProfileKey(draft.provider)) && (
            <Row label={draft.provider === "volcengine" && draft.appId ? t("Access Token") : t("API Key")} setting="voice-api-key" hint={t("加密保存，只在本机或服务器上使用，不会发送到浏览器。")}>
              <input
                className="nx-input nx-input-sm"
                type="password"
                autoComplete="off"
                aria-label={t("API Key")}
                value={draft.apiKey}
                placeholder={draft.provider === "openai" ? t("本地服务可留空") : ""}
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
                  {t("清除已保存的密钥")}
                </button>
              )}
            </Row>
          )}

          <Row label={t("识别语言")} setting="voice-language">
            <Select ariaLabel={t("识别语言")} value={draft.language} options={languageOptions} onChange={(language) => update({ language })} />
          </Row>

          <div className="grid gap-3 border-t border-neutral-800/60 pt-3 sm:grid-cols-2">
            <Row
              label={t("热词")}
              setting="voice-hotwords"
              hint={t("每行一个专有名词、命令或人名（最多 64 个），识别服务和 AI 整理会按这里的写法拼写。")}
            >
              <textarea
                className="nx-input nx-input-sm min-h-[84px] font-mono"
                aria-label={t("热词")}
                spellCheck={false}
                autoCapitalize="none"
                placeholder={"NexTerm\nkubectl\nClaude Code"}
                value={draft.hotwords.join("\n")}
                onChange={(event) => update({ hotwords: event.target.value.split("\n") })}
              />
            </Row>
            <Row label={t("纠错表")} setting="voice-corrections" hint={t("识别结果里出现左边的文字时替换为右边（英文按整词、不区分大小写）。")}>
              <CorrectionsEditor corrections={draft.corrections} onChange={(corrections) => update({ corrections })} />
            </Row>
          </div>

          <div className="grid gap-3 border-t border-neutral-800/60 pt-3 sm:grid-cols-2">
            <Row label={t("静音阈值（dBFS）")} setting="voice-silence-threshold" hint={t("音量低于此值视为无声；整段录音都无声时不发送识别。环境嘈杂时调高。")}>
              <NumberField
                label={t("静音阈值（dBFS）")}
                value={draft.silenceThresholdDb}
                min={-70}
                max={-20}
                onChange={(silenceThresholdDb) => update({ silenceThresholdDb })}
              />
            </Row>
            <Row
              label={t("单次录音上限（秒）")}
              setting="voice-max-recording"
              hint={t("0 表示使用服务自身的上限：智谱 GLM-ASR 30 秒，其他上传识别 10 分钟，实时识别 60 分钟。")}
            >
              <NumberField
                label={t("单次录音上限（秒）")}
                value={draft.maxRecordingSeconds}
                min={0}
                max={3600}
                onChange={(maxRecordingSeconds) => update({ maxRecordingSeconds })}
              />
            </Row>
            {detectsPauses(draft.provider) && (
              <Row
                label={t("断句停顿（毫秒）")}
                setting="voice-end-silence"
                hint={t("实时识别中停顿多久算一句话结束。说话常停顿时调大，想更快出字时调小。范围 300 到 5000，默认 800。")}
              >
                <NumberField
                  label={t("断句停顿（毫秒）")}
                  value={draft.endSilenceMs}
                  min={300}
                  max={5000}
                  onChange={(endSilenceMs) => update({ endSilenceMs })}
                />
              </Row>
            )}
            <Row label={t("无声自动结束（秒）")} setting="voice-silence-stop" hint={t("持续这么久没有声音就自动结束录音；0 表示不自动结束。")}>
              <NumberField
                label={t("无声自动结束（秒）")}
                value={draft.silenceAutoStopSeconds}
                min={0}
                max={60}
                onChange={(silenceAutoStopSeconds) => update({ silenceAutoStopSeconds })}
              />
            </Row>
          </div>

          <div className="grid gap-3 border-t border-neutral-800/60 pt-3 sm:grid-cols-2">
            <Row label={t("AI 整理")} setting="voice-cleanup" hint={t("去掉口头语、重复和说错的部分，补全标点，保留原意和语言。")}>
              <Select ariaLabel={t("AI 整理")} value={draft.cleanup} options={cleanupOptions} onChange={(cleanup) => update({ cleanup })} />
            </Row>
            <Row label={t("整理使用的模型")} setting="voice-cleanup-model">
              <Select
                ariaLabel={t("整理使用的模型")}
                value={draft.cleanupProfileId}
                options={cleanupProfileOptions}
                disabled={draft.cleanup === "off"}
                onChange={(cleanupProfileId) => update({ cleanupProfileId })}
              />
            </Row>
            <Row label={t("AI 输入框的整理方式")} setting="voice-chat-style">
              <Select ariaLabel={t("AI 输入框的整理方式")} value={draft.chatStyle} options={chatStyleOptions} onChange={(chatStyle) => update({ chatStyle })} />
            </Row>
            <Row label={t("终端里的整理方式")} setting="voice-terminal-style">
              <Select
                ariaLabel={t("终端里的整理方式")}
                value={draft.terminalStyle}
                options={terminalStyleOptions}
                onChange={(terminalStyle) => update({ terminalStyle })}
              />
            </Row>
          </div>

          <label className="flex cursor-pointer items-center gap-3 border-t border-neutral-800/60 pt-3">
            <div className="min-w-0 flex-1">
              <div className="text-[12.5px] text-neutral-200" data-setting="voice-terminal-enter">
                {t("插入终端后按回车")}
              </div>
              <p className="nx-hint mt-0.5">
                {t("开启后识别结果插入终端会立即提交，说错的话也会被执行或发送。生成的命令始终不会自动回车。")}
              </p>
            </div>
            <input
              type="checkbox"
              className="h-4 w-4 shrink-0"
              aria-label={t("插入终端后按回车")}
              checked={draft.terminalEnter}
              onChange={(event) => update({ terminalEnter: event.target.checked })}
            />
          </label>

          <label className="flex cursor-pointer items-center gap-3 border-t border-neutral-800/60 pt-3">
            <div className="min-w-0 flex-1">
              <div className="text-[12.5px] text-neutral-200" data-setting="voice-context">
                {t("使用上下文")}
              </div>
              <p className="nx-hint mt-0.5">
                {t("开启后，终端最近的输出或 AI 对话的最近几轮会发送给语音识别服务（目前仅火山引擎使用）和整理用的 AI 模型，帮助识别命令、路径和名称。发送前会去掉常见密钥，并按 AI 信息脱敏设置处理。")}
              </p>
            </div>
            <input
              type="checkbox"
              className="h-4 w-4 shrink-0"
              aria-label={t("使用上下文")}
              checked={draft.useContext}
              onChange={(event) => update({ useContext: event.target.checked })}
            />
          </label>

          <label className="flex cursor-pointer items-center gap-3 border-t border-neutral-800/60 pt-3">
            <div className="min-w-0 flex-1">
              <div className="text-[12.5px] text-neutral-200" data-setting="voice-sounds">
                {t("提示音")}
              </div>
              <p className="nx-hint mt-0.5">{t("开始、结束和取消录音时播放简短提示音。录音中按 Esc 可取消。")}</p>
            </div>
            <input
              type="checkbox"
              className="h-4 w-4 shrink-0"
              aria-label={t("提示音")}
              checked={draft.sounds}
              onChange={(event) => update({ sounds: event.target.checked })}
            />
          </label>

          <div className="nx-hint flex flex-col gap-1 border-t border-neutral-800/60 pt-3" data-setting="voice-privacy">
            <span>
              {draft.provider === "browser"
                ? t("浏览器自带识别由浏览器厂商处理音频（例如 Chrome 会发送到 Google）；桌面与手机应用的内置网页组件通常不提供该功能。")
                : WEB
                  ? t("录音时，音频经你的 NexTerm 服务器实时转发到 {destination}，不会保存到磁盘或日志。", { destination })
                  : t("录音时，音频由 NexTerm 实时发送到 {destination}，不会保存到磁盘或日志。", { destination })}
            </span>
            {draft.cleanup !== "off" && <span>{t("AI 整理会把识别出的文字（不含音频）发送给所选的 AI 模型，并按 AI 信息脱敏设置处理。")}</span>}
            <span>{t("在手机和平板上，系统键盘自带的听写按键也可以直接在输入框里使用。")}</span>
          </div>

          <div className="flex flex-col gap-1.5 border-t border-neutral-800/60 pt-3">
            <span className="flex items-center gap-2 text-[12.5px] text-neutral-200">
              {t("测试麦克风与识别服务")}
              {isRemote(draft.provider) && (
                <span className={verified ? "text-green-300" : "text-[var(--nx-fg-tertiary)]"} data-testid="voice-verified">
                  {verified ? t("已验证") : t("未验证")}
                </span>
              )}
            </span>
            <VoiceTestControl draft={draft} disabled={!loaded} onVerified={onVerified} />
          </div>

          <div className="flex justify-end">
            <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={!changed || saving} onClick={save}>
              {saving ? t("正在保存…") : t("保存")}
            </button>
          </div>
        </div>
      </fieldset>
    </section>
  );
}
