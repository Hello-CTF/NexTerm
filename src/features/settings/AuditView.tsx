import { Fragment, useCallback, useEffect, useRef, useState } from "react";
import { assetApi, type Asset } from "../../ipc/commands";
import type { AuditEntryDto } from "../../ipc/types";
import { fleetApi, type FleetDevice } from "../../ipc/fleetApi";
import { useAuth } from "../auth/store";
import { WEB } from "../../ipc/env";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { IconHistory, IconRefresh } from "../../ui/icons";
import { KIND_LABELS } from "./auditLabels";
import { AuditTimelineView } from "./AuditTimelineView";
import { CommandLogView } from "./CommandLogView";
import { t } from "../../i18n";
import { useNow } from "../sharing/previewTime";
import { AuditDetails, ExpandToggle, ResultBadge, rowToggle, useAuditCompact } from "./auditRowParts";
import { summarizeAudit } from "./auditSummary";
import { auditTime, formatDuration } from "./auditTime";

interface AuditEntry {
  id: number;
  ts: number;
  sessionId: string | null;
  assetId: string | null;
  source: string;
  kind: string;
  payload: unknown;
  exitCode: number | null;
  durationMs: number | null;
}

type SourceFilter = "" | "user" | "ai" | "fleet" | "auth";

const FILTERS: { value: SourceFilter; label: string }[] = [
  { value: "", label: t("All") },
  { value: "user", label: t("User") },
  { value: "ai", label: "AI" },
  { value: "fleet", label: t("Device") },
  { value: "auth", label: t("Account") },
];

function sourceLabel(source: string): string {
  if (source === "ai") return "AI";
  if (source === "fleet") return t("Device");
  if (source === "auth") return t("Account");
  return t("User");
}

const PAGE_SIZE = 100;
const SKELETON_ROWS = 8;

function toEntry(r: AuditEntryDto): AuditEntry {
  return {
    id: r.id,
    ts: r.ts,
    sessionId: r.sessionId,
    assetId: r.assetId,
    source: r.source,
    kind: r.kind,
    payload: r.payload,
    exitCode: r.exitCode,
    durationMs: r.durationMs,
  };
}

function mergeEntries(prev: AuditEntry[], rows: AuditEntryDto[]): AuditEntry[] {
  if (prev.length === 0) return rows.map(toEntry);
  const seen = new Set(prev.map((e) => e.id));
  const added: AuditEntry[] = [];
  for (const r of rows) {
    if (seen.has(r.id)) continue;
    seen.add(r.id);
    added.push(toEntry(r));
  }
  return [...prev, ...added];
}

function AuditSkeletonRows() {
  return (
    <>
      {Array.from({ length: SKELETON_ROWS }, (_, i) => (
        <tr key={i} aria-hidden="true">
          <td>
            <span className="nx-skeleton w-4/5" />
          </td>
          <td>
            <span className="nx-skeleton nx-skeleton-chip w-3/5" />
          </td>
          <td>
            <span className="nx-skeleton w-3/5" />
          </td>
          <td>
            <span className="nx-skeleton w-3/4" />
          </td>
          <td>
            <span className="nx-skeleton ml-auto w-1/2" />
          </td>
        </tr>
      ))}
    </>
  );
}

const COLUMNS = 5;
// Time, source, action and result take 49em of the 11px header font (about 540px); the details column keeps about 22em.
const TABLE_MIN_WIDTH = 800;

function sourceBadge(source: string): string {
  return source === "ai" ? "nx-badge-purple" : source === "fleet" ? "nx-badge-green" : "nx-badge-blue";
}

function kindLabel(kind: string): { text: string; title: string; labelled: boolean } {
  const label = KIND_LABELS[kind];
  return label ? { text: label, title: `${label} (${kind})`, labelled: true } : { text: kind, title: kind, labelled: false };
}

export function AuditView() {
  const [bodyRef, compact] = useAuditCompact(TABLE_MIN_WIDTH);
  const user = useAuth((s) => s.user);
  const now = useNow(60_000);
  const [assets, setAssets] = useState<Asset[] | null>(null);
  const [expanded, setExpanded] = useState<ReadonlySet<number>>(() => new Set());
  const [view, setView] = useState<"audit" | "command" | "timeline">("audit");
  const [entries, setEntries] = useState<AuditEntry[]>([]);
  const [source, setSource] = useState<SourceFilter>("");
  const [devices, setDevices] = useState<FleetDevice[] | null>(null);
  const [deviceId, setDeviceId] = useState("");
  const [total, setTotal] = useState<number | null>(null);
  const [loading, setLoading] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [moreError, setMoreError] = useState<string | null>(null);
  const [lastPageFull, setLastPageFull] = useState(false);
  const loadSeq = useRef(0);
  const fetchedRef = useRef(0);

  // The device list only feeds the "filter by device" dropdown (WEB account mode); desktop/logged-out
  // never requests it, and the filter entry is hidden entirely. A 401 would trigger the global session-expired event, so it must never fire when logged out.
  useEffect(() => {
    if (!WEB || !user) return;
    let cancelled = false;
    fleetApi
      .devices()
      .then((r) => {
        if (!cancelled) setDevices(r.devices);
      })
      .catch(() => {
        if (!cancelled) setDevices(null);
      });
    return () => {
      cancelled = true;
    };
  }, [user]);

  // Asset names label the records' hosts; without the list the details keep the raw asset id.
  useEffect(() => {
    let cancelled = false;
    Promise.resolve()
      .then(() => assetApi.list())
      .then((list) => {
        if (!cancelled) setAssets(Array.isArray(list) ? list : null);
      })
      .catch(() => {
        if (!cancelled) setAssets(null);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  // With a device selected, query that device's full timeline by assetId (the source filter yields);
  // with none selected, keep filtering by source.
  const queryArgs = useCallback(
    (src: SourceFilter, device: string): Record<string, unknown> =>
      device ? { assetId: device } : { source: src || undefined },
    [],
  );

  const loadFirstPage = useCallback(async (src: SourceFilter, device: string) => {
    const seq = ++loadSeq.current;
    fetchedRef.current = 0;
    setEntries([]);
    setTotal(null);
    setError(null);
    setMoreError(null);
    setLastPageFull(false);
    setLoadingMore(false);
    setLoading(true);
    void (async () => {
      try {
        const count = await assetApi.auditCount(queryArgs(src, device));
        if (seq === loadSeq.current) setTotal(count.total);
      } catch {
        if (seq === loadSeq.current) setTotal(null);
      }
    })();
    try {
      const rows = await assetApi.auditQuery({ ...queryArgs(src, device), limit: PAGE_SIZE, offset: 0 });
      if (seq !== loadSeq.current) return;
      fetchedRef.current = rows.length;
      setLastPageFull(rows.length === PAGE_SIZE);
      setEntries(mergeEntries([], rows));
      setError(null);
    } catch (e) {
      if (seq === loadSeq.current) setError(describeError(e));
    } finally {
      if (seq === loadSeq.current) setLoading(false);
    }
  }, [queryArgs]);

  useEffect(() => {
    void loadFirstPage(source, deviceId);
  }, [source, deviceId, loadFirstPage]);

  if (view === "command") {
    return <CommandLogView onShowAudit={() => setView("audit")} onShowTimeline={() => setView("timeline")} />;
  }
  if (view === "timeline") {
    return <AuditTimelineView onShowAudit={() => setView("audit")} onShowCommand={() => setView("command")} />;
  }

  const hostName = (id: string | null | undefined): string | undefined =>
    id ? (devices?.find((d) => d.id === id)?.name ?? assets?.find((a) => a.id === id)?.name) : undefined;
  const toggle = (id: number) =>
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  const details = (e: AuditEntry) => {
    const host = hostName(e.assetId);
    return (
      <AuditDetails
        record={e}
        payload={e.payload}
        fields={[
          { label: t("Time"), value: auditTime(e.ts, now).title },
          { label: t("Kind"), value: e.kind, mono: true },
          { label: t("Source"), value: sourceLabel(e.source) },
          ...(e.sessionId ? [{ label: t("Session ID"), value: e.sessionId, mono: true }] : []),
          ...(e.assetId ? [{ label: t("Host"), value: host ? `${host} (${e.assetId})` : e.assetId, mono: !host }] : []),
          ...(e.exitCode !== null && e.exitCode !== undefined ? [{ label: t("Exit code"), value: String(e.exitCode), mono: true }] : []),
          ...(e.durationMs !== null && e.durationMs !== undefined ? [{ label: t("Duration"), value: formatDuration(e.durationMs), mono: true }] : []),
        ]}
      />
    );
  };

  const knownTotal = total !== null ? total : lastPageFull ? null : entries.length;
  const hasMore = lastPageFull && (knownTotal === null || entries.length < knownTotal);

  const loadMore = async () => {
    if (loading || loadingMore || !hasMore) return;
    const seq = loadSeq.current;
    const offset = fetchedRef.current;
    setLoadingMore(true);
    setMoreError(null);
    try {
      const rows = await assetApi.auditQuery({ ...queryArgs(source, deviceId), limit: PAGE_SIZE, offset });
      if (seq !== loadSeq.current) return;
      fetchedRef.current += rows.length;
      setLastPageFull(rows.length === PAGE_SIZE);
      setEntries((prev) => mergeEntries(prev, rows));
    } catch (e) {
      if (seq === loadSeq.current) setMoreError(describeError(e));
    } finally {
      if (seq === loadSeq.current) setLoadingMore(false);
    }
  };

  return (
    <div className="nx-pane">
      <div className="nx-toolbar flex-wrap">
        <IconHistory size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{t("Audit log")}</span>
        <div className="nx-segment">
          <button className="nx-segment-item is-active" disabled>
            {t("Audit")}
          </button>
          <button className="nx-segment-item" onClick={() => setView("command")}>
            {t("Commands")}
          </button>
          <button className="nx-segment-item" onClick={() => setView("timeline")}>
            {t("Timeline")}
          </button>
        </div>
        <span className="nx-hint">
          {error && entries.length === 0
            ? t("Failed to load audit records")
            : knownTotal !== null
              ? t("{knownTotal} in total", { knownTotal })
              : t("Loaded {length}", { length: entries.length })}
        </span>
        {error && entries.length > 0 && (
          <span className="nx-hint text-red-300">{t("Refresh failed: {error}", { error })}</span>
        )}
        <div className="nx-spacer" />
        {devices !== null && devices.length > 0 && (
          <Select
            className="w-[140px] shrink-0"
            ariaLabel={t("Filter by device")}
            value={deviceId}
            onChange={setDeviceId}
            options={[{ value: "", label: t("All devices") }, ...devices.map((d) => ({ value: d.id, label: d.name }))]}
          />
        )}
        <div className="nx-segment">
          {FILTERS.map((f) => (
            <button
              key={f.value}
              className={`nx-segment-item ${source === f.value ? "is-active" : ""}`}
              onClick={() => setSource(f.value)}
              disabled={deviceId !== ""}
              title={deviceId !== "" ? t("Source filter is ignored when filtering by device") : undefined}
            >
              {f.label}
            </button>
          ))}
        </div>
        <button
          className="nx-btn nx-btn-ghost"
          onClick={() => void loadFirstPage(source, deviceId)}
          disabled={loading}
        >
          <IconRefresh size={13} className={loading ? "animate-spin" : ""} />
          {t("Refresh")}
        </button>
      </div>

      <div ref={bodyRef} className="min-h-0 flex-1 overflow-auto">
        {compact ? (
        <ul className="m-0 flex list-none flex-col p-0" aria-label={t("Audit records")} data-testid="audit-cards">
          {entries.map((e) => {
            const kind = kindLabel(e.kind);
            const time = auditTime(e.ts, now);
            const host = hostName(e.assetId);
            const summary = summarizeAudit(e.kind, e.payload, { host });
            const open = expanded.has(e.id);
            return (
              <li key={e.id} className="nx-audit-card flex flex-col gap-1 border-b border-neutral-800/60 px-3 py-2.5" onClick={rowToggle(() => toggle(e.id))}>
                <div className="flex items-center gap-x-2">
                  <ExpandToggle expanded={open} onToggle={() => toggle(e.id)} />
                  <span className={`nx-badge ${sourceBadge(e.source)}`}>{sourceLabel(e.source)}</span>
                  <span className={`min-w-0 flex-1 truncate text-[12.5px] font-medium text-neutral-200 ${kind.labelled ? "" : "font-mono"}`} title={kind.title}>
                    {kind.text}
                  </span>
                  <span className="shrink-0 text-[12px]">
                    <ResultBadge exitCode={e.exitCode} durationMs={e.durationMs} />
                  </span>
                </div>
                <div className="truncate text-[11px] text-neutral-500" title={time.title}>
                  {time.text}
                  {host ? ` · ${host}` : ""}
                </div>
                {summary && <div className="nx-mono line-clamp-2 break-all text-[11.5px] text-neutral-400">{summary}</div>}
                {open && details(e)}
              </li>
            );
          })}
          {entries.length === 0 && loading && <li className="nx-hint px-3 py-4 text-center">{t("Loading…")}</li>}
          {entries.length === 0 && !loading && error && (
            <li className="flex flex-wrap items-center justify-center gap-2 px-3 py-4 text-center text-[12px]">
              <span className="min-w-0 break-words text-red-300">{t("Could not load audit records: {error}", { error })}</span>
              <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => void loadFirstPage(source, deviceId)} disabled={loading}>
                <IconRefresh size={12} />
                {t("Retry")}
              </button>
            </li>
          )}
          {entries.length === 0 && !loading && !error && (
            <li className="nx-hint px-3 py-4 text-center">{t("No records yet. They appear after you connect to a host, run a command or run an AI action.")}</li>
          )}
        </ul>
        ) : (
        <table className="nx-table nx-table-fixed">
          <thead>
            <tr>
              <th style={{ width: "17em" }}>{t("Time")}</th>
              <th style={{ width: "7em" }}>{t("Source")}</th>
              <th style={{ width: "15em" }}>{t("Actions")}</th>
              <th>{t("Details")}</th>
              <th style={{ width: "10em" }} className="nx-right">
                {t("Result")}
              </th>
            </tr>
          </thead>
          <tbody>
            {entries.map((e) => {
              const kind = kindLabel(e.kind);
              const time = auditTime(e.ts, now);
              const summary = summarizeAudit(e.kind, e.payload, { host: hostName(e.assetId) });
              const open = expanded.has(e.id);
              return (
                <Fragment key={e.id}>
                  <tr className={`nx-audit-row ${open ? "is-expanded" : ""}`} onClick={rowToggle(() => toggle(e.id))}>
                    <td className="truncate whitespace-nowrap" title={time.title}>
                      <ExpandToggle expanded={open} onToggle={() => toggle(e.id)} />
                      {time.text}
                    </td>
                    <td>
                      <span className={`nx-badge ${sourceBadge(e.source)}`}>{sourceLabel(e.source)}</span>
                    </td>
                    <td className={`truncate text-neutral-200 ${kind.labelled ? "" : "nx-mono"}`} title={kind.title}>
                      {kind.text}
                    </td>
                    <td className="nx-mono truncate" title={summary || undefined}>
                      {summary || <span className="text-neutral-500">—</span>}
                    </td>
                    <td className="nx-right">
                      <ResultBadge exitCode={e.exitCode} durationMs={e.durationMs} />
                    </td>
                  </tr>
                  {open && (
                    <tr className="nx-audit-detail-row">
                      <td colSpan={COLUMNS}>{details(e)}</td>
                    </tr>
                  )}
                </Fragment>
              );
            })}
            {entries.length === 0 && loading ? (
              <AuditSkeletonRows />
            ) : entries.length === 0 && error ? (
              <tr>
                <td colSpan={COLUMNS} className="nx-table-empty">
                  <span className="text-red-300">{t("Could not load audit records: {error}", { error })}</span>
                  <button
                    className="nx-btn nx-btn-ghost nx-btn-sm ml-2"
                    onClick={() => void loadFirstPage(source, deviceId)}
                    disabled={loading}
                  >
                    <IconRefresh size={12} />
                    {t("Retry")}
                  </button>
                </td>
              </tr>
            ) : entries.length === 0 ? (
              <tr>
                <td colSpan={COLUMNS} className="nx-table-empty">
                  {t("No records yet. They appear after you connect to a host, run a command or run an AI action.")}
                </td>
              </tr>
            ) : null}
          </tbody>
        </table>
        )}
      </div>

      {entries.length > 0 && (
        <div className="flex shrink-0 flex-wrap items-center gap-x-3 gap-y-1 border-t border-neutral-800/60 bg-neutral-950/40 px-3 py-1.5 text-[11px] text-neutral-500">
          <span className="nx-hint min-w-0 truncate">
            {knownTotal !== null ? t("Showing {length} / {knownTotal}", { length: entries.length, knownTotal }) : t("Showing {length}", { length: entries.length })}
          </span>
          <div className="nx-spacer" />
          {moreError ? (
            <>
              <span className="min-w-0 break-words text-red-300">{t("Could not load more: {moreError}", { moreError })}</span>
              <button
                className="nx-btn nx-btn-ghost nx-btn-xs"
                onClick={() => void loadMore()}
                disabled={loadingMore}
              >
                {loadingMore ? <IconRefresh size={11} className="animate-spin" /> : null}
                {t("Retry")}
              </button>
            </>
          ) : hasMore ? (
            <button
              className="nx-btn nx-btn-ghost nx-btn-xs"
              onClick={() => void loadMore()}
              disabled={loadingMore}
            >
              {loadingMore ? <IconRefresh size={11} className="animate-spin" /> : null}
              {t("Load more")}
            </button>
          ) : (
            <span>{t("All loaded")}</span>
          )}
        </div>
      )}

      <div className="flex shrink-0 items-center gap-3 border-t border-neutral-800/60 bg-neutral-950/40 px-3 py-1.5 text-[11px] text-neutral-500">
        <span>{t("Records session commands, AI actions, file writes and device online/offline events, with source, exit code and duration.")}</span>
      </div>
    </div>
  );
}
