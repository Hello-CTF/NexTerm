import { useCallback, useEffect, useId, useRef, useState, type ReactNode } from "react";
import { modelApi, type AiUsageSummaryRow, type ModelProfile, type ModelProfilesView, type ProviderTestResult } from "../../ipc/commands";
import type { AiCircuitStatusDto, ModelPrivacyOverride, ModelProviderKind, ModelThinkingMode } from "../../ipc/types";
import { useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { Combobox } from "../../ui/Combobox";
import { Select } from "../../ui/Select";
import { describeError } from "../../ui/errorText";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import {
  ANTHROPIC_DEFAULT_BASE_URL,
  ANTHROPIC_EFFORT_PRESETS,
  ANTHROPIC_MODELS,
  CIRCUIT_DEFAULT_COOLDOWN_SECONDS,
  CIRCUIT_DEFAULT_THRESHOLD,
  circuitCooldownFromInput,
  circuitCooldownLabel,
  circuitRuntimeState,
  circuitStatusText,
  circuitThresholdFromInput,
  circuitThresholdLabel,
  fallbackModelFromInput,
  fallbackModelLabel,
  idleTimeoutLabel,
  isAnthropicProfile,
  MAX_TOKENS_HARD_LIMIT,
  maxTokensFromInput,
  maxTokensLabel,
  MODEL_PARAM_DEFAULTS,
  profileKeyUnavailable,
  requestTimeoutLabel,
  sameModelProfile,
  selectModelProfileId,
  THINKING_BUDGET_MIN,
  thinkingBudgetFromInput,
  timeoutSecondsFromInput,
} from "./modelLifecycle";
import { formatTokens } from "./UsageRing";
import {
  IconCheck,
  IconCopy,
  IconChevronDown,
  IconChevronRight,
  IconClose,
  IconEye,
  IconEyeOff,
  IconKey,
  IconLoader,
  IconPlus,
  IconRefresh,
  IconSave,
  IconSparkles,
  IconTrash,
} from "../../ui/icons";
import { t } from "../../i18n";

interface ModelPreset {
  id: string;
  label: string;
  baseUrl: string;
  model: string;
}

const MODEL_PRESETS: ModelPreset[] = [
  { id: "moonshot", label: "Moonshot", baseUrl: "https://api.moonshot.cn/v1", model: "kimi-k3" },
  { id: "deepseek", label: "DeepSeek", baseUrl: "https://api.deepseek.com/v1", model: "deepseek-flash" },
  { id: "zhipu", label: "Zhipu", baseUrl: "https://open.bigmodel.cn/api/paas/v4", model: "glm-4.7-flash" },
  { id: "ollama", label: "Ollama", baseUrl: "http://127.0.0.1:11434/v1", model: "qwen2.5:7b" },
  { id: "anthropic", label: "Anthropic", baseUrl: ANTHROPIC_DEFAULT_BASE_URL, model: "claude-opus-5-5" },
];

const REASONING_EFFORT_PRESETS = ["minimal", "low", "medium", "high"] as const;
const CONTEXT_WINDOW_PRESETS = [131072, 262144, 524288, 1048576] as const;

type ModelDraft = Omit<ModelProfile, "temperature" | "contextWindow"> & {
  temperature: number | null;
  contextWindow: number | null;
};

function blankProfile(): ModelDraft {
  return {
    id: "",
    name: "",
    baseUrl: "",
    apiKey: "",
    model: "",
    temperature: null,
    contextWindow: null,
    proxy: null,
    stream: MODEL_PARAM_DEFAULTS.stream,
    fallbackModel: null,
    requestTimeoutSeconds: null,
    idleTimeoutSeconds: null,
    maxTokens: null,
    circuitFailureThreshold: null,
    circuitCooldownSeconds: null,
    reasoningEffort: "",
    provider: "",
    thinking: "",
    thinkingBudget: null,
  };
}

function paramSpecified(value: number | null, defaultValue: number): boolean {
  return value !== null && value !== defaultValue;
}

function modelDraftParamsAtDefaults(p: ModelDraft): boolean {
  return (
    !paramSpecified(p.temperature, MODEL_PARAM_DEFAULTS.temperature) &&
    !paramSpecified(p.contextWindow, MODEL_PARAM_DEFAULTS.contextWindow) &&
    (p.proxy ?? null) === MODEL_PARAM_DEFAULTS.proxy &&
    p.stream === MODEL_PARAM_DEFAULTS.stream &&
    (p.fallbackModel ?? null) === MODEL_PARAM_DEFAULTS.fallbackModel &&
    (p.reasoningEffort ?? "") === MODEL_PARAM_DEFAULTS.reasoningEffort &&
    (p.requestTimeoutSeconds ?? null) === MODEL_PARAM_DEFAULTS.requestTimeoutSeconds &&
    (p.idleTimeoutSeconds ?? null) === MODEL_PARAM_DEFAULTS.idleTimeoutSeconds &&
    (p.maxTokens ?? null) === MODEL_PARAM_DEFAULTS.maxTokens &&
    (p.circuitFailureThreshold ?? null) === MODEL_PARAM_DEFAULTS.circuitFailureThreshold &&
    (p.circuitCooldownSeconds ?? null) === MODEL_PARAM_DEFAULTS.circuitCooldownSeconds &&
    (p.thinking ?? "") === MODEL_PARAM_DEFAULTS.thinking &&
    (p.thinkingBudget ?? null) === MODEL_PARAM_DEFAULTS.thinkingBudget
  );
}

export function ModelManager({
  onRequestClose,
  onDirtyChange,
  listWidthClassName = "w-full min-w-0 min-[560px]:w-[30%] min-[560px]:min-w-[150px] min-[560px]:max-w-[210px] min-[560px]:shrink-0",
}: {
  onRequestClose?: () => void;
  onDirtyChange?: (dirty: boolean) => void;
  listWidthClassName?: string;
}) {
  const pushToast = useUi((s) => s.pushToast);
  const profilesRevision = useUi((s) => s.modelProfilesRevision);

  const [view, setView] = useState<ModelProfilesView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [draft, setDraft] = useState<ModelDraft | null>(null);
  const [busy, setBusy] = useState(false);
  const [showKey, setShowKey] = useState(false);
  const [models, setModels] = useState<string[]>([]);
  const [modelsOpen, setModelsOpen] = useState(false);
  const [testing, setTesting] = useState(false);
  const [testResult, setTestResult] = useState<ProviderTestResult | null>(null);
  const [circuitNonce, setCircuitNonce] = useState(0);

  const isNew = !!draft && draft.id === "";
  const anthropic = !!draft && isAnthropicProfile(draft);
  const savedProfile = view?.profiles.find((p) => p.id === draft?.id) ?? null;
  const dirty = !!draft && (!savedProfile || !sameModelProfile(savedProfile, draft as ModelProfile));
  const dirtyRef = useRef(dirty);
  dirtyRef.current = dirty;
  const isActive = !!draft && !!draft.id && view?.activeId === draft.id;
  const fieldId = useId();
  const advancedPanelId = useId();
  const [advancedState, setAdvancedState] = useState<{ id: string; open: boolean }>({ id: "", open: false });
  if (draft && advancedState.id !== draft.id) {
    setAdvancedState({ id: draft.id, open: false });
  }
  const advancedOpen = !!draft && advancedState.id === draft.id && advancedState.open;

  useEffect(() => {
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);

  const reload = useCallback(async (keepId?: string) => {
    try {
      const v = await modelApi.overview();
      setView(v);
      setLoadError(null);
      setDraft((prev) => {
        if (dirtyRef.current) return prev;
        const target = selectModelProfileId(v, keepId ?? prev?.id);
        const found = v.profiles.find((p) => p.id === target);
        return found ? { ...found } : null;
      });
    } catch (e) {
      setLoadError(describeError(e));
    }
  }, []);

  useEffect(() => {
    void reload();
  }, [profilesRevision, reload]);

  const patch = (p: Partial<ModelDraft>) => setDraft((prev) => (prev ? { ...prev, ...p } : prev));

  const paramsAtDefaults = !!draft && modelDraftParamsAtDefaults(draft);

  const resetParams = () =>
    setDraft((prev) =>
      prev
        ? {
            ...prev,
            temperature: null,
            contextWindow: null,
            proxy: null,
            stream: MODEL_PARAM_DEFAULTS.stream,
            fallbackModel: null,
            reasoningEffort: "",
            requestTimeoutSeconds: null,
            idleTimeoutSeconds: null,
            maxTokens: null,
            circuitFailureThreshold: null,
            circuitCooldownSeconds: null,
            thinking: "",
            thinkingBudget: null,
          }
        : prev,
    );

  const guardDiscard = async (what: string): Promise<boolean> => {
    if (!dirty) return true;
    return ask(t("有未保存的修改，{what}将丢弃。确定继续吗？", { what }), {
      title: t("放弃未保存的修改"),
      kind: "warning",
    });
  };

  const selectProfile = async (id: string) => {
    const p = view?.profiles.find((x) => x.id === id);
    if (!p) return;
    if (!(await guardDiscard(t("切换档案")))) return;
    setDraft({ ...p });
    setModels([]);
    setModelsOpen(false);
    setTestResult(null);
  };

  const newProfile = async () => {
    if (!(await guardDiscard(t("新增档案")))) return;
    setDraft(blankProfile());
    setModels([]);
    setModelsOpen(false);
    setTestResult(null);
  };

  const save = async () => {
    if (!draft) return;
    setBusy(true);
    try {
      const { temperature, contextWindow, reasoningEffort, privacy, provider, thinking, thinkingBudget, ...rest } = draft;
      const anthropic = provider === "anthropic";
      const payload = {
        ...rest,
        ...(anthropic ? { provider } : {}),
        ...(anthropic && thinking ? { thinking } : {}),
        ...(anthropic && thinking === "budget" && thinkingBudget != null ? { thinkingBudget } : {}),
        ...(temperature === null || anthropic ? {} : { temperature }),
        ...(contextWindow === null ? {} : { contextWindow }),
        ...(reasoningEffort ? { reasoningEffort } : {}),
        ...(privacy ? { privacy } : {}),
      } as ModelProfile;
      const saved = await modelApi.save(payload);
      setDraft((current) => {
        if (current && sameModelProfile(current as ModelProfile, draft as ModelProfile)) return { ...saved };
        return current;
      });
      useUi.getState().bumpModelProfilesRevision();
      setCircuitNonce((n) => n + 1);
      setView((prev) => {
        if (!prev) return prev;
        const exists = prev.profiles.some((p) => p.id === saved.id);
        return {
          ...prev,
          profiles: exists
            ? prev.profiles.map((p) => (p.id === saved.id ? saved : p))
            : [...prev.profiles, saved],
        };
      });
      pushToast("info", t("已保存模型档案「{name}」", { name: saved.name }));
      setTestResult(null);
    } catch (e) {
      pushToast("error", t("未能保存：{value}", { value: describeError(e) }));
    } finally {
      setBusy(false);
    }
  };

  const activate = async () => {
    if (!draft || !savedProfile) return;
    if (!(await guardDiscard(t("设为默认")))) return;
    const target = savedProfile;
    const previousActiveId = view?.activeId ?? null;
    // The list marks the new default at once; a failed switch puts the previous mark back.
    setView((prev) => (prev ? { ...prev, activeId: target.id } : prev));
    setBusy(true);
    try {
      await modelApi.activate(target.id);
      useUi.getState().bumpModelProfilesRevision();
      pushToast("info", t("默认模型已改为「{name}」", { name: target.name }));
    } catch (e) {
      setView((prev) => (prev && prev.activeId === target.id ? { ...prev, activeId: previousActiveId } : prev));
      pushToast("error", t("未能切换模型：{value}", { value: describeError(e) }));
    } finally {
      setBusy(false);
    }
  };

  // duplicate copies the saved profile, its API key included, and opens the copy for editing.
  const duplicate = async () => {
    if (!savedProfile) return;
    if (!(await guardDiscard(t("复制档案")))) return;
    const source = savedProfile;
    setBusy(true);
    try {
      const copied = await modelApi.duplicate(source.id, t("{name} 副本", { name: source.name || source.model }));
      setDraft({ ...copied });
      setModels([]);
      setModelsOpen(false);
      setTestResult(null);
      useUi.getState().bumpModelProfilesRevision();
      pushToast("info", t("已复制为「{name}」", { name: copied.name }));
    } catch (e) {
      pushToast("error", t("未能复制档案：{value}", { value: describeError(e) }));
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    if (!draft || !draft.id) return;
    const ok = await ask(t("确定要删除模型档案「{value}」吗？此操作不可撤销。", { value: draft.name || draft.model }), {
      title: t("删除档案"),
      kind: "warning",
    });
    if (!ok) return;
    const removed = draft;
    // The deleted profile leaves the list at once and the editor moves to the next one; a failed delete reloads
    // the saved list and reopens the profile.
    if (view) {
      const next = {
        ...view,
        profiles: view.profiles.filter((p) => p.id !== removed.id),
        activeId: view.activeId === removed.id ? null : view.activeId,
      };
      const nextId = selectModelProfileId(next);
      const found = next.profiles.find((p) => p.id === nextId);
      setView(next);
      setDraft(found ? { ...found } : null);
    }
    setModels([]);
    setModelsOpen(false);
    setTestResult(null);
    setBusy(true);
    try {
      await modelApi.remove(removed.id);
      useUi.getState().bumpModelProfilesRevision();
      pushToast("info", t("已删除档案「{value}」", { value: removed.name || removed.model }));
    } catch (e) {
      pushToast("error", t("未能删除：{value}", { value: describeError(e) }));
      setDraft((current) => (current && current.id !== removed.id ? { ...removed } : current));
      void reload(removed.id);
    } finally {
      setBusy(false);
    }
  };

  const refreshModels = async () => {
    if (!draft) return;
    setBusy(true);
    try {
      const list = await modelApi.refresh(draft as ModelProfile);
      setModels(list.models);
      setModelsOpen(true);
      if (list.malformed > 0) {
        pushToast("info", t("模型列表中有 {malformed} 项无法识别，已忽略", { malformed: list.malformed }));
      } else if (list.models.length === 0) {
        pushToast("info", t("未返回任何模型，请检查地址和密钥，或手动填写模型名"));
      }
    } catch (e) {
      pushToast("error", t("未能获取模型列表：{value}", { value: describeError(e) }));
    } finally {
      setBusy(false);
    }
  };

  const testConnection = async () => {
    if (!draft || !draft.id) return;
    setTesting(true);
    setTestResult(null);
    try {
      setTestResult(await modelApi.test(draft.id));
      setCircuitNonce((n) => n + 1);
    } catch (e) {
      pushToast("error", t("未能完成连接测试：{value}", { value: describeError(e) }));
    } finally {
      setTesting(false);
    }
  };

  const applyPreset = async (id: string) => {
    const tpl = MODEL_PRESETS.find((p) => p.id === id);
    if (!tpl) return;
    try {
      const preset = await modelApi.preset(id);
      setDraft((prev) => {
        const base = prev ?? blankProfile();
        return {
          ...base,
          name: base.name.trim() ? base.name : preset.name || tpl.id,
          baseUrl: preset.baseUrl,
          model: preset.model,
          provider: preset.provider ?? "",
          contextWindow: base.contextWindow ?? preset.contextWindow ?? null,
        };
      });
    } catch (e) {
      pushToast("error", t("未能读取预设：{value}", { value: describeError(e) }));
    }
  };

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-col gap-4 min-[560px]:flex-row">
        <div className={`flex flex-col ${listWidthClassName}`}>
          <div className="mb-1.5 flex items-center gap-1">
            <span className="text-[11px] font-medium text-neutral-300">{t("模型档案")}</span>
            <div className="nx-spacer" />
            <button
              className="nx-icon-btn nx-icon-btn-sm pointer-coarse:min-h-6 pointer-coarse:min-w-6"
              title={t("新增档案")}
              aria-label={t("新增档案")}
              onClick={() => void newProfile()}
            >
              <IconPlus size={13} />
            </button>
          </div>
          <div className="max-h-56 min-h-0 overflow-y-auto overscroll-contain rounded-md border border-neutral-800/70 bg-neutral-950/40 p-1 min-[560px]:min-h-[220px] min-[560px]:max-h-[420px]">
            {!view ? (
              loadError ? (
                <div className="px-2 py-3 text-center">
                  <div className="nx-hint text-red-300">{t("未能读取档案列表：{loadError}", { loadError })}</div>
                  <button
                    className="nx-btn nx-btn-ghost nx-btn-xs mt-1.5"
                    onClick={() => void reload()}
                  >
                    <IconRefresh size={11} />
                    {t("重试")}
                  </button>
                </div>
              ) : (
                <div className="nx-hint px-2 py-3 text-center text-[11px]">{t("正在读取模型档案…")}</div>
              )
            ) : (
              <>
                {loadError && (
                  <div className="mb-1 border-b border-neutral-800/60 px-2 pb-2 pt-1 text-center">
                    <div className="nx-hint text-red-300">{t("未能刷新档案列表：{loadError}", { loadError })}</div>
                    <button
                      className="nx-btn nx-btn-ghost nx-btn-xs mt-1.5"
                      onClick={() => void reload()}
                    >
                      <IconRefresh size={11} />
                      {t("重试")}
                    </button>
                  </div>
                )}
                {view.profiles.length > 0 ? (
                  view.profiles.map((p) => (
                    <button
                      key={p.id}
                      className={`nx-menu-item w-full items-start ${draft?.id === p.id ? "bg-blue-500/15" : ""}`}
                      title={p.model ? `${p.name} · ${p.model}` : p.baseUrl}
                      aria-current={draft?.id === p.id ? "true" : undefined}
                      data-profile-option={p.id}
                      onClick={() => void selectProfile(p.id)}
                    >
                      <span className="nx-menu-icon mt-0.5">
                        {view.activeId === p.id ? (
                          <IconCheck size={12} className="text-green-300" />
                        ) : (
                          <span className="nx-dot" />
                        )}
                      </span>
                      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                        <span className="flex min-w-0 items-baseline gap-1.5">
                          <span data-profile-option-name className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                            {p.name || p.model}
                          </span>
                          {view.activeId === p.id && (
                            <span className="nx-menu-hint shrink-0 text-green-400/80">{t("默认")}</span>
                          )}
                        </span>
                        {p.model && (
                          <span
                            data-profile-option-model
                            className="font-mono text-[10.5px] leading-snug text-[var(--nx-fg-tertiary)] [overflow-wrap:anywhere]"
                          >
                            {p.model}
                          </span>
                        )}
                      </span>
                    </button>
                  ))
                ) : (
                  <div className="nx-hint px-2 py-3 text-center text-[11px]">{t("暂无模型档案。点「+」添加，或使用预设。")}</div>
                )}
              </>
            )}
          </div>
          <div className="mt-2">
            <div className="mb-1 text-[10.5px] text-neutral-500">{t("快速填充（预设）")}</div>
            <div className="flex flex-wrap gap-1">
              {MODEL_PRESETS.map((p) => (
                <button
                  key={p.id}
                  className="nx-chip pointer-coarse:min-h-6"
                  title={t("填入 {id} 的默认地址和模型", { id: p.id })}
                  onClick={() => void applyPreset(p.id)}
                >
                  <IconSparkles size={10} />
                  <span>{p.label}</span>
                </button>
              ))}
            </div>
          </div>
        </div>

        <div className="min-w-0 flex-1">
          {draft ? (
            <div className="flex flex-col gap-2.5">
              <Field label={t("显示名称")} htmlFor={`${fieldId}-name`}>
                <input
                  id={`${fieldId}-name`}
                  className="nx-input"
                  placeholder={t("例如 公司 DeepSeek")}
                  value={draft.name}
                  onChange={(e) => patch({ name: e.target.value })}
                />
              </Field>

              <Field label={t("接口类型")} htmlFor={`${fieldId}-provider`}>
                <Select
                  id={`${fieldId}-provider`}
                  ariaLabel={t("接口类型")}
                  value={draft.provider ?? ""}
                  options={[
                    { value: "", label: t("OpenAI 兼容") },
                    { value: "anthropic", label: "Anthropic" },
                  ]}
                  onChange={(value) => {
                    const provider = value as ModelProviderKind;
                    patch({
                      provider,
                      ...(provider === "anthropic" && !draft.baseUrl.trim() ? { baseUrl: ANTHROPIC_DEFAULT_BASE_URL } : {}),
                    });
                  }}
                />
                {anthropic && (
                  <div className="nx-hint mt-1 text-[10.5px]">{t("使用 Anthropic Messages API，支持提示缓存与扩展思考。")}</div>
                )}
              </Field>

              <Field label="Base URL" htmlFor={`${fieldId}-base-url`}>
                <input
                  id={`${fieldId}-base-url`}
                  className="nx-input font-mono"
                  placeholder={anthropic ? ANTHROPIC_DEFAULT_BASE_URL : "https://api.deepseek.com/v1"}
                  value={draft.baseUrl}
                  onChange={(e) => patch({ baseUrl: e.target.value })}
                />
              </Field>

              <Field label="API Key" htmlFor={`${fieldId}-api-key`}>
                <div className="nx-field">
                  <span className="nx-field-icon">
                    <IconKey size={12} />
                  </span>
                  <input
                    id={`${fieldId}-api-key`}
                    className="nx-input pr-8 font-mono"
                    type={showKey ? "text" : "password"}
                    placeholder="sk-..."
                    value={draft.apiKey}
                    autoComplete="off"
                    onChange={(e) => patch({ apiKey: e.target.value })}
                  />
                  <button
                    className="nx-icon-btn nx-icon-btn-sm pointer-coarse:min-h-6 pointer-coarse:min-w-6 absolute top-1/2 right-1 -translate-y-1/2 disabled:opacity-40"
                    title={
                      profileKeyUnavailable(draft)
                        ? t("已保存的密钥不可查看，只能替换")
                        : showKey
                          ? t("隐藏密钥")
                          : t("显示密钥")
                    }
                    disabled={profileKeyUnavailable(draft)}
                    onClick={() => setShowKey((v) => !v)}
                  >
                    {showKey ? <IconEyeOff size={12} /> : <IconEye size={12} />}
                  </button>
                </div>
              </Field>

              <Field label={t("模型名")} htmlFor={`${fieldId}-model`}>
                <div className="relative flex gap-1">
                  {anthropic ? (
                    <div className="min-w-0 flex-1">
                      <Combobox
                        id={`${fieldId}-model`}
                        ariaLabel={t("模型名")}
                        className="font-mono"
                        placeholder="claude-opus-5-5"
                        value={draft.model}
                        options={ANTHROPIC_MODELS.map((value) => ({ value }))}
                        onChange={(value) => patch({ model: value })}
                      />
                    </div>
                  ) : (
                    <input
                      id={`${fieldId}-model`}
                      className="nx-input min-w-0 flex-1 font-mono"
                      placeholder="deepseek-chat"
                      value={draft.model}
                      onChange={(e) => patch({ model: e.target.value })}
                    />
                  )}
                  <button
                    className="nx-btn nx-btn-outline shrink-0"
                    title={t("使用当前地址和密钥获取模型列表")}
                    disabled={busy}
                    onClick={() => void refreshModels()}
                  >
                    {busy ? <IconLoader size={12} className="animate-spin" /> : <IconRefresh size={12} />}
                    {t("刷新模型列表")}
                  </button>
                  {modelsOpen && models.length > 0 && (
                    <div className="absolute top-full right-0 z-10 mt-1 max-h-52 w-[min(280px,calc(100vw-64px))] overflow-y-auto rounded-md border border-neutral-700 bg-neutral-900 p-1 shadow-lg">
                      <div className="nx-menu-title">{t("选择一项填入模型名")}</div>
                      {models.map((m) => (
                        <button
                          key={m}
                          className="nx-menu-item w-full"
                          onClick={() => {
                            patch({ model: m });
                            setModelsOpen(false);
                          }}
                        >
                          <span className="nx-menu-label font-mono">{m}</span>
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              </Field>

              <div className="mt-1 border-t border-neutral-800/60 pt-2.5">
                <button
                  type="button"
                  className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
                  aria-expanded={advancedOpen}
                  aria-controls={advancedPanelId}
                  onClick={() =>
                    setAdvancedState((prev) =>
                      draft && prev.id === draft.id ? { ...prev, open: !prev.open } : prev,
                    )
                  }
                >
                  {advancedOpen ? (
                    <IconChevronDown size={12} className="shrink-0" />
                  ) : (
                    <IconChevronRight size={12} className="shrink-0" />
                  )}
                  {t("高级参数")}
                </button>
                {advancedOpen && (
                  <div id={advancedPanelId} className="mt-2.5 flex flex-col gap-2.5">
                    <div className="nx-setting-label text-neutral-500">{t("生成与上下文")}</div>
                    <Field label={t("回退模型（可选）")} htmlFor={`${fieldId}-fallback`}>
                      <input
                        id={`${fieldId}-fallback`}
                        className="nx-input font-mono"
                        placeholder={t("主模型失败时改用的模型名")}
                        value={fallbackModelLabel(draft as ModelProfile)}
                        onChange={(e) => patch({ fallbackModel: fallbackModelFromInput(e.target.value) })}
                      />
                      {!isNew && <div className="nx-hint mt-1 text-[10.5px]">{t("清空后保存将移除回退模型。")}</div>}
                    </Field>

                    <div className="flex flex-col gap-3 min-[400px]:flex-row">
                      {!anthropic && (
                      <div className="flex-1">
                        <Field label={t("温度")} htmlFor={`${fieldId}-temperature`}>
                          <input
                            id={`${fieldId}-temperature`}
                            className="nx-input font-mono"
                            type="number"
                            min={0}
                            max={2}
                            step={0.1}
                            placeholder={t("接口地址默认（0–2）")}
                            value={draft.temperature ?? ""}
                            onChange={(e) =>
                              patch({ temperature: e.target.value === "" ? null : Number(e.target.value) })
                            }
                          />
                        </Field>
                      </div>
                      )}
                      <div className="flex-1">
                        <Field label={t("上下文窗口")} htmlFor={`${fieldId}-context`}>
                          <Combobox
                            id={`${fieldId}-context`}
                            ariaLabel={t("上下文窗口")}
                            className="font-mono"
                            placeholder={t("默认（256K tokens）")}
                            inputMode="numeric"
                            value={draft.contextWindow?.toString() ?? ""}
                            options={CONTEXT_WINDOW_PRESETS.map((value) => ({
                              value: value.toString(),
                              label: value === 1048576 ? "1M tokens" : `${value / 1024}K tokens`,
                            }))}
                            onChange={(value) => {
                              if (value === "" || /^\d+$/.test(value)) patch({ contextWindow: value === "" ? null : Number(value) });
                            }}
                          />
                          <div className="nx-hint mt-1 text-[10.5px]">{t("用于估算上下文用量，可自定义。")}</div>
                        </Field>
                      </div>
                    </div>

                    <Field label={t("思考强度")} htmlFor={`${fieldId}-reasoning-effort`}>
                      <Combobox
                        id={`${fieldId}-reasoning-effort`}
                        ariaLabel={t("思考强度")}
                        className="font-mono"
                        placeholder={t("使用服务商默认值")}
                        value={draft.reasoningEffort ?? ""}
                        options={(anthropic ? ANTHROPIC_EFFORT_PRESETS : REASONING_EFFORT_PRESETS).map((value) => ({ value }))}
                        onChange={(value) => patch({ reasoningEffort: value })}
                      />
                      <div className="nx-hint mt-1 text-[10.5px]">
                        {anthropic
                          ? t("作为 Anthropic 的 effort 参数发送；minimal 按 low 处理。")
                          : t("仅对支持的 OpenAI 兼容端点生效，可自定义。")}
                      </div>
                    </Field>

                    {anthropic && (
                      <Field label={t("扩展思考")} htmlFor={`${fieldId}-thinking`}>
                        <Select
                          id={`${fieldId}-thinking`}
                          ariaLabel={t("扩展思考")}
                          value={draft.thinking ?? ""}
                          options={[
                            { value: "", label: t("自适应（默认）") },
                            { value: "budget", label: t("固定预算（旧模型）") },
                            { value: "off", label: t("关闭（旧模型）") },
                          ]}
                          onChange={(value) => patch({ thinking: value as ModelThinkingMode })}
                        />
                        {draft.thinking === "budget" && (
                          <input
                            id={`${fieldId}-thinking-budget`}
                            aria-label={t("思考预算（tokens）")}
                            className="nx-input mt-1.5 font-mono"
                            type="number"
                            min={THINKING_BUDGET_MIN}
                            max={MAX_TOKENS_HARD_LIMIT}
                            step={1}
                            placeholder={t("思考预算（tokens），默认 8192")}
                            value={draft.thinkingBudget?.toString() ?? ""}
                            onChange={(e) => patch({ thinkingBudget: thinkingBudgetFromInput(e.target.value) })}
                          />
                        )}
                        <div className="nx-hint mt-1 text-[10.5px]">
                          {t("当前 Claude 模型只支持自适应思考，用思考强度控制深度；固定预算和关闭仅适用于旧模型。")}
                        </div>
                      </Field>
                    )}

                    <Field label={t("AI 信息脱敏")} htmlFor={`${fieldId}-privacy`}>
                      <Select
                        id={`${fieldId}-privacy`}
                        ariaLabel={t("AI 信息脱敏")}
                        value={draft.privacy ?? ""}
                        options={[
                          { value: "", label: t("跟随全局设置") },
                          { value: "on", label: t("始终开启") },
                          { value: "off", label: t("始终关闭") },
                        ]}
                        onChange={(value) => patch({ privacy: value as ModelPrivacyOverride })}
                      />
                      <div className="nx-hint mt-1 text-[10.5px]">
                        {t("仅对此模型生效，覆盖设置中的 AI 信息脱敏。始终开启需已选本地隐私模型，否则请求会被阻止。")}
                      </div>
                    </Field>

                    <Field label={t("最大输出")} htmlFor={`${fieldId}-max-tokens`}>
                      <input
                        id={`${fieldId}-max-tokens`}
                        className="nx-input font-mono"
                        type="number"
                        min={1}
                        max={MAX_TOKENS_HARD_LIMIT}
                        step={1}
                        placeholder={t("使用服务商默认值")}
                        value={maxTokensLabel(draft as ModelProfile)}
                        onChange={(e) => patch({ maxTokens: maxTokensFromInput(e.target.value) })}
                      />
                      <div className="nx-hint mt-1 text-[10.5px]">
                        {t("上限为上下文窗口的一半，且不超过 {MAX_TOKENS_HARD_LIMIT} tokens。", { MAX_TOKENS_HARD_LIMIT })}</div>
                    </Field>

                    <div className="nx-setting-label mt-1 text-neutral-500">{t("网络与容错")}</div>
                    <div className="flex flex-col gap-3 min-[400px]:flex-row">
                      <div className="flex-1">
                        <Field label={t("请求超时（秒）")} htmlFor={`${fieldId}-request-timeout`}>
                          <input
                            id={`${fieldId}-request-timeout`}
                            className="nx-input font-mono"
                            type="number"
                            min={1}
                            max={3600}
                            step={1}
                            placeholder={t("使用服务商默认值")}
                            value={requestTimeoutLabel(draft as ModelProfile)}
                            onChange={(e) => patch({ requestTimeoutSeconds: timeoutSecondsFromInput(e.target.value, false) })}
                          />
                        </Field>
                      </div>
                      <div className="flex-1">
                        <Field label={t("响应空闲超时（秒）")} htmlFor={`${fieldId}-idle-timeout`}>
                          <input
                            id={`${fieldId}-idle-timeout`}
                            className="nx-input font-mono"
                            type="number"
                            min={0}
                            max={3600}
                            step={1}
                            placeholder={t("接口地址默认；0 为关闭")}
                            value={idleTimeoutLabel(draft as ModelProfile)}
                            onChange={(e) => patch({ idleTimeoutSeconds: timeoutSecondsFromInput(e.target.value, true) })}
                          />
                        </Field>
                      </div>
                    </div>

                    <div className="flex flex-col gap-3 min-[400px]:flex-row">
                      <div className="flex-1">
                        <Field label={t("自动暂停阈值（次）")} htmlFor={`${fieldId}-circuit-threshold`}>
                          <input
                            id={`${fieldId}-circuit-threshold`}
                            className="nx-input font-mono"
                            type="number"
                            min={1}
                            max={100}
                            step={1}
                            placeholder={t("默认 {CIRCUIT_DEFAULT_THRESHOLD}", { CIRCUIT_DEFAULT_THRESHOLD })}
                            value={circuitThresholdLabel(draft as ModelProfile)}
                            onChange={(e) => patch({ circuitFailureThreshold: circuitThresholdFromInput(e.target.value) })}
                          />
                        </Field>
                      </div>
                      <div className="flex-1">
                        <Field label={t("自动暂停时长（秒）")} htmlFor={`${fieldId}-circuit-cooldown`}>
                          <input
                            id={`${fieldId}-circuit-cooldown`}
                            className="nx-input font-mono"
                            type="number"
                            min={1}
                            max={3600}
                            step={1}
                            placeholder={t("默认 {CIRCUIT_DEFAULT_COOLDOWN_SECONDS}", { CIRCUIT_DEFAULT_COOLDOWN_SECONDS })}
                            value={circuitCooldownLabel(draft as ModelProfile)}
                            onChange={(e) => patch({ circuitCooldownSeconds: circuitCooldownFromInput(e.target.value) })}
                          />
                        </Field>
                      </div>
                    </div>
                    <div className="nx-hint mt-0.5 text-[10.5px]">{t("连续失败达到阈值后暂停请求，到时自动恢复。")}</div>
                    {isNew ? (
                      <div className="nx-hint mt-0.5 text-[10.5px]">{t("保存后可查看暂停状态")}</div>
                    ) : (
                      <CircuitRuntimeStatus key={draft.id} profileId={draft.id} nonce={circuitNonce} />
                    )}

                    <Field label={t("代理")} htmlFor={`${fieldId}-proxy`}>
                      <input
                        id={`${fieldId}-proxy`}
                        className="nx-input font-mono"
                        placeholder="http://127.0.0.1:7890"
                        value={draft.proxy ?? ""}
                        onChange={(e) => patch({ proxy: e.target.value || null })}
                      />
                      <div className="nx-hint mt-1 text-[10.5px]">{t("留空则用 HTTPS_PROXY、HTTP_PROXY 或 ALL_PROXY 环境变量；macOS 未设置时用系统代理。")}</div>
                    </Field>

                    <label className="flex cursor-pointer items-center gap-2 text-[12px] text-neutral-300">
                      <input
                        className="nx-check"
                        type="checkbox"
                        checked={draft.stream}
                        onChange={(e) => patch({ stream: e.target.checked })}
                      />
                      {t("流式输出")}
                    </label>
                  </div>
                )}
              </div>

              <div className="nx-hint mt-0.5">
                {t("API 密钥加密保存在当前 NexTerm 实例；模型请求只发往所填接口地址。")}
              </div>
            </div>
          ) : (
            <div className="flex h-full min-h-[240px] flex-col items-center justify-center gap-2 text-center">
              <IconKey size={20} className="text-[var(--nx-fg-tertiary)]" />
              <div className="nx-hint max-w-[280px]">
                {t("选择档案编辑，或新增档案、使用预设。")}
              </div>
              <button className="nx-btn nx-btn-primary nx-btn-sm" onClick={() => void newProfile()}>
                <IconPlus size={12} />
                {t("新增档案")}
              </button>
            </div>
          )}
        </div>
      </div>

      {testResult && (
        <div
          className={`rounded-md border px-2.5 py-2 text-[11px] ${
            testResult.modelsOk && testResult.chatOk
              ? "nx-alert-success"
              : "nx-alert-danger"
          }`}
        >
          {testResult.modelsOk && testResult.chatOk ? (
            t("连接正常，可以使用")
          ) : (
            <div className="flex flex-col gap-0.5">
              {!testResult.modelsOk && <span>{t("未能获取模型列表：{value}", { value: testResult.modelsError || t("原因未知") })}</span>}
              {!testResult.chatOk && <span>{t("未能发起对话：{value}", { value: testResult.chatError || t("原因未知") })}</span>}
            </div>
          )}
        </div>
      )}

      <div className="flex flex-wrap items-center gap-2 border-t border-neutral-800/60 pt-3">
        {draft ? (
          <>
            {/* A zero basis with a fixed minimum keeps the line breaks the same
                whether or not the unsaved marker is showing. */}
            <span
              data-profile-status
              className="nx-hint min-w-24 flex-1 basis-0 self-center truncate text-[10.5px]"
              title={dirty ? t("有未保存的修改") : undefined}
            >
              {isNew ? t("新档案（尚未保存）") : isActive ? t("默认") : `${draft.name}`}
              {dirty && <span className="ml-1 text-[var(--nx-fg-warning)]">{t("· 有未保存的修改")}</span>}
            </span>
            <button
              className="nx-btn nx-btn-outline nx-btn-sm"
              title={t("只恢复高级参数，保存后生效")}
              disabled={busy || paramsAtDefaults}
              onClick={resetParams}
            >
              <IconRefresh size={12} />
              {t("恢复默认参数")}
            </button>
            <button
              className="nx-btn nx-btn-outline nx-btn-sm"
              title={
                isNew
                  ? t("保存后才能测试连接")
                  : dirty
                    ? t("有未保存的修改，保存后才能测试")
                    : t("使用已保存的档案测试连接")
              }
              disabled={busy || testing || isNew || dirty}
              onClick={() => void testConnection()}
            >
              {testing ? <IconLoader size={12} className="animate-spin" /> : <IconRefresh size={12} />}
              {testing ? t("正在测试…") : t("测试连接")}
            </button>
            <button
              className="nx-btn nx-btn-outline nx-btn-sm"
              title={
                isNew
                  ? t("保存后才能设为默认")
                  : isActive
                    ? t("已是默认档案")
                    : t("设为默认：新对话和未指定模型的对话使用它")
              }
              disabled={busy || isNew || isActive}
              onClick={() => void activate()}
            >
              <IconCheck size={12} />
              {t("设为默认")}
            </button>
            <button
              className="nx-btn nx-btn-outline nx-btn-sm"
              title={isNew ? t("保存后才能复制") : t("复制档案（含接口地址和 API 密钥）")}
              disabled={busy || isNew}
              onClick={() => void duplicate()}
            >
              <IconCopy size={12} />
              {t("复制档案")}
            </button>
            <button
              className="nx-btn nx-btn-danger nx-btn-sm"
              disabled={busy || isNew}
              onClick={() => void remove()}
            >
              <IconTrash size={12} />
              {t("删除档案")}
            </button>
            <button className="nx-btn nx-btn-primary nx-btn-sm" disabled={busy} onClick={() => void save()}>
              {busy ? <IconLoader size={12} className="animate-spin" /> : <IconSave size={12} />}
              {t("保存")}
            </button>
          </>
        ) : (
          onRequestClose && (
            <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={onRequestClose}>
              {t("关闭")}
            </button>
          )
        )}
      </div>
    </div>
  );
}

function CircuitRuntimeStatus({ profileId, nonce }: { profileId: string; nonce: number }) {
  const [status, setStatus] = useState<AiCircuitStatusDto | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [now, setNow] = useState(() => Date.now());

  const load = useCallback(async () => {
    try {
      setStatus(await modelApi.circuitStatus(profileId));
      setError(null);
    } catch (e) {
      setError(describeError(e));
    }
  }, [profileId]);

  useEffect(() => {
    void load();
  }, [load, nonce]);

  const state = status ? circuitRuntimeState(status, now) : null;
  const openUntil = status?.openUntil;

  useEffect(() => {
    if (state !== "open" || openUntil == null) return;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [state, openUntil]);

  return (
    <div className="mt-0.5 flex items-start gap-1.5">
      <span className="nx-hint flex-1 text-[10.5px]">
        {error ? (
          <span className="text-red-300">{t("未能读取暂停状态：{error}", { error })}</span>
        ) : !status ? (
          t("暂停状态加载中…")
        ) : (
          <span
            className={
              state === "open"
                ? "text-red-300"
                : state === "closed"
                  ? "text-[var(--nx-fg-warning)]"
                  : undefined
            }
          >
            {circuitStatusText(status, now)}
          </span>
        )}
      </span>
      <button
        className="nx-icon-btn nx-icon-btn-sm pointer-coarse:min-h-6 pointer-coarse:min-w-6 shrink-0"
        title={t("重新读取暂停状态")}
        onClick={() => void load()}
      >
        <IconRefresh size={11} />
      </button>
    </div>
  );
}

function sceneLabel(source: string): string {
  switch (source) {
    case "cron":
      return t("定时任务");
    case "subagent":
      return t("子任务");
    default:
      return t("对话");
  }
}

function formatLatency(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return "—";
  if (ms >= 1000) return `${(ms / 1000).toFixed(1)}s`;
  return `${Math.round(ms)}ms`;
}

export function UsageSummarySection() {
  const [rows, setRows] = useState<AiUsageSummaryRow[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [names, setNames] = useState<Record<string, string>>({});

  useEffect(() => {
    let canceled = false;
    void modelApi
      .usageSummary()
      .then((list) => {
        if (!canceled) setRows(list);
      })
      .catch((e) => {
        if (!canceled) setError(describeError(e));
      });
    void modelApi
      .overview()
      .then((view) => {
        if (canceled) return;
        const map: Record<string, string> = {};
        for (const p of view.profiles) map[p.id] = p.name;
        setNames(map);
      })
      .catch(() => undefined);
    return () => {
      canceled = true;
    };
  }, []);

  return (
    <div className="border-t border-neutral-800/60 pt-3">
      <div className="mb-1.5 text-[11px] font-medium text-neutral-300">{t("用量汇总（按场景 / 档案）")}</div>
      {error ? (
        <div className="nx-hint text-red-300">{t("未能加载用量：{error}", { error })}</div>
      ) : !rows ? (
        <div className="nx-hint text-[11px]">{t("用量加载中…")}</div>
      ) : rows.length === 0 ? (
        <div className="nx-hint text-[11px]">{t("暂无已完成的 AI 任务")}</div>
      ) : (
        <div className="max-h-40 overflow-y-auto rounded-md border border-neutral-800/70">
          <table className="w-full text-[11px]">
            <thead>
              <tr className="border-b border-neutral-800/70 text-neutral-500">
                <th className="px-2 py-1 text-left font-medium">{t("场景")}</th>
                <th className="px-2 py-1 text-left font-medium">{t("档案")}</th>
                <th className="px-2 py-1 text-right font-medium">{t("运行")}</th>
                <th className="px-2 py-1 text-right font-medium">{t("输入")}</th>
                <th className="px-2 py-1 text-right font-medium">{t("输出")}</th>
                <th className="px-2 py-1 text-right font-medium">{t("缓存写入")}</th>
                <th className="px-2 py-1 text-right font-medium">{t("平均延迟")}</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => (
                <tr key={`${row.source}/${row.profileId}`} className="border-b border-neutral-800/40 last:border-b-0">
                  <td className="px-2 py-1 text-neutral-300">{sceneLabel(row.source)}</td>
                  <td className="max-w-[140px] truncate px-2 py-1 text-neutral-300" title={row.profileId}>
                    {row.profileId ? (names[row.profileId] ?? row.profileId) : t("未记录")}
                  </td>
                  <td className="px-2 py-1 text-right font-mono text-neutral-400">{row.runs}</td>
                  <td className="px-2 py-1 text-right font-mono text-neutral-400">{formatTokens(row.tokensIn)}</td>
                  <td className="px-2 py-1 text-right font-mono text-neutral-400">{formatTokens(row.tokensOut)}</td>
                  <td className="px-2 py-1 text-right font-mono text-neutral-400">{formatTokens(row.cacheCreationTokens)}</td>
                  <td className="px-2 py-1 text-right font-mono text-neutral-400">{formatLatency(row.averageLatencyMs)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}

export function ModelPanel({ onClose }: { onClose: () => void }) {
  const [dirty, setDirty] = useState(false);
  const modalRef = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const layer = useOverlayFocus(true, modalRef);

  const requestClose = async () => {
    if (
      dirty &&
      !(await ask(t("有未保存的修改，关闭面板将丢弃。确定继续吗？"), {
        title: t("放弃未保存的修改"),
        kind: "warning",
      }))
    ) {
      return;
    }
    onClose();
  };

  return (
    <div className="nx-overlay z-[70]" onClick={() => void requestClose()}>
      <div
        ref={modalRef}
        className="nx-modal nx-modal-lg"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onClick={(e) => e.stopPropagation()}
        onKeyDown={(e) => {
          e.stopPropagation();
          if (!layer.isTopmost()) return;
          if (e.key === "Escape" && !e.repeat && !isImeKeyEvent(e)) {
            e.preventDefault();
            void requestClose();
            return;
          }
          trapOverlayTab(e, modalRef.current);
        }}
      >
        <div className="nx-modal-header">
          <IconKey size={14} className="text-neutral-400" />
          <span id={titleId} className="text-[13px] font-semibold text-neutral-100">{t("模型配置")}</span>
          <span className="nx-hint ml-1 text-[10.5px]">{t("多档案 · 密钥加密保存")}</span>
          <div className="nx-spacer" />
          <button className="nx-icon-btn nx-icon-btn-sm pointer-coarse:min-h-6 pointer-coarse:min-w-6" title={t("关闭模型配置")} aria-label={t("关闭模型配置")} onClick={() => void requestClose()}>
            <IconClose size={13} />
          </button>
        </div>

        <div className="nx-modal-body">
          <ModelManager onDirtyChange={setDirty} onRequestClose={() => void requestClose()} />
          <UsageSummarySection />
        </div>
      </div>
    </div>
  );
}

function Field({
  label,
  htmlFor,
  children,
}: {
  label: string;
  htmlFor: string;
  children: ReactNode;
}) {
  return (
    <div>
      <label className="nx-label" htmlFor={htmlFor}>{label}</label>
      {children}
    </div>
  );
}
