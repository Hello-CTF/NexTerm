import { useId, useState } from "react";
import { IconChevronDown, IconChevronRight } from "../../ui/icons";
import { t } from "../../i18n";

// Shared row view for account sync per-row comparison: the web CompareConsole (computed locally in the browser) and the desktop
// DesktopSyncConsole (sync_compare IPC) share the same badges/summary/list, keeping both ends consistent.

export type CompareRowState =
  | "local-only"
  | "remote-only"
  | "same"
  | "local-newer"
  | "remote-newer"
  | "local-deleted"
  | "remote-deleted"
  | "remote-undecryptable";

// CompareRowView is the minimal shape needed to render a row; both the web-internal Row (carrying local/remote details) and the
// desktop sync_compare returned rows are structurally compatible with it.
export interface CompareRowView {
  id: string;
  kind: string;
  name: string;
  state: CompareRowState;
  hasLocalRepairCopy?: boolean;
}

export type UndecryptableAction = "retry" | "restore-local" | "clear-cloud";

export const COMPARE_KIND_LABELS: Record<string, string> = {
  group: t("Groups"),
  asset: t("Assets"),
  snippet: t("Snippets"),
  credential: t("Credentials"),
  tombstone: t("Deletion markers"),
  transcript: t("Session records"),
  known_host: t("Known hosts"),
  ai_profile: t("AI model profiles"),
  ai_permission: t("AI permissions"),
  ai_grant: t("AI authorizations"),
  preference: t("Preferences"),
  state_rule: t("Status rules"),
  skill: t("AI skills"),
  memory: t("AI memory"),
  cron: t("Scheduled tasks"),
  snippet_steps: t("Snippet steps"),
  voice_profile: t("Voice input profiles"),
  voice_preferences: t("Voice input preferences"),
};

export function compareRowLabel(state: CompareRowState): { text: string; tone: string; hint: string } {
  switch (state) {
    case "local-only":
      return { text: t("This machine only"), tone: "", hint: t("Not on the server yet; a push creates it.") };
    case "remote-only":
      return { text: t("Server only"), tone: "", hint: t("Not on this machine yet; pulling and applying creates it.") };
    case "same":
      return { text: t("In sync"), tone: "nx-badge-green", hint: t("Both sides are identical.") };
    case "local-newer":
      return { text: t("Device is newer"), tone: "nx-badge-amber", hint: t("This device's version is newer. Pushing will overwrite the server.") };
    case "remote-newer":
      return { text: t("Server is newer"), tone: "nx-badge-amber", hint: t("The server version is newer. Pulling and applying it will overwrite this device.") };
    case "local-deleted":
      return { text: t("Deleted on this device"), tone: "nx-badge-amber", hint: t("This item was deleted on this machine.") };
    case "remote-deleted":
      return { text: t("Deleted on server"), tone: "nx-badge-amber", hint: t("This item was deleted on the server.") };
    case "remote-undecryptable":
      return { text: t("Cannot decrypt"), tone: "nx-badge-amber", hint: t("Does not match the current data key or is damaged. Auto sync skipped it; repair needs manual confirmation.") };
  }
}

const SUMMARY_KIND_ORDER = [
  "asset", "group", "snippet", "snippet_steps", "credential", "known_host", "ai_profile", "ai_permission",
  "ai_grant", "preference", "state_rule", "skill", "memory", "cron", "voice_profile", "voice_preferences", "transcript", "tombstone",
];

// Internal bookkeeping objects are not worth a count when they match; a differing one is described plainly.
function summaryKindLabel(kind: string): string {
  if (kind === "tombstone") return t("Deleted items");
  if (!kind) return t("Unrecognized data");
  return COMPARE_KIND_LABELS[kind] ?? kind;
}

const OPAQUE_ID_RE = /^[0-9A-HJKMNP-TV-Z]{26}(?:\s|$)/;

// compareRowTitle picks a human-readable title; raw ids and internal keys are demoted to secondary text.
export function compareRowTitle(r: CompareRowView): { title: string; secondary?: string } {
  if (r.kind === "tombstone") return { title: t("Deleted items"), secondary: r.name || r.id };
  if (r.kind === "ai_grant") return { title: t("AI authorizations"), secondary: r.name };
  if (!r.name || r.name === r.id || OPAQUE_ID_RE.test(r.name)) {
    return { title: r.kind ? (COMPARE_KIND_LABELS[r.kind] ?? r.kind) : t("Unrecognized data"), secondary: r.name || r.id };
  }
  return { title: r.name };
}

// compareSummary summary line grouped by category; rows null means still reading. Matching rows are only counted, never listed.
export function compareSummary(rows: CompareRowView[] | null): string {
  if (!rows) return t("Reading…");
  if (rows.length === 0) return t("Neither this device nor the server has anything to sync");
  const counts = new Map<string, number>();
  let diff = 0;
  for (const r of rows) {
    if (r.state !== "same") diff++;
    else if (r.kind === "tombstone" || !r.kind) continue;
    const key = r.state === "same" ? r.kind : r.kind || "";
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  const keys = [...counts.keys()].sort((x, y) => {
    const ix = SUMMARY_KIND_ORDER.indexOf(x);
    const iy = SUMMARY_KIND_ORDER.indexOf(y);
    return (ix < 0 ? 99 : ix) - (iy < 0 ? 99 : iy);
  });
  const groups = keys.map((k) => `${summaryKindLabel(k)} ${counts.get(k)}`).join(" · ");
  const verdict = diff === 0 ? t("All identical") : t("{diff} differences", { diff });
  return groups ? `${groups} — ${verdict}` : verdict;
}

// CompareDetails is the "compare details" collapsible block: title button + summary + row list (diffs first, guaranteed by the data side).
// rows null means no data yet (reading); error true hides the reading placeholder (the error is already presented in the alert area).
export function CompareDetails({ rows, error, onUndecryptableAction, actionsBusy }: {
  rows: CompareRowView[] | null;
  error?: boolean;
  onUndecryptableAction?: (id: string, action: UndecryptableAction) => void;
  actionsBusy?: boolean;
}) {
  const panelId = useId();
  const [open, setOpen] = useState(false);
  const diffRows = (rows ?? []).filter((r) => r.state !== "same");
  return (
    <div className="mb-1">
      <div className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
          aria-expanded={open}
          aria-controls={panelId}
          onClick={() => setOpen((v) => !v)}
        >
          {open ? (
            <IconChevronDown size={12} className="shrink-0" />
          ) : (
            <IconChevronRight size={12} className="shrink-0" />
          )}
          {t("Comparison details")}
        </button>
        <span className="nx-hint text-[11px]">{compareSummary(rows)}</span>
      </div>
      {open && (
        <div id={panelId} className="mt-2">
          {rows && rows.length === 0 && <div className="nx-hint py-3 text-[12px]">{t("Neither this device nor the server has anything to sync.")}</div>}
          {rows && rows.length > 0 && diffRows.length === 0 && (
            <div className="nx-hint px-0.5 py-2 text-[12px]">{t("This device and the server are fully in sync. Nothing to do.")}</div>
          )}
          {rows && diffRows.length > 0 && (
            <div className="max-h-[320px] overflow-y-auto rounded border border-neutral-800/60">
              {diffRows.map((r) => {
                const label = compareRowLabel(r.state);
                const { title, secondary } = compareRowTitle(r);
                return (
                  <div
                    key={r.id}
                    className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-neutral-800/40 px-2.5 py-1.5 last:border-b-0"
                    title={label.hint}
                  >
                    <span className="min-w-0 flex-1 truncate text-[12.5px] text-neutral-200" title={secondary ? `${title} (${secondary})` : title}>
                      {title}
                      {secondary && <span className="nx-hint ml-2 text-[11px]">{secondary}</span>}
                    </span>
                    {r.kind && title !== (COMPARE_KIND_LABELS[r.kind] ?? r.kind) && (
                      <span className="nx-hint shrink-0 text-[11px]">{COMPARE_KIND_LABELS[r.kind] ?? r.kind}</span>
                    )}
                    <span className={`nx-badge shrink-0 ${label.tone}`}>{label.text}</span>
                    {r.state === "remote-undecryptable" && onUndecryptableAction && (
                      <span className="flex shrink-0 flex-wrap items-center gap-1.5">
                        <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={actionsBusy}
                          onClick={() => onUndecryptableAction(r.id, "retry")}>{t("Retry reading")}</button>
                        <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={actionsBusy}
                          onClick={() => onUndecryptableAction(r.id, r.hasLocalRepairCopy ? "restore-local" : "clear-cloud")}>
                          {r.hasLocalRepairCopy ? t("Repair with this device's copy") : t("Clear server copy")}
                        </button>
                      </span>
                    )}
                  </div>
                );
              })}
            </div>
          )}
          {!rows && !error && <div className="nx-hint py-3 text-[12px]">{t("Reading data from this device and the server…")}</div>}
        </div>
      )}
    </div>
  );
}
