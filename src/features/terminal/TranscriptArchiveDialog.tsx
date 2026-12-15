import { useEffect, useId, useMemo, useRef, useState } from "react";
import { transcriptApi } from "../../ipc/commands";
import type {
  TranscriptArchiveProgress,
  TranscriptExportArchiveRequest,
  TranscriptExportArchiveResult,
} from "../../ipc/generated/types";
import { useUi } from "../../app/store";
import { finishSave, pickSavePath } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { Select } from "../../ui/Select";
import { IconRefresh } from "../../ui/icons";
import { ProgressBar } from "../../ui/DownloadProgress";
import { formatTranscriptBytes } from "./transcriptText";
import { compactDate, isoDate, localDayStart, sanitizeFileName, viewerTimeZone } from "./transcriptExport";
import { t } from "../../i18n";

type RangePreset = "1" | "7" | "30" | "90" | "all" | "custom";
type ArchiveContent = "cast" | "text" | "both";
type ArchiveFormat = "zip" | "tar.gz";

const PRESETS: { value: Exclude<RangePreset, "custom">; label: () => string }[] = [
  { value: "1", label: () => t("Last 1 day") },
  { value: "7", label: () => t("Last 7 days") },
  { value: "30", label: () => t("Last 30 days") },
  { value: "90", label: () => t("Last 90 days") },
  { value: "all", label: () => t("All") },
];

// presetDates returns the inclusive local day range of a quick pick: the last N days end today.
function presetDates(preset: Exclude<RangePreset, "custom">, now: Date): { from: string; to: string } {
  if (preset === "all") return { from: "", to: "" };
  const days = Number(preset);
  const from = new Date(now.getFullYear(), now.getMonth(), now.getDate() - (days - 1));
  return { from: isoDate(from), to: isoDate(now) };
}

// rangeBounds turns the inclusive day inputs into [startedFrom, startedBefore) in Unix ms; 0 is unbounded.
function rangeBounds(from: string, to: string): { startedFrom: number; startedBefore: number; valid: boolean } {
  const start = from ? localDayStart(from) : null;
  const end = to ? localDayStart(to) : null;
  const startedFrom = start ? start.getTime() : 0;
  const startedBefore = end ? new Date(end.getFullYear(), end.getMonth(), end.getDate() + 1).getTime() : 0;
  const valid = (!from || !!start) && (!to || !!end) && (!startedBefore || startedBefore > startedFrom);
  return { startedFrom, startedBefore, valid };
}

// The poll interval of a running export's progress; it also throttles how often the bar redraws.
const PROGRESS_POLL_MS = 250;

// Only transcripts whose content was not synced here are skipped; ones still recording are exported up to now.
function skippedReasons(result: TranscriptExportArchiveResult): string {
  return t("{count} with only synced metadata and no content", { count: result.skipped.contentOmitted });
}

function skippedCount(result: TranscriptExportArchiveResult): number {
  return result.skipped.contentOmitted;
}

export function archiveResultMessage(result: TranscriptExportArchiveResult, where: string): string {
  let message = t("Exported {count} records to {where}", { count: result.exported, where });
  const skipped = skippedCount(result);
  if (skipped > 0) message += t(". Skipped {count} records: {reasons}", { count: skipped, reasons: skippedReasons(result) });
  if (result.partial > 0) message += t(". {count} still recording, exported only up to when the export started", { count: result.partial });
  if (result.fullScreenSegments > 0) {
    message += t(". {count} full-screen program sessions (such as vim or top) are not in the text", { count: result.fullScreenSegments });
  }
  if (result.timingEstimated > 0) {
    message += t(". Some timestamps of {count} recordings are missing and were estimated at a fixed interval", { count: result.timingEstimated });
  }
  return message;
}

export function TranscriptArchiveDialog({
  assetId,
  hostName,
  allowAllHosts,
  onClose,
}: {
  // The host the panel shows; null when none is selected.
  assetId: string | null;
  hostName: string;
  // Only the global history tab offers exporting every host.
  allowAllHosts: boolean;
  onClose: () => void;
}) {
  const titleId = useId();
  const modalRef = useRef<HTMLDivElement>(null);
  const layer = useOverlayFocus(true, modalRef);
  const pushToast = useUi((state) => state.pushToast);
  const [preset, setPreset] = useState<RangePreset>("7");
  const [dates, setDates] = useState(() => presetDates("7", new Date()));
  const [scope, setScope] = useState<"host" | "all">(assetId ? "host" : "all");
  const [content, setContent] = useState<ArchiveContent>("cast");
  const [timestamps, setTimestamps] = useState(false);
  const [format, setFormat] = useState<ArchiveFormat>("zip");
  const [starredOnly, setStarredOnly] = useState(false);
  const [preview, setPreview] = useState<TranscriptExportArchiveResult | null>(null);
  const [previewError, setPreviewError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // taskId names the running export for its progress polls and the cancel button.
  const [taskId, setTaskId] = useState<string | null>(null);
  const [progress, setProgress] = useState<TranscriptArchiveProgress | null>(null);
  const [cancelling, setCancelling] = useState(false);
  const cancelledRef = useRef(false);
  const aliveRef = useRef(true);
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  const effectiveScope = allowAllHosts ? scope : "host";
  const bounds = rangeBounds(dates.from, dates.to);
  const request = useMemo<TranscriptExportArchiveRequest | null>(() => {
    if (!bounds.valid) return null;
    if (effectiveScope === "host" && !assetId) return null;
    return {
      format,
      content,
      timestamps: content !== "cast" && timestamps,
      starredOnly,
      ...(effectiveScope === "host" && assetId ? { assetId } : {}),
      ...(bounds.startedFrom ? { startedFrom: bounds.startedFrom } : {}),
      ...(bounds.startedBefore ? { startedBefore: bounds.startedBefore } : {}),
      ...viewerTimeZone(),
    };
  }, [bounds.valid, bounds.startedFrom, bounds.startedBefore, effectiveScope, assetId, format, content, timestamps, starredOnly]);

  // The dry run is a metadata query, so the count follows every change of the filter.
  useEffect(() => {
    if (!request) {
      setPreview(null);
      return;
    }
    let current = true;
    transcriptApi.exportArchive({ ...request, dryRun: true }).then(
      (result) => {
        if (!current) return;
        setPreview(result);
        setPreviewError(null);
      },
      (error: unknown) => {
        if (!current) return;
        setPreview(null);
        setPreviewError(describeError(error));
      },
    );
    return () => {
      current = false;
    };
  }, [request]);

  // While an export runs, its progress is polled; a poll that fails or finds no running export keeps the last state.
  useEffect(() => {
    if (!taskId) return;
    let current = true;
    const poll = () => {
      transcriptApi.exportArchiveProgress(taskId).then(
        (next) => {
          if (current && next.running) setProgress(next);
        },
        () => undefined,
      );
    };
    poll();
    const timer = setInterval(poll, PROGRESS_POLL_MS);
    return () => {
      current = false;
      clearInterval(timer);
    };
  }, [taskId]);

  const choosePreset = (value: Exclude<RangePreset, "custom">) => {
    setPreset(value);
    setDates(presetDates(value, new Date()));
  };

  const archiveName = () => {
    const scopeName = effectiveScope === "host" ? sanitizeFileName(hostName || "host").replace(/\s+/g, "-") : "all";
    const from = dates.from ? dates.from.replace(/-/g, "") : "all";
    const to = dates.to ? dates.to.replace(/-/g, "") : compactDate(new Date());
    return `nexterm-history-${scopeName}-${from}-${to}.${format}`;
  };

  const close = () => {
    if (!busy) onClose();
  };

  const runExport = async () => {
    if (!request || busy) return;
    const name = archiveName();
    const path = await pickSavePath(name);
    if (!path) return;
    const id = globalThis.crypto.randomUUID();
    cancelledRef.current = false;
    setProgress(null);
    setCancelling(false);
    setTaskId(id);
    setBusy(true);
    try {
      const result = await transcriptApi.exportArchive({ ...request, path, taskId: id });
      const where = await finishSave(path, name);
      if (!where) {
        pushToast("info", t("Save canceled"));
      } else {
        pushToast("success", archiveResultMessage(result, where));
      }
      if (aliveRef.current) onClose();
    } catch (error) {
      if (cancelledRef.current) {
        pushToast("info", t("Export cancelled; no file was saved"));
      } else {
        pushToast("error", t("Export failed: {value}", { value: describeError(error) }));
      }
    } finally {
      if (aliveRef.current) {
        setBusy(false);
        setTaskId(null);
        setProgress(null);
        setCancelling(false);
      }
    }
  };

  const cancelExport = () => {
    if (!taskId || cancelling) return;
    cancelledRef.current = true;
    setCancelling(true);
    transcriptApi.cancelArchive(taskId).catch((error: unknown) => {
      cancelledRef.current = false;
      if (aliveRef.current) setCancelling(false);
      pushToast("error", t("Could not cancel the export: {value}", { value: describeError(error) }));
    });
  };

  // Until the first poll answers, the bar starts from the dry run's totals.
  const shown: TranscriptArchiveProgress | null = progress ?? (busy && preview
    ? { taskId: taskId ?? "", running: true, transcripts: preview.exported, doneTranscripts: 0, bytes: preview.estimatedBytes, doneBytes: 0 }
    : null);

  const canExport = !!request && !!preview && preview.exported > 0 && !busy;

  return (
    <div className="nx-overlay" onClick={close}>
      <div
        ref={modalRef}
        className="nx-modal max-w-[520px]"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        data-testid="transcript-archive-dialog"
        tabIndex={-1}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={(event) => {
          event.stopPropagation();
          if (!layer.isTopmost()) return;
          if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
            event.preventDefault();
            close();
            return;
          }
          trapOverlayTab(event, modalRef.current);
        }}
      >
        <div className="nx-modal-body flex max-h-[75vh] flex-col gap-3 overflow-y-auto text-[12.5px]">
          <h2 id={titleId} className="text-[14px] font-semibold text-neutral-100">
            {t("Batch export terminal history")}
          </h2>

          <div className="flex flex-col gap-1.5">
            <span className="nx-hint">{t("Time range (by record start time)")}</span>
            <div className="nx-segment flex-wrap" role="group" aria-label={t("Quick time range")}>
              {PRESETS.map((option) => (
                <button
                  key={option.value}
                  type="button"
                  className={`nx-segment-item ${preset === option.value ? "is-active" : ""}`}
                  aria-pressed={preset === option.value}
                  onClick={() => choosePreset(option.value)}
                >
                  {option.label()}
                </button>
              ))}
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <input
                type="date"
                className="nx-input w-[150px]"
                aria-label={t("Start date")}
                value={dates.from}
                onChange={(event) => {
                  setPreset("custom");
                  setDates((current) => ({ ...current, from: event.target.value }));
                }}
              />
              <span className="nx-hint">-</span>
              <input
                type="date"
                className="nx-input w-[150px]"
                aria-label={t("End date")}
                value={dates.to}
                onChange={(event) => {
                  setPreset("custom");
                  setDates((current) => ({ ...current, to: event.target.value }));
                }}
              />
            </div>
            {!bounds.valid && <div className="text-[12px] text-red-300" role="alert">{t("The end date cannot be earlier than the start date")}</div>}
          </div>

          {allowAllHosts && (
            <label className="flex flex-col gap-1.5">
              <span className="nx-hint">{t("Scope")}</span>
              <Select
                ariaLabel={t("Export scope")}
                value={scope}
                options={[
                  { value: "host", label: assetId ? t("Current host: {name}", { name: hostName }) : t("Current host"), disabled: !assetId },
                  { value: "all", label: t("All hosts") },
                ]}
                onChange={(value) => setScope(value === "all" ? "all" : "host")}
              />
            </label>
          )}

          <div className="flex flex-wrap gap-3">
            <label className="flex min-w-[180px] flex-1 flex-col gap-1.5">
              <span className="nx-hint">{t("Content")}</span>
              <Select
                ariaLabel={t("Export content")}
                value={content}
                options={[
                  { value: "cast", label: t("asciicast recording (.cast)") },
                  { value: "text", label: t("Plain text (.txt)") },
                  { value: "both", label: t("Recordings and plain text") },
                ]}
                onChange={(value) => setContent(value as ArchiveContent)}
              />
            </label>
            <label className="flex min-w-[140px] flex-1 flex-col gap-1.5">
              <span className="nx-hint">{t("Archive format")}</span>
              <Select
                ariaLabel={t("Archive format")}
                value={format}
                options={[
                  { value: "zip", label: "zip" },
                  { value: "tar.gz", label: "tar.gz" },
                ]}
                onChange={(value) => setFormat(value as ArchiveFormat)}
              />
            </label>
          </div>

          {content !== "cast" && (
            <label className="flex items-center gap-2">
              <input type="checkbox" checked={timestamps} onChange={(event) => setTimestamps(event.target.checked)} />
              {t("Timestamp on each plain text line")}
            </label>
          )}
          <label className="flex items-center gap-2">
            <input type="checkbox" checked={starredOnly} onChange={(event) => setStarredOnly(event.target.checked)} />
            {t("Export starred records only")}
          </label>

          <div className="nx-hint" data-testid="transcript-archive-preview" aria-live="polite">
            {previewError
              ? t("Could not count records: {value}", { value: previewError })
              : preview
                ? (
                  <>
                    {t("{matched} records match, {exported} will be exported (recordings about {size}; the exported size will differ)", {
                      matched: preview.matched,
                      exported: preview.exported,
                      size: formatTranscriptBytes(preview.estimatedBytes),
                    })}
                    {skippedCount(preview) > 0 && (
                      <div className="text-amber-300">
                        {t("{count} records will be skipped: {reasons}", { count: skippedCount(preview), reasons: skippedReasons(preview) })}
                      </div>
                    )}
                    {preview.partial > 0 && (
                      <div>{t("{count} still recording; exported up to when the export started", { count: preview.partial })}</div>
                    )}
                  </>
                )
                : request
                  ? t("Counting…")
                  : null}
          </div>
          <p className="nx-hint text-[11.5px]">{t("Exports do not include keyboard input. The archive contains manifest.json, which lists every record and the reasons for skipping.")}</p>
          {busy && shown && (
            <div className="flex flex-col gap-1.5" data-testid="transcript-archive-progress">
              {/* Recorded bytes measure the work; empty recordings fall back to the transcript count. */}
              <ProgressBar
                label={t("Export progress")}
                transferred={shown.bytes > 0 ? shown.doneBytes : shown.doneTranscripts}
                total={shown.bytes > 0 ? shown.bytes : shown.transcripts}
              />
              <div className="nx-hint flex flex-wrap justify-between gap-2 tabular-nums">
                <span>
                  {t("{done} / {total} records", { done: shown.doneTranscripts, total: shown.transcripts })}
                </span>
                <span>
                  {t("Recordings {done} / {total}", {
                    done: formatTranscriptBytes(shown.doneBytes),
                    total: formatTranscriptBytes(shown.bytes),
                  })}
                </span>
              </div>
              {shown.current && (
                <div className="nx-hint truncate" title={shown.current}>
                  {t("Exporting: {name}", { name: shown.current })}
                </div>
              )}
            </div>
          )}
        </div>
        <div className="nx-modal-footer">
          {busy ? (
            <button type="button" className="nx-btn nx-btn-ghost" disabled={cancelling} onClick={cancelExport}>
              {cancelling ? t("Canceling…") : t("Cancel export")}
            </button>
          ) : (
            <button type="button" className="nx-btn nx-btn-ghost" onClick={close}>
              {t("Cancel")}
            </button>
          )}
          <button type="button" className="nx-btn nx-btn-primary" disabled={!canExport} onClick={() => void runExport()}>
            {busy ? <IconRefresh size={12} className="animate-spin" /> : null}
            {busy ? t("Exporting…") : t("Export")}
          </button>
        </div>
      </div>
    </div>
  );
}
