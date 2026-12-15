import { useEffect, useMemo, useRef, useState } from "react";
import {
  createExecBatchId,
  execBatchApi,
  type ExecBatchRequest,
  type ExecBatchResult,
} from "../../ipc/execBatchApi";
import { getProductionChallenge, type ExecBatchProductionChallenge } from "../production/productionChallenge";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { IconPlay, IconStop } from "../../ui/icons";
import { ProductionConfirmationDialog } from "./ProductionConfirmationDialog";
import { TargetSetPicker, type TargetSetPickerTarget } from "./TargetSetPicker";
import {
  analyzeDriftResults,
  driftDiffLineText,
  driftFileCommand,
  driftTextDiff,
  type DriftAnalysis,
  type DriftGroup,
} from "./drift";
import { t } from "../../i18n";
import { joinStats } from "../../ui/listText";

const MAX_TARGETS = 64;
const MAX_DIFF_LINES = 500;

function resultName(result: ExecBatchResult): string {
  return result.sessionName || result.sessionId;
}

function GroupHosts({ group, onPin }: { group: DriftGroup; onPin: (sessionId: string) => void }) {
  return (
    <div>
      <div className="mt-2 flex flex-wrap gap-1.5">
        {group.results.map((result) => (
          <button
            type="button"
            key={result.sessionId}
            className="nx-badge"
            title={t("Pin {value} as baseline", { value: resultName(result) })}
            onClick={() => onPin(result.sessionId)}
          >
            {resultName(result)}
          </button>
        ))}
      </div>
      {group.results.filter((result) => result.stderr).map((result) => (
        <details key={result.sessionId} className="mt-1 text-[11px]">
          <summary className="cursor-pointer text-neutral-500">{t("Error output of {value}", { value: resultName(result) })}</summary>
          <pre className="nx-pre mt-1 max-h-32 overflow-auto whitespace-pre-wrap break-all">{result.stderr}</pre>
        </details>
      ))}
    </div>
  );
}

export function DriftComparePanel({
  targets,
  metadataError,
}: {
  targets: readonly TargetSetPickerTarget[];
  metadataError?: string | null;
}) {
  const [selected, setSelected] = useState<string[]>([]);
  const [sourceKind, setSourceKind] = useState<"file" | "command">("file");
  const [source, setSource] = useState("/etc/hostname");
  const [running, setRunning] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [analysis, setAnalysis] = useState<DriftAnalysis | null>(null);
  const [production, setProduction] = useState<{
    request: ExecBatchRequest;
    challenge: ExecBatchProductionChallenge;
  } | null>(null);
  const [baselineGroupId, setBaselineGroupId] = useState<string | null>(null);
  const [compareGroupId, setCompareGroupId] = useState<string | null>(null);
  const [baselineSessionId, setBaselineSessionId] = useState<string | null>(null);
  const activeRef = useRef<string | null>(null);

  useEffect(() => {
    const available = new Set(targets.map((target) => target.id));
    setSelected((current) => current.filter((id) => available.has(id)));
  }, [targets]);

  useEffect(
    () => () => {
      const active = activeRef.current;
      activeRef.current = null;
      if (active) void execBatchApi.cancel(active).catch(() => undefined);
    },
    [],
  );

  const selectedIds = targets.filter((target) => selected.includes(target.id)).map((target) => target.id);
  const groups = useMemo(() => analysis?.groups ?? [], [analysis]);
  const baselineGroup = groups.find((group) => group.id === baselineGroupId) ?? groups[0];
  const compareGroup = groups.find((group) => group.id === compareGroupId && group.id !== baselineGroup?.id)
    ?? groups.find((group) => group.id !== baselineGroup?.id);
  const baselineResult = baselineGroup?.results.find((result) => result.sessionId === baselineSessionId);
  const diff = useMemo(() => {
    if (!baselineGroup || !compareGroup || baselineGroup.binary || compareGroup.binary
      || baselineGroup.truncated || compareGroup.truncated) return [];
    return driftTextDiff(baselineGroup.content, compareGroup.content);
  }, [baselineGroup, compareGroup]);

  const run = async (request: ExecBatchRequest) => {
    if (activeRef.current) return;
    activeRef.current = request.batchId;
    setRunning(true);
    setError(null);
    setAnalysis(null);
    setProduction(null);
    try {
      const batch = await execBatchApi.execute(request);
      const next = await analyzeDriftResults(batch.results);
      if (activeRef.current !== request.batchId) return;
      setAnalysis(next);
      setBaselineGroupId(next.groups[0]?.id ?? null);
      setCompareGroupId(next.groups.find((group) => group.id !== next.groups[0]?.id)?.id ?? null);
      setBaselineSessionId(null);
    } catch (cause) {
      if (activeRef.current !== request.batchId) return;
      const challenge = getProductionChallenge(cause, "exec_batch_production_confirmation");
      if (challenge?.batchId === request.batchId) {
        const unconfirmed = { ...request };
        delete unconfirmed.productionConfirmation;
        setProduction({ request: unconfirmed, challenge });
      } else {
        setError(describeError(cause));
      }
    } finally {
      if (activeRef.current === request.batchId) {
        activeRef.current = null;
        setRunning(false);
      }
    }
  };

  const start = () => {
    if (selectedIds.length === 0) {
      setError(t("Choose at least one connected SSH or managed device session"));
      return;
    }
    if (selectedIds.length > MAX_TARGETS) {
      setError(t("Compare up to {MAX_TARGETS} targets at a time", { MAX_TARGETS }));
      return;
    }
    let command: string;
    try {
      command = sourceKind === "file" ? driftFileCommand(source) : source;
    } catch (cause) {
      setError(describeError(cause));
      return;
    }
    if (!command.trim() || /[\r\n\0]/.test(command)) {
      setError(t("Enter a single-line read-only command or a valid file path"));
      return;
    }
    void run({
      batchId: createExecBatchId(),
      sessionIds: selectedIds,
      command,
      timeoutMs: 30000,
      maxConcurrent: 4,
    });
  };

  const changeSource = (value: string) => {
    setSource(value);
    setProduction(null);
  };

  return (
    <section className="flex flex-col" aria-label={t("Configuration and output drift comparison")}>
      <form
        className="flex flex-col gap-3 px-3 pb-3"
        onSubmit={(event) => {
          event.preventDefault();
          start();
        }}
      >
        <TargetSetPicker
          targets={targets}
          selectedIds={selected}
          onChange={(ids) => {
            setSelected(ids);
            setProduction(null);
          }}
          disabled={running}
          maxTargets={MAX_TARGETS}
          metadataError={metadataError}
        />
        <div className="flex flex-wrap items-end gap-2">
          <div className="flex flex-col gap-1 text-[11px] text-neutral-500">
            {t("Compare source")}
            <Select
              className="w-32"
              ariaLabel={t("Drift source")}
              value={sourceKind}
              disabled={running}
              onChange={(value) => {
                const kind = value as "file" | "command";
                setSourceKind(kind);
                setSource(kind === "file" ? "/etc/hostname" : "uname -a");
                setProduction(null);
              }}
              options={[
                { value: "file", label: t("File path") },
                { value: "command", label: t("Read-only command") },
              ]}
            />
          </div>
          <label className="flex min-w-56 flex-1 flex-col gap-1 text-[11px] text-neutral-500">
            {sourceKind === "file" ? t("Remote file path") : t("Remote read-only command")}
            <input
              className="nx-input font-mono text-xs"
              aria-label={sourceKind === "file" ? t("Drift file path") : t("Drift read-only command")}
              value={source}
              disabled={running}
              onChange={(event) => changeSource(event.target.value)}
            />
          </label>
          {running ? (
            <button
              type="button"
              className="nx-btn nx-btn-danger"
              onClick={() => {
                const active = activeRef.current;
                if (active) void execBatchApi.cancel(active).catch((cause) => setError(describeError(cause)));
              }}
            >
              <IconStop size={13} /> {t("Cancel comparison")}
            </button>
          ) : (
            <button type="submit" className="nx-btn nx-btn-primary" disabled={targets.length === 0}>
              <IconPlay size={13} /> {t("Run comparison")}
            </button>
          )}
        </div>
        <div className="text-[11px] text-neutral-500">
          {t("Enter only commands that do not change the host. Hosts with identical output are grouped together.")}
        </div>
        {error && <div role="alert" className="text-[11px] text-red-300">{error}</div>}
        {running && <div role="status" className="text-[11px] text-blue-300">{t("Reading and grouping live output…")}</div>}
      </form>

      {production && (
        <ProductionConfirmationDialog
          challenge={production.challenge}
          contentHash={production.challenge.commandHash}
          command={production.request.command}
          onCancel={() => setProduction(null)}
          onConfirm={(environmentNames) => void run({
            ...production.request,
            productionConfirmation: {
              confirmed: true,
              targetSetHash: production.challenge.targetSetHash,
              commandHash: production.challenge.commandHash,
              ...(environmentNames ? { environmentNames } : {}),
            },
          })}
        />
      )}

      {analysis && (
        <div className="border-t border-neutral-800/70 px-3 py-3" data-testid="drift-results">
          <div className="mb-3 flex flex-wrap items-center gap-2 text-[11px]">
            <span className="font-medium text-neutral-300">{t("Content groups")}</span>
            <span className="nx-hint">
              {joinStats([t("{count} groups", { count: groups.length }), t("{count} failed targets", { count: analysis.failures.length })])}
            </span>
            {baselineResult && <span className="nx-badge nx-badge-blue">{t("Baseline: {name}", { name: resultName(baselineResult) })}</span>}
          </div>
          {groups.length === 0 && <div className="text-[11px] text-neutral-500">{t("No successful output available to compare.")}</div>}
          <div className="flex flex-col gap-2">
            {groups.map((group, index) => (
              <article key={group.id} className="rounded border border-neutral-800/70 p-2.5" data-group-id={group.id}>
                <div className="flex flex-wrap items-center gap-2 text-[11px]">
                  <span className="font-medium text-neutral-200">{t("Group {value} · {length} hosts", { value: index + 1, length: group.results.length })}</span>
                  <span className="nx-mono text-[10px] text-neutral-500" title={group.hash}>SHA-256 {group.hash.slice(0, 12)}…</span>
                  {group.truncated && <span className="nx-badge nx-badge-amber">{t("Output truncated; only part is returned for comparison")}</span>}
                  {group.binary && <span className="nx-badge nx-badge-amber">{t("Binary, no text diff")}</span>}
                  <span className="nx-spacer" />
                  <button
                    type="button"
                    className="nx-link"
                    disabled={group.id === baselineGroup?.id}
                    onClick={() => {
                      setBaselineGroupId(group.id);
                      setBaselineSessionId(null);
                      if (compareGroupId === group.id) setCompareGroupId(groups.find((item) => item.id !== group.id)?.id ?? null);
                    }}
                  >
                    {t("Set as baseline group")}
                  </button>
                  <button
                    type="button"
                    className="nx-link"
                    disabled={group.id === baselineGroup?.id || group.id === compareGroup?.id}
                    onClick={() => setCompareGroupId(group.id)}
                  >
                    {t("Compare this group")}
                  </button>
                </div>
                <GroupHosts group={group} onPin={(sessionId) => {
                  setBaselineGroupId(group.id);
                  setBaselineSessionId(sessionId);
                  if (compareGroupId === group.id) setCompareGroupId(groups.find((item) => item.id !== group.id)?.id ?? null);
                }} />
                {group.binary ? (
                  <div className="mt-2 text-[11px] text-neutral-500">{t("Binary output of {length} characters; grouping only.", { length: group.content.length })}</div>
                ) : (
                  <details className="mt-2">
                    <summary className="cursor-pointer text-[11px] text-neutral-500">{t("View this group's output")}</summary>
                    <pre className="nx-pre mt-1 max-h-48 overflow-auto whitespace-pre-wrap break-all">
                      {group.content || t("(empty output)")}
                    </pre>
                  </details>
                )}
              </article>
            ))}
          </div>

          {baselineGroup && compareGroup && (
            <div className="mt-4 border-t border-neutral-800/70 pt-3" data-testid="drift-diff">
              <div className="mb-2 text-[11px] font-medium text-neutral-300">
                {t("Difference between groups: {value} → comparison group", { value: baselineResult ? resultName(baselineResult) : t("Baseline group") })}
              </div>
              {baselineGroup.truncated || compareGroup.truncated ? (
                <div className="text-[11px] text-amber-300">{t("The output of at least one group was truncated, so full content differences cannot be determined from it.")}</div>
              ) : baselineGroup.binary || compareGroup.binary ? (
                <div className="text-[11px] text-amber-300">{t("Binary output does not support line-by-line diff comparison.")}</div>
              ) : (
                <>
                  <div className="nx-pre max-h-96 overflow-auto whitespace-pre-wrap break-all font-mono text-[11px]" aria-label={t("Line-level differences between groups")}>
                    {diff.slice(0, MAX_DIFF_LINES).map((line, index) => (
                      <div key={index} className={line.kind === "add" ? "text-green-300" : line.kind === "del" ? "text-red-300" : "text-neutral-500"}>
                        {driftDiffLineText(line)}
                      </div>
                    ))}
                  </div>
                  {diff.length > MAX_DIFF_LINES && (
                    <div className="mt-1 text-[10px] text-neutral-500">{t("Showing only the first {MAX_DIFF_LINES} diff lines out of {length}.", { MAX_DIFF_LINES, length: diff.length })}</div>
                  )}
                </>
              )}
            </div>
          )}

          {analysis.failures.length > 0 && (
            <div className="mt-4 border-t border-neutral-800/70 pt-3">
              <div className="mb-2 text-[11px] font-medium text-neutral-300">{t("Targets not in a group")}</div>
              <table className="nx-table">
                <tbody>
                  {analysis.failures.map((result) => (
                    <tr key={result.sessionId}>
                      <td>{resultName(result)}</td>
                      <td className="text-red-300">{result.status}</td>
                      <td className="whitespace-pre-wrap break-all text-neutral-400">
                        {result.error || result.stderr || t("Command did not complete successfully")}
                        {result.truncated && t("(output truncated)")}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      )}
    </section>
  );
}
