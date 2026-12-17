import { useEffect, useId, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { useQuery } from "@tanstack/react-query";
import { useSessionList } from "../../app/store";
import { assetApi, type Asset, type SessionInfo } from "../../ipc/commands";
import type { ExecBatchResult, ExecBatchResultRow, ExecBatchStatus } from "../../ipc/execBatchApi";
import {
  runbookApi,
  type RunbookConfirmationPolicy,
  type RunbookHistory,
  type RunbookStep,
  type RunbookStepState,
} from "../../ipc/runbookApi";
import { describeError } from "../../ui/errorText";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { IconPlay, IconStop, IconXCircle } from "../../ui/icons";
import type { Prompt } from "../../ipc/generated/types";
import { ScriptActivity, ScriptDirectiveHelp, ScriptPrompts } from "./RunbookScriptActivity";
import { ProductionConfirmationDialog } from "../execbatch/ProductionConfirmationDialog";
import { TargetSetPicker, type TargetSetPickerTarget } from "../execbatch/TargetSetPicker";
import { assetTagValues } from "./assetSearch";
import { useSnippetVariablePrompt } from "./SnippetVariablePrompt";
import { analyzeSnippetSteps } from "./snippetVariables";
import { isMultiStep, type Snippet } from "./snippetInsert";
import { Select } from "../../ui/Select";
import { t, translateMessage } from "../../i18n";

import {
  abortMultiHostPrompt,
  cancelMultiHostRun,
  confirmMultiHostProduction,
  confirmMultiHostStep,
  discardMultiHostRun,
  dismissMultiHostRun,
  respondToMultiHostPrompt,
  retryMultiHostPrepare,
  setMultiHostRenderContext,
  startMultiHostRun,
  terminalRun,
  useMultiHostRun,
} from "./multiHostRunStore";
import { joinNames, quoted } from "../../ui/listText";

const MAX_TARGETS = 64;

// A single-command snippet runs as one step named after the snippet.
function snippetRunSteps(snippet: Snippet): RunbookStep[] {
  if (isMultiStep(snippet)) {
    return (snippet.steps ?? []).map((step, index) => ({
      id: step.id,
      name: step.name.trim() || t("Step {value}", { value: index + 1 }),
      ...(step.description ? { description: step.description } : {}),
      command: step.command,
      ...(step.confirm ? { confirm: true } : {}),
      ...(step.interactive ? { interactive: true } : {}),
    }));
  }
  return [{ id: `${snippet.id}-step-1`, name: snippet.name, command: snippet.body }];
}

const RUN_STATUS_LABELS: Record<string, string> = {
  awaiting_render: t("Waiting for variables"),
  awaiting_confirmation: t("Waiting for confirmation"),
  running: t("Running"),
  awaiting_production_confirmation: t("Waiting for production confirmation"),
  success: t("Success"),
  failed: t("Failed"),
  canceled: t("Canceled"),
};

const STEP_STATUS_LABELS: Record<string, string> = {
  ...RUN_STATUS_LABELS,
  pending: t("Pending"),
  skipped: t("Skipped"),
};

const TARGET_STATUS_LABELS: Record<ExecBatchStatus, string> = {
  success: t("Success"),
  exit_error: t("Command failed"),
  transport_error: t("Connection error"),
  timeout: t("Timed out"),
  canceled: t("Canceled"),
  skipped: t("Skipped"),
};

function statusClass(status: string): string {
  if (status === "success") return "text-green-300";
  if (status === "canceled" || status === "pending" || status === "skipped") return "text-neutral-400";
  if (status === "timeout" || status.includes("confirmation")) return "text-amber-300";
  if (status === "failed" || status === "exit_error" || status === "transport_error") return "text-red-300";
  return "text-blue-300";
}

function collectTargets(sessions: readonly SessionInfo[], assets: readonly Asset[]): TargetSetPickerTarget[] {
  const assetsById = new Map(assets.map((asset) => [asset.id, asset]));
  return sessions
    .filter((session) => (session.kind === "ssh" || session.kind === "device") && session.status === "connected")
    .map((session) => {
      const asset = session.assetId ? assetsById.get(session.assetId) : undefined;
      return {
        id: session.id,
        label: asset?.name.trim() || session.name,
        sessionName: session.name,
        endpoint: asset?.host ?? (session.kind === "device" ? t("Managed device · Confirm before running") : null),
        tags: assetTagValues(asset?.tags ?? ""),
        workspaceNames: [],
        envCount: 0,
      };
    });
}

function LiveResultMatrix({ step }: { step: RunbookStepState }) {
  if (step.results.length === 0 && !step.error) return null;
  return (
    <div className="mt-2 overflow-x-auto" data-testid={`runbook-step-results-${step.number}`}>
      {step.error && <div className="mb-2 whitespace-pre-wrap break-all text-[11px] text-red-300">{translateMessage(step.error)}</div>}
      {step.results.length > 0 && (
        <table className="nx-table min-w-[560px]">
          <thead><tr><th>{t("Target")}</th><th>{t("Status")}</th><th>{t("Exit code")}</th><th>{t("Output / Error")}</th></tr></thead>
          <tbody>
            {step.results.map((result) => (
              <LiveResultRow key={result.sessionId} result={result} />
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}

function LiveResultRow({ result }: { result: ExecBatchResult }) {
  return (
    <tr>
      <td>
        <div className="truncate text-neutral-300" title={result.sessionId}>{result.sessionName}</div>
      </td>
      <td className={statusClass(result.status)}>{TARGET_STATUS_LABELS[result.status as ExecBatchStatus] ?? result.status}</td>
      <td className="nx-mono">{result.exitCode ?? "—"}{result.signal ? ` (${result.signal})` : ""}</td>
      <td className="max-w-80">
        {result.error && <div className="whitespace-pre-wrap break-all text-red-300">{translateMessage(result.error)}</div>}
        {(result.stdout || result.stderr) && (
          <details>
            <summary className="cursor-pointer text-neutral-400">{t("View output")}</summary>
            {result.stdout && <pre className="nx-pre mt-1 max-h-32 overflow-auto whitespace-pre-wrap break-all">{result.stdout}</pre>}
            {result.stderr && <pre className="nx-pre mt-1 max-h-32 overflow-auto whitespace-pre-wrap break-all">{result.stderr}</pre>}
          </details>
        )}
      </td>
    </tr>
  );
}

function HistoryResult({ result }: { result: ExecBatchResultRow }) {
  return (
    <tr>
      <td title={result.sessionId}>{result.sessionName}</td>
      <td className={statusClass(result.status)}>{TARGET_STATUS_LABELS[result.status as ExecBatchStatus] ?? result.status}</td>
      <td className="nx-mono">{result.exitCode ?? "—"}</td>
      <td>{result.errorKind || "—"}</td>
    </tr>
  );
}

function RunHistoryView({ history }: { history: RunbookHistory }) {
  return (
    <div className="mt-3 border-t border-neutral-800 pt-3" data-testid="runbook-history">
      <div className="mb-2 flex flex-wrap gap-2 text-[11px] text-neutral-400">
        <span title={t("Snippet {runbookId} · run {runId}", { runbookId: history.runbookId, runId: history.runId })}>{t("This run")}</span>
        <span>{t("Reached step {reachedStep} / {stepCount}", { reachedStep: history.reachedStep, stepCount: history.stepCount })}</span>
        <span className={statusClass(history.status)}>{RUN_STATUS_LABELS[history.status] ?? history.status}</span>
      </div>
      {history.batches.map((batch) => (
        <div key={batch.batch.id} className="mb-3 rounded border border-neutral-800 p-2">
          <div className="mb-1 text-[11px] text-neutral-400">
            <span title={t("Batch {id}", { id: batch.batch.id })}>{t("Page")} {batch.batch.stepNumber} {t("​")}</span> · {RUN_STATUS_LABELS[batch.batch.status] ?? batch.batch.status}
          </div>
          <table className="nx-table min-w-[520px]">
            <thead><tr><th>{t("Target")}</th><th>{t("Status")}</th><th>{t("Exit code")}</th><th>{t("Failure reason")}</th></tr></thead>
            <tbody>{batch.results.map((result) => <HistoryResult key={result.sessionId} result={result} />)}</tbody>
          </table>
        </div>
      ))}
    </div>
  );
}

export function MultiHostRunPanel({ snippet, onClose, onBack }: { snippet: Snippet; onClose: () => void; onBack?: () => void }) {
  const sessions = useSessionList();
  const assetsQuery = useQuery({ queryKey: ["assets"], queryFn: () => assetApi.list(), retry: false });
  const targets = useMemo(() => collectTargets(sessions, assetsQuery.data ?? []), [sessions, assetsQuery.data]);
  const steps = useMemo(() => snippetRunSteps(snippet), [snippet]);
  const [selected, setSelected] = useState<string[]>([]);
  const [policy, setPolicy] = useState<RunbookConfirmationPolicy>("every_step");
  const [stopOnFailure, setStopOnFailure] = useState(true);
  const { run, busy, canceling, error: runError } = useMultiHostRun(snippet.id);
  const [localError, setLocalError] = useState<string | null>(null);
  const promptingRef = useRef(false);
  const error = localError ?? runError;
  const [history, setHistory] = useState<RunbookHistory | null>(null);
  const [historyError, setHistoryError] = useState<string | null>(null);
  const [historyLoading, setHistoryLoading] = useState(false);
  const mountedRef = useRef(true);
  const modalRef = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const layer = useOverlayFocus(true, modalRef);
  const { promptForValues, promptElement } = useSnippetVariablePrompt();

  useEffect(() => {
    const available = new Set(targets.map((target) => target.id));
    setSelected((current) => {
      const next = current.filter((id) => available.has(id));
      return next.length === current.length ? current : next;
    });
  }, [targets]);

  // The run belongs to the store: unmounting only detaches this view.
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (promptingRef.current) abortMultiHostPrompt(snippet.id);
    };
  }, [snippet.id]);

  const renderContext = useMemo(() => ({
    sessions: new Map(sessions.map((session) => [session.id, session])),
    assets: new Map((assetsQuery.data ?? []).map((asset) => [asset.id, asset])),
    labels: new Map(targets.map((target) => [target.id, target.label])),
  }), [sessions, assetsQuery.data, targets]);
  useEffect(() => { setMultiHostRenderContext(snippet.id, renderContext); }, [snippet.id, renderContext]);

  const start = () => {
    if (selected.length === 0) {
      setLocalError(t("Choose at least one connected SSH or managed device session"));
      return;
    }
    if (promptingRef.current || busy) return;
    setHistory(null);
    setLocalError(null);
    void (async () => {
      let analysis: ReturnType<typeof analyzeSnippetSteps>;
      try {
        analysis = analyzeSnippetSteps(steps.map((step) => step.command));
      } catch (cause) {
        setLocalError(describeError(cause));
        return;
      }
      if (analysis.unknownVariables.length > 0) {
        setLocalError(t("Unknown variables: {join}", { join: joinNames(analysis.unknownVariables.map((variable) => quoted(variable))) }));
        return;
      }
      setMultiHostRenderContext(snippet.id, renderContext);
      await startMultiHostRun({
        snippetId: snippet.id,
        snippetName: snippet.name,
        stepCount: steps.length,
        sessionIds: targets.filter((target) => selected.includes(target.id)).map((target) => target.id),
        policy,
        stopOnFailure,
        collectValues: async () => {
          if (!analysis.hasVariables) return {};
          promptingRef.current = true;
          try {
            return await promptForValues(t("Fill in variables · {name}", { name: snippet.name }), analysis.variables);
          } finally {
            promptingRef.current = false;
          }
        },
      });
    })();
  };

  const confirmStep = () => { void confirmMultiHostStep(snippet.id); };
  const retryPrepare = () => { void retryMultiHostPrepare(snippet.id); };
  const confirmProduction = (environmentNames?: string[]) => { void confirmMultiHostProduction(snippet.id, environmentNames); };
  const cancelRun = () => cancelMultiHostRun(snippet.id);
  const respondToPrompt = (prompt: Prompt, value: string, applyAll: boolean) =>
    respondToMultiHostPrompt(snippet.id, prompt.id, value, applyAll);

  // Closing or going back is an explicit user action, so it still stops a live run; unmounting does not.
  const closePanel = () => {
    discardMultiHostRun(snippet.id);
    onClose();
  };

  const backToSnippets = () => {
    discardMultiHostRun(snippet.id);
    onBack?.();
  };

  const loadHistory = async () => {
    if (!run || historyLoading) return;
    const runId = run.runId;
    setHistoryLoading(true);
    setHistoryError(null);
    try {
      const result = await runbookApi.historyGet(runId);
      if (mountedRef.current) setHistory(result);
    } catch (cause) {
      if (mountedRef.current) setHistoryError(t("Failed to read history: {value}", { value: describeError(cause) }));
    } finally {
      if (mountedRef.current) setHistoryLoading(false);
    }
  };

  const onModalKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    event.stopPropagation();
    if (!layer.isTopmost()) return;
    if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
      event.preventDefault();
      if (onBack) backToSnippets();
      else closePanel();
      return;
    }
    trapOverlayTab(event, modalRef.current);
  };

  const active = run !== null && !terminalRun(run.status);

  return (
    <div className="nx-overlay" onClick={(event) => { event.stopPropagation(); if (onBack) backToSnippets(); else closePanel(); }}>
      <div
        ref={modalRef}
        className="nx-modal flex nx-modal-lg max-h-[min(88dvh,100%)] flex-col"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={onModalKeyDown}
      >
        <div className="nx-modal-header shrink-0 flex-wrap">
          {onBack && (
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={backToSnippets}>
              {t("← Snippets")}
            </button>
          )}
          <span id={titleId} className="text-[13px] font-semibold text-neutral-100">{t("Run on multiple hosts · {name}", { name: snippet.name })}</span>
          <span className="nx-hint hidden sm:inline">{t("Run each step of the snippet on multiple hosts in order; every step asks for confirmation first by default")}</span>
        </div>
        <div className="nx-modal-body min-h-0 flex-1 overflow-y-auto">
          {error && <div role="alert" className="mb-3 flex items-start gap-1.5 text-[12px] text-red-400"><IconXCircle size={13} className="mt-0.5 shrink-0" />{error}</div>}
          {!run ? (
            <div className="grid gap-4 md:grid-cols-[minmax(0,1fr)_280px]">
            <div className="min-w-0">
              {snippet.description && <p className="mb-2 text-[11.5px] text-neutral-400">{snippet.description}</p>}
              {snippet.steps?.some((step) => step.waitFor) && (
                <p className="nx-hint mb-2" role="note" data-testid="multi-host-wait-ignored">
                  {t("In a multi-host run each step starts after the previous command finishes, so the steps' “wait for output” conditions are not used.")}
                </p>
              )}
              <ScriptDirectiveHelp />
              <div className="mb-3 flex flex-col gap-2" aria-label={t("Snippet steps")}>
                {steps.map((step, index) => (
                  <div key={step.id} className="rounded border border-neutral-800 p-2.5" data-testid={`multi-host-step-${index + 1}`}>
                    <div className="mb-1.5 flex flex-wrap items-center gap-2 text-[12px]">
                      <span className="nx-badge">{index + 1}</span>
                      <span className="font-medium text-neutral-200">{step.name}</span>
                      {step.confirm && <span className="nx-badge text-amber-300">{t("Confirm before running")}</span>}
                      {step.interactive && <span className="nx-badge">{t("Interactive commands")}</span>}
                    </div>
                    {step.description && <p className="mb-1.5 text-[11px] text-neutral-500">{step.description}</p>}
                    <pre className="nx-pre whitespace-pre-wrap break-all text-[11px]">{step.command}</pre>
                  </div>
                ))}
              </div>
            </div>
            <div className="min-w-0">
              <TargetSetPicker
                targets={targets}
                selectedIds={selected}
                onChange={setSelected}
                maxTargets={MAX_TARGETS}
                legend={t("Hosts to run on")}
                searchAriaLabel={t("Search run targets")}
                metadataError={assetsQuery.isError ? t("Failed to load asset details: {value}", { value: describeError(assetsQuery.error) }) : null}
              />
              <div className="mt-3 flex flex-col gap-2 text-[11px] text-neutral-400">
                <div className="flex flex-col gap-1">
                  <span>{t("Confirm before running")}</span>
                  <Select
                    ariaLabel={t("Confirm before running")}
                    value={policy}
                    options={[
                      { value: "every_step", label: t("Confirm every step") },
                      { value: "production_only", label: t("Confirms only steps marked \"Confirm before running\" and production hosts") },
                    ]}
                    onChange={(value) => setPolicy(value as RunbookConfirmationPolicy)}
                  />
                </div>
                <label className="flex items-center gap-1.5">
                  <input type="checkbox" className="accent-blue-500" checked={stopOnFailure} onChange={(event) => setStopOnFailure(event.target.checked)} />
                  {t("Stop the remaining steps if any host fails (default)")}
                </label>
              </div>
            </div>
            </div>
          ) : (
            <div data-testid="runbook-run-view">
              <div className="mb-3 flex flex-wrap items-center gap-2">
                <span className="font-medium text-neutral-200">{run.runbookName}</span>
                <span className={statusClass(run.status)}>{RUN_STATUS_LABELS[run.status] ?? run.status}</span>
                <span className="nx-hint">{t("Step {currentStep} / {stepCount} · {value}", { currentStep: run.currentStep, stepCount: run.stepCount, value: run.stopOnFailure ? t("Stop on failure") : t("Continue on failure") })}</span>
              </div>
              <div className="flex flex-col gap-2">
                {run.steps.map((step) => (
                  <section key={step.step.id} className={`rounded border p-2.5 ${step.number === run.currentStep && active ? "border-blue-900/70" : "border-neutral-800"}`}>
                    <div className="flex flex-wrap items-center gap-2 text-[12px]">
                      <span className="nx-badge">{step.number}</span>
                      <span className="font-medium text-neutral-200">{step.step.name}</span>
                      <span className={statusClass(step.status)}>{STEP_STATUS_LABELS[step.status] ?? step.status}</span>
                    </div>
                    {step.step.description && <p className="mt-1 text-[11px] text-neutral-500">{step.step.description}</p>}
                    {step.number === run.currentStep && step.status === "awaiting_confirmation" && (
                      <div className="mt-2" data-testid="runbook-step-confirmation">
                        <div className="mb-1 text-[11px] text-amber-300">{t("Confirm the commands below. The next step starts only after this step finishes.")}</div>
                        {(step.renderedCommands ?? []).map((rendered) => (
                          <div key={rendered.sessionId} className="mb-1">
                            <div className="text-[10.5px] text-neutral-500" title={rendered.sessionId}>{targets.find((target) => target.id === rendered.sessionId)?.label ?? rendered.sessionId}</div>
                            <pre className="nx-pre whitespace-pre-wrap break-all text-[11px]">{rendered.command}</pre>
                          </div>
                        ))}
                      </div>
                    )}
                    <LiveResultMatrix step={step} />
                  </section>
                ))}
              </div>
              <ScriptPrompts prompts={run.prompts ?? []} disabled={canceling || terminalRun(run.status)} onRespond={respondToPrompt} />
              <ScriptActivity live={run.live ?? []} answers={run.answers ?? []} />
              {run.status === "awaiting_render" && !busy && (
                <button type="button" className="nx-btn mt-3" onClick={retryPrepare}>{t("Prepare the current step again")}</button>
              )}
              {run.status === "awaiting_confirmation" && (
                <button type="button" className="nx-btn nx-btn-primary mt-3" disabled={busy || canceling} onClick={confirmStep}>
                  <IconPlay size={13} />{t("Confirm and run step {currentStep}", { currentStep: run.currentStep })}
                </button>
              )}
              {run.status === "running" && <div role="status" className="mt-3 text-[11px] text-blue-300" title={run.activeBatchId ? t("Batch {activeBatchId}", { activeBatchId: run.activeBatchId }) : undefined}>{t("Running step {currentStep}…", { currentStep: run.currentStep })}</div>}
              {terminalRun(run.status) && run.steps.some((step) => step.batchIds.length > 0) && (
                <button type="button" className="nx-btn mt-3" disabled={historyLoading} onClick={() => void loadHistory()}>
                  {historyLoading ? t("Reading history…") : t("View history of this run")}
                </button>
              )}
              {historyError && <div role="alert" className="mt-2 text-[11px] text-red-300">{historyError}</div>}
              {history && <RunHistoryView history={history} />}
            </div>
          )}
        </div>
        <div className="nx-modal-footer shrink-0">
          <span className="nx-hint mr-auto">{t("Cancelling stops the current step and later steps; it does not close the terminal.")}</span>
          {run && terminalRun(run.status) && <button type="button" className="nx-btn" onClick={() => { dismissMultiHostRun(snippet.id); setHistory(null); setLocalError(null); }}>{t("Back")}</button>}
          {active && <button type="button" className="nx-btn nx-btn-danger" disabled={canceling} onClick={() => void cancelRun()}><IconStop size={12} />{canceling ? t("Canceling…") : t("Cancel run")}</button>}
          {!run && <button type="button" className="nx-btn nx-btn-primary" disabled={busy || targets.length === 0} onClick={start}><IconPlay size={13} />{t("Start run")}</button>}
          <button type="button" className="nx-btn nx-btn-ghost" onClick={closePanel}>{t("Close")}</button>
        </div>
      </div>
      {promptElement}
      {run?.productionChallenge && run.status === "awaiting_production_confirmation" && (
        <ProductionConfirmationDialog
          key={`${run.productionChallenge.targetSetHash}:${run.productionChallenge.commandHash}`}
          challenge={run.productionChallenge}
          contentHash={run.productionChallenge.commandHash}
          command={run.productionCommand ?? ""}
          onConfirm={confirmProduction}
          onCancel={() => void cancelRun()}
        />
      )}
    </div>
  );
}
