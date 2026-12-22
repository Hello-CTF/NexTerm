import { useEffect, useMemo, useRef, useState } from "react";
import { aiApi, type AiPermissionConfig } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { useSyncedRefresh } from "../../app/syncedRefresh";
import { ask } from "../../ui/dialogs";
import { isImeKeyEvent } from "../../ui/DialogHost";
import { describeError } from "../../ui/errorText";
import { IconClose, IconPlus, IconShield } from "../../ui/icons";
import { showSettingsSection } from "./settingsNavigation";
import { t } from "../../i18n";

const RULE_PAGE_SIZE = 8;

// AiRulesCard edits the danger rules the AI must confirm or refuse. Each
// change saves immediately; writes are serialized and always apply to the
// latest saved list, so quick consecutive edits never overwrite each other.
export function AiRulesCard() {
  const pushToast = useUi((s) => s.pushToast);
  const accountEpoch = useUi((s) => s.accountEpoch);
  const rulePrefill = useUi((s) => s.aiRulePrefill);
  const [aiPerm, setAiPerm] = useState<AiPermissionConfig | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [draft, setDraft] = useState("");
  const [draftOpen, setDraftOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [page, setPage] = useState(0);
  const queue = useRef<Promise<unknown>>(Promise.resolve());
  const pending = useRef(0);

  const load = () => {
    setLoadError(null);
    aiApi
      .getPermission()
      .then(setAiPerm)
      .catch((e: unknown) => setLoadError(describeError(e)));
  };
  useEffect(() => {
    setAiPerm(null);
    load();
  }, [accountEpoch]);
  useSyncedRefresh(() => {
    if (pending.current === 0) load();
  });

  useEffect(() => {
    if (rulePrefill === null) return;
    setDraft(rulePrefill);
    setDraftOpen(true);
    useUi.getState().setAiRulePrefill(null);
    showSettingsSection("settings-ai-rules");
  }, [rulePrefill]);

  const q = query.trim().toLowerCase();
  const rules = useMemo(() => aiPerm?.dangerRules ?? [], [aiPerm?.dangerRules]);
  const filtered = useMemo(() => rules.filter((r) => !q || r.toLowerCase().includes(q)), [rules, q]);
  const pageCount = Math.max(1, Math.ceil(filtered.length / RULE_PAGE_SIZE));
  const currentPage = Math.min(page, pageCount - 1);
  const pageRules = filtered.slice(currentPage * RULE_PAGE_SIZE, (currentPage + 1) * RULE_PAGE_SIZE);

  // change computes the new list from the latest saved one; it returns false
  // (and saves nothing) when transform declines the change.
  const change = (transform: (current: string[]) => string[] | null, done: string): Promise<boolean> => {
    pending.current += 1;
    setSaving(true);
    const run = queue.current.then(async () => {
      try {
        const latest = await aiApi.getPermission();
        const next = transform(latest.dangerRules);
        if (!next) return false;
        await aiApi.setPermission({ ...latest, dangerRules: next });
        setAiPerm({ ...latest, dangerRules: next });
        pushToast("success", done);
        return true;
      } catch (e) {
        pushToast("error", t("Failed to save block rules: {value}. Rules unchanged.", { value: describeError(e) }));
        load();
        return false;
      }
    });
    queue.current = run;
    void run.then(() => {
      pending.current -= 1;
      if (pending.current === 0) setSaving(false);
    });
    return run;
  };

  const has = (list: string[], rule: string, except?: string) =>
    list.some((x) => x !== except && x.toLowerCase() === rule.toLowerCase());

  const addRule = async () => {
    const r = draft.trim();
    if (!r) {
      setDraftOpen(false);
      return;
    }
    let duplicate = false;
    const ok = await change((cur) => {
      if (has(cur, r)) {
        duplicate = true;
        return null;
      }
      return [...cur, r];
    }, t("Added block rule \"{r}\"", { r }));
    if (duplicate) {
      pushToast("info", t("Rule \"{r}\" already exists and was not added again", { r }));
      return;
    }
    if (ok) {
      setDraft("");
      setDraftOpen(false);
    }
  };

  const editRule = async (orig: string, next: string): Promise<boolean> => {
    const r = next.trim();
    if (!r || r === orig) return false;
    let duplicate = false;
    const ok = await change((cur) => {
      if (has(cur, r, orig)) {
        duplicate = true;
        return null;
      }
      return cur.map((x) => (x === orig ? r : x));
    }, t("Block rule \"{r}\" modified", { r }));
    if (duplicate) pushToast("info", t("Rule \"{r}\" already exists and was not changed", { r }));
    return ok;
  };

  const removeRule = async (rule: string) => {
    const confirmed = await ask(t("Delete the block rule \"{rule}\"?\nOnce deleted, commands matching this rule will no longer require confirmation or be rejected.", { rule }), {
      title: t("Delete block rule"),
      kind: "warning",
    });
    if (!confirmed) return;
    await change((cur) => cur.filter((x) => x !== rule), t("Deleted block rule \"{rule}\"", { rule }));
  };

  return (
    <section id="settings-ai-rules" className="nx-card scroll-mt-12">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconShield size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("AI block rules")}</span>
        {aiPerm && (
          <span className={`nx-badge ${rules.length ? "nx-badge-amber" : ""}`}>{t("{length} entries", { length: rules.length })}</span>
        )}
        {saving && (
          <span className="nx-hint" role="status">
            {t("Saving…")}
          </span>
        )}
      </div>
      <p className="nx-hint mb-3.5">
        {t("On a matching command, path or SQL, read-write, auto-run and full-access modes ask for confirmation; read-only and unattended modes refuse it. Whole-word, case-insensitive matching. Changes are saved immediately.")}
      </p>

      {loadError && (
        <div role="alert" className="nx-alert nx-alert-danger mb-2 flex flex-wrap items-center gap-2">
          <span className="min-w-0 flex-1 break-words">{t("Failed to read block rules: {loadError}", { loadError })}</span>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={load}>
            {t("Retry")}
          </button>
        </div>
      )}

      {rules.length > 0 && (
        <input
          className="nx-input nx-input-sm mb-1.5 w-full font-mono"
          aria-label={t("Search block rules")}
          placeholder={t("Search rules")}
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            setPage(0);
          }}
        />
      )}
      <div className="mb-1.5 flex flex-col gap-1">
        {pageRules.map((r) => (
          <div key={r} className="flex items-center gap-1">
            <input
              className="nx-input nx-input-sm min-w-0 flex-1 font-mono"
              aria-label={t("Block rule {r}", { r })}
              defaultValue={r}
              title={r}
              disabled={saving}
              onKeyDown={(e) => {
                if (e.key === "Enter" && !isImeKeyEvent(e)) {
                  e.preventDefault();
                  e.currentTarget.blur();
                }
              }}
              onBlur={(e) => {
                const input = e.currentTarget;
                void editRule(r, input.value).then((ok) => {
                  if (!ok && input.isConnected) input.value = r;
                });
              }}
            />
            <button
              type="button"
              className="nx-icon-btn"
              title={t("Delete rule")}
              aria-label={t("Delete block rule {r}", { r })}
              disabled={saving}
              onClick={() => void removeRule(r)}
            >
              <IconClose size={11} />
            </button>
          </div>
        ))}
        {draftOpen && (
          <input
            autoFocus
            className="nx-input nx-input-sm w-full font-mono"
            aria-label={t("New block rule")}
            placeholder={t("For example kubectl delete; Enter to save, Esc to cancel")}
            value={draft}
            disabled={saving}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !isImeKeyEvent(e)) {
                e.preventDefault();
                void addRule();
              }
              if (e.key === "Escape") {
                setDraft("");
                setDraftOpen(false);
              }
            }}
          />
        )}
        {aiPerm && rules.length === 0 && !draftOpen && <div className="nx-hint text-[11px]">{t("No block rules")}</div>}
        {aiPerm && rules.length > 0 && filtered.length === 0 && (
          <div className="nx-hint text-[11px]">{t("No matching rules")}</div>
        )}
      </div>
      {filtered.length > RULE_PAGE_SIZE && (
        <div className="mb-1.5 flex items-center gap-2 text-[11px] text-neutral-500">
          <span>
            {t("Page {value} / {pageCount}", { value: currentPage + 1, pageCount })}
          </span>
          <div className="nx-spacer" />
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-xs"
            disabled={currentPage === 0}
            onClick={() => setPage((p) => Math.max(0, p - 1))}
          >
            {t("Previous page")}
          </button>
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-xs"
            disabled={currentPage >= pageCount - 1}
            onClick={() => setPage((p) => Math.min(pageCount - 1, p + 1))}
          >
            {t("Next page")}
          </button>
        </div>
      )}
      <button
        type="button"
        className="nx-btn nx-btn-outline nx-btn-sm"
        disabled={!aiPerm || saving}
        onClick={() => setDraftOpen(true)}
      >
        <IconPlus size={11} />
        {t("Add rule")}
      </button>

      <p className="nx-hint mt-3 border-t border-neutral-800/60 pt-2 text-[11px]">
        {t("Irreversible operations (formatting disks, wiping system directories, dropping databases) are rejected outright.")}
      </p>
    </section>
  );
}
