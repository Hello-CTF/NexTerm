import { useCallback, useEffect, useRef, useState } from "react";
import { AI_MAX_TURNS_DEFAULT, AI_MAX_TURNS_MAX, AI_MAX_TURNS_MIN, aiRunSettingsApi } from "../../ipc/aiRunSettingsApi";
import { useUi } from "../../app/store";
import { getAccountDefaults, getAccountOverrides, subscribeAccountOverrides } from "../../app/preferences";
import { describeError } from "../../ui/errorText";
import { IconActivity } from "../../ui/icons";
import { SyncScopeBadge } from "./SyncScopeBadge";
import { AdvancedSettings } from "./AdvancedSettings";
import { t } from "../../i18n";

function parseMaxTurns(text: string): number | null {
  if (!/^\d+$/.test(text.trim())) return null;
  const value = Number(text.trim());
  return value >= AI_MAX_TURNS_MIN && value <= AI_MAX_TURNS_MAX ? value : null;
}

// The account preferences the backend keeps the run settings in (internal/ai/agent/run_settings.go).
const RUN_PREFERENCE_KEYS = ["ai.maxTurns", "ai.recordEvidence"] as const;

function runPreferenceSignature(): string {
  const overrides = getAccountOverrides();
  const defaults = getAccountDefaults();
  return JSON.stringify(RUN_PREFERENCE_KEYS.map((key) => [overrides[key], defaults[key]]));
}

// AiRunSettingsCard edits the step limit of one AI assistant run and whether runs record evidence. The backend reads
// them when each run starts, so a saved value applies to the next run. They are account preferences that sync to the
// account's other devices; a desktop without a sync account keeps them on this computer until it signs in.
export function AiRunSettingsCard() {
  const pushToast = useUi((s) => s.pushToast);
  const accountEpoch = useUi((s) => s.accountEpoch);
  const [saved, setSaved] = useState<number | null>(null);
  const [draft, setDraft] = useState("");
  const [loadError, setLoadError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [recordEvidence, setRecordEvidence] = useState<boolean | null>(null);
  // A value loaded again (after a sync) replaces the field only while it holds no unsaved edit.
  const editing = useRef({ saved, draft });
  editing.current = { saved, draft };

  const load = useCallback(() => {
    let cancelled = false;
    setLoadError(null);
    Promise.resolve()
      .then(() => aiRunSettingsApi.get())
      .then((settings) => {
        if (cancelled) return;
        const current = editing.current;
        if (current.saved === null || current.draft === String(current.saved)) setDraft(String(settings.maxTurns));
        setSaved(settings.maxTurns);
        setRecordEvidence(settings.recordEvidence);
      })
      .catch((e: unknown) => {
        if (!cancelled) setLoadError(describeError(e));
      });
    return () => {
      cancelled = true;
    };
  }, []);
  useEffect(() => {
    setSaved(null);
    setRecordEvidence(null);
    return load();
  }, [accountEpoch, load]);
  // A change from another device arrives with the account preferences; the card shows it without reopening.
  useEffect(() => {
    let signature = runPreferenceSignature();
    let cancel: (() => void) | null = null;
    const stop = subscribeAccountOverrides(() => {
      const next = runPreferenceSignature();
      if (next === signature) return;
      signature = next;
      cancel?.();
      cancel = load();
    });
    return () => {
      stop();
      cancel?.();
    };
  }, [load]);

  const value = parseMaxTurns(draft);
  const unchanged = value === null || value === saved;
  const save = () => {
    if (value === null || saving) return;
    setSaving(true);
    aiRunSettingsApi
      .set({ maxTurns: value })
      .then((settings) => {
        setSaved(settings.maxTurns);
        setDraft(String(settings.maxTurns));
        pushToast("success", t("Maximum steps per answer saved"));
      })
      .catch((e: unknown) => pushToast("error", t("Could not save the maximum steps per answer: {value}", { value: describeError(e) })))
      .finally(() => setSaving(false));
  };

  const saveRecordEvidence = (next: boolean) => {
    if (saved === null || saving) return;
    const previous = recordEvidence;
    // The switch follows the tap at once; a failed save puts it back.
    setRecordEvidence(next);
    setSaving(true);
    aiRunSettingsApi
      .set({ maxTurns: saved, recordEvidence: next })
      .then((settings) => {
        setRecordEvidence(settings.recordEvidence);
        pushToast("success", settings.recordEvidence ? t("Run evidence recording turned on") : t("Run evidence recording turned off"));
      })
      .catch((e: unknown) => {
        setRecordEvidence(previous);
        pushToast("error", t("Failed to save the run evidence setting: {value}", { value: describeError(e) }));
      })
      .finally(() => setSaving(false));
  };

  return (
    <section id="settings-ai-run" className="nx-card scroll-mt-12">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconActivity size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("AI runs")}</span>
        <SyncScopeBadge scope="sync" />
      </div>
      {loadError && (
        <div role="alert" className="nx-alert nx-alert-danger mb-2 flex flex-wrap items-center gap-2">
          <span className="min-w-0 flex-1 break-words">{t("Could not load the AI run settings: {loadError}", { loadError })}</span>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => load()}>
            {t("Retry")}
          </button>
        </div>
      )}
      <label className="mt-3 flex cursor-pointer items-center gap-3">
        <div className="min-w-0 flex-1">
          <div className="text-[12.5px] text-neutral-200" data-setting="ai-record-evidence">
            {t("Record run evidence")}
          </div>
          <p className="nx-hint mt-0.5">
            {t("Seals each run's tool output and final answer into a tamper-evident record. When off, new runs are not recorded; existing records are kept.")}
          </p>
        </div>
        <input
          type="checkbox"
          className="h-4 w-4 shrink-0"
          aria-label={t("Record run evidence")}
          checked={recordEvidence ?? true}
          disabled={recordEvidence === null || saved === null || saving}
          onChange={(event) => saveRecordEvidence(event.target.checked)}
        />
      </label>
      <AdvancedSettings
        panel="ai-run-advanced"
        className="mt-3.5 border-t border-neutral-800/60 pt-3"
        changed={saved === null ? undefined : Number(saved !== AI_MAX_TURNS_DEFAULT)}
      >
        <div className="mt-3">
          <p className="nx-hint mb-2">
            {t("Most steps per answer (each model call is one step). At the limit the answer pauses; click Continue to resume.")}
          </p>
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-[12.5px] text-neutral-200" data-setting="ai-max-turns">
              {t("Maximum steps per answer")}
            </span>
            <input
              type="number"
              className="nx-input nx-input-sm w-[96px]"
              aria-label={t("Maximum steps per answer")}
              min={AI_MAX_TURNS_MIN}
              max={AI_MAX_TURNS_MAX}
              step={1}
              value={draft}
              disabled={saved === null}
              aria-invalid={draft !== "" && value === null ? true : undefined}
              onChange={(e) => setDraft(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  if (!unchanged) save();
                }
              }}
            />
            <span className="nx-hint">{t("Range {min}-{max}, default {max}",{ min: AI_MAX_TURNS_MIN, max: AI_MAX_TURNS_MAX })}</span>
            <button
              type="button"
              className="nx-btn nx-btn-outline nx-btn-sm"
              disabled={unchanged || saving}
              title={value === null ? t("Enter a whole number from {min} to {max}", { min: AI_MAX_TURNS_MIN, max: AI_MAX_TURNS_MAX }) : unchanged ? t("No changes yet") : undefined}
              onClick={save}
            >
              {saving ? t("Saving…") : t("Save")}
            </button>
          </div>
          {draft !== "" && value === null && (
            <p className="nx-hint mt-1 text-amber-300" role="alert">
              {t("Enter a whole number from {min} to {max}", { min: AI_MAX_TURNS_MIN, max: AI_MAX_TURNS_MAX })}
            </p>
          )}
        </div>
      </AdvancedSettings>
    </section>
  );
}
