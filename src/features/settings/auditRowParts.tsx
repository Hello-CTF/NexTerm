import type { MouseEvent, ReactNode } from "react";
import { t } from "../../i18n";
import { copyTextWithToast } from "../../ui/copyWithToast";
import { IconChevronDown, IconChevronRight, IconCopy } from "../../ui/icons";
import { useCompactWidth } from "../../lib/useCompactWidth";
import { formatDuration } from "./auditTime";
import { prettyValue } from "./auditSummary";
import "./audit.css";

// The interface text size scales the em-based columns, so the card layout threshold scales with it.
function uiTextFactor(): number {
  if (typeof document === "undefined") return 1;
  const value = Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--nx-ui-text-factor"));
  return Number.isFinite(value) && value > 0 ? value : 1;
}

// useAuditCompact switches a log to cards while its pane is narrower than the table's columns need at 1x text.
export function useAuditCompact(minTableWidth: number): [(el: HTMLElement | null) => void, boolean] {
  return useCompactWidth(Math.round(minTableWidth * uiTextFactor()));
}

// shortId keeps a long id readable in a narrow cell; the full id goes in the title and the details.
export function shortId(id: string): string {
  return id.length > 12 ? `${id.slice(0, 8)}…` : id;
}

export function ResultBadge({ exitCode, durationMs }: { exitCode: number | null | undefined; durationMs: number | null | undefined }) {
  const hasExit = exitCode !== null && exitCode !== undefined;
  const hasDuration = durationMs !== null && durationMs !== undefined;
  if (!hasExit && !hasDuration) return <span className="text-neutral-500">—</span>;
  return (
    <span className="whitespace-nowrap">
      {hasExit &&
        (exitCode === 0 ? (
          <span className="text-green-300" title={t("Success")}>✓ 0</span>
        ) : (
          <span className="text-red-300" title={t("Failed")}>✗ {exitCode}</span>
        ))}
      {hasExit && hasDuration && <span className="text-neutral-500"> · </span>}
      {hasDuration && <span className="nx-mono text-neutral-500">{formatDuration(durationMs)}</span>}
    </span>
  );
}

export function ExpandToggle({ expanded, onToggle }: { expanded: boolean; onToggle: () => void }) {
  return (
    <button
      type="button"
      className="nx-audit-expand"
      aria-expanded={expanded}
      aria-label={expanded ? t("Hide details") : t("Show details")}
      onClick={(event) => {
        event.stopPropagation();
        onToggle();
      }}
    >
      {expanded ? <IconChevronDown size={12} /> : <IconChevronRight size={12} />}
    </button>
  );
}

// rowToggle expands a row on a plain click, not on a click inside a control or one that ends a text selection.
export function rowToggle(onToggle: () => void) {
  return (event: MouseEvent<HTMLElement>) => {
    const target = event.target instanceof Element ? event.target : null;
    if (target?.closest("button, a, input, select, textarea, [role='menuitem']")) return;
    if ((window.getSelection?.()?.toString() ?? "") !== "") return;
    onToggle();
  };
}

export interface DetailField {
  label: string;
  value: ReactNode;
  mono?: boolean;
}

// AuditDetails is the expanded view of one record: the record's fields, then every payload key, and a copy button
// for the whole record as JSON.
export function AuditDetails({ fields, payload, record }: { fields: DetailField[]; payload?: unknown; record: unknown }) {
  const payloadObject = payload !== null && typeof payload === "object" && !Array.isArray(payload) ? (payload as Record<string, unknown>) : null;
  const payloadRows: DetailField[] = payloadObject
    ? Object.entries(payloadObject).map(([key, value]) => ({ label: key, value: prettyValue(value), mono: true }))
    : payload === null || payload === undefined
      ? []
      : [{ label: t("Details"), value: prettyValue(payload), mono: true }];
  const rows = [...fields, ...payloadRows];
  return (
    <div className="nx-audit-details" data-testid="audit-details">
      <dl className="nx-audit-details-grid">
        {rows.map((row, i) => (
          <div key={`${row.label}:${i}`} className="contents">
            <dt className={payloadObject && i >= fields.length ? "nx-mono" : undefined}>{row.label}</dt>
            <dd className={row.mono ? "nx-mono" : undefined}>{row.value}</dd>
          </div>
        ))}
      </dl>
      <button
        type="button"
        className="nx-btn nx-btn-ghost nx-btn-xs"
        onClick={(event) => {
          event.stopPropagation();
          void copyTextWithToast(JSON.stringify(record, null, 2), t("Copied"));
        }}
      >
        <IconCopy size={11} />
        {t("Copy JSON")}
      </button>
    </div>
  );
}
