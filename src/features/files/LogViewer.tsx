import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useVirtualizer } from "@tanstack/react-virtual";
import { assetApi, fsApi, toAppError } from "../../ipc/commands";
import { describeError } from "../../ui/errorText";
import { useUi } from "../../app/store";
import "../../ui/skeleton.css";
import { Select } from "../../ui/Select";
import { copyText } from "../../ui/clipboard";
import { fileVisual } from "./fileTypes";
import { bytesFromBase64 } from "./fileCodec";
import {
  IconAlert,
  IconChevronLeft,
  IconChevronRight,
  IconClose,
  IconEye,
  IconRefresh,
  IconSearch,
} from "../../ui/icons";
import { formatNumber, t } from "../../i18n";
import { formatBytes } from "../../ui/format";

const CHUNK_SIZE = 256 * 1024;

const NARROW_QUERY = "(max-width: 560px)";

function matchesNarrow(): boolean {
  return typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia(NARROW_QUERY).matches;
}

const LOG_ENCODINGS = ["utf-8", "gbk", "gb18030", "big5", "latin1"];

const LOG_ENCODING_LABEL: Record<string, string> = {
  "utf-8": "UTF-8",
  gbk: "GBK",
  gb18030: "GB18030",
  big5: "Big5",
  latin1: "Latin1",
};

interface LogChunk {
  offset: number;
  size: number;
  bytes: number;
  truncated: boolean;
  text: string;
}

export interface LogViewerProps {
  sessionId: string;
  path: string;
  onClose?: () => void;
}

function highlight(line: string, query: string): ReactNode {
  const q = query.trim().toLowerCase();
  if (!q) return line;
  const parts: ReactNode[] = [];
  const lower = line.toLowerCase();
  let pos = 0;
  let key = 0;
  for (;;) {
    const hit = lower.indexOf(q, pos);
    if (hit < 0) {
      parts.push(line.slice(pos));
      break;
    }
    if (hit > pos) parts.push(line.slice(pos, hit));
    parts.push(
      <mark key={key++} className="rounded-[2px] bg-amber-300/40 px-0 text-inherit">
        {line.slice(hit, hit + q.length)}
      </mark>,
    );
    pos = hit + q.length;
  }
  return parts;
}


// chunkText describes the chunk on screen; each combination of cut lines is its own sentence.
function chunkText(page: number, pages: number, size: string, firstCut: boolean, lastCut: boolean): string {
  if (firstCut && lastCut) return t("Chunk {page} / {pages} ({size} per page; line numbers are positions within the chunk, first line may be incomplete, last line continues on the next page)", { page, pages, size });
  if (firstCut) return t("Chunk {page} / {pages} ({size} per page; line numbers are positions within the chunk, first line may be incomplete)", { page, pages, size });
  if (lastCut) return t("Chunk {page} / {pages} ({size} per page; line numbers are positions within the chunk, last line continues on the next page)", { page, pages, size });
  return t("Chunk {page} / {pages} ({size} per page; line numbers are positions within the chunk)", { page, pages, size });
}
export function LogViewer({ sessionId, path, onClose }: LogViewerProps) {
  const [chunk, setChunk] = useState<LogChunk | null>(null);
  const [offset, setOffset] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<{ message: string; unsupported: boolean } | null>(null);
  const [query, setQuery] = useState("");
  const [pageDraft, setPageDraft] = useState("");
  const [enc, setEnc] = useState("utf-8");
  const encRef = useRef(enc);
  encRef.current = enc;
  const encTouchedRef = useRef(false);
  const offsetRef = useRef(offset);
  offsetRef.current = offset;
  const requestGenerationRef = useRef(0);
  // Narrow screens wrap long lines by default and move paging to a bottom row so nothing overflows.
  const [narrow, setNarrow] = useState(matchesNarrow);
  const [wrap, setWrap] = useState(matchesNarrow);
  const [notice, setNotice] = useState<string | null>(null);
  const scrollToEndRef = useRef(false);
  const assetId = useUi((s) => s.sessions.find((x) => x.id === sessionId)?.assetId ?? null);

  const load = useCallback(
    async (requested: number) => {
      const generation = ++requestGenerationRef.current;
      const requestedOffset = requested;
      const encoding = encRef.current;
      setLoading(true);
      setError(null);
      try {
        let res = await fsApi.readRange(sessionId, path, requestedOffset, CHUNK_SIZE);
        if (generation !== requestGenerationRef.current) return;
        if (res.size > 0 && res.offset >= res.size) {
          const last = Math.max(0, Math.floor((res.size - 1) / CHUNK_SIZE) * CHUNK_SIZE);
          res = await fsApi.readRange(sessionId, path, last, CHUNK_SIZE);
          if (generation !== requestGenerationRef.current) return;
        }
        const bytes = bytesFromBase64(res.contentBase64);
        setChunk({
          offset: res.offset,
          size: res.size,
          bytes: bytes.length,
          truncated: res.truncated,
          text: new TextDecoder(encoding).decode(bytes),
        });
        setOffset(res.offset);
      } catch (e) {
        if (generation !== requestGenerationRef.current) return;
        const app = toAppError(e);
        setChunk(null);
        setError({ message: app.message, unsupported: app.code === "unsupported" });
      } finally {
        if (generation === requestGenerationRef.current) setLoading(false);
      }
    },
    [sessionId, path],
  );

  useEffect(() => {
    void load(0);
    return () => {
      requestGenerationRef.current += 1;
    };
  }, [load]);

  useEffect(() => {
    if (!assetId) return;
    let cancelled = false;
    void assetApi
      .list()
      .then((assets) => {
        if (cancelled) return;
        const raw = assets.find((a) => a.id === assetId)?.options?.encoding;
        if (typeof raw !== "string") return;
        const value = raw.trim().toLowerCase();
        const normalized = value === "utf8" ? "utf-8" : value === "iso-8859-1" ? "latin1" : value;
        if (!LOG_ENCODINGS.includes(normalized) || encTouchedRef.current) return;
        encRef.current = normalized;
        setEnc(normalized);
        void load(offsetRef.current);
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [assetId, load]);

  useEffect(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
    const mql = window.matchMedia(NARROW_QUERY);
    const onChange = () => setNarrow(mql.matches);
    mql.addEventListener?.("change", onChange);
    return () => mql.removeEventListener?.("change", onChange);
  }, []);

  const pages = chunk ? Math.max(1, Math.ceil(chunk.size / CHUNK_SIZE)) : 1;
  const page = Math.floor(offset / CHUNK_SIZE) + 1;

  useEffect(() => {
    setPageDraft(String(page));
  }, [page]);

  const gotoPage = (next: number) => {
    const clamped = Math.min(pages, Math.max(1, next));
    void load((clamped - 1) * CHUNK_SIZE);
  };

  const changeEncoding = (next: string) => {
    encTouchedRef.current = true;
    encRef.current = next;
    setEnc(next);
    void load(offsetRef.current);
  };

  const lines = useMemo(() => chunk?.text.split("\n") ?? [], [chunk]);
  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return null;
    return lines
      .map((text, index) => ({ text, index }))
      .filter(({ text }) => text.toLowerCase().includes(q));
  }, [lines, query]);
  const rowItems = useMemo(() => filtered ?? lines.map((text, index) => ({ text, index })), [filtered, lines]);
  const scrollRef = useRef<HTMLDivElement>(null);
  const virtualizer = useVirtualizer({
    count: rowItems.length,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => 18.6,
    overscan: 20,
  });
  useEffect(() => {
    if (!scrollToEndRef.current || !chunk || loading) return;
    scrollToEndRef.current = false;
    if (rowItems.length > 0) virtualizer.scrollToIndex(rowItems.length - 1, { align: "end" });
  }, [chunk, loading, rowItems.length, virtualizer]);

  const jumpToLatest = () => {
    if (page < pages) {
      scrollToEndRef.current = true;
      gotoPage(pages);
    } else if (rowItems.length > 0) {
      virtualizer.scrollToIndex(rowItems.length - 1, { align: "end" });
    }
  };

  const copyVisible = async () => {
    if (rowItems.length === 0) return;
    try {
      await copyText(rowItems.map((r) => r.text).join("\n"));
      setNotice(t("Copied {length} log lines", { length: rowItems.length }));
    } catch (e) {
      setNotice(t("Copy failed: {value}", { value: describeError(toAppError(e).message) }));
    }
  };

  const virtualItems = virtualizer.getVirtualItems();
  const windowTop = virtualItems.length > 0 ? virtualItems[0].start : 0;
  const lastItem = virtualItems[virtualItems.length - 1];
  const windowBottom = Math.max(0, virtualizer.getTotalSize() - (lastItem ? lastItem.start + lastItem.size : 0));

  const { Icon, tone } = fileVisual(path, "file");

  const pagerBar = (
    <div
      className={
        narrow
          ? "flex shrink-0 items-center justify-center gap-1 border-t border-neutral-800/60 px-2 py-1 [padding-bottom:calc(0.25rem+var(--nx-safe-bottom,0px))]"
          : "flex shrink-0 items-center gap-0.5"
      }
      role="group"
      aria-label={t("Paged")}
      data-testid="log-pager"
    >
      <button
        className="nx-btn nx-btn-ghost nx-btn-sm"
        disabled={loading || page <= 1}
        onClick={() => gotoPage(1)}
        title={t("First page")}
      >
        {t("First")}
      </button>
      <button
        className="nx-icon-btn"
        disabled={loading || page <= 1}
        onClick={() => gotoPage(page - 1)}
        title={t("Previous page")}
        aria-label={t("Previous page")}
      >
        <IconChevronLeft size={13} />
      </button>
      <form
        className="flex items-center gap-1"
        onSubmit={(e) => {
          e.preventDefault();
          const next = Number.parseInt(pageDraft, 10);
          if (Number.isFinite(next)) gotoPage(next);
          else setPageDraft(String(page));
        }}
      >
        <input
          className="nx-input nx-input-sm w-14 text-center font-mono"
          value={pageDraft}
          inputMode="numeric"
          aria-label={t("Page number")}
          title={t("Enter a page number and press Enter to jump")}
          onChange={(e) => setPageDraft(e.target.value)}
          onFocus={(e) => e.currentTarget.select()}
        />
      </form>
      <span className="shrink-0 text-[11px] text-neutral-500">{t("/ {pages} pages", { pages })}</span>
      <button
        className="nx-icon-btn"
        disabled={loading || page >= pages}
        onClick={() => gotoPage(page + 1)}
        title={t("Next page")}
        aria-label={t("Next page")}
      >
        <IconChevronRight size={13} />
      </button>
      <button
        className="nx-btn nx-btn-ghost nx-btn-sm"
        disabled={loading || page >= pages}
        onClick={() => gotoPage(pages)}
        title={t("Last page (end of log)")}
      >
        {t("Last page")}
      </button>
    </div>
  );

  return (
    <div className="nx-pane bg-term">
      <div className="nx-toolbar">
        <Icon size={14} className={`shrink-0 ${tone}`} />
        <span className="nx-toolbar-title truncate font-mono">{path}</span>
        <span className="nx-badge nx-badge-amber shrink-0" title={t("Read-only view; the remote file is not modified")}>
          <span className="nx-dot" />
          {t("Read-only log")}
        </span>
        <div className="nx-spacer" />
        <button
          className="nx-icon-btn"
          title={t("Reload the current chunk (the log file may have grown)")}
          disabled={loading}
          onClick={() => void load(offset)}
        >
          <IconRefresh size={13} />
        </button>
        {!narrow && pagerBar}
        {onClose && (
          <button className="nx-icon-btn" onClick={onClose} title={t("Close log viewer")}>
            <IconClose size={14} />
          </button>
        )}
      </div>

      <div
        className="flex shrink-0 flex-wrap items-center gap-1.5 border-b border-neutral-800/60 px-2.5 py-1"
        data-testid="log-subbar"
      >
        <Select
          className="w-auto shrink-0"
          triggerClassName="nx-btn nx-btn-ghost nx-btn-sm font-mono"
          ariaLabel={t("Log encoding")}
          title={t("Log encoding: {value} (follows the asset's terminal encoding by default)", { value: LOG_ENCODING_LABEL[enc] })}
          value={enc}
          options={LOG_ENCODINGS.map((k) => ({ value: k, label: LOG_ENCODING_LABEL[k] }))}
          onChange={changeEncoding}
        />
        <div className="nx-field min-w-[8rem] max-w-none flex-1 basis-40 sm:flex-none sm:basis-auto sm:w-44">
          <span className="nx-field-icon">
            <IconSearch size={12} />
          </span>
          <input
            className="nx-input nx-input-sm font-mono"
            value={query}
            spellCheck={false}
            placeholder={t("Filter current chunk…")}
            title={t("Filter lines within the loaded chunks; the filter still applies after paging")}
            onChange={(e) => setQuery(e.target.value)}
          />
        </div>
        {filtered && (
          <span className="shrink-0 text-[11px] text-neutral-500" role="status">
            {t("{length} matching lines", { length: filtered.length })}
          </span>
        )}
        <label className="flex shrink-0 cursor-pointer items-center gap-1 text-[12px] text-neutral-300 pointer-coarse:min-h-11">
          <input type="checkbox" checked={wrap} onChange={(e) => setWrap(e.target.checked)} />
          {t("Word wrap")}
        </label>
        <button
          className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
          disabled={loading || rowItems.length === 0}
          onClick={() => void copyVisible()}
          title={t("Copy the log lines shown in the current chunk")}
        >
          {t("Copy logs")}
        </button>
        <button
          className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
          disabled={loading || !chunk}
          onClick={jumpToLatest}
          title={t("Jump to the end of the log (last line of the last page)")}
        >
          {t("Jump to latest")}
        </button>
        {notice && (
          <span className="shrink-0 text-[11px] text-neutral-500" role="status">
            {notice}
          </span>
        )}
      </div>

      {error ? (
        <div className="m-3 flex items-start gap-2 nx-alert nx-alert-danger">
          <IconAlert size={14} className="mt-0.5 shrink-0" />
          <div className="min-w-0 flex-1">
            {error.unsupported ? (
              <div className="break-words">
                {t("The current connection does not support remote log viewing. Use the built-in editor or download the file to view it locally")}
              </div>
            ) : (
              <>
                <div className="break-words">{describeError(error.message)}</div>
                <button className="nx-link mt-1 text-[11px]" onClick={() => void load(offset)}>
                  {t("Retry")}
                </button>
              </>
            )}
          </div>
        </div>
      ) : loading && !chunk ? (
        <div role="status" aria-label={t("Loading")} className="p-3">
          {Array.from({ length: 10 }, (_, i) => (
            <div key={i} className="nx-skeleton-row" aria-hidden="true">
              <span className="nx-skeleton nx-skeleton-icon" />
              <span className="nx-skeleton min-w-0 flex-1" />
            </div>
          ))}
          <span className="nx-sr-only">{t("Loading…")}</span>
        </div>
      ) : chunk && chunk.size === 0 ? (
        <div className="nx-empty">{t("This file is empty")}</div>
      ) : chunk ? (
        <div
          role="log"
          aria-label={t("Log content {path}", { path })}
          ref={scrollRef}
          data-wrap={wrap ? "true" : "false"}
          className="min-h-0 flex-1 overflow-auto overscroll-contain px-1 py-1 font-mono text-[12px] leading-[1.55]"
        >
          {/* Keep virtual padding inside the viewport so it cannot enlarge the flex item. */}
          <div style={{ paddingTop: windowTop, paddingBottom: windowBottom }}>
            {virtualItems.map((vi) => {
              const { text, index } = rowItems[vi.index];
              return (
                <div
                  key={vi.key}
                  data-index={vi.index}
                  ref={wrap ? virtualizer.measureElement : undefined}
                  className="flex gap-3 rounded px-2 hover:bg-neutral-800/30 max-[560px]:gap-2"
                >
                  <span className="w-12 shrink-0 max-[560px]:w-9 select-none text-right text-neutral-500">
                    {index + 1}
                  </span>
                  <span className={wrap ? "min-w-0 whitespace-pre-wrap break-all" : "whitespace-pre"}>{highlight(text, query)}</span>
                </div>
              );
            })}
            {filtered && filtered.length === 0 && (
              <div className="nx-hint px-2 py-4 text-center">{t("No lines match in the current chunk")}</div>
            )}
          </div>
        </div>
      ) : null}

      {chunk && !error && (
        <div className="flex min-h-[24px] shrink-0 flex-wrap items-center gap-x-2 gap-y-0.5 border-t border-neutral-800/60 px-3 text-[10.5px] text-neutral-500">
          <IconEye size={11} />
          <span>{t("Read-only; the remote file is not modified")}</span>
          <span className="text-neutral-700">|</span>
          <span>
            {t("Bytes {toLocaleString}–{toLocaleString2} /{value}{value2}", { toLocaleString: formatNumber(chunk.offset), toLocaleString2: formatNumber(chunk.offset + Math.max(chunk.bytes - 1, 0)), value: " ", value2: formatBytes(chunk.size) })}
          </span>
          <span className="text-neutral-700">|</span>
          <span>
            {chunkText(page, pages, formatBytes(CHUNK_SIZE), chunk.offset > 0, chunk.truncated)}</span>
          <div className="nx-spacer" />
          <span className="max-[560px]:hidden">{t("Search filters only the chunks loaded so far")}</span>
        </div>
      )}
      {narrow && pagerBar}
    </div>
  );
}
