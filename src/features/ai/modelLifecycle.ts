import type { ModelProfile, ModelProfilesView } from "../../ipc/commands";
import type { AiCircuitStatusDto } from "../../ipc/types";
import { t } from "../../i18n";

export function requestTimeoutLabel(profile: ModelProfile): string {
  return profile.requestTimeoutSeconds?.toString() ?? "";
}

export function idleTimeoutLabel(profile: ModelProfile): string {
  return profile.idleTimeoutSeconds?.toString() ?? "";
}

export function timeoutSecondsFromInput(raw: string, allowZero: boolean): number | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const value = Number(trimmed);
  if (!Number.isFinite(value)) return null;
  const rounded = Math.round(value);
  if (allowZero ? rounded < 0 : rounded < 1) return null;
  return rounded;
}

export const MAX_TOKENS_HARD_LIMIT = 32768;

export function maxTokensLabel(profile: ModelProfile): string {
  return profile.maxTokens?.toString() ?? "";
}

export function maxTokensFromInput(raw: string): number | null {
  return positiveIntFromInput(raw);
}

export const CIRCUIT_DEFAULT_THRESHOLD = 5;
export const CIRCUIT_DEFAULT_COOLDOWN_SECONDS = 300;

export function circuitThresholdLabel(profile: ModelProfile): string {
  return profile.circuitFailureThreshold?.toString() ?? "";
}

export function circuitCooldownLabel(profile: ModelProfile): string {
  return profile.circuitCooldownSeconds?.toString() ?? "";
}

export function circuitThresholdFromInput(raw: string): number | null {
  return positiveIntFromInput(raw);
}

export function circuitCooldownFromInput(raw: string): number | null {
  return positiveIntFromInput(raw);
}

export type CircuitRuntimeState = "open" | "closed" | "expired" | "zero";

export function circuitRuntimeState(
  status: AiCircuitStatusDto,
  now: number,
): CircuitRuntimeState {
  if (status.openUntil != null) return status.openUntil > now ? "open" : "expired";
  return status.consecutiveFailures > 0 ? "closed" : "zero";
}

export function circuitRemainingSeconds(openUntil: number, now: number): number {
  return Math.max(0, Math.ceil((openUntil - now) / 1000));
}

export function circuitStatusText(status: AiCircuitStatusDto, now: number): string {
  const openUntil = status.openUntil;
  if (openUntil != null) {
    if (openUntil > now) {
      return t("Paused: {consecutiveFailures} consecutive failures; resumes automatically in {value} seconds", { consecutiveFailures: status.consecutiveFailures, value: circuitRemainingSeconds(openUntil, now) });
    }
    return t("Pause ended after {consecutiveFailures} consecutive failures; it will resume on the next request", { consecutiveFailures: status.consecutiveFailures });
  }
  if (status.consecutiveFailures > 0) {
    return t("Running: {consecutiveFailures} consecutive failures recently", { consecutiveFailures: status.consecutiveFailures });
  }
  return t("Running normally: no consecutive failures");
}

function positiveIntFromInput(raw: string): number | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const value = Number(trimmed);
  if (!Number.isFinite(value)) return null;
  const rounded = Math.round(value);
  if (rounded < 1) return null;
  return rounded;
}

export function selectModelProfileId(
  view: ModelProfilesView,
  preferredId?: string,
): string | null {
  const candidates = [preferredId, view.activeId, view.profiles[0]?.id];
  for (const candidate of candidates) {
    if (candidate && view.profiles.some((profile) => profile.id === candidate)) return candidate;
  }
  return null;
}

export function fallbackModelFromInput(raw: string): string | null {
  const trimmed = raw.trim();
  return trimmed ? trimmed : null;
}

export function fallbackModelLabel(profile: ModelProfile): string {
  return profile.fallbackModel ?? "";
}

export const MODEL_PARAM_DEFAULTS = {
  temperature: 0.3,
  contextWindow: 262144,
  proxy: null,
  stream: true,
  fallbackModel: null,
  reasoningEffort: "",
  requestTimeoutSeconds: null,
  idleTimeoutSeconds: null,
  maxTokens: null,
  circuitFailureThreshold: null,
  circuitCooldownSeconds: null,
  thinking: "",
  thinkingBudget: null,
} as const;

export const ANTHROPIC_DEFAULT_BASE_URL = "https://api.anthropic.com";

// Current Claude models offered in the picker; any other ID can still be typed.
export const ANTHROPIC_MODELS = ["claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5", "claude-fable-5-2"] as const;

export const ANTHROPIC_EFFORT_PRESETS = ["low", "medium", "high", "xhigh", "max"] as const;

export const THINKING_BUDGET_MIN = 1024;

export function isAnthropicProfile(profile: { provider?: string }): boolean {
  return profile.provider === "anthropic";
}

export function thinkingBudgetFromInput(raw: string): number | null {
  return positiveIntFromInput(raw);
}

export function resetModelParams(profile: ModelProfile): ModelProfile {
  return { ...profile, ...MODEL_PARAM_DEFAULTS };
}

export function modelParamsAtDefaults(profile: ModelProfile): boolean {
  return (
    profile.temperature === MODEL_PARAM_DEFAULTS.temperature &&
    profile.contextWindow === MODEL_PARAM_DEFAULTS.contextWindow &&
    (profile.proxy ?? null) === MODEL_PARAM_DEFAULTS.proxy &&
    profile.stream === MODEL_PARAM_DEFAULTS.stream &&
    fallbackModelLabel(profile) === (MODEL_PARAM_DEFAULTS.fallbackModel ?? "") &&
    (profile.reasoningEffort ?? "") === MODEL_PARAM_DEFAULTS.reasoningEffort &&
    (profile.requestTimeoutSeconds ?? null) === MODEL_PARAM_DEFAULTS.requestTimeoutSeconds &&
    (profile.idleTimeoutSeconds ?? null) === MODEL_PARAM_DEFAULTS.idleTimeoutSeconds &&
    (profile.maxTokens ?? null) === MODEL_PARAM_DEFAULTS.maxTokens &&
    (profile.circuitFailureThreshold ?? null) === MODEL_PARAM_DEFAULTS.circuitFailureThreshold &&
    (profile.circuitCooldownSeconds ?? null) === MODEL_PARAM_DEFAULTS.circuitCooldownSeconds &&
    (profile.thinking ?? "") === MODEL_PARAM_DEFAULTS.thinking &&
    (profile.thinkingBudget ?? null) === MODEL_PARAM_DEFAULTS.thinkingBudget
  );
}

export function profileKeyUnavailable(profile: { apiKey?: string }): boolean {
  const trimmed = (profile.apiKey ?? "").trim();
  return trimmed !== "" && /^[*•●·…]+$/.test(trimmed);
}

export function sameModelProfile(a: ModelProfile, b: ModelProfile): boolean {
  return (
    a.name === b.name &&
    a.baseUrl === b.baseUrl &&
    a.apiKey === b.apiKey &&
    a.model === b.model &&
    a.temperature === b.temperature &&
    a.contextWindow === b.contextWindow &&
    (a.proxy ?? "") === (b.proxy ?? "") &&
    a.stream === b.stream &&
    fallbackModelLabel(a) === fallbackModelLabel(b) &&
    (a.requestTimeoutSeconds ?? null) === (b.requestTimeoutSeconds ?? null) &&
    (a.idleTimeoutSeconds ?? null) === (b.idleTimeoutSeconds ?? null) &&
    (a.maxTokens ?? null) === (b.maxTokens ?? null) &&
    (a.circuitFailureThreshold ?? null) === (b.circuitFailureThreshold ?? null) &&
    (a.circuitCooldownSeconds ?? null) === (b.circuitCooldownSeconds ?? null) &&
    (a.reasoningEffort ?? "") === (b.reasoningEffort ?? "") &&
    (a.privacy ?? "") === (b.privacy ?? "") &&
    (a.provider ?? "") === (b.provider ?? "") &&
    (a.thinking ?? "") === (b.thinking ?? "") &&
    (a.thinkingBudget ?? null) === (b.thinkingBudget ?? null)
  );
}
