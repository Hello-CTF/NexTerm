import { useEffect, useId, useMemo, useRef, useState } from "react";
import { aiApi } from "../../../ipc/commands";
import type { AiConversationExportRequest, AiConversationExportResult, AiConversationStatus } from "../../../ipc/types";
import { useUi } from "../../../app/store";
import { finishSave, pickSavePath } from "../../../ui/dialogs";
import { describeError } from "../../../ui/errorText";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../../ui/DialogHost";
import { Select } from "../../../ui/Select";
import { IconRefresh } from "../../../ui/icons";
import { compactDate, sanitizeFileName, viewerTimeZone } from "../../terminal/transcriptExport";
import {
  RANGE_PRESETS,
  WORKBENCH_STATUSES,
  conversationExportLabels,
  conversationStatusLabel,
  presetDates,
  rangeBounds,
  type RangePreset,
} from "./workbenchShared";
import { t } from "../../../i18n";

type ArchiveScope = "host" | "unlinked" | "all";
type ArchiveFormat = "zip" | "tar.gz";

export interface ConversationArchiveDefaults {
  // unlinked starts from the conversations without a host (the global view's "No host" filter).
  unlinked?: boolean;
  status?: AiConversationStatus;
  query?: string;
  preset?: RangePreset;
  dates?: { from: string; to: string };
}

export function conversationArchiveMessage(result: AiConversationExportResult, where: string): string {
  let message = t("Exported {count} conversations to {where}", { count: result.exported, where });
  if (result.skipped.running > 0) {
    message += t(". Skipped {count} conversations that are still running", { count: result.skipped.running });
  }
  return message;
}

export function ConversationArchiveDialog({
  assetId,
  hostName,
  allowAllHosts,
  defaults = {},
  hostNames,
  onClose,
}: {
  // The host the view shows; null when none is selected.
  assetId: string | null;
  hostName: string;
  // Only the global views offer exporting every host or the conversations without one.
  allowAllHosts: boolean;
  defaults?: ConversationArchiveDefaults;
  // Names of the hosts the viewer knows, used for the archive's directories.
  hostNames?: Record<string, string>;
  onClose: () => void;
}) {
  const titleId = useId();
  const modalRef = useRef<HTMLDivElement>(null);
  const layer = useOverlayFocus(true, modalRef);
  const pushToast = useUi((state) => state.pushToast);
  const [preset, setPreset] = useState<RangePreset>(defaults.preset ?? "all");
  const [dates, setDates] = useState(() =>
    defaults.dates ?? presetDates(defaults.preset && defaults.preset !== "custom" ? defaults.preset : "all", new Date()));
  const [scope, setScope] = useState<ArchiveScope>(assetId ? "host" : defaults.unlinked ? "unlinked" : "all");
  const [status, setStatus] = useState<AiConversationStatus | "">(defaults.status ?? "");
  const [includeJson, setIncludeJson] = useState(false);
  const [format, setFormat] = useState<ArchiveFormat>("zip");
  const [preview, setPreview] = useState<AiConversationExportResult | null>(null);
  const [previewError, setPreviewError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const aliveRef = useRef(true);
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  const query = defaults.query?.trim() ?? "";
  const effectiveScope: ArchiveScope = allowAllHosts ? scope : "host";
  const bounds = rangeBounds(dates.from, dates.to);
  const request = useMemo<AiConversationExportRequest | null>(() => {
    if (!bounds.valid) return null;
    if (effectiveScope === "host" && !assetId) return null;
    return {
      format,
      includeJson,
      ...(effectiveScope === "host" && assetId ? { assetId } : {}),
      ...(effectiveScope === "unlinked" ? { unlinked: true } : {}),
      ...(status ? { status } : {}),
      ...(query ? { query } : {}),
      ...(bounds.updatedFrom ? { updatedFrom: bounds.updatedFrom } : {}),
      ...(bounds.updatedBefore ? { updatedBefore: bounds.updatedBefore } : {}),
      ...viewerTimeZone(),
    };
  }, [bounds.valid, bounds.updatedFrom, bounds.updatedBefore, effectiveScope, assetId, format, includeJson, status, query]);

  // The dry run only reads metadata, so the count follows every change of the selection.
  useEffect(() => {
    if (!request) {
      setPreview(null);
      return;
    }
    let current = true;
    aiApi.conversationExport({ ...request, dryRun: true }).then(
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

  const choosePreset = (value: Exclude<RangePreset, "custom">) => {
    setPreset(value);
    setDates(presetDates(value, new Date()));
  };

  const archiveName = () => {
    const scopeName =
      effectiveScope === "host" ? sanitizeFileName(hostName || "host").replace(/\s+/g, "-") : effectiveScope === "unlinked" ? "unlinked" : "all";
    const from = dates.from ? dates.from.replace(/-/g, "") : "all";
    const to = dates.to ? dates.to.replace(/-/g, "") : compactDate(new Date());
    return `nexterm-ai-${scopeName}-${from}-${to}.${format}`;
  };

  const close = () => {
    if (!busy) onClose();
  };

  const runExport = async () => {
    if (!request || busy) return;
    const name = archiveName();
    const path = await pickSavePath(name);
    if (!path) return;
    setBusy(true);
    try {
      const names = { ...(hostNames ?? {}), ...(assetId && hostName ? { [assetId]: hostName } : {}) };
      const result = await aiApi.conversationExport({ ...request, path, labels: conversationExportLabels(), hostNames: names });
      const where = await finishSave(path, name);
      if (!where) pushToast("info", t("Save canceled"));
      else pushToast("success", conversationArchiveMessage(result, where));
      if (aliveRef.current) onClose();
    } catch (error) {
      pushToast("error", t("Export failed: {value}", { value: describeError(error) }));
    } finally {
      if (aliveRef.current) setBusy(false);
    }
  };

  const canExport = !!request && !!preview && preview.exported > 0 && !busy;

  return (
    <div className="nx-overlay" onClick={close}>
      <div
        ref={modalRef}
        className="nx-modal max-w-[520px]"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        data-testid="ai-archive-dialog"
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
            {t("Batch export AI conversations")}
          </h2>

          <div className="flex flex-col gap-1.5">
            <span className="nx-hint">{t("Time range (by last activity)")}</span>
            <div className="nx-segment flex-wrap" role="group" aria-label={t("Quick time range")}>
              {RANGE_PRESETS.map((option) => (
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

          <div className="flex flex-wrap gap-3">
            {allowAllHosts && (
              <label className="flex min-w-[180px] flex-1 flex-col gap-1.5">
                <span className="nx-hint">{t("Scope")}</span>
                <Select
                  ariaLabel={t("Export scope")}
                  value={scope}
                  options={[
                    { value: "host", label: assetId ? t("Current host: {name}", { name: hostName }) : t("Current host"), disabled: !assetId },
                    { value: "unlinked", label: t("No host") },
                    { value: "all", label: t("All hosts") },
                  ]}
                  onChange={(value) => setScope(value === "all" ? "all" : value === "unlinked" ? "unlinked" : "host")}
                />
              </label>
            )}
            <label className="flex min-w-[140px] flex-1 flex-col gap-1.5">
              <span className="nx-hint">{t("Status")}</span>
              <Select
                ariaLabel={t("Status of exported conversations")}
                value={status}
                options={[{ value: "", label: t("All statuses") }, ...WORKBENCH_STATUSES.map((value) => ({ value, label: conversationStatusLabel(value) }))]}
                onChange={(value) => setStatus(value as AiConversationStatus | "")}
              />
            </label>
            <label className="flex min-w-[120px] flex-1 flex-col gap-1.5">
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
          {query ? <div className="nx-hint">{t("Export only conversations matching the search \"{query}\"", { query })}</div> : null}

          <label className="flex items-center gap-2">
            <input type="checkbox" checked={includeJson} onChange={(event) => setIncludeJson(event.target.checked)} />
            {t("Also export the raw JSON records")}
          </label>

          <div className="nx-hint" data-testid="ai-archive-preview" aria-live="polite">
            {previewError
              ? t("Could not count conversations: {value}", { value: previewError })
              : preview
                ? (
                  <>
                    {t("{matched} conversations match, {exported} will be exported", { matched: preview.matched, exported: preview.exported })}
                    {preview.skipped.running > 0 && (
                      <div className="text-amber-300">
                        {t("{count} conversations that are still running will be skipped", { count: preview.skipped.running })}
                      </div>
                    )}
                  </>
                )
                : request
                  ? t("Counting…")
                  : null}
          </div>
          <p className="nx-hint text-[11.5px]">
            {t("Each conversation is exported as Markdown with its text, tool call summaries, file change diffs and approvals. manifest.json lists every conversation and why any were skipped.")}
          </p>
        </div>
        <div className="nx-modal-footer">
          <button type="button" className="nx-btn nx-btn-ghost" disabled={busy} onClick={close}>
            {t("Cancel")}
          </button>
          <button type="button" className="nx-btn nx-btn-primary" disabled={!canExport} onClick={() => void runExport()}>
            {busy ? <IconRefresh size={12} className="animate-spin" /> : null}
            {busy ? t("Exporting…") : t("Export")}
          </button>
        </div>
      </div>
    </div>
  );
}
