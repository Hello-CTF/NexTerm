import { useEffect, useId, useState } from "react";
import { stateRuleApi, type StateRuleScreenDTO, type StateRuleValidateResult } from "../../ipc/stateRuleApi";
import { resolveHostLabel } from "../hosts/hostLabel";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import {
  STATE_RULE_MAX_LINES,
  STATE_RULE_TARGETS,
  patternWarning,
  saveRequestFromForm,
  type StateRuleDraftForm,
  type StateRuleTarget,
} from "./stateRuleDraft";
import { t } from "../../i18n";

// How long typing settles before the rule is checked again.
export const RULE_VALIDATE_DELAY_MS = 250;

export interface RuleValidation {
  result: StateRuleValidateResult | null;
  // The check itself failed (the backend was unreachable); the rule may still be valid.
  error: string | null;
  pending: boolean;
}

// useRuleValidation checks the rule with the backend's own validation (state_rule_validate) once typing settles and,
// given a screen, tests it there. Replies for an older form are dropped.
export function useRuleValidation(form: StateRuleDraftForm, screen: StateRuleScreenDTO | null): RuleValidation {
  const [state, setState] = useState<RuleValidation>({ result: null, error: null, pending: true });
  const request = JSON.stringify([saveRequestFromForm(form), screen]);
  useEffect(() => {
    let current = true;
    setState((previous) => ({ ...previous, pending: true }));
    const [rule, testScreen] = JSON.parse(request) as [ReturnType<typeof saveRequestFromForm>, StateRuleScreenDTO | null];
    const timer = setTimeout(() => {
      stateRuleApi.validate(rule, testScreen ?? undefined).then(
        (result) => {
          if (current) setState({ result, error: null, pending: false });
        },
        (cause: unknown) => {
          if (current) setState({ result: null, error: describeError(cause), pending: false });
        },
      );
    }, RULE_VALIDATE_DELAY_MS);
    return () => {
      current = false;
      clearTimeout(timer);
    };
  }, [request]);
  return state;
}

export interface HostOption {
  id: string;
  name: string;
}

interface StateRuleFormProps {
  form: StateRuleDraftForm;
  onChange: (form: StateRuleDraftForm) => void;
  hosts: readonly HostOption[];
  // Names a host id that is not in `hosts` (managed device, deleted asset, ...).
  hostLabel?: (id: string) => string;
  validation: RuleValidation;
  // A save the backend rejected; shown with the field errors.
  saveError?: string | null;
  // Limits the target states offered (a marking may not keep the state the user rejected).
  targets?: readonly StateRuleTarget[];
}

function FieldError({ id, message }: { id: string; message: string | null }) {
  if (!message) return null;
  return (
    <div id={id} className="mt-1 text-[11.5px] text-red-400">
      {message}
    </div>
  );
}

const fallbackHostLabel = (id: string) => resolveHostLabel(id, { assets: undefined, devices: undefined, loading: false });

export function StateRuleForm({ form, onChange, hosts, hostLabel, validation, saveError, targets }: StateRuleFormProps) {
  const id = useId();
  const result = validation.result;
  const invalid = result && !result.valid ? result : null;
  const fieldError = (...fields: string[]) => (invalid && fields.includes(invalid.field ?? "") ? invalid.error ?? null : null);
  const generalError = invalid && !["name", "scope", "region", "lines", "pattern", "state", "keys"].includes(invalid.field ?? "") ? invalid.error ?? null : null;
  const set = (patch: Partial<StateRuleDraftForm>) => onChange({ ...form, ...patch });
  const offered = STATE_RULE_TARGETS.filter((target) => !targets || targets.includes(target.value) || target.value === form.state);
  const patternError = fieldError("pattern");
  const scopeError = fieldError("scope");
  const linesError = fieldError("lines", "region");
  const stateError = fieldError("state");
  const nameError = fieldError("name");
  const keysError = fieldError("keys");
  const warning = patternWarning(form.pattern);
  const describedBy = (error: string | null, errorId: string, ...extra: string[]) => {
    const ids = [...(error ? [errorId] : []), ...extra];
    return ids.length > 0 ? ids.join(" ") : undefined;
  };

  return (
    <div className="flex flex-col gap-3">
      <div>
        <label className="nx-setting-label mb-1 block" htmlFor={`${id}-pattern`}>
          {t("Match pattern (RE2 regex)")}
        </label>
        <textarea
          id={`${id}-pattern`}
          className="nx-input nx-mono min-h-[56px] w-full"
          rows={2}
          spellCheck={false}
          aria-invalid={patternError ? true : undefined}
          aria-describedby={describedBy(patternError, `${id}-pattern-error`, ...(warning ? [`${id}-pattern-warning`] : []))}
          value={form.pattern}
          onChange={(event) => set({ pattern: event.target.value })}
        />
        <FieldError id={`${id}-pattern-error`} message={patternError} />
        {warning && (
          <div id={`${id}-pattern-warning`} className="mt-1 text-[11.5px] text-amber-400" data-pattern-warning>
            {warning}
          </div>
        )}
      </div>
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <div>
          <label className="nx-setting-label mb-1 block" htmlFor={`${id}-region`}>
            {t("Match area")}
          </label>
          <div className="flex gap-2">
            <Select
              id={`${id}-region`}
              className="min-w-0 flex-1"
              ariaLabel={t("Match area")}
              ariaInvalid={Boolean(linesError)}
              ariaDescribedBy={describedBy(linesError, `${id}-lines-error`)}
              value={form.region}
              onChange={(value) => set({ region: value === "title" ? "title" : "bottom" })}
              options={[
                { value: "bottom", label: t("Bottom of screen") },
                { value: "title", label: t("Window title") },
              ]}
            />
            {form.region === "bottom" && (
              <input
                className="nx-input w-20"
                type="number"
                min={1}
                max={STATE_RULE_MAX_LINES}
                aria-label={t("Bottom lines")}
                aria-invalid={linesError ? true : undefined}
                aria-describedby={describedBy(linesError, `${id}-lines-error`)}
                value={form.lines}
                onChange={(event) => set({ lines: Math.trunc(Number(event.target.value)) || 0 })}
              />
            )}
          </div>
          <FieldError id={`${id}-lines-error`} message={linesError} />
        </div>
        <div>
          <label className="nx-setting-label mb-1 block" htmlFor={`${id}-state`}>
            {t("When matched, treat as")}
          </label>
          <Select
            id={`${id}-state`}
            className="w-full"
            ariaLabel={t("When matched, treat as")}
            ariaInvalid={Boolean(stateError)}
            ariaDescribedBy={describedBy(stateError, `${id}-state-error`)}
            value={form.state}
            onChange={(value) => set({ state: value as StateRuleTarget })}
            options={offered.map((target) => ({ value: target.value, label: target.label }))}
          />
          <FieldError id={`${id}-state-error`} message={stateError} />
        </div>
        <div>
          <label className="nx-setting-label mb-1 block" htmlFor={`${id}-scope`}>
            {t("Applies to")}
          </label>
          <Select
            id={`${id}-scope`}
            className="w-full"
            ariaLabel={t("Applies to")}
            ariaInvalid={Boolean(scopeError)}
            ariaDescribedBy={describedBy(scopeError, `${id}-scope-error`)}
            value={form.scope === "host" ? form.assetId || "host:" : "global"}
            onChange={(value) => {
              if (value === "global") set({ scope: "global", assetId: "" });
              else set({ scope: "host", assetId: value === "host:" ? "" : value });
            }}
            options={[
              { value: "global", label: t("All hosts") },
              ...(form.scope === "host" && !form.assetId ? [{ value: "host:", label: t("Choose host…") }] : []),
              ...(form.scope === "host" && form.assetId && !hosts.some((host) => host.id === form.assetId)
                ? [{ value: form.assetId, label: hostLabel?.(form.assetId) || fallbackHostLabel(form.assetId) }]
                : []),
              ...hosts.map((host) => ({ value: host.id, label: t("{name} only", { name: host.name }) })),
            ]}
          />
          <FieldError id={`${id}-scope-error`} message={scopeError} />
        </div>
        <div>
          <label className="nx-setting-label mb-1 block" htmlFor={`${id}-name`}>
            {t("Name")}
          </label>
          <input
            id={`${id}-name`}
            className="nx-input w-full"
            placeholder={t("Leave empty to use the match pattern")}
            aria-invalid={nameError ? true : undefined}
            aria-describedby={describedBy(nameError, `${id}-name-error`)}
            value={form.name}
            onChange={(event) => set({ name: event.target.value })}
          />
          <FieldError id={`${id}-name-error`} message={nameError} />
        </div>
      </div>
      {form.state === "needs_me" && (
        <div>
          <label className="nx-setting-label mb-1 block" htmlFor={`${id}-keys`}>
            {t("Response key (optional)")}
          </label>
          <input
            id={`${id}-keys`}
            className="nx-input nx-mono w-full"
            placeholder={t("For example y")}
            aria-invalid={keysError ? true : undefined}
            aria-describedby={describedBy(keysError, `${id}-keys-error`, `${id}-keys-hint`)}
            value={form.keys}
            onChange={(event) => set({ keys: event.target.value })}
          />
          <p id={`${id}-keys-hint`} className="nx-hint mt-1">{t("When the status is \"Needs attention\", it is shown as a button and sent only after you click it.")}</p>
          <FieldError id={`${id}-keys-error`} message={keysError} />
        </div>
      )}
      <label className="flex items-center gap-2 text-[12.5px] text-neutral-200">
        <input type="checkbox" checked={form.enabled} onChange={(event) => set({ enabled: event.target.checked })} />
        {t("Enable")}
      </label>
      <RuleCheckStatus
        validation={validation}
        generalError={generalError}
        saveError={saveError ?? null}
        fieldMessage={invalid && !generalError ? invalid.error ?? null : null}
      />
    </div>
  );
}

function RuleCheckStatus({
  validation,
  generalError,
  saveError,
  fieldMessage,
}: {
  validation: RuleValidation;
  generalError: string | null;
  saveError: string | null;
  fieldMessage: string | null;
}) {
  const result = validation.result;
  return (
    <div className="flex flex-col gap-2" aria-live="polite">
      {fieldMessage && <span className="sr-only">{t("Invalid rule: {fieldMessage}", { fieldMessage })}</span>}
      {generalError && (
        <div className="nx-alert nx-alert-danger text-[12px]" role="alert">
          {generalError}
        </div>
      )}
      {validation.error && (
        <div className="nx-alert nx-alert-danger text-[12px]" role="alert">
          {t("Unable to check the rule: {error}", { error: validation.error })}
        </div>
      )}
      {saveError && (
        <div className="nx-alert nx-alert-danger text-[12px]" role="alert">
          {t("Save failed: {saveError}", { saveError })}
        </div>
      )}
      {result?.valid && result.tested && (
        <div className={`nx-alert text-[12px] ${result.matched ? "nx-alert-success" : ""}`} data-rule-test={result.matched ? "match" : "miss"}>
          <div>{result.matched ? t("Matches the current screen.") : t("Does not match the current screen.")}</div>
          {result.region !== undefined && (
            <pre className="nx-code mt-1.5 max-h-32 overflow-auto whitespace-pre-wrap break-all text-[11px]">{result.region || t("(region is empty)")}</pre>
          )}
        </div>
      )}
      {validation.pending && <div className="nx-hint text-[11.5px]">{t("Checking…")}</div>}
    </div>
  );
}
