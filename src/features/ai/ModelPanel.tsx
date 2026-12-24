import { useCallback, useEffect, useId, useRef, useState, type ReactNode } from "react";
import { modelApi, type AiUsageSummaryRow, type ModelProfile, type ModelProfilesView, type ProviderTestResult } from "../../ipc/commands";
import type { AiCircuitStatusDto, ModelPrivacyOverride, ModelProviderKind, ModelThinkingMode } from "../../ipc/types";
import { useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { isPhoneApp } from "../../app/phoneApp";
import { isAndroidShell } from "../../ui/mobileDownload";
import { Combobox } from "../../ui/Combobox";
import { Select } from "../../ui/Select";
import { SecretInput } from "../../ui/SecretInput";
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
  requestTimeoutLabel,
  sameModelProfile,
  selectModelProfileId,
  THINKING_BUDGET_MIN,
  thinkingBudgetFromInput,
  timeoutSecondsFromInput,
} from "./modelLifecycle";
import { needsModelChoice } from "./ChooseModel";
import { formatTokens } from "./UsageRing";
import {
  IconCheck,
  IconCheckCircle,
  IconCopy,
  IconChevronDown,
  IconChevronRight,
  IconClose,
  IconKey,
  IconLoader,
  IconPlus,
  IconRefresh,
  IconSave,
  IconSparkles,
  IconTrash,
  IconXCircle,
  IconZap,
} from "../../ui/icons";
import { t } from "../../i18n";

/** A connection test either returns both checks or fails before reporting them. */
type ConnectionTestOutcome = ProviderTestResult | { fatal: string };

function connectionCheckLabel(ok: boolean, error: string | null): string {
  return ok ? t("Available") : t("Failed ({value})", { value: error || t("Cause not identified") });
}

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
  const [models, setModels] = useState<string[]>([]);
  const [modelsOpen, setModelsOpen] = useState(false);
  const [testing, setTesting] = useState(false);
  const [testResult, setTestResult] = useState<ConnectionTestOutcome | null>(null);
  const [circuitNonce, setCircuitNonce] = useState(0);

  const isNew = !!draft && draft.id === "";
  const anthropic = !!draft && isAnthropicProfile(draft);
  const savedProfile = view?.profiles.find((p) => p.id === draft?.id) ?? null;
  const dirty = !!draft && (!savedProfile || !sameModelProfile(savedProfile, draft as ModelProfile));
  const testPassed = !!testResult && !("fatal" in testResult) && testResult.modelsOk && testResult.chatOk;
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
    return ask(t("You have unsaved changes; {what} will discard them. Continue?", { what }), {
      title: t("Discard unsaved changes"),
      kind: "warning",
    });
  };

  const selectProfile = async (id: string) => {
    const p = view?.profiles.find((x) => x.id === id);
    if (!p) return;
    if (!(await guardDiscard(t("Switch profile")))) return;
    setDraft({ ...p });
    setModels([]);
    setModelsOpen(false);
    setTestResult(null);
  };

  const newProfile = async () => {
    if (!(await guardDiscard(t("Add profile")))) return;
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
      pushToast("info", t("Saved model profile \"{name}\"", { name: saved.name }));
      setTestResult(null);
    } catch (e) {
      pushToast("error", t("Failed to save: {value}", { value: describeError(e) }));
    } finally {
      setBusy(false);
    }
  };

  const activate = async () => {
    if (!draft || !savedProfile) return;
    if (!(await guardDiscard(t("Set as default")))) return;
    const target = savedProfile;
    const previousActiveId = view?.activeId ?? null;
    // The list marks the new default at once; a failed switch puts the previous mark back.
    setView((prev) => (prev ? { ...prev, activeId: target.id } : prev));
    setBusy(true);
    try {
      await modelApi.activate(target.id);
      useUi.getState().bumpModelProfilesRevision();
      pushToast("info", t("Default model changed to \"{name}\"", { name: target.name }));
    } catch (e) {
      setView((prev) => (prev && prev.activeId === target.id ? { ...prev, activeId: previousActiveId } : prev));
      pushToast("error", t("Failed to switch model: {value}", { value: describeError(e) }));
    } finally {
      setBusy(false);
    }
  };

  // duplicate copies the saved profile, its API key included, and opens the copy for editing.
  const duplicate = async () => {
    if (!savedProfile) return;
    if (!(await guardDiscard(t("Copy profile")))) return;
    const source = savedProfile;
    setBusy(true);
    try {
      const copied = await modelApi.duplicate(source.id, t("{name} copy", { name: source.name || source.model }));
      setDraft({ ...copied });
      setModels([]);
      setModelsOpen(false);
      setTestResult(null);
      useUi.getState().bumpModelProfilesRevision();
      pushToast("info", t("Copied as \"{name}\"", { name: copied.name }));
    } catch (e) {
      pushToast("error", t("Could not copy the profile: {value}", { value: describeError(e) }));
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    if (!draft || !draft.id) return;
    const ok = await ask(t("Delete the model profile \"{value}\"? This cannot be undone.", { value: draft.name || draft.model }), {
      title: t("Delete profile"),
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
      pushToast("info", t("Deleted profile \"{value}\"", { value: removed.name || removed.model }));
    } catch (e) {
      pushToast("error", t("Failed to delete: {value}", { value: describeError(e) }));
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
        pushToast("info", t("{malformed} items in the model list were not recognized and were ignored", { malformed: list.malformed }));
      } else if (list.models.length === 0) {
        pushToast("info", t("No models returned. Check the address and key, or enter a model name manually."));
      }
    } catch (e) {
      pushToast("error", t("Failed to get model list: {value}", { value: describeError(e) }));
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
      const fatal = describeError(e);
      setTestResult({ fatal });
      pushToast("error", t("Failed to complete the connection test: {value}", { value: fatal }));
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
      pushToast("error", t("Failed to read presets: {value}", { value: describeError(e) }));
    }
  };

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-col gap-4 min-[560px]:flex-row">
        <div className={`flex flex-col ${listWidthClassName}`}>
          <div className="mb-1.5 flex items-center gap-1">
            <span className="text-[11px] font-medium text-neutral-300">{t("Model profile")}</span>
            <div className="nx-spacer" />
            <button
              className="nx-icon-btn nx-icon-btn-sm pointer-coarse:min-h-6 pointer-coarse:min-w-6"
              title={t("Add profile")}
              aria-label={t("Add profile")}
              onClick={() => void newProfile()}
            >
              <IconPlus size={13} />
            </button>
          </div>
          <div className="max-h-56 min-h-0 overflow-y-auto overscroll-contain rounded-md border border-neutral-800/70 bg-neutral-950/40 p-1 min-[560px]:min-h-[220px] min-[560px]:max-h-[420px]">
            {!view ? (
              loadError ? (
                <div className="px-2 py-3 text-center">
                  <div className="nx-hint text-red-300">{t("Could not read the profile list: {loadError}", { loadError })}</div>
                  <button
                    className="nx-btn nx-btn-ghost nx-btn-xs mt-1.5"
                    onClick={() => void reload()}
                  >
                    <IconRefresh size={11} />
                    {t("Retry")}
                  </button>
                </div>
              ) : (
                <div className="nx-hint px-2 py-3 text-center text-[11px]">{t("Reading model profiles…")}</div>
              )
            ) : (
              <>
                {loadError && (
                  <div className="mb-1 border-b border-neutral-800/60 px-2 pb-2 pt-1 text-center">
                    <div className="nx-hint text-red-300">{t("Could not refresh the profile list: {loadError}", { loadError })}</div>
                    <button
                      className="nx-btn nx-btn-ghost nx-btn-xs mt-1.5"
                      onClick={() => void reload()}
                    >
                      <IconRefresh size={11} />
                      {t("Retry")}
                    </button>
                  </div>
                )}
                {needsModelChoice(view) && <p className="px-2 pb-1.5 pt-1 text-[11px] text-amber-300">{t("A model has to be chosen on this device: the ones here came from your encrypted account. Open a profile, check its address and choose \"Set as default\".")}</p>}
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
                            <span className="nx-menu-hint shrink-0 text-green-400/80">{t("Default")}</span>
                          )}
                          {p.received && <span className="nx-menu-hint shrink-0 text-amber-300">{t("Not allowed on this device yet")}</span>}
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
                  <div className="nx-hint px-2 py-3 text-center text-[11px]">{t("No model profiles. Click \"+\" to add one, or use a preset.")}</div>
                )}
              </>
            )}
          </div>
          <div className="mt-2">
            <div className="mb-1 text-[10.5px] text-neutral-500">{t("Quick fill (presets)")}</div>
            <div className="flex flex-wrap gap-1 pointer-coarse:gap-2">
              {MODEL_PRESETS.map((p) => (
                <button
                  key={p.id}
                  className="nx-chip pointer-coarse:min-h-10 pointer-coarse:px-3"
                  title={t("Fill in the default address and model of {id}", { id: p.id })}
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
              <Field label={t("Display name")} htmlFor={`${fieldId}-name`}>
                <input
                  id={`${fieldId}-name`}
                  className="nx-input"
                  placeholder={t("For example Company DeepSeek")}
                  value={draft.name}
                  onChange={(e) => patch({ name: e.target.value })}
                />
              </Field>

              <Field label={t("API type")} htmlFor={`${fieldId}-provider`}>
                <Select
                  id={`${fieldId}-provider`}
                  ariaLabel={t("API type")}
                  value={draft.provider ?? ""}
                  options={[
                    { value: "", label: t("OpenAI-compatible") },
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
                  <div className="nx-hint mt-1 text-[10.5px]">{t("Uses the Anthropic Messages API, with prompt caching and extended thinking.")}</div>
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
                <SecretInput
                  id={`${fieldId}-api-key`}
                  placeholder="sk-..."
                  value={draft.apiKey}
                  onChange={(apiKey) => patch({ apiKey })}
                />
              </Field>

              <Field label={t("Model name")} htmlFor={`${fieldId}-model`}>
                <div className="relative flex gap-1">
                  {anthropic ? (
                    <div className="min-w-0 flex-1">
                      <Combobox
                        id={`${fieldId}-model`}
                        ariaLabel={t("Model name")}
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
                    title={t("Fetch the model list with the current address and key")}
                    disabled={busy}
                    onClick={() => void refreshModels()}
                  >
                    {busy ? <IconLoader size={12} className="animate-spin" /> : <IconRefresh size={12} />}
                    {t("Refresh model list")}
                  </button>
                  {modelsOpen && models.length > 0 && (
                    <div className="absolute top-full right-0 z-10 mt-1 max-h-52 w-[min(280px,calc(100vw-64px))] overflow-y-auto rounded-md border border-neutral-700 bg-neutral-900 p-1 shadow-lg">
                      <div className="nx-menu-title">{t("Choose one to fill in the model name")}</div>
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
                  {t("Advanced parameters")}
                </button>
                {advancedOpen && (
                  <div id={advancedPanelId} className="mt-2.5 flex flex-col gap-2.5">
                    <div className="nx-setting-label text-neutral-500">{t("Generation and context")}</div>
                    <Field label={t("Fallback model (optional)")} htmlFor={`${fieldId}-fallback`}>
                      <input
                        id={`${fieldId}-fallback`}
                        className="nx-input font-mono"
                        placeholder={t("Model name to use when the primary model fails")}
                        value={fallbackModelLabel(draft as ModelProfile)}
                        onChange={(e) => patch({ fallbackModel: fallbackModelFromInput(e.target.value) })}
                      />
                      {!isNew && <div className="nx-hint mt-1 text-[10.5px]">{t("Saving after clearing will remove the fallback model.")}</div>}
                    </Field>

                    <div className="flex flex-col gap-3 min-[400px]:flex-row">
                      {!anthropic && (
                      <div className="flex-1">
                        <Field label={t("Temperature")} htmlFor={`${fieldId}-temperature`}>
                          <input
                            id={`${fieldId}-temperature`}
                            className="nx-input font-mono"
                            type="number"
                            min={0}
                            max={2}
                            step={0.1}
                            placeholder={t("API default (0–2)")}
                            value={draft.temperature ?? ""}
                            onChange={(e) =>
                              patch({ temperature: e.target.value === "" ? null : Number(e.target.value) })
                            }
                          />
                        </Field>
                      </div>
                      )}
                      <div className="flex-1">
                        <Field label={t("Context window")} htmlFor={`${fieldId}-context`}>
                          <Combobox
                            id={`${fieldId}-context`}
                            ariaLabel={t("Context window")}
                            className="font-mono"
                            placeholder={t("Default (256K tokens)")}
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
                          <div className="nx-hint mt-1 text-[10.5px]">{t("Used to estimate context usage. Custom values allowed.")}</div>
                        </Field>
                      </div>
                    </div>

                    <Field label={t("Reasoning effort")} htmlFor={`${fieldId}-reasoning-effort`}>
                      <Combobox
                        id={`${fieldId}-reasoning-effort`}
                        ariaLabel={t("Reasoning effort")}
                        className="font-mono"
                        placeholder={t("Use the provider default")}
                        value={draft.reasoningEffort ?? ""}
                        options={(anthropic ? ANTHROPIC_EFFORT_PRESETS : REASONING_EFFORT_PRESETS).map((value) => ({ value }))}
                        onChange={(value) => patch({ reasoningEffort: value })}
                      />
                      <div className="nx-hint mt-1 text-[10.5px]">
                        {anthropic
                          ? t("Sent as the Anthropic effort parameter; minimal is treated as low.")
                          : t("Applies only to supported OpenAI-compatible endpoints. Custom values allowed.")}
                      </div>
                    </Field>

                    {anthropic && (
                      <Field label={t("Extended thinking")} htmlFor={`${fieldId}-thinking`}>
                        <Select
                          id={`${fieldId}-thinking`}
                          ariaLabel={t("Extended thinking")}
                          value={draft.thinking ?? ""}
                          options={[
                            { value: "", label: t("Adaptive (default)") },
                            { value: "budget", label: t("Fixed budget (older models)") },
                            { value: "off", label: t("Off (older models)") },
                          ]}
                          onChange={(value) => patch({ thinking: value as ModelThinkingMode })}
                        />
                        {draft.thinking === "budget" && (
                          <input
                            id={`${fieldId}-thinking-budget`}
                            aria-label={t("Thinking budget (tokens)")}
                            className="nx-input mt-1.5 font-mono"
                            type="number"
                            min={THINKING_BUDGET_MIN}
                            max={MAX_TOKENS_HARD_LIMIT}
                            step={1}
                            placeholder={t("Thinking budget (tokens), default 8192")}
                            value={draft.thinkingBudget?.toString() ?? ""}
                            onChange={(e) => patch({ thinkingBudget: thinkingBudgetFromInput(e.target.value) })}
                          />
                        )}
                        <div className="nx-hint mt-1 text-[10.5px]">
                          {t("Current Claude models support only adaptive thinking; use reasoning effort to control depth. Fixed budget and off apply only to older models.")}
                        </div>
                      </Field>
                    )}

                    <Field label={t("AI data masking")} htmlFor={`${fieldId}-privacy`}>
                      <Select
                        id={`${fieldId}-privacy`}
                        ariaLabel={t("AI data masking")}
                        value={draft.privacy ?? ""}
                        options={[
                          { value: "", label: t("Follow global setting") },
                          { value: "on", label: t("Always on") },
                          { value: "off", label: t("Always off") },
                        ]}
                        onChange={(value) => patch({ privacy: value as ModelPrivacyOverride })}
                      />
                      <div className="nx-hint mt-1 text-[10.5px]">
                        {t("Applies to this model only; overrides AI data masking in Settings. Always on requires a local privacy model, otherwise requests are blocked.")}
                      </div>
                    </Field>

                    <Field label={t("Max output")} htmlFor={`${fieldId}-max-tokens`}>
                      <input
                        id={`${fieldId}-max-tokens`}
                        className="nx-input font-mono"
                        type="number"
                        min={1}
                        max={MAX_TOKENS_HARD_LIMIT}
                        step={1}
                        placeholder={t("Use the provider default")}
                        value={maxTokensLabel(draft as ModelProfile)}
                        onChange={(e) => patch({ maxTokens: maxTokensFromInput(e.target.value) })}
                      />
                      <div className="nx-hint mt-1 text-[10.5px]">
                        {t("The limit is half of the context window and at most {MAX_TOKENS_HARD_LIMIT} tokens.", { MAX_TOKENS_HARD_LIMIT })}</div>
                    </Field>

                    <div className="nx-setting-label mt-1 text-neutral-500">{t("Network and fault tolerance")}</div>
                    <div className="flex flex-col gap-3 min-[400px]:flex-row">
                      <div className="flex-1">
                        <Field label={t("Request timeout (seconds)")} htmlFor={`${fieldId}-request-timeout`}>
                          <input
                            id={`${fieldId}-request-timeout`}
                            className="nx-input font-mono"
                            type="number"
                            min={1}
                            max={3600}
                            step={1}
                            placeholder={t("Use the provider default")}
                            value={requestTimeoutLabel(draft as ModelProfile)}
                            onChange={(e) => patch({ requestTimeoutSeconds: timeoutSecondsFromInput(e.target.value, false) })}
                          />
                        </Field>
                      </div>
                      <div className="flex-1">
                        <Field label={t("Response idle timeout (seconds)")} htmlFor={`${fieldId}-idle-timeout`}>
                          <input
                            id={`${fieldId}-idle-timeout`}
                            className="nx-input font-mono"
                            type="number"
                            min={0}
                            max={3600}
                            step={1}
                            placeholder={t("API default; 0 turns it off")}
                            value={idleTimeoutLabel(draft as ModelProfile)}
                            onChange={(e) => patch({ idleTimeoutSeconds: timeoutSecondsFromInput(e.target.value, true) })}
                          />
                        </Field>
                      </div>
                    </div>

                    <div className="flex flex-col gap-3 min-[400px]:flex-row">
                      <div className="flex-1">
                        <Field label={t("Auto-pause threshold (times)")} htmlFor={`${fieldId}-circuit-threshold`}>
                          <input
                            id={`${fieldId}-circuit-threshold`}
                            className="nx-input font-mono"
                            type="number"
                            min={1}
                            max={100}
                            step={1}
                            placeholder={t("Default {CIRCUIT_DEFAULT_THRESHOLD}", { CIRCUIT_DEFAULT_THRESHOLD })}
                            value={circuitThresholdLabel(draft as ModelProfile)}
                            onChange={(e) => patch({ circuitFailureThreshold: circuitThresholdFromInput(e.target.value) })}
                          />
                        </Field>
                      </div>
                      <div className="flex-1">
                        <Field label={t("Auto-pause duration (seconds)")} htmlFor={`${fieldId}-circuit-cooldown`}>
                          <input
                            id={`${fieldId}-circuit-cooldown`}
                            className="nx-input font-mono"
                            type="number"
                            min={1}
                            max={3600}
                            step={1}
                            placeholder={t("Default {CIRCUIT_DEFAULT_COOLDOWN_SECONDS}", { CIRCUIT_DEFAULT_COOLDOWN_SECONDS })}
                            value={circuitCooldownLabel(draft as ModelProfile)}
                            onChange={(e) => patch({ circuitCooldownSeconds: circuitCooldownFromInput(e.target.value) })}
                          />
                        </Field>
                      </div>
                    </div>
                    <div className="nx-hint mt-0.5 text-[10.5px]">{t("Requests pause after consecutive failures reach the threshold, then resume automatically.")}</div>
                    {isNew ? (
                      <div className="nx-hint mt-0.5 text-[10.5px]">{t("Pause status can be viewed after saving")}</div>
                    ) : (
                      <CircuitRuntimeStatus key={draft.id} profileId={draft.id} nonce={circuitNonce} />
                    )}

                    <Field label={t("Proxy")} htmlFor={`${fieldId}-proxy`}>
                      <input
                        id={`${fieldId}-proxy`}
                        className="nx-input font-mono"
                        placeholder="http://127.0.0.1:7890"
                        value={draft.proxy ?? ""}
                        onChange={(e) => patch({ proxy: e.target.value || null })}
                      />
                      <div className="nx-hint mt-1 text-[10.5px]">{!isPhoneApp()
                        ? t("Leave empty to use HTTPS_PROXY, HTTP_PROXY or ALL_PROXY; on macOS the system proxy is used if none is set.")
                        : isAndroidShell()
                          ? t("The Android system proxy is not detected. Enter it here if your network needs one.")
                          : t("Leave empty to use the manual HTTP proxy of the current Wi-Fi network. Automatic proxy configuration is not supported.")}</div>
                    </Field>

                    <label className="flex cursor-pointer items-center gap-2 text-[12px] text-neutral-300">
                      <input
                        className="nx-check"
                        type="checkbox"
                        checked={draft.stream}
                        onChange={(e) => patch({ stream: e.target.checked })}
                      />
                      {t("Streaming output")}
                    </label>
                  </div>
                )}
              </div>

              <div className="nx-hint mt-0.5">
                {t("API keys are stored encrypted on this NexTerm instance; model requests go only to the endpoint you enter.")}
              </div>
            </div>
          ) : (
            <div className="flex h-full min-h-[240px] flex-col items-center justify-center gap-2 text-center">
              <IconKey size={20} className="text-[var(--nx-fg-tertiary)]" />
              <div className="nx-hint max-w-[280px]">
                {t("Select a profile to edit, add one, or use a preset.")}
              </div>
              <button className="nx-btn nx-btn-primary nx-btn-sm" onClick={() => void newProfile()}>
                <IconPlus size={12} />
                {t("Add profile")}
              </button>
            </div>
          )}
        </div>
      </div>

      {testResult && (
        <div
          role="status"
          data-connection-test-result
          className={`rounded-md border px-2.5 py-2 text-[11px] ${testPassed ? "nx-alert-success" : "nx-alert-danger"}`}
        >
          <div className="mb-0.5 flex items-center gap-1.5 font-semibold">
            {testPassed ? <IconCheckCircle size={12} className="shrink-0" /> : <IconXCircle size={12} className="shrink-0" />}
            {testPassed ? t("Connection OK; ready to use") : t("Connection failed")}
          </div>
          {"fatal" in testResult ? (
            <span className="break-words">{t("Call failed: {fatal}", { fatal: testResult.fatal })}</span>
          ) : (
            <div className="flex flex-col gap-0.5 break-words">
              <span>{t("Model list: {value}", { value: connectionCheckLabel(testResult.modelsOk, testResult.modelsError) })}</span>
              <span>{t("Actual conversation: {value}", { value: connectionCheckLabel(testResult.chatOk, testResult.chatError) })}</span>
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
              title={dirty ? t("Unsaved changes") : undefined}
            >
              {isNew ? t("New profile (not saved yet)") : isActive ? t("Default") : `${draft.name}`}
              {dirty && <span className="ml-1 text-[var(--nx-fg-warning)]">{t("· unsaved changes")}</span>}
            </span>
            <button
              className="nx-btn nx-btn-outline nx-btn-sm"
              title={t("Restores advanced parameters only; takes effect after saving")}
              disabled={busy || paramsAtDefaults}
              onClick={resetParams}
            >
              <IconRefresh size={12} />
              {t("Restore default parameters")}
            </button>
            <button
              className="nx-btn nx-btn-outline nx-btn-sm"
              title={
                isNew
                  ? t("Save before testing the connection")
                  : dirty
                    ? t("Unsaved changes. Save before testing")
                    : t("Test the connection with the saved profile")
              }
              disabled={busy || testing || isNew || dirty}
              onClick={() => void testConnection()}
            >
              {testing ? <IconLoader size={12} className="animate-spin" /> : <IconZap size={12} />}
              {testing ? t("Testing…") : t("Test connection")}
            </button>
            <button
              className="nx-btn nx-btn-outline nx-btn-sm"
              title={
                isNew
                  ? t("Save before setting as default")
                  : isActive
                    ? t("Already the default profile")
                    : t("Set as default: used by new conversations and those without their own model")
              }
              disabled={busy || isNew || isActive}
              onClick={() => void activate()}
            >
              <IconCheck size={12} />
              {t("Set as default")}
            </button>
            <button
              className="nx-btn nx-btn-outline nx-btn-sm"
              title={isNew ? t("Save before copying") : t("Copy profile (including endpoint and API key)")}
              disabled={busy || isNew}
              onClick={() => void duplicate()}
            >
              <IconCopy size={12} />
              {t("Copy profile")}
            </button>
            <button
              className="nx-btn nx-btn-danger nx-btn-sm"
              disabled={busy || isNew}
              onClick={() => void remove()}
            >
              <IconTrash size={12} />
              {t("Delete profile")}
            </button>
            <button className="nx-btn nx-btn-primary nx-btn-sm" disabled={busy} onClick={() => void save()}>
              {busy ? <IconLoader size={12} className="animate-spin" /> : <IconSave size={12} />}
              {t("Save")}
            </button>
          </>
        ) : (
          onRequestClose && (
            <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={onRequestClose}>
              {t("Close")}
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
          <span className="text-red-300">{t("Could not read the paused state: {error}", { error })}</span>
        ) : !status ? (
          t("Loading pause status…")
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
        title={t("Reload pause status")}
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
      return t("Scheduled tasks");
    case "subagent":
      return t("Subtask");
    default:
      return t("Conversation");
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
      <div className="mb-1.5 text-[11px] font-medium text-neutral-300">{t("Usage summary (by scenario / profile)")}</div>
      {error ? (
        <div className="nx-hint text-red-300">{t("Could not load usage: {error}", { error })}</div>
      ) : !rows ? (
        <div className="nx-hint text-[11px]">{t("Loading usage…")}</div>
      ) : rows.length === 0 ? (
        <div className="nx-hint text-[11px]">{t("No completed AI tasks")}</div>
      ) : (
        <div className="max-h-40 overflow-y-auto rounded-md border border-neutral-800/70">
          <table className="w-full text-[11px]">
            <thead>
              <tr className="border-b border-neutral-800/70 text-neutral-500">
                <th className="px-2 py-1 text-left font-medium">{t("Scenario")}</th>
                <th className="px-2 py-1 text-left font-medium">{t("Profile")}</th>
                <th className="px-2 py-1 text-right font-medium">{t("Run")}</th>
                <th className="px-2 py-1 text-right font-medium">{t("Input")}</th>
                <th className="px-2 py-1 text-right font-medium">{t("Output")}</th>
                <th className="px-2 py-1 text-right font-medium">{t("Cache writes")}</th>
                <th className="px-2 py-1 text-right font-medium">{t("Average latency")}</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => (
                <tr key={`${row.source}/${row.profileId}`} className="border-b border-neutral-800/40 last:border-b-0">
                  <td className="px-2 py-1 text-neutral-300">{sceneLabel(row.source)}</td>
                  <td className="max-w-[140px] truncate px-2 py-1 text-neutral-300" title={row.profileId}>
                    {row.profileId ? (names[row.profileId] ?? row.profileId) : t("Not recorded")}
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
      !(await ask(t("You have unsaved changes; closing the panel will discard them. Continue?"), {
        title: t("Discard unsaved changes"),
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
          <span id={titleId} className="text-[13px] font-semibold text-neutral-100">{t("Model settings")}</span>
          <span className="nx-hint ml-1 text-[10.5px]">{t("Multiple profiles · keys stored encrypted")}</span>
          <div className="nx-spacer" />
          <button className="nx-icon-btn nx-icon-btn-sm pointer-coarse:min-h-6 pointer-coarse:min-w-6" title={t("Close model configuration")} aria-label={t("Close model configuration")} onClick={() => void requestClose()}>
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
