import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties, type MouseEvent as ReactMouseEvent } from "react";
import {
  assetApi,
  transcriptApi,
  type TranscriptChunk,
  type TranscriptMatch,
  type TranscriptSearchResult,
  type TranscriptSummary,
} from "../../ipc/commands";
import { useUi } from "../../app/store";
import { startPolling } from "../../app/usePolling";
import { ask, finishSave, pickSavePath } from "../../ui/dialogs";
import { copyText } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import {
  IconAlert,
  IconArchive,
  IconArrowLeft,
  IconClock,
  IconCopy,
  IconGlobe,
  IconHistory,
  IconRefresh,
  IconSearch,
  IconStar,
  IconTrash,
} from "../../ui/icons";
import {
  createTranscriptDecoder,
  formatTranscriptDuration,
  stripAnsi,
  type TranscriptDecoder,
} from "./transcriptText";
import { TranscriptReplayView } from "./TranscriptReplayView";
import { TranscriptArchiveDialog } from "./TranscriptArchiveDialog";
import { TranscriptShareMenu } from "../sharing/TranscriptShareMenu";
import { exportFileName, viewerTimeZone } from "./transcriptExport";
import { ResizeHandle } from "../../ui/ResizeHandle";
import { usePaneWidth } from "../../ui/usePaneWidth";
import { ContextMenu, type ContextMenuState } from "../../ui/ContextMenu";
import { useTranscriptFocus } from "./transcriptFocus";
import { t } from "../../i18n";
import { isImeEnter } from "../../ui/imeEnter";
import { withNote } from "../../ui/listText";
import { formatBytes, formatTime } from "../../ui/format";
import { tabListKeys } from "../../ui/rovingKeys";

const POLL_MS = 5000;
const TRANSCRIPT_LIST_WIDTH = { min: 200, max: 520, default: 300 };
const PAGE_BYTES = 512 * 1024;
const TERMINAL_ASSET_KINDS = new Set(["ssh", "local", "docker", "winrm", "telnet"]);

interface LoadedChunk {
  seq: number;
  ts: number;
  tabId: string;
  text: string;
}

interface HostOption {
  assetId: string;
  name: string;
  kind: string;
  deleted: boolean;
}

function hostLabel(host: HostOption): string {
  return host.deleted ? withNote(host.name, t("deleted")) : host.name;
}

function badgeClass(summary: TranscriptSummary): string {
  if (summary.active) return "nx-badge nx-badge-green";
  if (summary.endedAt === null) return "nx-badge nx-badge-amber";
  return "nx-badge nx-badge-blue";
}

function badgeText(summary: TranscriptSummary): string {
  if (summary.active) return t("In progress");
  if (summary.endedAt === null) return t("Ended abnormally");
  return t("Ended");
}

function normalizeRead(result: {
  chunks: TranscriptChunk[];
  nextSeq: number;
  done: boolean;
  totalBytes: number;
} | null): { chunks: TranscriptChunk[]; nextSeq: number; done: boolean; totalBytes: number } {
  if (!result || !Array.isArray(result.chunks)) {
    return { chunks: [], nextSeq: 0, done: true, totalBytes: 0 };
  }
  return result;
}

export function TranscriptHistoryPanel({
  visible = true,
  assetId: sourceAssetId,
  fixedHost = false,
}: {
  visible?: boolean;
  workspaceId?: string;
  assetId?: string;
  // Scoped to one host (a host workspace tab): no host selector is shown.
  fixedHost?: boolean;
}) {
  const pushToast = useUi((s) => s.pushToast);
  const [hosts, setHosts] = useState<HostOption[] | null>(null);
  const [hostsError, setHostsError] = useState<string | null>(null);
  const [assetId, setAssetId] = useState<string | null>(sourceAssetId ?? null);
  const appliedSourceAssetIdRef = useRef(sourceAssetId);
  const [sessions, setSessions] = useState<TranscriptSummary[] | null>(null);
  const [sessionsError, setSessionsError] = useState<string | null>(null);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [chunks, setChunks] = useState<LoadedChunk[]>([]);
  const [nextSeq, setNextSeq] = useState(0);
  const [done, setDone] = useState(true);
  const [readerLoading, setReaderLoading] = useState(false);
  const [readerError, setReaderError] = useState<string | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [query, setQuery] = useState("");
  const [matches, setMatches] = useState<TranscriptMatch[] | null>(null);
  const [searching, setSearching] = useState(false);
  const [searchTruncated, setSearchTruncated] = useState<TranscriptSearchResult["truncatedReason"] | null>(null);
  const [searchError, setSearchError] = useState<string | null>(null);
  const [syncToggleError, setSyncToggleError] = useState<string | null>(null);
  const [exportMenu, setExportMenu] = useState<ContextMenuState | null>(null);
  const [archiveOpen, setArchiveOpen] = useState(false);
  // Lists every starred transcript of the host instead of the most recent ones.
  const [starredOnly, setStarredOnly] = useState(false);
  const [viewMode, setViewMode] = useState<"text" | "replay">("text");
  const [listWidth, setListWidth] = usePaneWidth("transcript-history-list", TRANSCRIPT_LIST_WIDTH);
  const [loadedId, setLoadedId] = useState<string | null>(null);
  // A focus request moves through "select" (wait for the session list) and "load" (wait for the text reader).
  const [pendingFocus, setPendingFocus] = useState<{
    assetId: string;
    transcriptId: string;
    ts: number;
    seq?: number;
    stage: "select" | "load";
  } | null>(null);
  const [focusTs, setFocusTs] = useState<{ transcriptId: string; ts: number } | null>(null);
  const focusRequest = useTranscriptFocus((s) => s.request);
  const focusRetriedRef = useRef(false);
  const readerRef = useRef<HTMLDivElement | null>(null);
  const decoderRef = useRef<TranscriptDecoder | null>(null);
  const hostsGenerationRef = useRef(0);
  const sessionsGenerationRef = useRef(0);
  const readerGenerationRef = useRef(0);
  const searchGenerationRef = useRef(0);

  const loadHosts = useCallback(async () => {
    const generation = ++hostsGenerationRef.current;
    try {
      const [assets, transcriptHosts] = await Promise.all([
        assetApi.list(),
        transcriptApi.hosts(),
      ]);
      if (generation !== hostsGenerationRef.current) return;
      const merged: HostOption[] = [];
      const seen = new Set<string>();
      for (const asset of assets.filter((candidate) => TERMINAL_ASSET_KINDS.has(candidate.kind))) {
        merged.push({ assetId: asset.id, name: asset.name, kind: asset.kind, deleted: false });
        seen.add(asset.id);
      }
      for (const host of Array.isArray(transcriptHosts) ? transcriptHosts : []) {
        if (seen.has(host.assetId)) continue;
        merged.push({
          assetId: host.assetId,
          name: host.assetName || host.assetId,
          kind: host.assetKind,
          deleted: host.assetDeleted,
        });
        seen.add(host.assetId);
      }
      setHosts(merged);
      setHostsError(null);
    } catch (error) {
      if (generation === hostsGenerationRef.current) setHostsError(describeError(error));
    }
  }, []);

  useEffect(() => {
    if (!fixedHost) void loadHosts();
    return () => {
      hostsGenerationRef.current += 1;
      sessionsGenerationRef.current += 1;
      readerGenerationRef.current += 1;
      searchGenerationRef.current += 1;
    };
  }, [loadHosts, fixedHost]);

  useEffect(() => {
    if (sourceAssetId === undefined || sourceAssetId === appliedSourceAssetIdRef.current) return;
    appliedSourceAssetIdRef.current = sourceAssetId;
    sessionsGenerationRef.current += 1;
    readerGenerationRef.current += 1;
    searchGenerationRef.current += 1;
    setAssetId(sourceAssetId);
    setSelectedId(null);
    setSessions(null);
  }, [sourceAssetId]);

  const loadSessions = useCallback(async () => {
    if (!assetId) return;
    const generation = ++sessionsGenerationRef.current;
    try {
      const list = await (starredOnly ? transcriptApi.list(assetId, true) : transcriptApi.list(assetId));
      if (generation !== sessionsGenerationRef.current) return;
      setSessions(Array.isArray(list) ? list : []);
      setSessionsError(null);
    } catch (error) {
      if (generation === sessionsGenerationRef.current) setSessionsError(describeError(error));
    }
  }, [assetId, starredOnly]);

  useEffect(() => {
    if (!assetId) return;
    void loadSessions();
  }, [assetId, loadSessions]);

  // The initial load above already ran; the poll only keeps the list fresh while the panel is shown and the page is visible.
  useEffect(() => {
    if (!visible || !assetId) return;
    return startPolling(() => loadSessions(), { intervalMs: POLL_MS, immediate: false });
  }, [visible, assetId, loadSessions]);

  const selected = useMemo(
    () => sessions?.find((summary) => summary.id === selectedId) ?? null,
    [sessions, selectedId],
  );

  const decodeChunks = useCallback((incoming: TranscriptChunk[], reachedDone: boolean) => {
    const decoder = decoderRef.current;
    if (!decoder) return;
    const sorted = incoming.filter((chunk) => (chunk.kind ?? 0) === 0).sort((a, b) => a.seq - b.seq);
    const decoded = sorted.map((chunk) => ({
      seq: chunk.seq,
      ts: chunk.ts,
      tabId: chunk.tabId,
      text: decoder.push(chunk.dataBase64),
    }));
    const rest = reachedDone ? decoder.flush() : "";
    setChunks((prev) => {
      const seen = new Set(prev.map((chunk) => chunk.seq));
      const merged = [...prev];
      for (const chunk of decoded) {
        if (seen.has(chunk.seq)) continue;
        seen.add(chunk.seq);
        merged.push(chunk);
      }
      merged.sort((a, b) => a.seq - b.seq);
      if (rest && merged.length > 0) {
        const last = merged[merged.length - 1];
        merged[merged.length - 1] = { ...last, text: last.text + rest };
      }
      return merged;
    });
  }, []);

  const loadReader = useCallback(
    async (id: string, afterSeq: number, generation: number) => {
      const result = normalizeRead(await transcriptApi.read(id, afterSeq, PAGE_BYTES));
      if (generation !== readerGenerationRef.current) return null;
      decodeChunks(result.chunks, result.done);
      setLoadedId(id);
      setNextSeq(result.nextSeq);
      setDone(result.done);
      return result;
    },
    [decodeChunks],
  );

  const reloadReader = useCallback(
    async (id: string) => {
      const generation = ++readerGenerationRef.current;
      searchGenerationRef.current += 1;
      decoderRef.current = createTranscriptDecoder();
      setReaderLoading(true);
      setLoadedId(null);
      setLoadingMore(false);
      setReaderError(null);
      setChunks([]);
      setNextSeq(0);
      setDone(false);
      setMatches(null);
      setSearching(false);
      setSearchError(null);
      try {
        await loadReader(id, 0, generation);
      } catch (error) {
        if (generation === readerGenerationRef.current) {
          setReaderError(describeError(error));
        }
      } finally {
        if (generation === readerGenerationRef.current) setReaderLoading(false);
      }
    },
    [loadReader],
  );

  useEffect(() => {
    searchGenerationRef.current += 1;
    setSearching(false);
    if (!selectedId) {
      readerGenerationRef.current += 1;
      decoderRef.current = null;
      setReaderLoading(false);
      setLoadingMore(false);
      setChunks([]);
      setNextSeq(0);
      setDone(true);
      setReaderError(null);
      setMatches(null);
      setSearchError(null);
      setQuery("");
    } else if (selected?.contentOmitted) {
      readerGenerationRef.current += 1;
      decoderRef.current = null;
      setReaderLoading(false);
      setLoadingMore(false);
      setReaderError(null);
      setChunks([]);
      setNextSeq(0);
      setDone(true);
      setMatches(null);
      setSearchError(null);
    } else {
      void reloadReader(selectedId);
    }
    return () => {
      readerGenerationRef.current += 1;
      searchGenerationRef.current += 1;
    };
  }, [selectedId, selected?.contentOmitted, reloadReader]);

  const loadMore = async () => {
    if (!selectedId || loadingMore || done) return;
    const generation = readerGenerationRef.current;
    const id = selectedId;
    setLoadingMore(true);
    try {
      await loadReader(id, nextSeq, generation);
    } catch (error) {
      if (generation === readerGenerationRef.current) {
        setReaderError(describeError(error));
      }
    } finally {
      if (generation === readerGenerationRef.current) setLoadingMore(false);
    }
  };

  const runSearch = async () => {
    if (!selectedId || selected?.contentOmitted) return;
    const id = selectedId;
    const trimmed = query.trim();
    const generation = ++searchGenerationRef.current;
    if (!trimmed) {
      setMatches(null);
      setSearching(false);
      setSearchError(null);
      return;
    }
    setSearching(true);
    setSearchError(null);
    setSearchTruncated(null);
    try {
      const found = await transcriptApi.search(id, trimmed);
      if (generation !== searchGenerationRef.current) return;
      setMatches(Array.isArray(found?.matches) ? found.matches : []);
      setSearchTruncated(found?.truncated ? (found.truncatedReason ?? "scan_limit") : null);
    } catch (error) {
      if (generation !== searchGenerationRef.current) return;
      setMatches(null);
      setSearchError(describeError(error));
    } finally {
      if (generation === searchGenerationRef.current) setSearching(false);
    }
  };

  const jumpToMatch = async (match: TranscriptMatch) => {
    if (!selectedId) return;
    const id = selectedId;
    const generation = readerGenerationRef.current;
    try {
      let cursor = nextSeq;
      let reachedDone = done;
      while (cursor <= match.seq && !reachedDone) {
        const result = await loadReader(id, cursor, generation);
        if (!result) return;
        cursor = result.nextSeq;
        reachedDone = result.done;
      }
      window.requestAnimationFrame(() => {
        if (generation !== readerGenerationRef.current) return;
        const target = readerRef.current?.querySelector(`[data-chunk-seq="${match.seq}"]`);
        target?.scrollIntoView({ block: "center" });
      });
    } catch (error) {
      if (generation === readerGenerationRef.current) {
        setReaderError(describeError(error));
      }
    }
  };

  const copyLoaded = async () => {
    try {
      await copyText(chunks.map((chunk) => chunk.text).join(""));
      pushToast("success", done ? t("Output copied") : t("Copied the loaded output (not everything is loaded yet)"));
    } catch (error) {
      pushToast("error", t("Copy failed: {value}", { value: describeError(error) }));
    }
  };

  const refresh = () => {
    void loadSessions();
    if (selectedId && !selected?.contentOmitted) void reloadReader(selectedId);
  };

  const removeTranscript = async (summary: TranscriptSummary) => {
    const ok = await ask(
      t("Delete the terminal records of \"{assetName}\" on {value}?\n\nThis cannot be undone.", { assetName: summary.assetName, value: formatTime(summary.startedAt) }),
      { title: t("Delete terminal record"), kind: "warning" },
    );
    if (!ok) return;
    try {
      await transcriptApi.remove(summary.id);
      pushToast("success", t("Terminal record deleted"));
      if (selectedId === summary.id) setSelectedId(null);
      await loadSessions();
    } catch (error) {
      pushToast("error", t("Delete failed: {value}", { value: describeError(error) }));
    }
  };

  const exportCast = async (summary: TranscriptSummary) => {
    if (summary.contentOmitted) return;
    const name = exportFileName(summary, "cast");
    const path = await pickSavePath(name);
    if (!path) return;
    try {
      const result = await transcriptApi.exportCast(summary.id, path);
      const where = await finishSave(path, name);
      const estimated = result.timingEstimated ? t(". Some timestamps are missing and were estimated at a fixed interval") : "";
      pushToast(where ? "success" : "info", where ? t("Exported to {where}{estimated}", { where, estimated }) : t("Save canceled"));
    } catch (error) {
      pushToast("error", t("Export failed: {value}", { value: describeError(error) }));
    }
  };

  const exportText = async (summary: TranscriptSummary, timestamps: boolean) => {
    if (summary.contentOmitted) return;
    const name = exportFileName(summary, "txt");
    const path = await pickSavePath(name);
    if (!path) return;
    try {
      const result = await transcriptApi.exportText(summary.id, path, { timestamps, ...viewerTimeZone() });
      const where = await finishSave(path, name);
      if (!where) {
        pushToast("info", t("Save canceled"));
        return;
      }
      const omitted = result.fullScreenSegments > 0
        ? t(". {count} full-screen program sessions (such as vim or top) are not in the text", { count: result.fullScreenSegments })
        : "";
      pushToast("success", t("Exported to {where}{omitted}", { where, omitted }));
    } catch (error) {
      pushToast("error", t("Export failed: {value}", { value: describeError(error) }));
    }
  };

  const openExportTextMenu = (event: ReactMouseEvent<HTMLElement>, summary: TranscriptSummary) => {
    const rect = event.currentTarget.getBoundingClientRect();
    setExportMenu({
      x: rect.left,
      y: rect.bottom,
      items: [
        { kind: "item", label: t("Plain text"), onSelect: () => void exportText(summary, false) },
        { kind: "item", label: t("Plain text with a timestamp on each line"), onSelect: () => void exportText(summary, true) },
      ],
    });
  };

  const toggleTranscriptSync = async (summary: TranscriptSummary) => {
    if (summary.syncOptIn) {
      const ok = await ask(
        t("Turn off account sync for this record?\n\nSynced copies on other devices will be deleted and the local record is kept."),
        { title: t("Turn off account sync"), kind: "warning" },
      );
      if (!ok) return;
    }
    const optIn = !summary.syncOptIn;
    try {
      await transcriptApi.syncOptIn(summary.id, optIn);
      setSyncToggleError(null);
      pushToast("success", optIn ? t("Sync turned on for this record") : t("Sync turned off for this record"));
      await loadSessions();
    } catch (error) {
      setSyncToggleError(describeError(error));
    }
  };

  const toggleStar = async (summary: TranscriptSummary) => {
    const starred = !summary.starred;
    try {
      await transcriptApi.star(summary.id, starred);
      await loadSessions();
    } catch (error) {
      pushToast("error", t("Could not update the star: {error}", { error: describeError(error) }));
    }
  };

  const switchAsset = (nextAssetId: string | null) => {
    appliedSourceAssetIdRef.current = nextAssetId ?? undefined;
    sessionsGenerationRef.current += 1;
    readerGenerationRef.current += 1;
    searchGenerationRef.current += 1;
    setAssetId(nextAssetId);
    setSelectedId(null);
    setSessions(null);
    setPendingFocus(null);
    useUi.getState().updateTab("history", { assetId: nextAssetId ?? undefined });
  };

  // Consume a focus request (search hit or command history entry) once this panel is the visible one for its host.
  useEffect(() => {
    if (!focusRequest || !visible) return;
    if (fixedHost && focusRequest.assetId !== sourceAssetId) return;
    const { nonce, assetId: targetAsset, transcriptId, ts, seq } = focusRequest;
    useTranscriptFocus.getState().clear(nonce);
    focusRetriedRef.current = false;
    setPendingFocus({ assetId: targetAsset, transcriptId, ts, seq, stage: "select" });
    setFocusTs(null);
    if (targetAsset !== assetId) {
      appliedSourceAssetIdRef.current = targetAsset;
      sessionsGenerationRef.current += 1;
      readerGenerationRef.current += 1;
      searchGenerationRef.current += 1;
      setAssetId(targetAsset);
      setSelectedId(null);
      setSessions(null);
      if (!fixedHost) useUi.getState().updateTab("history", { assetId: targetAsset });
    }
  }, [focusRequest, visible, fixedHost, sourceAssetId, assetId]);

  useEffect(() => {
    if (!pendingFocus || pendingFocus.stage !== "select") return;
    if (assetId !== pendingFocus.assetId || sessions === null) return;
    const target = sessions.find((summary) => summary.id === pendingFocus.transcriptId);
    if (!target) {
      if (!focusRetriedRef.current) {
        focusRetriedRef.current = true;
        void loadSessions();
        return;
      }
      setPendingFocus(null);
      pushToast("info", t("The terminal record was not found. It may have been deleted."));
      return;
    }
    setSelectedId(target.id);
    if (pendingFocus.seq === undefined || target.contentOmitted) {
      setViewMode(target.contentOmitted ? "text" : "replay");
      setFocusTs({ transcriptId: target.id, ts: pendingFocus.ts });
      setPendingFocus(null);
      return;
    }
    setViewMode("text");
    setPendingFocus({ ...pendingFocus, stage: "load" });
  }, [pendingFocus, assetId, sessions, loadSessions, pushToast]);

  useEffect(() => {
    if (!pendingFocus || pendingFocus.stage !== "load") return;
    if (readerError) {
      setPendingFocus(null);
      return;
    }
    if (selectedId !== pendingFocus.transcriptId || loadedId !== pendingFocus.transcriptId) return;
    if (viewMode !== "text" || pendingFocus.seq === undefined) return;
    const { seq, ts } = pendingFocus;
    setPendingFocus(null);
    void jumpToMatch({ seq, ts, preview: "" });
    // jumpToMatch reads the current render's reader state, which is what this effect was gated on.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pendingFocus, selectedId, loadedId, viewMode, readerError]);

  const hostOptions = hosts ?? [];
  const sessionList = sessions ?? [];
  // A fixed-host panel does not load the host list; its transcripts carry the host name.
  const currentHostName = hostOptions.find((host) => host.assetId === assetId)?.name
    ?? sessionList.find((summary) => summary.assetName)?.assetName
    ?? "";

  // Opens (or switches) the tools workspace history tab with this host preselected.
  const openGlobalHistory = () => {
    if (!assetId) return;
    useUi.getState().addTab({ id: "history", kind: "history", title: t("Terminal history"), assetId, closable: true });
  };

  return (
    <div className="nx-pane" data-testid="transcript-history">
      <div className="nx-toolbar nx-wrap-toolbar">
        <IconHistory size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{t("Terminal history")}</span>
        {!fixedHost && <Select
          className="w-[280px] max-w-full max-[640px]:order-9 max-[640px]:w-auto max-[640px]:basis-full"
          ariaLabel={t("Choose hosts")}
          value={assetId ?? ""}
          disabled={hostOptions.length === 0}
          placeholder={hostOptions.length === 0 ? t("No hosts available") : t("Choose a host")}
          options={hostOptions.map((host) => ({ value: host.assetId, label: hostLabel(host) }))}
          onChange={(value) => switchAsset(value || null)}
        />}
        <div className="nx-spacer" />
        <button
          className={`nx-btn nx-btn-ghost ${starredOnly ? "text-amber-300" : ""}`}
          aria-pressed={starredOnly}
          disabled={!assetId}
          title={t("Show only starred recordings. Starred recordings are never removed by automatic or manual cleanup")}
          onClick={() => {
            sessionsGenerationRef.current += 1;
            setSessions(null);
            setStarredOnly((current) => !current);
          }}
        >
          <IconStar size={13} fill={starredOnly ? "currentColor" : "none"} />
          {t("Starred only")}
        </button>
        <button
          className="nx-btn nx-btn-ghost"
          disabled={!assetId}
          onClick={refresh}
        >
          <IconRefresh size={13} />
          {t("Refresh")}
        </button>
        <button
          className="nx-btn nx-btn-ghost"
          disabled={fixedHost && !assetId}
          title={t("Package the records from a time period into a zip or tar.gz export")}
          onClick={() => setArchiveOpen(true)}
        >
          <IconArchive size={13} />
          {t("Batch export")}
        </button>
        {fixedHost && (
          <button
            className="nx-btn nx-btn-ghost"
            disabled={!assetId}
            title={t("Open the global terminal history in the tools workspace")}
            onClick={openGlobalHistory}
          >
            <IconGlobe size={13} />
            {t("All history")}
          </button>
        )}
      </div>

      {hostsError && (
        <div className="flex items-center gap-2 border-b border-red-900/50 bg-red-950/40 px-3 py-2 text-[12px] text-red-300">
          <IconAlert size={13} />
          {t("Could not read the host list: {hostsError}", { hostsError })}
          <button className="nx-btn nx-btn-ghost nx-btn-xs" onClick={() => void loadHosts()}>
            {t("Retry")}
          </button>
        </div>
      )}

      {syncToggleError && (
        <div className="flex items-center gap-2 border-b border-red-900/50 bg-red-950/40 px-3 py-2 text-[12px] text-red-300">
          <IconAlert size={13} />
          {t("Failed to change sync: {syncToggleError}", { syncToggleError })}
          <button className="nx-btn nx-btn-ghost nx-btn-xs" onClick={() => setSyncToggleError(null)}>
            {t("Close")}
          </button>
        </div>
      )}

      <div className="flex min-h-0 flex-1 flex-col md:flex-row">
        <div
          className={`flex min-h-0 flex-col border-b border-neutral-800/60 max-md:max-h-none max-md:flex-1 md:max-h-none md:w-[var(--nx-transcript-list-w)] md:shrink-0 md:border-b-0 md:border-r ${
            selectedId ? "max-h-[38%] max-md:hidden" : "max-h-[38%]"
          }`}
          style={{ "--nx-transcript-list-w": `${listWidth}px` } as CSSProperties}
        >
          <div className="min-h-0 flex-1 overflow-auto">
            <table className="nx-table nx-table-cards">
              <thead>
                <tr>
                  <th>{t("Terminal records")}</th>
                  <th style={{ width: 132 }} />
                </tr>
              </thead>
              <tbody>
                {sessionList.map((summary) => (
                  <tr
                    key={summary.id}
                    className={`cursor-pointer pointer-coarse:min-h-11 ${summary.id === selectedId ? "bg-neutral-800/60" : ""}`}
                    onClick={() => {
                      setPendingFocus(null);
                      setSelectedId(summary.id);
                    }}
                  >
                    <td>
                      <div className="text-[12.5px] font-medium text-neutral-200">
                        {formatTime(summary.startedAt)}
                        {summary.tabTitle && (
                          <span className="ml-1.5 font-normal text-neutral-400">{summary.tabTitle}</span>
                        )}
                      </div>
                      <div className="mt-0.5 text-[11px] text-neutral-500">
                        {formatTranscriptDuration(summary.startedAt, summary.endedAt)} ·{" "}
                        {formatBytes(summary.storedBytes || summary.bytes)}
                        {summary.truncated && t(" · Truncated")}
                        {summary.contentOmitted && t(" · Only record information is kept; there is no output content")}
                        {summary.assetDeleted && t(" · Host deleted")}
                      </div>
                    </td>
                    <td className="nx-right">
                      <div className="flex flex-wrap items-center justify-end gap-1.5 max-[640px]:justify-start">
                        <button
                          className={`nx-btn nx-btn-ghost nx-btn-xs ${summary.starred ? "text-amber-300" : ""}`}
                          aria-pressed={Boolean(summary.starred)}
                          title={summary.starred ? t("Unstar") : t("Star: never removed by automatic or manual cleanup")}
                          aria-label={summary.starred ? t("Unstar this recording") : t("Star this recording")}
                          onClick={(event) => {
                            event.stopPropagation();
                            void toggleStar(summary);
                          }}
                        >
                          <IconStar size={11} fill={summary.starred ? "currentColor" : "none"} />
                        </button>
                        {summary.endedAt !== null ? (
                          <button
                            className={`nx-btn nx-btn-ghost nx-btn-xs ${summary.syncOptIn ? "text-green-400" : ""}`}
                            title={
                              summary.syncOptIn
                                ? t("Account sync is on for this record. If you turn it off, synced copies on other devices will be deleted and the record on this device is kept.")
                                : t("Sync this record to other devices through your account (encrypted on the client; the server stores only ciphertext)")
                            }
                            aria-label={summary.syncOptIn ? t("Turn off sync for this record") : t("Turn on sync for this record")}
                            onClick={(event) => {
                              event.stopPropagation();
                              void toggleTranscriptSync(summary);
                            }}
                          >
                            {summary.syncOptIn ? t("Sync turned on") : t("Sync")}
                          </button>
                        ) : (
                          <button
                            className="nx-btn nx-btn-ghost nx-btn-xs"
                            disabled
                            title={
                              summary.active
                                ? t("A record in progress can have sync turned on only after it ends")
                                : t("This record has no end time, so sync cannot be turned on")
                            }
                            aria-label={t("Sync unavailable")}
                          >
                            {t("Sync")}
                          </button>
                        )}
                        <span className={badgeClass(summary)}>
                          <span className="nx-dot" />
                          {badgeText(summary)}
                        </span>
                        <button
                          className="nx-btn nx-btn-ghost nx-btn-xs"
                          title={t("Delete this record")}
                          aria-label={t("Delete this record")}
                          onClick={(event) => {
                            event.stopPropagation();
                            void removeTranscript(summary);
                          }}
                        >
                          <IconTrash size={11} />
                        </button>
                      </div>
                    </td>
                  </tr>
                ))}
                {sessionsError && (
                  <tr>
                    <td colSpan={2} className="nx-table-empty text-red-300">
                      {t("Could not read terminal history: {sessionsError}", { sessionsError })}
                    </td>
                  </tr>
                )}
                {!sessionsError && sessions !== null && sessionList.length === 0 && (
                  <tr>
                    <td colSpan={2} className="nx-table-empty">
                      {starredOnly ? t("This host has no starred recordings") : t("No terminal history for this host")}
                      <div className="mt-1.5 text-[11px] text-neutral-500">
                        {t("After you connect to this host and the terminal produces output, records are saved here automatically.")}
                      </div>
                    </td>
                  </tr>
                )}
                {!sessionsError && sessions === null && assetId && (
                  <tr>
                    <td colSpan={2} className="nx-table-empty">
                      {t("Loading…")}
                    </td>
                  </tr>
                )}
                {!sessionsError && !assetId && hosts !== null && (
                  <tr>
                    <td colSpan={2} className="nx-table-empty">
                      {hostOptions.length === 0 ? t("No hosts to view") : t("Choose a host to view terminal history")}
                      <div className="mt-1.5 text-[11px] text-neutral-500">
                        {hostOptions.length === 0
                          ? t("Add a host and connect a terminal first.")
                          : t("Choose the host to view from the list above so you do not see another host's records.")}
                      </div>
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          </div>
        </div>

        <div className="hidden md:block">
          <ResizeHandle
            side="left"
            width={listWidth}
            min={TRANSCRIPT_LIST_WIDTH.min}
            max={TRANSCRIPT_LIST_WIDTH.max}
            defaultWidth={TRANSCRIPT_LIST_WIDTH.default}
            onChange={setListWidth}
          />
        </div>

        <div
          className={`min-h-0 min-w-0 flex-1 flex-col ${selectedId ? "flex" : "flex max-md:hidden"}`}
          data-testid="transcript-detail"
        >
          <div className="flex items-center gap-2 border-b border-neutral-800/60 px-3 py-1.5 md:hidden">
            <button
              className="nx-btn nx-btn-ghost nx-btn-sm pointer-coarse:min-h-11"
              aria-label={t("Back to record list")}
              onClick={() => setSelectedId(null)}
            >
              <IconArrowLeft size={13} />
              {t("Record list")}
            </button>
            {selected && (
              <span className="min-w-0 flex-1 truncate text-right text-[11px] text-neutral-500">
                {formatTime(selected.startedAt)}
              </span>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-2 border-b border-neutral-800/60 px-3 py-2">
            {viewMode === "text" ? (
              <>
                <div className="relative min-w-[160px] flex-1">
                  <IconSearch size={12} className="pointer-events-none absolute left-2 top-1/2 -translate-y-1/2 text-neutral-500" />
                  <input
                    className="nx-input nx-input-sm w-full pl-7 pointer-coarse:min-h-11 pointer-coarse:text-[16px]"
                    placeholder={t("Search in the selected records…")}
                    aria-label={t("Search terminal records")}
                    enterKeyHint="search"
                    autoCapitalize="off"
                    autoCorrect="off"
                    spellCheck={false}
                    onFocus={(event) => event.currentTarget.scrollIntoView({ block: "nearest" })}
                    value={query}
                    disabled={!selected || selected.contentOmitted}
                    onChange={(event) => setQuery(event.target.value)}
                    onKeyDown={(event) => {
                      if (event.key === "Enter" && !isImeEnter(event)) {
                        event.preventDefault();
                        void runSearch();
                      }
                    }}
                  />
                </div>
                <button
                  className="nx-btn nx-btn-ghost nx-btn-sm pointer-coarse:min-h-11"
                  disabled={!selected || selected.contentOmitted || searching}
                  onClick={() => void runSearch()}
                >
                  {searching ? <IconRefresh size={12} className="animate-spin" /> : <IconSearch size={12} />}
                  {t("Search")}
                </button>
              </>
            ) : (
              <span className="flex-1 text-[11px] text-neutral-500">
                {t("Replay terminal output along the recorded timeline; input is disabled during replay")}
              </span>
            )}
            <button
              className="nx-btn nx-btn-ghost nx-btn-sm pointer-coarse:min-h-11"
              aria-label={t("Export asciicast")}
              disabled={!selected || selected.contentOmitted}
              title={
                selected?.contentOmitted
                  ? t("Only metadata of this record was synced and it has no output, so it cannot be exported")
                  : t("Exports terminal output only, without keyboard input; can be played with asciinema")
              }
              onClick={() => selected && void exportCast(selected)}
            >
              {t("Export asciicast")}
            </button>
            <button
              className="nx-btn nx-btn-ghost nx-btn-sm pointer-coarse:min-h-11"
              aria-label={t("Export text")}
              aria-haspopup="menu"
              disabled={!selected || selected.contentOmitted}
              title={
                selected?.contentOmitted
                  ? t("Only metadata of this record was synced and it has no output, so it cannot be exported")
                  : t("Export plain text as it appeared in the terminal: colors and control sequences removed, without keyboard input or full-screen program screens")
              }
              onClick={(event) => selected && openExportTextMenu(event, selected)}
            >
              {t("Export text")}
            </button>
            {selected && <TranscriptShareMenu summary={selected} />}
            <div className="flex overflow-hidden rounded border border-neutral-700/60" role="tablist" aria-label={t("Record view")} onKeyDown={tabListKeys}>
              {(["text", "replay"] as const).map((mode) => (
                <button
                  key={mode}
                  role="tab"
                  aria-selected={viewMode === mode}
                  tabIndex={viewMode === mode ? 0 : -1}
                  className={`px-2 py-1 text-[11px] pointer-coarse:min-h-11 pointer-coarse:px-4 ${
                    viewMode === mode
                      ? "bg-neutral-700/70 text-neutral-100"
                      : "text-neutral-400 hover:bg-neutral-800/60"
                  }`}
                  onClick={() => {
                    setFocusTs(null);
                    setViewMode(mode);
                  }}
                >
                  {mode === "text" ? t("Text") : t("Replay")}
                </button>
              ))}
            </div>
          </div>

          {viewMode === "replay" && selected ? (
            <TranscriptReplayView
              transcriptId={selected.id}
              contentOmitted={selected.contentOmitted}
              initialTs={focusTs?.transcriptId === selected.id ? focusTs.ts : undefined}
            />
          ) : (
            <>

          {(matches !== null || searchError) && (
            <div className="max-h-[140px] shrink-0 overflow-auto overscroll-contain border-b max-[560px]:max-h-[35%] border-neutral-800/60">
              {searchError && (
                <div className="px-3 py-2 text-[12px] text-red-300">{t("Search failed: {searchError}", { searchError })}</div>
              )}
              {!searchError && matches !== null && matches.length === 0 && (
                <div className="px-3 py-2 text-[12px] text-neutral-500">
                  {searchTruncated ? t("Searched part of the content and found no match; search limit reached") : t("No matching content")}
                </div>
              )}
              {!searchError && matches !== null && matches.length > 0 && searchTruncated && (
                <div role="status" className="px-3 py-1.5 text-[12px] text-amber-300">
                  {searchTruncated === "matches"
                    ? t("Search limit reached: only the first {count} matches are shown, the rest was not searched", { count: matches.length })
                    : t("Search limit reached: only the first part of the record was searched, the rest was not")}
                </div>
              )}
              {!searchError &&
                matches !== null &&
                matches.map((match, index) => (
                  <button
                    key={`${match.seq}-${index}`}
                    className="block w-full truncate px-3 py-1.5 text-left text-[12px] text-neutral-300 hover:bg-neutral-800/60 pointer-coarse:min-h-11 pointer-coarse:py-2.5 max-[560px]:line-clamp-2 max-[560px]:whitespace-normal max-[560px]:break-all"
                    title={stripAnsi(match.preview)}
                    onClick={() => void jumpToMatch(match)}
                  >
                    <span className="font-mono text-neutral-500">#{match.seq + 1}</span>{" "}
                    {stripAnsi(match.preview).trim()}
                  </button>
                ))}
            </div>
          )}

          <div ref={readerRef} className="min-h-0 flex-1 overflow-auto overscroll-contain px-3 py-2">
            {!selected && !readerLoading && (
              <div className="flex h-full items-center justify-center text-[12px] text-neutral-500">
                {t("Choose a terminal record on the left to view its output")}
              </div>
            )}
            {readerLoading && (
              <div className="flex h-full items-center justify-center text-[12px] text-neutral-500">
                {t("Loading…")}
              </div>
            )}
            {readerError && (
              <div className="flex h-full items-center justify-center gap-2 text-[12px] text-red-300">
                <IconAlert size={13} />
                {t("Could not read the terminal transcript: {readerError}", { readerError })}
              </div>
            )}
            {selected?.contentOmitted && !readerLoading && !readerError && (
              <div className="flex h-full items-center justify-center text-[12px] text-neutral-500">
                {t("Only record information is kept; there is no output content")}
              </div>
            )}
            {selected && !selected.contentOmitted && !readerLoading && !readerError && (
              <pre className="font-mono whitespace-pre-wrap break-all text-[12px] leading-relaxed text-neutral-300 max-[560px]:text-[11.5px]">
                {chunks.map((chunk) => (
                  <span key={chunk.seq} data-chunk-seq={chunk.seq}>
                    {chunk.text}
                  </span>
                ))}
                {chunks.length === 0 && done && t("(this record has no output)")}
              </pre>
            )}
          </div>
            </>
          )}

          <div className="flex shrink-0 flex-wrap items-center gap-x-2 gap-y-1 border-t border-neutral-800/60 px-3 py-2 pb-[max(0.5rem,var(--nx-safe-bottom,0px))] text-[11px] text-neutral-500">
            <IconClock size={11} />
            {selected ? (
              <>
                {t("Started {value} ·{value2}{value3} · {chunks} output chunks", { value: formatTime(selected.startedAt), value2: " ", value3: formatBytes(selected.storedBytes || selected.bytes), chunks: selected.chunks })}
                {selected.truncated && t(" · Size limit reached; later output was not recorded")}
              </>
            ) : (
              t("Terminal sessions are recorded automatically (including keyboard input) and kept per session")
            )}
            <div className="nx-spacer" />
            {selected && !selected.contentOmitted && viewMode === "text" && chunks.length > 0 && (
              <button
                className="nx-btn nx-btn-ghost nx-btn-xs pointer-coarse:min-h-11"
                aria-label={t("Copy loaded output")}
                onClick={() => void copyLoaded()}
              >
                <IconCopy size={11} />
                {t("Copy")}
              </button>
            )}
            {selected && !done && viewMode === "text" && (
              <button
                className="nx-btn nx-btn-ghost nx-btn-xs"
                disabled={loadingMore}
                onClick={() => void loadMore()}
              >
                {loadingMore ? <IconRefresh size={11} className="animate-spin" /> : null}
                {t("Load more")}
              </button>
            )}
          </div>
        </div>
      </div>
      <ContextMenu state={exportMenu} onClose={() => setExportMenu(null)} />
      {archiveOpen && (
        <TranscriptArchiveDialog
          assetId={assetId}
          hostName={currentHostName}
          allowAllHosts={!fixedHost}
          onClose={() => setArchiveOpen(false)}
        />
      )}
    </div>
  );
}
