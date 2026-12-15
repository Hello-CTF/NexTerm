import { useCallback, useEffect, useRef, useState } from "react";
import { assetApi } from "../../ipc/commands";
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
import { useCompactWidth } from "../../lib/useCompactWidth";
import { t } from "../../i18n";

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
            <span className="nx-skeleton ml-auto w-1/3" />
          </td>
          <td>
            <span className="nx-skeleton ml-auto w-1/2" />
          </td>
        </tr>
      ))}
    </>
  );
}

export function AuditView() {
  const [bodyRef, compact] = useCompactWidth(640);
  const user = useAuth((s) => s.user);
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
          {entries.map((e) => (
            <li key={e.id} className="flex flex-col gap-1 border-b border-neutral-800/60 px-3 py-2.5">
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                <span className={`nx-badge ${e.source === "ai" ? "nx-badge-purple" : e.source === "fleet" ? "nx-badge-green" : "nx-badge-blue"}`}>
                  {sourceLabel(e.source)}
                </span>
                <span className="min-w-0 flex-1 break-words text-[12.5px] font-medium text-neutral-200" title={e.kind}>
                  {KIND_LABELS[e.kind] ?? e.kind}
                </span>
                {e.exitCode !== null && (
                  <span className={`text-[12px] ${e.exitCode === 0 ? "text-green-300" : "text-red-300"}`} title={e.exitCode === 0 ? t("Success") : t("Failed")}>
                    {e.exitCode === 0 ? "✓ 0" : `✗ ${e.exitCode}`}
                  </span>
                )}
                {e.durationMs !== null && <span className="nx-mono text-[11px] text-neutral-500">{e.durationMs}ms</span>}
              </div>
              <div className="nx-mono text-[11px] text-neutral-500">{new Date(e.ts).toLocaleString()}</div>
              <div className="nx-mono line-clamp-3 break-all text-[11.5px] text-neutral-400" title={JSON.stringify(e.payload)}>
                {JSON.stringify(e.payload)}
              </div>
            </li>
          ))}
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
              <th style={{ width: 168 }}>{t("Time")}</th>
              <th style={{ width: 72 }}>{t("Source")}</th>
              <th style={{ width: 140 }}>{t("Actions")}</th>
              <th>{t("Details")}</th>
              <th style={{ width: 84 }} className="nx-right">
                {t("Exit code")}
              </th>
              <th style={{ width: 84 }} className="nx-right">
                {t("Duration")}
              </th>
            </tr>
          </thead>
          <tbody>
            {entries.map((e) => (
              <tr key={e.id}>
                <td className="nx-mono whitespace-nowrap">{new Date(e.ts).toLocaleString()}</td>
                <td>
                  <span className={`nx-badge ${e.source === "ai" ? "nx-badge-purple" : e.source === "fleet" ? "nx-badge-green" : "nx-badge-blue"}`}>
                    {sourceLabel(e.source)}
                  </span>
                </td>
                <td className="font-mono text-[11.5px] text-neutral-200" title={e.kind}>
                  {KIND_LABELS[e.kind] ?? e.kind}
                </td>
                <td className="nx-mono max-w-[520px] truncate" title={JSON.stringify(e.payload)}>
                  {JSON.stringify(e.payload)}
                </td>
                <td className="nx-right">
                  {e.exitCode === null ? (
                    <span className="text-neutral-600">—</span>
                  ) : e.exitCode === 0 ? (
                    <span className="text-green-300" title={t("Success")}>
                      ✓ 0
                    </span>
                  ) : (
                    <span className="text-red-300" title={t("Failed")}>
                      ✗ {e.exitCode}
                    </span>
                  )}
                </td>
                <td className="nx-right nx-mono">
                  {e.durationMs === null ? <span className="text-neutral-600">—</span> : `${e.durationMs}ms`}
                </td>
              </tr>
            ))}
            {entries.length === 0 && loading ? (
              <AuditSkeletonRows />
            ) : entries.length === 0 && error ? (
              <tr>
                <td colSpan={6} className="nx-table-empty">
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
                <td colSpan={6} className="nx-table-empty">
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
