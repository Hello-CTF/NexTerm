import { Fragment, useCallback, useEffect, useRef, useState } from "react";
import { assetApi, type Asset } from "../../ipc/commands";
import type { CommandEntryDto } from "../../ipc/types";
import { WEB } from "../../ipc/env";
import { useAuth } from "../auth/store";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { IconRefresh, IconTerminal } from "../../ui/icons";
import { t } from "../../i18n";
import { useNow } from "../sharing/previewTime";
import { AuditDetails, ExpandToggle, ResultBadge, rowToggle, shortId, useAuditCompact } from "./auditRowParts";
import { auditTime, formatDuration } from "./auditTime";

interface CommandEntry {
  id: number;
  sessionId: string;
  tabId: string;
  assetId: string;
  userId: string | null;
  command: string;
  source: string;
  exitCode: number | null;
  startedAt: number;
  finishedAt: number;
}

const PAGE_SIZE = 100;
const SKELETON_ROWS = 8;

const SOURCE_LABELS: Record<string, string> = {
  terminal: t("Terminal"),
  exec: t("Run"),
};

function toEntry(r: CommandEntryDto): CommandEntry {
  return {
    id: r.id,
    sessionId: r.sessionId,
    tabId: r.tabId,
    assetId: r.assetId,
    userId: r.userId,
    command: r.command,
    source: r.source,
    exitCode: r.exitCode,
    startedAt: r.startedAt,
    finishedAt: r.finishedAt,
  };
}

function mergeEntries(prev: CommandEntry[], rows: CommandEntryDto[]): CommandEntry[] {
  if (prev.length === 0) return rows.map(toEntry);
  const seen = new Set(prev.map((e) => e.id));
  const added: CommandEntry[] = [];
  for (const r of rows) {
    if (seen.has(r.id)) continue;
    seen.add(r.id);
    added.push(toEntry(r));
  }
  return [...prev, ...added];
}

function CommandSkeletonRows() {
  return (
    <>
      {Array.from({ length: SKELETON_ROWS }, (_, i) => (
        <tr key={i} aria-hidden="true">
          <td>
            <span className="nx-skeleton w-4/5" />
          </td>
          <td>
            <span className="nx-skeleton w-3/5" />
          </td>
          <td>
            <span className="nx-skeleton w-3/4" />
          </td>
          <td>
            <span className="nx-skeleton w-3/4" />
          </td>
          <td>
            <span className="nx-skeleton w-full" />
          </td>
          <td>
            <span className="nx-skeleton nx-skeleton-chip w-2/5" />
          </td>
          <td>
            <span className="nx-skeleton ml-auto w-1/3" />
          </td>
        </tr>
      ))}
    </>
  );
}

const COLUMNS = 7;
// Time, device, user, session, source and result take 56em of the 11px header font (about 620px); the command column keeps about 22em.
const TABLE_MIN_WIDTH = 880;

function durationOf(e: CommandEntry): number | null {
  return e.finishedAt > 0 && e.startedAt > 0 && e.finishedAt >= e.startedAt ? e.finishedAt - e.startedAt : null;
}

// Command audit track: structured records of commands executed in sessions (device/user/session/exit code);
// data comes from OSC 133 shell integration observation; plain output and other sources are not included.
export function CommandLogView({ onShowAudit, onShowTimeline }: { onShowAudit: () => void; onShowTimeline?: () => void }) {
  const [bodyRef, compact] = useAuditCompact(TABLE_MIN_WIDTH);
  const now = useNow(60_000);
  const [expanded, setExpanded] = useState<ReadonlySet<number>>(() => new Set());
  // In server multi-user mode, non-superadmins can only read their own command records (server-enforced), so the user filter entry is not offered.
  const account = useAuth((s) => s.user);
  const userFilterLocked = WEB && account !== null && account.role !== "superadmin";
  const [entries, setEntries] = useState<CommandEntry[]>([]);
  const [assets, setAssets] = useState<Asset[] | null>(null);
  const [assetId, setAssetId] = useState("");
  const [userId, setUserId] = useState("");
  const [sessionId, setSessionId] = useState("");
  const [total, setTotal] = useState<number | null>(null);
  const [loading, setLoading] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [moreError, setMoreError] = useState<string | null>(null);
  const [lastPageFull, setLastPageFull] = useState(false);
  const loadSeq = useRef(0);
  const fetchedRef = useRef(0);

  useEffect(() => {
    let cancelled = false;
    assetApi
      .list()
      .then((rows) => {
        if (!cancelled) setAssets(rows.filter((a) => a.deletedAt === null));
      })
      .catch(() => {
        if (!cancelled) setAssets(null);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const queryArgs = useCallback(
    (device: string, user: string, session: string): Record<string, unknown> => ({
      assetId: device || undefined,
      userId: userFilterLocked ? undefined : user || undefined,
      sessionId: session || undefined,
    }),
    [userFilterLocked],
  );

  const loadFirstPage = useCallback(
    async (device: string, user: string, session: string) => {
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
          const count = await assetApi.commandCount(queryArgs(device, user, session));
          if (seq === loadSeq.current) setTotal(count.total);
        } catch {
          if (seq === loadSeq.current) setTotal(null);
        }
      })();
      try {
        const rows = await assetApi.commandQuery({ ...queryArgs(device, user, session), limit: PAGE_SIZE, offset: 0 });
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
    },
    [queryArgs],
  );

  useEffect(() => {
    void loadFirstPage(assetId, userId, sessionId);
  }, [assetId, userId, sessionId, loadFirstPage]);

  const knownTotal = total !== null ? total : lastPageFull ? null : entries.length;
  const hasMore = lastPageFull && (knownTotal === null || entries.length < knownTotal);

  const loadMore = async () => {
    if (loading || loadingMore || !hasMore) return;
    const seq = loadSeq.current;
    const offset = fetchedRef.current;
    setLoadingMore(true);
    setMoreError(null);
    try {
      const rows = await assetApi.commandQuery({ ...queryArgs(assetId, userId, sessionId), limit: PAGE_SIZE, offset });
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

  const assetName = (id: string) => assets?.find((a) => a.id === id)?.name ?? id;
  // The signed-in account's own records read as its name; other users keep a short id with the full one in the title.
  const userLabel = (id: string | null): string | null =>
    id === null ? null : account && id === account.id ? `${account.display_name || account.username} ${t("(you)")}` : shortId(id);
  const toggle = (id: number) =>
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  const details = (e: CommandEntry) => {
    const duration = durationOf(e);
    const host = assetName(e.assetId);
    return (
      <AuditDetails
        record={e}
        fields={[
          { label: t("Time"), value: auditTime(e.finishedAt, now).title },
          { label: t("Command"), value: e.command, mono: true },
          { label: t("Device"), value: host === e.assetId ? e.assetId : `${host} (${e.assetId})` },
          ...(e.userId ? [{ label: t("User ID"), value: e.userId, mono: true }] : []),
          { label: t("Session ID"), value: e.sessionId, mono: true },
          { label: t("Source"), value: SOURCE_LABELS[e.source] ?? e.source },
          ...(e.exitCode !== null ? [{ label: t("Exit code"), value: String(e.exitCode), mono: true }] : []),
          ...(duration !== null ? [{ label: t("Duration"), value: formatDuration(duration), mono: true }] : []),
        ]}
      />
    );
  };

  return (
    <div className="nx-pane">
      <div className="nx-toolbar flex-wrap">
        <IconTerminal size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{t("Command log")}</span>
        <div className="nx-segment">
          <button className="nx-segment-item" onClick={onShowAudit}>
            {t("Audit")}
          </button>
          <button className="nx-segment-item is-active" disabled>
            {t("Commands")}
          </button>
          {onShowTimeline && (
            <button className="nx-segment-item" onClick={onShowTimeline}>
              {t("Timeline")}
            </button>
          )}
        </div>
        <span className="nx-hint">
          {error && entries.length === 0
            ? t("Failed to load command records")
            : knownTotal !== null
              ? t("{knownTotal} in total", { knownTotal })
              : t("Loaded {length}", { length: entries.length })}
        </span>
        {error && entries.length > 0 && (
          <span className="nx-hint text-red-300">{t("Refresh failed: {error}", { error })}</span>
        )}
        <div className="nx-spacer" />
        <Select
          className="w-[140px] shrink-0"
          ariaLabel={t("Filter by device")}
          value={assetId}
          onChange={setAssetId}
          options={[{ value: "", label: t("All devices") }, ...(assets ?? []).map((a) => ({ value: a.id, label: a.name }))]}
        />
        {!userFilterLocked && (
          <input
            className="nx-input shrink-0"
            style={{ width: 120 }}
            aria-label={t("Filter by user")}
            placeholder={t("User ID")}
            value={userId}
            onChange={(e) => setUserId(e.target.value.trim())}
          />
        )}
        <input
          className="nx-input shrink-0"
          style={{ width: 140 }}
          aria-label={t("Filter by session")}
          placeholder={t("Session ID")}
          value={sessionId}
          onChange={(e) => setSessionId(e.target.value.trim())}
        />
        <button
          className="nx-btn nx-btn-ghost"
          onClick={() => void loadFirstPage(assetId, userId, sessionId)}
          disabled={loading}
        >
          <IconRefresh size={13} className={loading ? "animate-spin" : ""} />
          {t("Refresh")}
        </button>
      </div>

      <div ref={bodyRef} className="min-h-0 flex-1 overflow-auto">
        {compact ? (
        <ul className="m-0 flex list-none flex-col p-0" aria-label={t("Command log")} data-testid="command-cards">
          {entries.map((e) => {
            const time = auditTime(e.finishedAt, now);
            const user = userLabel(e.userId);
            const open = expanded.has(e.id);
            return (
              <li key={e.id} className="nx-audit-card flex flex-col gap-1 border-b border-neutral-800/60 px-3 py-2.5" onClick={rowToggle(() => toggle(e.id))}>
                <div className="flex items-center gap-x-2">
                  <ExpandToggle expanded={open} onToggle={() => toggle(e.id)} />
                  <span className={`nx-badge ${e.source === "exec" ? "nx-badge-green" : "nx-badge-blue"}`}>
                    {SOURCE_LABELS[e.source] ?? e.source}
                  </span>
                  <span className="min-w-0 flex-1 truncate text-[12.5px] font-medium text-neutral-200" title={assetName(e.assetId)}>
                    {assetName(e.assetId)}
                  </span>
                  <span className="shrink-0 text-[12px]">
                    <ResultBadge exitCode={e.exitCode} durationMs={durationOf(e)} />
                  </span>
                </div>
                <div className="nx-mono line-clamp-2 break-all text-[11.5px] text-neutral-300" title={e.command}>
                  {e.command}
                </div>
                <div className="truncate text-[11px] text-neutral-500" title={time.title}>
                  {time.text} · <span title={e.sessionId}>{shortId(e.sessionId)}</span>
                  {user && e.userId ? (
                    <>
                      {" · "}
                      <span title={e.userId}>{user}</span>
                    </>
                  ) : null}
                </div>
                {open && details(e)}
              </li>
            );
          })}
          {entries.length === 0 && loading && <li className="nx-hint px-3 py-4 text-center">{t("Loading…")}</li>}
          {entries.length === 0 && !loading && error && (
            <li className="flex flex-wrap items-center justify-center gap-2 px-3 py-4 text-center text-[12px]">
              <span className="min-w-0 break-words text-red-300">{t("Could not load command records: {error}", { error })}</span>
              <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => void loadFirstPage(assetId, userId, sessionId)} disabled={loading}>
                <IconRefresh size={12} />
                {t("Retry")}
              </button>
            </li>
          )}
          {entries.length === 0 && !loading && !error && (
            <li className="nx-hint px-3 py-4 text-center">{t("No records yet. Only commands run in shells with OSC 133 integration enabled are recorded.")}</li>
          )}
        </ul>
        ) : (
        <table className="nx-table nx-table-fixed">
          <thead>
            <tr>
              <th style={{ width: "17em" }}>{t("Time")}</th>
              <th style={{ width: "9em" }}>{t("Device")}</th>
              <th style={{ width: "8em" }}>{t("User")}</th>
              <th style={{ width: "7em" }}>{t("Sessions")}</th>
              <th>{t("Commands")}</th>
              <th style={{ width: "6em" }}>{t("Source")}</th>
              <th style={{ width: "9em" }} className="nx-right">
                {t("Result")}
              </th>
            </tr>
          </thead>
          <tbody>
            {entries.map((e) => {
              const time = auditTime(e.finishedAt, now);
              const user = userLabel(e.userId);
              const open = expanded.has(e.id);
              return (
                <Fragment key={e.id}>
                  <tr className={`nx-audit-row ${open ? "is-expanded" : ""}`} onClick={rowToggle(() => toggle(e.id))}>
                    <td className="truncate whitespace-nowrap" title={time.title}>
                      <ExpandToggle expanded={open} onToggle={() => toggle(e.id)} />
                      {time.text}
                    </td>
                    <td className="truncate" title={assetName(e.assetId)}>
                      {assetName(e.assetId)}
                    </td>
                    <td className="truncate" title={e.userId ?? ""}>
                      {user ?? <span className="text-neutral-600">—</span>}
                    </td>
                    <td className="nx-mono truncate" title={e.sessionId}>
                      {shortId(e.sessionId)}
                    </td>
                    <td className="nx-mono truncate" title={e.command}>
                      {e.command}
                    </td>
                    <td>
                      <span className={`nx-badge ${e.source === "exec" ? "nx-badge-green" : "nx-badge-blue"}`}>
                        {SOURCE_LABELS[e.source] ?? e.source}
                      </span>
                    </td>
                    <td className="nx-right">
                      <ResultBadge exitCode={e.exitCode} durationMs={durationOf(e)} />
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
              <CommandSkeletonRows />
            ) : entries.length === 0 && error ? (
              <tr>
                <td colSpan={COLUMNS} className="nx-table-empty">
                  <span className="text-red-300">{t("Could not load command records: {error}", { error })}</span>
                  <button
                    className="nx-btn nx-btn-ghost nx-btn-sm ml-2"
                    onClick={() => void loadFirstPage(assetId, userId, sessionId)}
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
                  {t("No records yet. Only commands run in shells with OSC 133 integration enabled are recorded.")}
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
        <span>
          {t("Only sessions with OSC 133 shell integration are recorded (injected locally or supported remotely). Command text comes from the screen line and may include the prompt; plain output and other sources are not recorded.")}
        </span>
      </div>
    </div>
  );
}
