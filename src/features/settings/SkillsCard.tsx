import { useCallback, useEffect, useRef, useState } from "react";
import { useUi } from "../../app/store";
import { useSyncedRefresh } from "../../app/syncedRefresh";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import {
  IconBot,
  IconEdit,
  IconPlus,
  IconRefresh,
  IconTrash,
  IconXCircle,
} from "../../ui/icons";
import {
  isValidSkillName,
  type SkillEntry,
  type SkillsApi,
  type SkillOverrideInput,
} from "./skillsApi";
import { skillSummary } from "./skillText";
import { t } from "../../i18n";
import { rich } from "../../ui/richText";

type Draft =
  | { kind: "create"; name: string; description: string; body: string }
  | { kind: "edit-loading"; entry: SkillEntry }
  | { kind: "edit"; entry: SkillEntry; description: string; body: string; disabled: boolean };

const BODY_PLACEHOLDER = t("Write the steps and notes in Markdown, for example:\n1. Run nginx -t to check the configuration first\n2. Run systemctl reload nginx only if the check passes\n3. If it fails, report the error and do not force a restart");

export function SkillsCard({ api }: { api: SkillsApi }) {
  const pushToast = useUi((s) => s.pushToast);

  // Entries are tagged with the api they were loaded from. A list loaded
  // for a previous owner never renders under the next owner's api, even
  // while the current owner's list is still in flight.
  const [entries, setEntries] = useState<{ api: SkillsApi; items: SkillEntry[] } | null>(null);
  const [loading, setLoading] = useState(true);
  // The list error is tagged the same way: a failure from a previous owner
  // never renders under the next owner's api, not even on the first
  // committed frame after a swap.
  const [errorState, setErrorState] = useState<{ api: SkillsApi; message: string } | null>(null);

  // Drafts are tagged the same way: an editor opened for a previous owner
  // is not part of the render under the next owner's api, even before
  // passive effects run.
  const [draftState, setDraftState] = useState<{ api: SkillsApi; value: Draft } | null>(null);
  const draft = draftState !== null && draftState.api === api ? draftState.value : null;
  const setDraft = useCallback(
    (next: Draft | null) => {
      setDraftState(next === null ? null : { api, value: next });
    },
    [api],
  );
  const [saving, setSaving] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);
  const [busyName, setBusyName] = useState<string | null>(null);

  const visibleEntries = entries !== null && entries.api === api ? entries.items : null;
  const error = errorState !== null && errorState.api === api ? errorState.message : null;

  // Latest owner, assigned during render so owner checks see a swap in the
  // same commit — passive effects run too late for this.
  const apiRef = useRef(api);
  apiRef.current = api;

  const aliveRef = useRef(true);
  const loadGenRef = useRef(0);
  const editGenRef = useRef(0);
  const epochRef = useRef(0);
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  // The api prop identifies the owner scope. Every time it changes, the
  // previous owner's epoch ends: open drafts close, pending reads and
  // mutations are abandoned by the epoch checks below, and in-flight
  // list loads are superseded by the new owner's reload.
  useEffect(() => {
    epochRef.current += 1;
    editGenRef.current += 1;
    setDraft(null);
    setFormError(null);
    setSaving(false);
    setBusyName(null);
  }, [api, setDraft]);

  const reload = useCallback(async () => {
    // A refresh/retry callback retained from a previous owner must not
    // touch the current owner's load generation or backend: reject the
    // stale captured api before incrementing the shared generation or
    // issuing any call.
    if (apiRef.current !== api) return;
    const gen = ++loadGenRef.current;
    const epoch = epochRef.current;
    setLoading(true);
    setErrorState(null);
    try {
      const next = await api.list();
      if (!aliveRef.current || gen !== loadGenRef.current || epoch !== epochRef.current || apiRef.current !== api) return;
      setEntries({ api, items: next });
    } catch (e) {
      if (!aliveRef.current || gen !== loadGenRef.current || epoch !== epochRef.current || apiRef.current !== api) return;
      setEntries(null);
      setErrorState({ api, message: describeError(e) });
    } finally {
      if (aliveRef.current && gen === loadGenRef.current && apiRef.current === api) setLoading(false);
    }
  }, [api]);

  useEffect(() => {
    void reload();
  }, [reload]);
  useSyncedRefresh(() => void reload());

  const closeDraft = () => {
    editGenRef.current++;
    setDraft(null);
    setFormError(null);
  };

  const openCreate = () => {
    setFormError(null);
    setDraft({ kind: "create", name: "", description: "", body: "" });
  };

  const openEdit = async (entry: SkillEntry) => {
    // Row handlers must compare their captured owner against the latest
    // api: a retained closure from before an owner swap still sees its own
    // render's entries/api, so only the apiRef check detects the swap.
    if (entries === null || entries.api !== api || apiRef.current !== api) return;
    const gen = ++editGenRef.current;
    const epoch = epochRef.current;
    setFormError(null);
    setDraft({ kind: "edit-loading", entry });
    try {
      const material = await api.getEffective(entry.name);
      if (!aliveRef.current || gen !== editGenRef.current || epoch !== epochRef.current || apiRef.current !== api) return;
      setDraft({ kind: "edit", entry, description: material.description, body: material.body, disabled: entry.disabled });
    } catch (e) {
      if (!aliveRef.current || gen !== editGenRef.current || epoch !== epochRef.current || apiRef.current !== api) return;
      setDraft(null);
      pushToast("error", t("Failed to read skill content: {value}", { value: describeError(e) }));
    }
  };

  const saveDraft = async () => {
    if (!draft || saving || draft.kind === "edit-loading") return;
    let input: SkillOverrideInput;
    if (draft.kind === "create") {
      const name = draft.name.trim();
      if (!isValidSkillName(name)) {
        setFormError(t("Lowercase letters, digits and hyphens only, up to 64 characters, e.g. nginx-check"));
        return;
      }
      if (!draft.description.trim() || !draft.body.trim()) {
        setFormError(t("Fill in \"When to use\" and \"Content\""));
        return;
      }
      input = { name, description: draft.description.trim(), body: draft.body };
    } else {
      if (!draft.description.trim() || !draft.body.trim()) {
        setFormError(t("Fill in \"When to use\" and \"Content\""));
        return;
      }
      input = { name: draft.entry.name, description: draft.description.trim(), body: draft.body, disabled: draft.disabled };
    }
    // Re-check the draft's owner against the latest api immediately before
    // the backend call: a stale closure (e.g. a click delivered after a
    // synchronous owner swap) must never send the previous owner's draft
    // to the current owner's backend.
    if (draftState === null || draftState.api !== apiRef.current) return;
    setSaving(true);
    setFormError(null);
    const epoch = epochRef.current;
    try {
      await api.saveOverride(input);
      if (epoch !== epochRef.current) return;
      pushToast("success", draft.kind === "create" ? t("Skill created") : t("Skill saved"));
      setDraft(null);
      await reload();
    } catch (e) {
      if (epoch !== epochRef.current) return;
      setFormError(describeError(e));
    } finally {
      if (aliveRef.current && epoch === epochRef.current) setSaving(false);
    }
  };

  const toggleDisable = async (entry: SkillEntry) => {
    if (busyName !== null || entries === null || entries.api !== api || apiRef.current !== api) return;
    setBusyName(entry.name);
    const epoch = epochRef.current;
    try {
      if (entry.disabled) {
        const override = entry.override;
        if (override && (override.description !== undefined || override.body !== undefined)) {
          await api.saveOverride({
            name: entry.name,
            description: override.description,
            body: override.body,
            disabled: false,
          });
        } else {
          await api.deleteOverride(entry.name);
        }
        if (epoch !== epochRef.current || apiRef.current !== api) return;
        pushToast("success", t("Skill {name} enabled", { name: entry.name }));
      } else {
        await api.saveOverride({
          name: entry.name,
          description: entry.override?.description,
          body: entry.override?.body,
          disabled: true,
        });
        if (epoch !== epochRef.current || apiRef.current !== api) return;
        pushToast("success", t("Skill {name} disabled; the AI will no longer use it", { name: entry.name }));
      }
      await reload();
    } catch (e) {
      if (epoch !== epochRef.current || apiRef.current !== api) return;
      pushToast("error", entry.disabled ? t("Failed to enable the skill: {error}", { error: describeError(e) }) : t("Failed to disable the skill: {error}", { error: describeError(e) }));
    } finally {
      if (aliveRef.current && epoch === epochRef.current && apiRef.current === api) setBusyName(null);
    }
  };

  const remove = async (entry: SkillEntry) => {
    if (entries === null || entries.api !== api || apiRef.current !== api) return;
    const epoch = epochRef.current;
    const builtin = entry.source === "embedded";
    const ok = builtin
      ? await ask(t("Restore the default content of the built-in skill {name}?\n\nYour changes and disabled setting will be discarded, and the skill returns to the built-in version and is enabled again.", { name: entry.name }), { title: t("Restore defaults"), kind: "warning" })
      : await ask(t("Delete the skill {name}?\n\nThe AI can no longer use it, and this cannot be undone.", { name: entry.name }), { title: t("Delete skill"), kind: "warning" });
    if (!ok || epoch !== epochRef.current || apiRef.current !== api) return;
    setBusyName(entry.name);
    try {
      await api.deleteOverride(entry.name);
      if (epoch !== epochRef.current || apiRef.current !== api) return;
      pushToast("success", builtin ? t("Restored the default content of skill {name}", { name: entry.name }) : t("Deleted skill {name}", { name: entry.name }));
      await reload();
    } catch (e) {
      if (epoch !== epochRef.current || apiRef.current !== api) return;
      pushToast("error", builtin ? t("Failed to restore the skill defaults: {error}", { error: describeError(e) }) : t("Failed to delete the skill: {error}", { error: describeError(e) }));
    } finally {
      if (aliveRef.current && epoch === epochRef.current && apiRef.current === api) setBusyName(null);
    }
  };

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconBot size={15} className="text-purple-300" />
        <span className="nx-card-title">{t("AI skills")}</span>
        {visibleEntries && <span className="nx-badge">{t("{length} items", { length: visibleEntries.length })}</span>}
        <div className="nx-spacer" />
        <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => void reload()}>
          <IconRefresh size={11} className={loading ? "animate-spin" : undefined} />
          {t("Refresh")}
        </button>
      </div>
      <p className="nx-hint mb-3.5">
        {rich(t("A skill is an operating manual for the AI. The AI decides whether to use it based on \"When to use\", and you can also type {slash} in the AI chat box to select a skill directly."), { slash: <code>/</code> })}
      </p>

      {draft === null ? (
        <div className="mb-3">
          <button className="nx-btn nx-btn-outline nx-btn-sm" onClick={openCreate}>
            <IconPlus size={11} />
            {t("New skill")}
          </button>
        </div>
      ) : draft.kind === "edit-loading" ? (
        <div className="mb-3 flex items-center gap-2 border-b border-neutral-800/60 pb-3" aria-busy="true">
          <span className="text-[12.5px] text-neutral-200">{t("Reading skill content…")}</span>
          <IconRefresh size={11} className="animate-spin text-neutral-500" />
          <div className="nx-spacer" />
          <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={closeDraft}>
            {t("Cancel")}
          </button>
        </div>
      ) : (
        <div className="mb-3 flex flex-col gap-2.5 rounded-md border border-neutral-800/70 p-3">
          <div className="text-[12.5px] font-semibold text-neutral-200">
            {draft.kind === "create" ? t("New skill") : t("Edit skill {name}", { name: draft.entry.name })}
          </div>
          {draft.kind === "create" && (
            <label className="flex flex-col gap-1 text-[11.5px] text-neutral-400">
              {t("Name")}
              <input
                className="nx-input nx-input-sm"
                placeholder={t("For example nginx-check")}
                aria-label={t("Skill name")}
                value={draft.name}
                onChange={(e) => setDraft({ ...draft, name: e.target.value })}
              />
              <span className="nx-hint text-[11px]">{t("Lowercase letters, digits, and hyphens; type /{value} in a chat to use it", { value: draft.name.trim() || t("Name") })}</span>
            </label>
          )}
          <label className="flex flex-col gap-1 text-[11.5px] text-neutral-400">
            {t("When to use")}
            <input
              className="nx-input nx-input-sm"
              placeholder={t("For example: Check the nginx configuration and reload it safely")}
              aria-label={t("When to use")}
              value={draft.description}
              onChange={(e) => setDraft({ ...draft, description: e.target.value })}
            />
            <span className="nx-hint text-[11px]">{t("The AI uses this to decide whether to use the skill")}</span>
          </label>
          <label className="flex flex-col gap-1 text-[11.5px] text-neutral-400">
            {t("Content")}
            <textarea
              className="nx-input min-h-[200px] font-mono text-[12px] leading-relaxed"
              placeholder={BODY_PLACEHOLDER}
              aria-label={t("Skill content")}
              value={draft.body}
              onChange={(e) => setDraft({ ...draft, body: e.target.value })}
            />
          </label>
          {formError && (
            <div className="nx-alert nx-alert-danger flex items-start gap-2 text-[12px]" role="alert">
              <IconXCircle size={13} className="mt-0.5 shrink-0" />
              <span className="min-w-0 break-words">{formError}</span>
            </div>
          )}
          <div className="flex flex-wrap items-center gap-2">
            <div className="nx-spacer" />
            <button className="nx-btn nx-btn-ghost nx-btn-sm" disabled={saving} onClick={closeDraft}>
              {t("Cancel")}
            </button>
            <button className="nx-btn nx-btn-primary nx-btn-sm" disabled={saving} onClick={() => void saveDraft()}>
              {saving ? t("Saving…") : t("Save")}
            </button>
          </div>
        </div>
      )}

      {visibleEntries === null ? (
        error ? (
          <div className="nx-alert nx-alert-danger flex items-start gap-2" role="alert">
            <IconXCircle size={13} className="mt-0.5 shrink-0" />
            <div className="min-w-0 flex-1">
              <div className="break-words">{error}</div>
              <button className="nx-btn nx-btn-outline nx-btn-sm mt-2" onClick={() => void reload()}>
                <IconRefresh size={11} />
                {t("Retry")}
              </button>
            </div>
          </div>
        ) : (
          <div className="nx-hint py-2 text-[12px]" aria-busy="true">
            {t("Reading…")}
          </div>
        )
      ) : visibleEntries.length === 0 ? (
        draft === null && <div className="nx-hint py-2 text-[12px]">{t("No skills yet. Write common troubleshooting or ops steps as skills; the AI follows them on similar tasks.")}</div>
      ) : (
        <div className="flex flex-col gap-1.5">
          {visibleEntries.map((entry) => (
            <div key={entry.name} className="flex items-start gap-2.5 rounded-md border border-neutral-800/70 px-3 py-2">
              <input
                type="checkbox"
                className="mt-0.5 h-3.5 w-3.5 shrink-0"
                aria-label={entry.disabled ? t("Enable skill {name}", { name: entry.name }) : t("Disable skill {name}", { name: entry.name })}
                title={entry.disabled ? t("Disabled; the AI will not use it") : t("Enabled")}
                checked={!entry.disabled}
                disabled={busyName !== null}
                onChange={() => void toggleDisable(entry)}
              />
              <div className="min-w-0 flex-1">
                <div
                  className={`truncate text-[12.5px] font-medium ${entry.disabled ? "text-neutral-500" : "text-neutral-200"}`}
                  title={`${entry.name} · ${entry.digest}`}
                >
                  {entry.name}
                </div>
                <div
                  className={`break-words text-[12px] ${entry.disabled ? "text-neutral-500" : "text-neutral-400"}`}
                  title={skillSummary(entry) === entry.description ? undefined : t("Description the AI reads: {description}", { description: entry.description })}
                >
                  {skillSummary(entry)}
                </div>
              </div>
              <button
                className="nx-icon-btn nx-icon-btn-sm shrink-0"
                title={t("Edit this skill")}
                aria-label={t("Edit skill {name}", { name: entry.name })}
                onClick={() => void openEdit(entry)}
              >
                <IconEdit size={11} />
              </button>
              {entry.source === "embedded" ? (
                entry.override !== undefined && (
                  <button
                    className="nx-icon-btn nx-icon-btn-sm shrink-0"
                    title={t("Restore built-in default content")}
                    aria-label={t("Restore default skill {name}", { name: entry.name })}
                    disabled={busyName !== null}
                    onClick={() => void remove(entry)}
                  >
                    <IconRefresh size={11} className={busyName === entry.name ? "animate-spin" : undefined} />
                  </button>
                )
              ) : (
                <button
                  className="nx-icon-btn nx-icon-btn-sm is-danger shrink-0"
                  title={t("Delete this skill")}
                  aria-label={t("Delete skill {name}", { name: entry.name })}
                  disabled={busyName !== null}
                  onClick={() => void remove(entry)}
                >
                  {busyName === entry.name ? <IconRefresh size={11} className="animate-spin" /> : <IconTrash size={11} />}
                </button>
              )}
            </div>
          ))}
        </div>
      )}
    </section>
  );
}
