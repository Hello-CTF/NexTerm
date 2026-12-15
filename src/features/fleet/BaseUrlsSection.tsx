// Base URL (fleet base URLs) card: superadmins can edit in order (add/remove/move up/down),
// regular users are read-only. Changes are saved via PUT /fleet/base-urls, following the server-normalized response.
// Saving only affects devices enrolled afterwards; already-enrolled devices hold the address list issued at enroll time.

import { useEffect, useRef, useState } from "react";
import { type FleetBaseURLEntry } from "../../ipc/fleetApi";
import { useUi } from "../../app/store";
import { describeError } from "../../ui/errorText";
import { isImeEnter } from "../../ui/imeEnter";
import { IconArrowDown, IconArrowUp, IconChevronRight, IconGlobe, IconPlus, IconRefresh, IconSave, IconTrash, IconXCircle } from "../../ui/icons";
import { MAX_BASE_URLS, validateBaseURL } from "./baseUrlValidation";
import { fleetClient } from "./clients";
import { t } from "../../i18n";
import { labeled } from "../../ui/listText";

interface BaseUrlsSectionProps {
  entries: FleetBaseURLEntry[];
  isAdmin: boolean;
  onSaved: (entries: FleetBaseURLEntry[]) => void;
  status?: "loading" | "error" | "ready";
  loadError?: string | null;
  onRetry?: () => void;
}

export function BaseUrlsSection({ entries, isAdmin, onSaved, status = "ready", loadError = null, onRetry }: BaseUrlsSectionProps) {
  const pushToast = useUi((s) => s.pushToast);
  const [draft, setDraft] = useState<FleetBaseURLEntry[]>(entries);
  const [dirty, setDirty] = useState(false);
  const [input, setInput] = useState("");
  const [insecure, setInsecure] = useState(false);
  const [inputError, setInputError] = useState<string | null>(null);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [open, setOpen] = useState(false);
  // After a successful save, draft is already the server-authoritative list; skip the immediately following prop sync,
  // so the effect does not overwrite the server result with the pre-save entries prop.
  const skipPropSync = useRef(false);

  useEffect(() => {
    if (dirty) return;
    if (skipPropSync.current) {
      skipPropSync.current = false;
      return;
    }
    setDraft(entries);
  }, [entries, dirty]);

  const add = () => {
    const result = validateBaseURL(input, insecure);
    if (result.error) {
      setInputError(result.error);
      return;
    }
    if (draft.some((e) => e.url === result.url)) {
      setInputError(t("This address is already in the list"));
      return;
    }
    if (draft.length >= MAX_BASE_URLS) {
      setInputError(t("At most {MAX_BASE_URLS} enrollment addresses are allowed", { MAX_BASE_URLS }));
      return;
    }
    setDraft([...draft, { url: result.url, ...(insecure ? { insecure: true } : {}) }]);
    setDirty(true);
    setInput("");
    setInsecure(false);
    setInputError(null);
  };

  const remove = (index: number) => {
    setDraft(draft.filter((_, i) => i !== index));
    setDirty(true);
  };

  const move = (index: number, delta: -1 | 1) => {
    const next = index + delta;
    if (next < 0 || next >= draft.length) return;
    const copy = [...draft];
    [copy[index], copy[next]] = [copy[next], copy[index]];
    setDraft(copy);
    setDirty(true);
  };

  const save = async () => {
    setSaving(true);
    setSaveError(null);
    try {
      const saved = await fleetClient().putBaseUrls(draft);
      onSaved(saved.base_urls);
      setDraft(saved.base_urls);
      setDirty(false);
      skipPropSync.current = true;
      pushToast("success", t("Enrollment address saved"));
    } catch (e) {
      setSaveError(describeError(e));
    } finally {
      setSaving(false);
    }
  };

  return (
    <section className="nx-card">
      <div className="flex flex-wrap items-center gap-2">
        <IconGlobe size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Enrollment address")}</span>
        <span className="nx-hint min-w-0 flex-1 truncate">
          {status === "loading"
            ? t("Reading…")
            : status === "error"
              ? t("Failed to read")
              : draft.length === 0
                ? isAdmin
                  ? t("Not configured: new devices cannot enroll. Expand to add one.")
                  : t("Not configured: new devices cannot enroll. Contact a super administrator.")
                : draft.length > 1
                  ? t("{length} addresses · {url} etc. · Tried in order; the first reachable address is the current endpoint", { length: draft.length, url: draft[0].url })
                  : t("{length} addresses · {url} · Tried in order; the first reachable address is the current endpoint", { length: draft.length, url: draft[0].url })}
        </span>
        {dirty && status === "ready" && <span className="nx-badge nx-badge-amber shrink-0">{t("Unsaved changes")}</span>}
        {status === "error" && (
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs shrink-0" onClick={onRetry}>
            <IconRefresh size={11} />
            {t("Retry")}
          </button>
        )}
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
          aria-expanded={open}
          onClick={() => setOpen((v) => !v)}
        >
          <IconChevronRight size={11} className={open ? "rotate-90" : ""} />
          {open ? t("Collapse") : isAdmin ? t("Expand to edit") : t("Expand")}
        </button>
      </div>

      {open && status === "loading" && <div className="nx-hint py-2 text-[12px]">{t("Reading enrollment address…")}</div>}
      {open && status === "error" && (
        <div className="nx-alert nx-alert-danger mt-2 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{labeled(t("Failed to read enrollment address"), loadError)}</span>
        </div>
      )}
      {open && status === "ready" && (
        <>
          <p className="nx-hint mb-3 mt-1">
            {t("The address devices use to connect to this server (for example https://nexterm.example.com). Changes only affect devices enrolled afterward.")}
            {!isAdmin && t(" Only a super administrator can change this.")}
          </p>

          {draft.length === 0 && (
            <div className="nx-hint py-1 text-[12px]">
              {isAdmin ? t("No enrollment address is configured, so new devices cannot enroll. Add a server address that devices can reach below.") : t("No enrollment address is configured, so new devices cannot enroll. Ask a super administrator to configure one.")}
            </div>
          )}

          {draft.length > 0 && (
            <div className="mb-3 flex flex-col gap-1">
              {draft.map((entry, index) => (
                <div
                  key={entry.url}
                  className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded border border-neutral-800/60 px-2.5 py-1.5"
                >
                  <span className="nx-hint shrink-0 text-[11px]">#{index + 1}</span>
                  <code className="nx-code min-w-0 flex-1 break-all font-mono text-[12px]" title={entry.url}>
                    {entry.url}
                  </code>
                  {entry.insecure && (
                    <span className="nx-badge nx-badge-amber shrink-0" title={t("Allow plaintext HTTP or skip TLS verification; for internal networks or self-signed certificates only")}>
                      {t("Insecure transport")}
                    </span>
                  )}
                  {isAdmin && (
                    <span className="flex shrink-0 items-center gap-0.5">
                      <button
                        type="button"
                        className="nx-btn nx-btn-ghost nx-btn-xs"
                        disabled={saving || index === 0}
                        title={t("Move up")}
                        aria-label={t("Move {url} up", { url: entry.url })}
                        onClick={() => move(index, -1)}
                      >
                        <IconArrowUp size={11} />
                      </button>
                      <button
                        type="button"
                        className="nx-btn nx-btn-ghost nx-btn-xs"
                        disabled={saving || index === draft.length - 1}
                        title={t("Move down")}
                        aria-label={t("Move {url} down", { url: entry.url })}
                        onClick={() => move(index, 1)}
                      >
                        <IconArrowDown size={11} />
                      </button>
                      <button
                        type="button"
                        className="nx-btn nx-btn-ghost nx-btn-xs"
                        disabled={saving}
                        title={t("Delete")}
                        aria-label={t("Delete {url}", { url: entry.url })}
                        onClick={() => remove(index)}
                      >
                        <IconTrash size={11} />
                      </button>
                    </span>
                  )}
                </div>
              ))}
            </div>
          )}

          {isAdmin && (
            <div className="flex flex-col gap-2 border-t border-neutral-800/60 pt-3">
              <div className="flex flex-wrap items-center gap-2">
                <input
                  className="nx-input min-w-0 flex-1"
                  style={{ maxWidth: 420 }}
                  placeholder="https://nexterm.example.com"
                  value={input}
                  aria-label={t("New enrollment address")}
                  disabled={saving}
                  onChange={(e) => {
                    setInput(e.target.value);
                    setInputError(null);
                  }}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" && !isImeEnter(e)) {
                      e.preventDefault();
                      add();
                    }
                  }}
                />
                <label className="flex shrink-0 items-center gap-1.5 text-[12px] text-neutral-300">
                  <input
                    type="checkbox"
                    checked={insecure}
                    disabled={saving}
                    onChange={(e) => {
                      setInsecure(e.target.checked);
                      setInputError(null);
                    }}
                  />
                  {t("Allow plaintext HTTP or skip TLS verification")}
                </label>
                <button
                  type="button"
                  className="nx-btn nx-btn-outline shrink-0"
                  disabled={saving || !input.trim() || draft.length >= MAX_BASE_URLS}
                  onClick={add}
                >
                  <IconPlus size={12} />
                  {t("Add")}
                </button>
              </div>
              {inputError && (
                <div className="nx-alert nx-alert-danger flex items-start gap-2">
                  <IconXCircle size={13} className="mt-0.5 shrink-0" />
                  <span>{inputError}</span>
                </div>
              )}
              {saveError && (
                <div className="nx-alert nx-alert-danger flex items-start gap-2">
                  <IconXCircle size={13} className="mt-0.5 shrink-0" />
                  <span className="min-w-0 flex-1 break-words">{t("Could not save the access address: {saveError}", { saveError })}</span>
                </div>
              )}
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  className="nx-btn nx-btn-primary nx-btn-sm"
                  disabled={status !== "ready" || !dirty || saving}
                  onClick={() => void save()}
                >
                  <IconSave size={12} />
                  {saving ? t("Saving…") : t("Save changes")}
                </button>
                {!saving && dirty && <span className="nx-hint text-[11px]">{t("Unsaved changes")}</span>}
              </div>
            </div>
          )}
        </>
      )}
    </section>
  );
}
