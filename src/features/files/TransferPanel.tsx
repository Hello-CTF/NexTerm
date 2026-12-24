import { memo, useMemo, useState } from "react";
import { useUi } from "../../app/store";
import { describeTarget } from "../../ui/dialogs";
import { IconClose, IconDownload, IconUpload } from "../../ui/icons";
import { canShareDownload, shareDownload } from "../../ui/mobileDownload";
import { formatEta, progressPercent } from "./fileProgress";
import { baseName } from "./pathUtils";
import { TRANSFER_STATUS_LABEL } from "./transferQueue";
import {
  canRetryFailed,
  cancelTransfers,
  cancelTransferTask,
  canRestartTransfer,
  canResumeTransfer,
  clearFinishedTransfers,
  restartTransferTask,
  resumeTransferTask,
  retryFailedTransfers,
  summarizeTransfers,
  transferEta,
  transferMatchesScope,
  useTransferStore,
  type ScopedTransferTask,
} from "./transferStore";
import { t as tr } from "../../i18n";
import { formatBytes } from "../../ui/format";

// A folder can queue thousands of files. Beyond this many rows the panel shows those that run or failed first.
const MAX_ROWS = 200;

function visibleRows(tasks: ScopedTransferTask[]): ScopedTransferTask[] {
  if (tasks.length <= MAX_ROWS) return tasks;
  const matters = (task: ScopedTransferTask) => task.status === "running" || task.status === "failed";
  const shown = new Set(tasks.filter(matters).slice(0, MAX_ROWS));
  for (const task of tasks) {
    if (shown.size >= MAX_ROWS) break;
    if (task.status === "queued") shown.add(task);
  }
  for (const task of tasks) {
    if (shown.size >= MAX_ROWS) break;
    shown.add(task);
  }
  return tasks.filter((task) => shown.has(task));
}

const TransferRow = memo(function TransferRow({ task, showTarget }: { task: ScopedTransferTask; showTarget: boolean }) {
  const name = baseName(task.remotePath);
  const localPath = task.file?.name ?? task.document?.name ?? describeTarget(task.localPath, name);
  const pathText =
    task.direction === "upload"
      ? `${localPath} -> ${task.remotePath}`
      : `${task.remotePath} -> ${localPath}`;
  const percent = progressPercent(task);
  const active = task.status === "queued" || task.status === "running";
  const eta = transferEta(task);
  const rateText =
    task.status === "running" && !task.cancelling && task.rateBps
      ? eta === null
        ? tr("{rate}/s", { rate: formatBytes(Math.round(task.rateBps)) })
        : tr("{rate}/s · {eta} left", { rate: formatBytes(Math.round(task.rateBps)), eta: formatEta(eta) })
      : null;
  return (
    <div className="px-3 py-1" data-task-key={task.id}>
      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
        <span
          className={task.direction === "upload" ? "shrink-0 text-blue-300" : "shrink-0 text-green-300"}
          title={task.direction === "upload" ? tr("Upload") : tr("Download")}
        >
          {task.direction === "upload" ? <IconUpload size={12} /> : <IconDownload size={12} />}
        </span>
        <span className="min-w-0 flex-[1_1_6rem] truncate font-mono text-[11px] text-neutral-300" title={pathText}>
          {name}
        </span>
        {active && (
          <span
            className="nx-progress w-16 shrink-0"
            role="progressbar"
            aria-valuemin={0}
            aria-valuemax={100}
            aria-valuenow={percent}
          >
            <span className="nx-progress-bar" style={{ width: `${percent}%` }} />
          </span>
        )}
        {rateText && (
          <span className="shrink-0 whitespace-nowrap text-[10px] text-neutral-500" data-testid="transfer-rate">
            {rateText}
          </span>
        )}
        <span
          className={`min-w-12 shrink-0 text-right text-[11px] ${
            task.status === "failed" ? "text-red-300" : "text-neutral-500"
          }`}
        >
          {task.status === "running"
            ? task.cancelling
              ? tr("Cancelling")
              : task.preparing
                ? tr("Preparing")
              : task.saving
                ? tr("Saving…")
                : `${percent}%`
            : TRANSFER_STATUS_LABEL[task.status]}
        </span>
        {(canRestartTransfer(task) || task.restartPreparing) && (
          <button
            type="button"
            className="nx-link shrink-0"
            title={task.restartPreparing ? tr("Preparing to retransfer from the start") : tr("Retransfer this transfer task from the start")}
            aria-label={tr("Retransfer {name} from the start", { name })}
            disabled={task.restartPreparing}
            onClick={() => void restartTransferTask(task.id)}
          >
            {task.restartPreparing ? tr("Preparing") : tr("Retransfer from the start")}
          </button>
        )}
        {canResumeTransfer(task) && (
          <button
            type="button"
            className="nx-link shrink-0"
            title={tr("Resume this transfer")}
            aria-label={tr("Resume {name}", { name })}
            onClick={() => resumeTransferTask(task.id)}
          >
            {tr("Resume")}
          </button>
        )}
        {canShareDownload(task.share) && (
          <button
            type="button"
            className="nx-link shrink-0"
            aria-label={tr("Share {name}", { name })}
            onClick={() => task.share && shareDownload(task.share)}
          >
            {tr("Share")}
          </button>
        )}
        {(task.status === "queued" || task.status === "running") && !task.saving && (
          <button
            type="button"
            className="nx-icon-btn nx-icon-btn-sm"
            title={
              task.status === "queued"
                ? tr("Cancel this queued task")
                : task.cancelling
                  ? tr("Canceling this transfer task")
                  : tr("Cancel this transfer task")
            }
            aria-label={tr("Cancel {name}", { name })}
            disabled={task.cancelling}
            onClick={() => cancelTransferTask(task.id)}
          >
            <IconClose size={11} />
          </button>
        )}
      </div>
      {showTarget && (
        <div
          className="truncate pl-5 text-[10px] text-neutral-500"
          title={tr("{targetName} · session {sessionId}", { targetName: task.targetName, sessionId: task.sessionId })}
        >
          {task.targetName}
        </div>
      )}
      {task.error && (
        <div className="nx-xfer-error truncate pl-5 text-[11px] text-red-300" title={task.error}>
          {task.error}
        </div>
      )}
    </div>
  );
});

function TransferTotals({ tasks }: { tasks: ScopedTransferTask[] }) {
  const summary = useMemo(() => summarizeTransfers(tasks), [tasks]);
  if (!summary) return null;
  const parts = [
    tr("{finished} of {count} files", { finished: summary.finished, count: summary.count }),
    summary.total === null
      ? formatBytes(summary.transferred)
      : tr("{transferred} of {total}", { transferred: formatBytes(summary.transferred), total: formatBytes(summary.total) }),
  ];
  if (summary.rateBps > 0) {
    const rate = formatBytes(Math.round(summary.rateBps));
    parts.push(
      summary.etaSeconds === null
        ? tr("{rate}/s", { rate })
        : tr("{rate}/s · {eta} left", { rate, eta: formatEta(summary.etaSeconds) }),
    );
  }
  return (
    <div className="px-3 pt-0.5 text-[11px] text-neutral-500" data-testid="transfer-totals">
      {parts.join(" · ")}
    </div>
  );
}

export function TransferPanel({ sessionId }: { sessionId: string }) {
  const [showAll, setShowAll] = useState(false);
  const hostId = useUi(
    (s) =>
      s.sessions.find((item) => item.id === sessionId)?.assetId ??
      s.workspaces.find((item) => item.sessionId === sessionId)?.assetId ??
      null,
  );
  const allTasks = useTransferStore((s) => s.tasks);
  if (allTasks.length === 0) return null;
  const tasks = showAll
    ? allTasks
    : allTasks.filter((task) => transferMatchesScope(task, sessionId, hostId));
  const active = tasks.filter((t) => t.status === "queued" || t.status === "running").length;
  const scope = showAll ? ("global" as const) : { sessionId, hostId };
  const rows = visibleRows(tasks);
  return (
    <div
      className="nx-xfer-panel shrink-0 border-t border-neutral-800/60 bg-neutral-950/60"
      data-testid="transfer-panel"
    >
      <div className="flex flex-wrap items-center gap-x-2 px-3 pt-1.5 text-[11px] text-neutral-500">
        <span className="shrink-0 font-semibold text-neutral-300">{tr("Transfers")}</span>
        <span className="min-w-0 truncate">
          {tasks.length === 0 ? tr("No tasks") : active > 0 ? tr("{active} in progress", { active }) : tr("Ended")}
        </span>
        <span className="nx-spacer" />
        <button
          type="button"
          className="nx-link shrink-0"
          aria-pressed={!showAll}
          title={showAll ? tr("Show transfer tasks for the current host") : tr("Show transfer tasks for all hosts")}
          onClick={() => setShowAll((current) => !current)}
        >
          {showAll ? tr("All") : tr("This computer")}
        </button>
        {tasks.some(canRetryFailed) && (
          <button type="button" className="nx-link shrink-0" onClick={() => retryFailedTransfers(scope)}>
            {tr("Retry failed")}
          </button>
        )}
        {active > 1 && (
          <button type="button" className="nx-link shrink-0" onClick={() => cancelTransfers(scope)}>
            {tr("Cancel all")}
          </button>
        )}
        {active < tasks.length && (
          <button
            type="button"
            className="nx-link shrink-0"
            title={tr("Clear finished")}
            onClick={() => clearFinishedTransfers(scope)}
          >
            {tr("Clear")}
          </button>
        )}
      </div>
      <TransferTotals tasks={tasks} />
      <div className="max-h-36 overflow-y-auto pb-1.5">
        {tasks.length === 0 ? (
          <div className="px-3 py-2 text-[11px] text-neutral-500">{tr("No transfer tasks")}</div>
        ) : (
          rows.map((t) => <TransferRow key={t.id} task={t} showTarget={showAll} />)
        )}
        {rows.length < tasks.length && (
          <div className="px-3 py-1 text-[11px] text-neutral-500">
            {tr("{count} more are not shown", { count: tasks.length - rows.length })}
          </div>
        )}
      </div>
    </div>
  );
}
