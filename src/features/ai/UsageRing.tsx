import { useCallback, useEffect, useRef, useState } from "react";
import type { AiRunDto, AiUsageSummaryRow } from "../../ipc/types";
import { t } from "../../i18n";

export interface AiUsage {
  promptTokens: number;
  completionTokens: number;
  cachedTokens: number;
  contextWindow: number;
  summaryPromptTokens?: number;
  summaryCompletionTokens?: number;
}

export interface UsageRingProps {
  usage?: AiUsage | null;
  size?: number;
  className?: string;
  runs?: AiRunDto[];
  loadSummary?: () => Promise<AiUsageSummaryRow[]>;
}

const STROKE = 2.5;

function clampPercent(x: number): number {
  if (!Number.isFinite(x)) return 0;
  return Math.max(0, Math.min(100, x));
}

export function usedPercent(promptTokens: number, contextWindow: number): number {
  if (contextWindow <= 0) return 0;
  return clampPercent((promptTokens / contextWindow) * 100);
}

export function cacheHitPercent(promptTokens: number, cachedTokens: number): number {
  if (promptTokens <= 0) return 0;
  return clampPercent((Math.min(cachedTokens, promptTokens) / promptTokens) * 100);
}

export function formatTokens(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`;
  return String(Math.round(n));
}

function ringTone(percent: number): string {
  if (percent >= 85) return "text-red-400";
  if (percent >= 60) return "text-amber-400";
  return "text-green-400";
}

function labelTone(percent: number): string {
  if (percent >= 85) return "text-red-400";
  if (percent >= 60) return "text-[var(--nx-fg-warning)]";
  return "text-green-300";
}

export interface SceneUsage {
  runs: number;
  tokensIn: number;
  tokensOut: number;
  cacheCreationTokens: number;
  averageLatencyMs: number;
}

function emptySceneUsage(): SceneUsage {
  return { runs: 0, tokensIn: 0, tokensOut: 0, cacheCreationTokens: 0, averageLatencyMs: 0 };
}

function safeCount(value: number): number {
  return Number.isFinite(value) && value > 0 ? value : 0;
}

export function aggregateUsageRows(rows: AiUsageSummaryRow[]): {
  chat: SceneUsage;
  title: SceneUsage;
  cron: SceneUsage;
  subagent: SceneUsage;
} {
  const chat = emptySceneUsage();
  const title = emptySceneUsage();
  const cron = emptySceneUsage();
  const subagent = emptySceneUsage();
  for (const row of rows) {
    const target =
      row.source === "title" ? title : row.source === "cron" ? cron : row.source === "subagent" ? subagent : chat;
    const runs = safeCount(row.runs);
    const weighted = target.averageLatencyMs * target.runs + safeCount(row.averageLatencyMs) * runs;
    target.runs += runs;
    target.tokensIn += safeCount(row.tokensIn);
    target.tokensOut += safeCount(row.tokensOut);
    target.cacheCreationTokens += safeCount(row.cacheCreationTokens);
    target.averageLatencyMs = target.runs > 0 ? Math.round(weighted / target.runs) : 0;
  }
  return { chat, title, cron, subagent };
}

export interface RunErrorStats {
  runs: number;
  retries: number;
  failures: number;
  retryRate: number;
  failureRate: number;
}

export function runErrorStats(runs: AiRunDto[]): RunErrorStats {
  const finished = runs.filter((run) => run.finishedAt != null && run.source !== "title");
  let retries = 0;
  let failures = 0;
  for (const run of finished) {
    retries += safeCount(run.retries);
    failures += safeCount(run.failures);
  }
  const total = finished.length;
  const errors = retries + failures;
  return {
    runs: total,
    retries,
    failures,
    retryRate: errors > 0 ? retries / errors : 0,
    failureRate: errors > 0 ? failures / errors : 0,
  };
}

function percentText(rate: number): string {
  return `${(rate * 100).toFixed(0)}%`;
}

export function UsageRing({ usage, size = 18, className = "", runs, loadSummary }: UsageRingProps) {
  const [detailsOpen, setDetailsOpen] = useState(false);
  const [summaryRows, setSummaryRows] = useState<AiUsageSummaryRow[] | null>(null);
  const [summaryFailed, setSummaryFailed] = useState(false);
  const containerRef = useRef<HTMLSpanElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const detailsAvailable = runs !== undefined || loadSummary !== undefined;

  const prompt = usage?.promptTokens ?? 0;
  const completion = usage?.completionTokens ?? 0;
  const cached = usage?.cachedTokens ?? 0;
  const window = usage?.contextWindow ?? 0;
  const summaryPrompt = usage?.summaryPromptTokens ?? 0;
  const summaryCompletion = usage?.summaryCompletionTokens ?? 0;
  const hasMainTokens = prompt > 0 || completion > 0;
  const hasSummary = summaryPrompt > 0 || summaryCompletion > 0;
  const hasData = usage != null && window > 0;

  const used = usedPercent(prompt, window);
  const hit = cacheHitPercent(prompt, cached);

  const center = size / 2;
  const radius = (size - STROKE) / 2;
  const circumference = 2 * Math.PI * radius;
  const dash = (used / 100) * circumference;

  const label = hasData
    ? t("Context usage {toFixed}% ({value} / {value2}), cache hit {toFixed2}%", { toFixed: used.toFixed(0), value: formatTokens(prompt), value2: formatTokens(window), toFixed2: hit.toFixed(0) })
    : t("No usage yet");

  useEffect(() => {
    if (!detailsOpen) return;
    const onPointerDown = (event: PointerEvent) => {
      if (!containerRef.current?.contains(event.target as Node)) setDetailsOpen(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      event.stopPropagation();
      setDetailsOpen(false);
      triggerRef.current?.focus();
    };
    document.addEventListener("pointerdown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [detailsOpen]);

  const loadSummaryRows = useCallback(() => {
    if (!loadSummary) return;
    setSummaryFailed(false);
    loadSummary().then(setSummaryRows).catch(() => setSummaryFailed(true));
  }, [loadSummary]);

  const toggleDetails = () => {
    setDetailsOpen((open) => !open);
    if (!detailsOpen && loadSummary && summaryRows === null && !summaryFailed) {
      loadSummaryRows();
    }
  };

  const ring = (
    <svg width={size} height={size} viewBox={`0 0 ${size} ${size}`} className="block">
      <circle
        cx={center}
        cy={center}
        r={radius}
        fill="none"
        stroke="currentColor"
        strokeWidth={STROKE}
        className="text-neutral-800"
      />
      {hasData ? (
        <circle
          cx={center}
          cy={center}
          r={radius}
          fill="none"
          stroke="currentColor"
          strokeWidth={STROKE}
          strokeLinecap="round"
          strokeDasharray={`${dash} ${circumference - dash}`}
          transform={`rotate(-90 ${center} ${center})`}
          className={ringTone(used)}
        />
      ) : (
        <circle
          cx={center}
          cy={center}
          r={radius}
          fill="none"
          stroke="currentColor"
          strokeWidth={STROKE}
          strokeLinecap="round"
          strokeDasharray="2 3"
          className="text-neutral-500"
        />
      )}
      <text
        x={center}
        y={center + size * 0.11}
        textAnchor="middle"
        fontSize={Math.max(6, size * 0.32)}
        className={hasData ? labelTone(used) : "text-neutral-500"}
        fill="currentColor"
      >
        {hasData ? used.toFixed(0) : "–"}
      </text>
    </svg>
  );

  return (
    <span
      ref={containerRef}
      className={`group relative inline-flex shrink-0 items-center pointer-coarse:min-h-6 pointer-coarse:min-w-6 ${className}`}
    >
      {detailsAvailable ? (
        <button
          ref={triggerRef}
          type="button"
          aria-expanded={detailsOpen}
          title={t("View usage details")}
          onClick={toggleDetails}
          className={`nx-cbar-icon pointer-coarse:min-h-6 pointer-coarse:min-w-6 ${detailsOpen ? "is-open" : ""}`}
        >
          <span role="img" aria-label={label} className="inline-flex items-center">
            {ring}
          </span>
        </button>
      ) : (
        <span role="img" aria-label={label} tabIndex={0} className="inline-flex items-center">
          {ring}
        </span>
      )}

      {!detailsOpen ? (
        <span className="pointer-events-none absolute bottom-full right-0 z-20 mb-1.5 hidden w-max group-hover:block group-focus-within:block">
        <span className="block rounded-lg border border-neutral-700 bg-neutral-900 px-2.5 py-1.5 text-[11px] leading-relaxed text-neutral-300 shadow-xl">
          {hasData || hasMainTokens || hasSummary ? (
            <>
              {hasData ? (
                <>
                  <span className="block font-medium text-neutral-100">
                    {t("Context usage {toFixed}%", { toFixed: used.toFixed(0) })}</span>
                  <span className="block font-mono text-[10.5px] text-neutral-400">
                    {formatTokens(prompt)} / {formatTokens(window)} tokens
                  </span>
                  <span
                    className={`block ${
                      hit > 0 ? "text-green-400" : "text-neutral-500"
                    }`}
                  >
                    {t("Cache hits {toFixed}%", { toFixed: hit.toFixed(0) })}</span>
                </>
              ) : null}
              {hasMainTokens ? (
                <span className="block">
                  {t("Chat request input {value} · output {value2} tokens", { value: formatTokens(prompt), value2: formatTokens(completion) })}</span>
              ) : null}
              {hasSummary ? (
                <span className="block">
                  {t("Context summary: input {value} · output {value2} tokens", { value: formatTokens(summaryPrompt), value2: formatTokens(summaryCompletion) })}</span>
              ) : null}
            </>
          ) : (
            <span className="block text-neutral-500">{t("No usage yet")}</span>
          )}
        </span>
        </span>
      ) : null}

      {detailsAvailable && detailsOpen ? (
        <UsageDetails usage={usage} runs={runs} summaryRows={summaryRows} summaryFailed={summaryFailed} onRetrySummary={loadSummaryRows} />
      ) : null}
    </span>
  );
}

function UsageDetails({
  usage,
  runs,
  summaryRows,
  summaryFailed,
  onRetrySummary,
}: {
  usage?: AiUsage | null;
  runs?: AiRunDto[];
  summaryRows: AiUsageSummaryRow[] | null;
  summaryFailed: boolean;
  onRetrySummary: () => void;
}) {
  const errorStats = runs ? runErrorStats(runs) : null;
  const scenes = summaryRows ? aggregateUsageRows(summaryRows) : null;
  const prompt = usage?.promptTokens ?? 0;
  const completion = usage?.completionTokens ?? 0;
  const summaryPrompt = usage?.summaryPromptTokens ?? 0;
  const summaryCompletion = usage?.summaryCompletionTokens ?? 0;
  const hasMainTokens = prompt > 0 || completion > 0;
  const hasSummary = summaryPrompt > 0 || summaryCompletion > 0;
  return (
    <span className="nx-composer-popover absolute bottom-full right-0 z-20 mb-1.5 block w-72 max-w-[calc(100vw-1.5rem)] max-h-[min(320px,60dvh)] overflow-y-auto rounded-lg border border-neutral-700 bg-neutral-900 px-2.5 py-2 text-left text-[11px] leading-relaxed shadow-xl">
      <span className="mb-0.5 block font-medium text-neutral-100">{t("Usage details")}</span>
      {hasMainTokens ? (
        <span className="block text-neutral-300">
          {t("Chat request input {value} · output {value2} tokens", { value: formatTokens(prompt), value2: formatTokens(completion) })}</span>
      ) : null}
      {hasSummary ? (
        <span className="block text-neutral-300">
          {t("Context summary: input {value} · output {value2} tokens", { value: formatTokens(summaryPrompt), value2: formatTokens(summaryCompletion) })}</span>
      ) : null}
      {errorStats && errorStats.runs > 0 ? (
        <span className="block text-neutral-300">
          {t("This conversation: {runs} replies · retryable errors {retries} ({value}) · failures {failures} ({value2})", { runs: errorStats.runs, retries: errorStats.retries, value: percentText(errorStats.retryRate), failures: errorStats.failures, value2: percentText(errorStats.failureRate) })}</span>
      ) : null}
      {scenes ? (
        <>
          <span className="block text-neutral-300">
            {t("Chat {runs} runs · input {value} · output {value2}{value3} (all conversations)", { runs: scenes.chat.runs, value: formatTokens(scenes.chat.tokensIn), value2: " ", value3: formatTokens(scenes.chat.tokensOut) })}
          </span>
          {scenes.cron.runs > 0 ? (
            <span className="block text-neutral-300">
              {t("Scheduled jobs {runs} runs · input {value} · output {value2}{value3} (all conversations)", { runs: scenes.cron.runs, value: formatTokens(scenes.cron.tokensIn), value2: " ", value3: formatTokens(scenes.cron.tokensOut) })}
            </span>
          ) : null}
          {scenes.subagent.runs > 0 ? (
            <span className="block text-neutral-300">
              {t("Sub-tasks {runs} runs · input {value} · output {value2}{value3} (all conversations)", { runs: scenes.subagent.runs, value: formatTokens(scenes.subagent.tokensIn), value2: " ", value3: formatTokens(scenes.subagent.tokensOut) })}
            </span>
          ) : null}
          <span className="block text-neutral-500">
            {t("Titles {runs} runs · input {value} · output {value2}{value3} (counted separately)", { runs: scenes.title.runs, value: formatTokens(scenes.title.tokensIn), value2: " ", value3: formatTokens(scenes.title.tokensOut) })}
          </span>
        </>
      ) : null}
      {summaryFailed ? (
        <span className="flex items-center gap-1.5">
          <span className="text-red-300">{t("Failed to load usage summary")}</span>
          <button type="button" className="nx-btn nx-btn-outline nx-btn-xs" onClick={onRetrySummary}>
            {t("Retry")}
          </button>
        </span>
      ) : null}
      {!errorStats && !scenes && !summaryFailed ? (
        <span className="block text-neutral-500">{t("Loading...")}</span>
      ) : null}
    </span>
  );
}
