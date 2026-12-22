import type { QueryClient } from "@tanstack/react-query";
import { create } from "zustand";
import { fsApi } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import { EVENTS, listenEvent, type FsProgressEvent } from "../../ipc/events";
import { isStagedPath, stageFile } from "../../ipc/webFiles";
import { copyAndroidDocument, discardFolderFile, finishFolderFile, releaseAndroidFolder, type AndroidDocument } from "../../ui/androidFolders";
import { discardStaged, finishSave, pickLocalFile, pickSavePath } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { ANDROID_PUBLIC_FOLDER, isAndroidShell, shareAction, takeDownloadShare, type DownloadShare } from "../../ui/mobileDownload";
import { isMac, isWindows } from "../../app/platform";
import { useUi } from "../../app/store";
import { fileChunkSource, uploadChunked } from "./chunkedUpload";
import { baseName } from "./pathUtils";
import type { TransferDirection, TransferTask } from "./transferQueue";
import { createTransferTaskId } from "./transferTaskId";
import { t as tr } from "../../i18n";
import { joinPhrases } from "../../ui/listText";

export { createTransferTaskId } from "./transferTaskId";

export interface ScopedTransferTask extends TransferTask {
  hostId: string | null;
  targetName: string;
  // rateBps is a smoothed transfer rate in bytes per second while the task runs.
  rateBps?: number;
  rateSample?: { at: number; transferred: number };
  // share is set for a finished Android download that can be handed to another app.
  share?: DownloadShare;
  // size is the size the listing told, before the transfer reports one.
  size?: number;
  // preparing: the content is on its way to where the backend reads it (browser staging, Android copy).
  preparing?: boolean;
  // saving: the bytes arrived and Android copies the file into the shared Downloads folder.
  saving?: boolean;
}

interface TransferTarget {
  hostId: string | null;
  targetName: string;
}

export interface UploadItem {
  localPath: string;
  remotePath: string;
  // file uploads content instead of a local path (desktop drops, where the webview exposes no
  // OS path); localPath stays empty in that case.
  file?: File;
  document?: AndroidDocument;
  // The size in bytes, when it is known, for the total before the transfer starts.
  size?: number;
}

export interface DownloadItem {
  remotePath: string;
  localPath: string;
  // pack downloads the directory at remotePath as a remote-built tar.gz.
  pack?: boolean;
  publishName?: string;
  size?: number;
}

// SkippedItem is a batch entry shown as skipped; reason says why when it is not a plain conflict skip.
export type SkippedItem = (UploadItem | DownloadItem) & { reason?: string };

interface TransferStoreState {
  tasks: ScopedTransferTask[];
}

export const useTransferStore = create<TransferStoreState>()(() => ({
  tasks: [],
}));

type CancellationOutcome = "accepted" | "not_accepted" | "unconfirmed";

interface CancellationRequest {
  attemptId?: string;
  result: Promise<CancellationOutcome>;
  settle: (outcome: CancellationOutcome) => boolean;
  waiting: boolean;
}

interface CancellationTimeout {
  request: CancellationRequest;
  timeout: ReturnType<typeof setTimeout>;
}

// A small file spends most of its time waiting for the link, so several of one host run side by side; the rest of the
// places stay free for other hosts. A browser has six connections to the server and needs some for everything else.
const MAX_RUNNING_TRANSFERS = WEB ? 4 : 8;
const MAX_RUNNING_PER_HOST = WEB ? 3 : 4;
const LISTING_REFRESH_MS = 2_000;
const CANCEL_SETTLE_TIMEOUT_MS = 10_000;
const running = new Map<string, string>();
const cancellationRequests = new Map<string, CancellationRequest>();
const cancellationTimeouts = new Map<string, CancellationTimeout>();
// What copies the content of a task before its upload; aborted when the task is cancelled.
const preparations = new Map<string, AbortController>();
// Queued transfers the server had no space for; they wait until another one ends.
const waitingForSpace = new Set<string>();
let batchSeq = 0;
let pumping = false;
let progressSubscribed = false;
let transferEpoch = 0;

type SettleHandler = (task: ScopedTransferTask) => void;
const settleHandlers = new Set<SettleHandler>();

export function subscribeTransferSettled(fn: SettleHandler): () => void {
  settleHandlers.add(fn);
  return () => {
    settleHandlers.delete(fn);
  };
}

// bindTransferQueryClient refreshes a session's cached listings whenever one of its transfers settles. The file tree
// remounts on a workspace switch and reuses cached listings, so the refresh cannot depend on a mounted component:
// listings no tree observes are dropped after an upload (it changes the remote directory) and load again on the next
// mount; the ones on screen refetch for any transfer.
export function bindTransferQueryClient(qc: QueryClient): () => void {
  // A folder settles many files a second: the first refreshes at once, the others together.
  const pending = new Map<string, boolean>();
  const timers = new Map<string, ReturnType<typeof setTimeout>>();
  const refresh = (sessionId: string, uploaded: boolean) => {
    const filters = { queryKey: ["fs", sessionId] };
    if (uploaded) qc.removeQueries({ ...filters, type: "inactive" });
    void qc.invalidateQueries(filters);
    timers.set(sessionId, setTimeout(() => {
      timers.delete(sessionId);
      const waiting = pending.get(sessionId);
      if (waiting === undefined) return;
      pending.delete(sessionId);
      refresh(sessionId, waiting);
    }, LISTING_REFRESH_MS));
  };
  const unsubscribe = subscribeTransferSettled((task) => {
    const uploaded = task.direction === "upload";
    if (timers.has(task.sessionId)) pending.set(task.sessionId, uploaded || pending.get(task.sessionId) === true);
    else refresh(task.sessionId, uploaded);
  });
  return () => {
    unsubscribe();
    for (const timer of timers.values()) clearTimeout(timer);
    timers.clear();
  };
}

function applyTransferProgress(task: ScopedTransferTask, event: FsProgressEvent): ScopedTransferTask {
  if (
    event.done &&
    event.error &&
    event.transferred === 0 &&
    event.total === 0 &&
    task.transferred > 0 &&
    task.total > task.transferred
  ) {
    return task;
  }
  return { ...task, ...nextRate(task, event.transferred), transferred: event.transferred, total: event.total };
}

const RATE_SAMPLE_MS = 500;
const RATE_SMOOTHING = 0.3;

function nextRate(task: ScopedTransferTask, transferred: number): Pick<ScopedTransferTask, "rateBps" | "rateSample"> {
  const now = Date.now();
  const sample = task.rateSample;
  if (!sample || transferred < sample.transferred) {
    return { rateBps: undefined, rateSample: { at: now, transferred } };
  }
  const elapsed = now - sample.at;
  if (elapsed < RATE_SAMPLE_MS) return { rateBps: task.rateBps, rateSample: sample };
  const instant = ((transferred - sample.transferred) * 1000) / elapsed;
  const rateBps = task.rateBps === undefined ? instant : task.rateBps + RATE_SMOOTHING * (instant - task.rateBps);
  return { rateBps, rateSample: { at: now, transferred } };
}

// transferEta returns the estimated seconds left for a running task, or null while unknown.
export function transferEta(task: ScopedTransferTask): number | null {
  if (task.status !== "running" || !task.rateBps || task.rateBps <= 0 || task.total <= 0) return null;
  return Math.max(0, Math.ceil((task.total - task.transferred) / task.rateBps));
}

function ensureProgressSubscription(): void {
  if (progressSubscribed) return;
  progressSubscribed = true;
  void listenEvent<FsProgressEvent>(EVENTS.fsProgress, (event) => {
    if (!event.taskId) return;
    useTransferStore.setState((s) => ({
      tasks: s.tasks.map((t) => (t.id === event.taskId ? applyTransferProgress(t, event) : t)),
    }));
  });
}

function newTask(
  batchId: string,
  sessionId: string,
  target: TransferTarget,
  direction: TransferDirection,
  item: UploadItem | DownloadItem,
  status: TransferTask["status"],
  refreshDir?: string,
): ScopedTransferTask {
  return {
    id: createTransferTaskId(),
    batchId,
    sessionId,
    ...target,
    direction,
    remotePath: item.remotePath,
    localPath: item.localPath,
    file: "file" in item ? item.file : undefined,
    document: "document" in item ? item.document : undefined,
    pack: "pack" in item ? item.pack : undefined,
    publishName: "publishName" in item ? item.publishName : undefined,
    status,
    transferred: 0,
    total: item.size ?? 0,
    size: item.size,
    refreshDir,
  };
}

function resolveTransferTarget(sessionId: string): TransferTarget {
  const { sessions, workspaces } = useUi.getState();
  const session = sessions?.find((item) => item.id === sessionId);
  const workspace = workspaces?.find((item) => item.sessionId === sessionId);
  return {
    hostId: session?.assetId ?? workspace?.assetId ?? null,
    targetName: session?.name?.trim() || workspace?.title?.trim() || tr("Session {sessionId}", { sessionId }),
  };
}

export function transferMatchesScope(
  task: ScopedTransferTask,
  sessionId: string,
  hostId: string | null,
): boolean {
  return task.sessionId === sessionId || Boolean(hostId && task.hostId === hostId);
}

function enqueueBatch(
  sessionId: string,
  direction: TransferDirection,
  ready: (UploadItem | DownloadItem)[],
  skipped: SkippedItem[],
  refreshDir?: string,
): string {
  ensureProgressSubscription();
  batchSeq += 1;
  const batchId = `b${batchSeq}`;
  const target = resolveTransferTarget(sessionId);
  const tasks = [
    ...ready.map((item) => newTask(batchId, sessionId, target, direction, item, "queued", refreshDir)),
    ...skipped.map((item) => ({
      ...newTask(batchId, sessionId, target, direction, item, "skipped", refreshDir),
      resultText: item.reason
        ? tr("Skipped: {remotePath} ({reason})", { remotePath: item.remotePath, reason: item.reason })
        : tr("Skipped: {remotePath}", { remotePath: item.remotePath }),
    })),
  ];
  useTransferStore.setState((s) => ({ tasks: [...s.tasks, ...tasks] }));
  void pump();
  batchSettleCheck(batchId);
  return batchId;
}

export function enqueueUploads(sessionId: string, items: UploadItem[], refreshDir?: string): string {
  return enqueueBatch(sessionId, "upload", items, [], refreshDir);
}

export function enqueueUploadBatch(
  sessionId: string,
  uploads: UploadItem[],
  skipped: SkippedItem[],
  refreshDir?: string,
): string {
  return enqueueBatch(sessionId, "upload", uploads, skipped, refreshDir);
}

export function enqueueDownload(sessionId: string, item: DownloadItem): string {
  return enqueueBatch(sessionId, "download", [item], []);
}

// enqueueDownloadBatch queues downloads that settle as one batch; skipped entries stay visible in the panel.
export function enqueueDownloadBatch(sessionId: string, downloads: DownloadItem[], skipped: SkippedItem[]): string {
  return enqueueBatch(sessionId, "download", downloads, skipped);
}

export function enqueuePackDownload(sessionId: string, item: Omit<DownloadItem, "pack">): string {
  return enqueueBatch(sessionId, "download", [{ ...item, pack: true }], []);
}

function transferHostKey(task: ScopedTransferTask): string {
  return task.hostId ? `host:${task.hostId}` : `session:${task.sessionId}`;
}

function hasValidLocalPath(task: ScopedTransferTask): boolean {
  return task.localPath !== "" && (!WEB || isStagedPath(task.localPath));
}

// A file that arrived whole but could not take its place needs only that last step again.
function hasPartial(task: ScopedTransferTask): boolean {
  return task.transferred > 0 && (task.total > task.transferred || (task.status === "failed" && task.total === task.transferred));
}

function transferErrorInfo(error: unknown): { code?: string; resource?: string; reason?: string } {
  if (!error || typeof error !== "object") return {};
  const value = error as { code?: unknown; detail?: unknown };
  const detail = value.detail && typeof value.detail === "object"
    ? value.detail as { resource?: unknown; reason?: unknown }
    : undefined;
  return {
    code: typeof value.code === "string" ? value.code : undefined,
    resource: typeof detail?.resource === "string" ? detail.resource : undefined,
    reason: typeof detail?.reason === "string" ? detail.reason : undefined,
  };
}

function resumeIssueFromError(error: unknown): TransferTask["resumeIssue"] {
  const detail = transferErrorInfo(error);
  if (detail.resource === "local_staging" && detail.reason === "staged_not_found") {
    return "local_staging_missing";
  }
  return undefined;
}

function createCancellationRequest(attemptId: string | undefined): CancellationRequest {
  let settled = false;
  let resolve!: (outcome: CancellationOutcome) => void;
  const result = new Promise<CancellationOutcome>((resolveResult) => {
    resolve = resolveResult;
  });
  return {
    attemptId,
    result,
    waiting: false,
    settle: (outcome) => {
      if (settled) return false;
      settled = true;
      resolve(outcome);
      return true;
    },
  };
}

function clearCancellationTimeout(id: string, request?: CancellationRequest): void {
  const current = cancellationTimeouts.get(id);
  if (!current || (request && current.request !== request)) return;
  clearTimeout(current.timeout);
  cancellationTimeouts.delete(id);
}

function clearCancellationRequest(id: string, request?: CancellationRequest): void {
  const current = request ?? cancellationRequests.get(id);
  if (request && cancellationRequests.get(id) !== request) return;
  current?.settle("unconfirmed");
  if (!request || cancellationRequests.get(id) === request) cancellationRequests.delete(id);
  clearCancellationTimeout(id, current);
}

function isCurrentCancellationRequest(id: string, attemptId: string | undefined, request: CancellationRequest): boolean {
  if (cancellationRequests.get(id) !== request) return false;
  const task = useTransferStore.getState().tasks.find((item) => item.id === id);
  return task !== undefined && task.attemptId === attemptId && task.status === "running";
}

function cancellationAccepted(id: string, attemptId: string | undefined): Promise<CancellationOutcome> {
  const request = cancellationRequests.get(id);
  if (!request || request.attemptId !== attemptId) return Promise.resolve("not_accepted");
  request.waiting = true;
  return request.result;
}

function armCancellationTimeout(id: string, attemptId: string | undefined, request: CancellationRequest): void {
  clearCancellationTimeout(id);
  const timeout = setTimeout(() => {
    if (cancellationTimeouts.get(id)?.request !== request) return;
    cancellationTimeouts.delete(id);
    if (cancellationRequests.get(id) !== request) return;
    request.settle("unconfirmed");
    if (request.waiting) return;
    const task = useTransferStore.getState().tasks.find((item) => item.id === id);
    if (!task || task.attemptId !== attemptId || task.status !== "running" || !task.cancelling) return;
    const message = task.cancelAccepted
      ? tr("The request to cancel \"{remotePath}\" was accepted, but the transfer has not stopped; retry the cancellation or disconnect the session", { remotePath: task.remotePath })
      : tr("Cancelling \"{remotePath}\" has not been confirmed by the backend and the transfer has not stopped; retry the cancellation or disconnect the session", { remotePath: task.remotePath });
    useTransferStore.setState((state) => ({
      tasks: state.tasks.map((item) => item.id === id ? { ...item, cancelling: false, error: message } : item),
    }));
    useUi.getState().pushToast("error", message);
  }, CANCEL_SETTLE_TIMEOUT_MS);
  cancellationTimeouts.set(id, { request, timeout });
}

function hasSource(task: ScopedTransferTask): boolean {
  return hasValidLocalPath(task) || (task.direction === "upload" && (task.file !== undefined || task.document !== undefined));
}

// A resumed transfer continues from the bytes the backend can prove are there, and otherwise starts over by itself. A
// cancelled upload leaves nothing on the host.
export function canResumeTransfer(task: ScopedTransferTask): boolean {
  return (
    (task.status === "failed" || (task.status === "cancelled" && task.direction === "download")) &&
    !task.cancelling &&
    !task.restartPreparing &&
    !task.resumeIssue &&
    !task.pack &&
    hasPartial(task) &&
    hasValidLocalPath(task)
  );
}

export function canRestartTransfer(task: ScopedTransferTask): boolean {
  return (
    (task.status === "failed" || task.status === "cancelled") &&
    !task.restartPreparing &&
    (task.resumeIssue === "local_staging_missing" || (hasSource(task) && !canResumeTransfer(task)))
  );
}

function requeued(task: ScopedTransferTask, resume: boolean): ScopedTransferTask {
  return {
    ...task,
    status: "queued",
    resume,
    transferred: resume ? task.transferred : 0,
    cancelling: false,
    cancelAccepted: false,
    resumeIssue: undefined,
    restartPreparing: false,
    error: undefined,
    resultText: undefined,
  };
}

export function resumeTransferTask(id: string): void {
  const task = useTransferStore.getState().tasks.find((item) => item.id === id);
  if (!task || !canResumeTransfer(task)) return;
  clearCancellationRequest(id);
  useTransferStore.setState((state) => ({
    tasks: state.tasks.map((item) => (item.id === id ? requeued(item, true) : item)),
  }));
  pump();
}

// canRetryFailed says whether a failed task can run again without asking the user for a file.
export function canRetryFailed(task: ScopedTransferTask): boolean {
  return task.status === "failed" && !task.resumeIssue && (canResumeTransfer(task) || canRestartTransfer(task));
}

// retryFailedTransfers queues every failed transfer of a scope again.
export function retryFailedTransfers(scope: TransferScope): void {
  const retried = new Set(useTransferStore.getState().tasks.filter((task) => inScope(task, scope) && canRetryFailed(task)).map((task) => task.id));
  if (retried.size === 0) return;
  for (const id of retried) clearCancellationRequest(id);
  useTransferStore.setState((state) => ({
    tasks: state.tasks.map((item) => (retried.has(item.id) ? requeued(item, canResumeTransfer(item)) : item)),
  }));
  pump();
}

export async function restartTransferTask(id: string): Promise<void> {
  const task = useTransferStore.getState().tasks.find((item) => item.id === id);
  if (!task || !canRestartTransfer(task)) return;
  clearCancellationRequest(id);
  useTransferStore.setState((state) => ({
    tasks: state.tasks.map((item) => item.id === id ? { ...item, restartPreparing: true } : item),
  }));
  let localPath = task.localPath;
  try {
    if (task.resumeIssue === "local_staging_missing") {
      const selected = task.direction === "upload"
        ? await pickLocalFile()
        : await pickSavePath(baseName(task.remotePath));
      if (!selected) {
        useTransferStore.setState((state) => ({
          tasks: state.tasks.map((item) => item.id === id ? { ...item, restartPreparing: false } : item),
        }));
        return;
      }
      localPath = selected;
    }
    const latest = useTransferStore.getState().tasks.find((item) => item.id === id);
    if (!latest || latest.resumeIssue !== task.resumeIssue ||
        (latest.status !== "failed" && latest.status !== "cancelled")) {
      if (localPath !== task.localPath) await discardStaged(localPath).catch(() => undefined);
      return;
    }
    useTransferStore.setState((state) => ({
      tasks: state.tasks.map((item) =>
        item.id === id
          ? { ...requeued(item, false), localPath, total: 0, size: undefined }
          : item,
      ),
    }));
    pump();
  } catch (error) {
    const message = tr("Failed to prepare the retransfer from the start: {value}", { value: describeError(error) });
    useTransferStore.setState((state) => ({
      tasks: state.tasks.map((item) =>
        item.id === id ? { ...item, restartPreparing: false, error: message } : item,
      ),
    }));
    useUi.getState().pushToast("error", message);
  }
}

// cancelWaiting cancels queued tasks. Browser mode can stage a file again, so its copy goes. An app cannot pick a file
// again by itself, so the picked copy stays for a restart until the task is cleared, as after a running transfer.
function cancelWaiting(tasks: ScopedTransferTask[]): void {
  const waiting = new Set(tasks.filter((task) => task.status === "queued").map((task) => task.id));
  useTransferStore.setState((state) => ({
    tasks: state.tasks.map((item) =>
      waiting.has(item.id)
        ? {
            ...item,
            status: "cancelled" as const,
            localPath: WEB && item.file ? "" : item.localPath,
            resultText: tr("Canceled: {remotePath}", { remotePath: item.remotePath }),
          }
        : item,
    ),
  }));
  const batches = new Set<string>();
  for (const task of tasks) {
    if (!waiting.has(task.id)) continue;
    waitingForSpace.delete(task.id);
    if (WEB && task.localPath) void discardStaged(task.localPath).catch(() => undefined);
    batches.add(task.batchId);
  }
  for (const batchId of batches) batchSettleCheck(batchId);
}

export function cancelTransferTask(id: string): void {
  const task = useTransferStore.getState().tasks.find((item) => item.id === id);
  // A download being saved is already complete: the backend has nothing left to cancel.
  if (!task || task.cancelling || task.saving) return;
  if (task.status === "running") {
    const attemptId = task.attemptId;
    clearCancellationRequest(id);
    useTransferStore.setState((state) => ({
      tasks: state.tasks.map((item) =>
        item.id === id ? { ...item, cancelling: true, cancelAccepted: false, error: undefined } : item,
      ),
    }));
    preparations.get(id)?.abort();
    const request = createCancellationRequest(attemptId);
    cancellationRequests.set(id, request);
    armCancellationTimeout(id, attemptId, request);
    void fsApi.cancel(id, attemptId).then((accepted) => {
      if (!isCurrentCancellationRequest(id, attemptId, request)) return;
      const latest = useTransferStore.getState().tasks.find((item) => item.id === id);
      if (!latest) return;
      if (!request.settle(accepted ? "accepted" : "not_accepted")) return;
      if (accepted) {
        useTransferStore.setState((state) => ({
          tasks: state.tasks.map((item) => item.id === id ? { ...item, cancelAccepted: true } : item),
        }));
        return;
      }
      clearCancellationRequest(id, request);
      const message = tr("Cancelling \"{remotePath}\" had no effect: the backend could not find the running task, so the transfer is still in progress", { remotePath: latest.remotePath });
      useTransferStore.setState((state) => ({
        tasks: state.tasks.map((item) =>
          item.id === id ? { ...item, cancelling: false, cancelAccepted: false, error: message } : item,
        ),
      }));
      useUi.getState().pushToast("error", message);
    }).catch((error) => {
      if (!isCurrentCancellationRequest(id, attemptId, request)) return;
      if (!request.settle("not_accepted")) return;
      clearCancellationRequest(id, request);
      const message = tr("Failed to cancel the transfer: {value}", { value: describeError(error) });
      useTransferStore.setState((state) => ({
        tasks: state.tasks.map((item) =>
          item.id === id ? { ...item, cancelling: false, cancelAccepted: false, error: message } : item,
        ),
      }));
      useUi.getState().pushToast("error", message);
    });
    return;
  }
  cancelWaiting([task]);
}

// cancelTransfers cancels everything of a scope that has not finished.
export function cancelTransfers(scope: TransferScope): void {
  const tasks = useTransferStore.getState().tasks.filter((task) => inScope(task, scope));
  cancelWaiting(tasks);
  for (const task of tasks) if (task.status === "running") cancelTransferTask(task.id);
}

export interface TransferSummary {
  // Files of the batches that still run, and how many of them are finished in any way.
  count: number;
  finished: number;
  transferred: number;
  // null while the size of a file is unknown.
  total: number | null;
  rateBps: number;
  etaSeconds: number | null;
}

// summarizeTransfers adds up the batches that still run; null when that is no more than one file.
export function summarizeTransfers(tasks: ScopedTransferTask[]): TransferSummary | null {
  const active = new Set(tasks.filter((task) => task.status === "queued" || task.status === "running").map((task) => task.batchId));
  const summary = { count: 0, finished: 0, transferred: 0, rateBps: 0 };
  let total: number | null = 0;
  let left = 0;
  for (const task of tasks) {
    if (!active.has(task.batchId) || task.status === "skipped") continue;
    summary.count += 1;
    if (task.status !== "queued" && task.status !== "running") {
      summary.finished += 1;
      // What a failed or cancelled file did not move is not coming any more.
      const moved = task.status === "done" ? Math.max(task.total, task.transferred) : task.transferred;
      summary.transferred += moved;
      if (total !== null) total += moved;
      continue;
    }
    summary.transferred += task.transferred;
    if (task.status === "running") summary.rateBps += task.rateBps ?? 0;
    if (task.total <= 0 && task.size === undefined) total = null;
    else if (total !== null) total += task.total;
    left += Math.max(0, task.total - task.transferred);
  }
  if (summary.count < 2) return null;
  return { ...summary, total, etaSeconds: total !== null && summary.rateBps > 0 ? Math.ceil(left / summary.rateBps) : null };
}

export type TransferScope = { sessionId: string; hostId: string | null } | "global";

function inScope(task: ScopedTransferTask, scope: TransferScope): boolean {
  return scope === "global" || transferMatchesScope(task, scope.sessionId, scope.hostId);
}

// discardLocal deletes the copy or the unfinished file behind a task.
async function discardLocal(task: ScopedTransferTask, localPath: string): Promise<void> {
  if (localPath === "") return;
  if (task.publishName !== undefined) {
    // Without a name to publish it stays under its path like any download, and only the backend knows its partial file.
    if (task.status !== "done" && task.publishName !== "") await discardFolderFile(localPath).catch(() => undefined);
    return;
  }
  await discardStaged(localPath).catch(() => undefined);
}

// discardPartial has the backend delete what an unfinished task that ran may have kept for a resume.
function discardPartial(task: ScopedTransferTask): void {
  if (task.attemptId === undefined || task.pack || task.status === "done") return;
  void fsApi.discardTransfer(task.id).catch(() => undefined);
}

// forgetTask removes everything a task leaves outside the list.
function forgetTask(task: ScopedTransferTask): void {
  clearCancellationRequest(task.id);
  void discardLocal(task, task.localPath);
  discardPartial(task);
}

// releaseUnusedFolders lets go of the picked Android folders no task needs any more.
function releaseUnusedFolders(gone: ScopedTransferTask[]): void {
  const folders = new Set(gone.flatMap((task) => (task.document ? [task.document.folder] : [])));
  if (folders.size === 0) return;
  for (const task of useTransferStore.getState().tasks) {
    if (task.document && task.status !== "done" && task.status !== "skipped") folders.delete(task.document.folder);
  }
  for (const folder of folders) void releaseAndroidFolder(folder);
}

export function clearFinishedTransfers(scope: TransferScope): void {
  const removed = useTransferStore.getState().tasks.filter(
    (task) =>
      inScope(task, scope) &&
      task.status !== "queued" &&
      task.status !== "running",
  );
  const ids = new Set(removed.map((task) => task.id));
  useTransferStore.setState((state) => ({ tasks: state.tasks.filter((task) => !ids.has(task.id)) }));
  for (const task of removed) forgetTask(task);
  releaseUnusedFolders(removed);
}

export function resetTransferQueue(): void {
  transferEpoch += 1;
  waitingForSpace.clear();
  const { tasks } = useTransferStore.getState();
  useTransferStore.setState({ tasks: [] });
  for (const task of tasks) {
    if (running.has(task.id)) {
      clearCancellationRequest(task.id);
      preparations.get(task.id)?.abort();
    } else {
      forgetTask(task);
    }
  }
  releaseUnusedFolders(tasks);
}

// nextTask is the first waiting task of the host with the fewest running ones, so that a long queue for one host does
// not hold up another.
function nextTask(): ScopedTransferTask | undefined {
  const load = new Map<string, number>();
  for (const host of running.values()) load.set(host, (load.get(host) ?? 0) + 1);
  // Two transfers of one remote file, or into one local file, at a time would leave the result to chance.
  const { tasks } = useTransferStore.getState();
  const busy = new Set(tasks.filter((task) => running.has(task.id)).flatMap(fileKeys));
  let best: ScopedTransferTask | undefined;
  let bestLoad = MAX_RUNNING_PER_HOST;
  for (const task of tasks) {
    if (task.status !== "queued" || running.has(task.id) || waitingForSpace.has(task.id)) continue;
    const hostLoad = load.get(transferHostKey(task)) ?? 0;
    if (hostLoad >= bestLoad || fileKeys(task).some((key) => busy.has(key))) continue;
    best = task;
    bestLoad = hostLoad;
    if (hostLoad === 0) break;
  }
  return best;
}

function fileKeys(task: ScopedTransferTask): string[] {
  const remote = `remote ${transferHostKey(task)} ${task.remotePath}`;
  return task.direction === "download" ? [remote, `local ${localFileKey(task.localPath)}`] : [remote];
}

export function localCaseInsensitive(): boolean {
  return isWindows() || isMac() || isAndroidShell();
}

// localFileKey is the same for two paths of one local file.
function localFileKey(path: string): string {
  return localCaseInsensitive() ? path.toLowerCase() : path;
}

// unfinishedDownloadPaths are the local files that waiting and running downloads are going to write.
export function unfinishedDownloadPaths(): string[] {
  return useTransferStore.getState().tasks
    .filter((task) => task.direction === "download" && (task.status === "queued" || task.status === "running"))
    .map((task) => task.localPath);
}

function pump(): void {
  if (pumping) return;
  pumping = true;
  try {
    while (running.size < MAX_RUNNING_TRANSFERS) {
      const task = nextTask();
      if (!task) break;
      running.set(task.id, transferHostKey(task));
      useTransferStore.setState((state) => ({
        tasks: state.tasks.map((item) =>
          item.id === task.id && item.status === "queued"
            ? { ...item, status: "running" as const, rateBps: undefined, rateSample: undefined }
            : item,
        ),
      }));
      const epoch = transferEpoch;
      void execute(task.id, epoch).finally(() => {
        running.delete(task.id);
        if (!waitingForSpace.has(task.id)) waitingForSpace.clear();
        // Several can be refused at once. The last goes on alone, so that nothing waits for a transfer that is not there.
        else if (running.size === 0) waitingForSpace.delete(task.id);
        pump();
      });
    }
  } finally {
    pumping = false;
  }
}

// prepareUpload brings the content of a browser file or an Android document to where the backend can read it.
async function prepareUpload(task: ScopedTransferTask): Promise<string> {
  const controller = new AbortController();
  preparations.set(task.id, controller);
  const patch = (changes: Partial<ScopedTransferTask>) =>
    useTransferStore.setState((state) => ({
      tasks: state.tasks.map((item) => (item.id === task.id ? { ...item, ...changes } : item)),
    }));
  patch({ preparing: true });
  let localPath = "";
  try {
    if (task.document) localPath = await copyAndroidDocument(task.document, controller.signal);
    else if (task.file) localPath = (await stageFile(task.file, { signal: controller.signal })).path;
    return localPath;
  } catch (error) {
    if (controller.signal.aborted) throw Object.assign(new Error("cancelled"), { code: "cancelled" });
    throw error;
  } finally {
    preparations.delete(task.id);
    patch({ preparing: false, localPath });
  }
}

async function execute(id: string, epoch: number): Promise<void> {
  const current = () => useTransferStore.getState().tasks.find((t) => t.id === id);
  const active = () => epoch === transferEpoch && current() !== undefined;
  const attemptId = createTransferTaskId();
  useTransferStore.setState((state) => ({
    tasks: state.tasks.map((item) =>
      item.id === id
        ? { ...item, attemptId, cancelling: false, cancelAccepted: false, restartPreparing: false }
        : item,
    ),
  }));
  const task = current();
  if (!task) return;
  let status: TransferTask["status"] = "done";
  let error: string | undefined;
  let resultText: string;
  let resumeIssue: TransferTask["resumeIssue"];
  let share: DownloadShare | undefined;
  let cancellationRequest: CancellationRequest | undefined;
  let localPath = task.localPath;
  let resume = task.resume === true;
  let waits = false;
  try {
    if (task.direction === "upload") {
      if (localPath === "" && (task.document || (WEB && task.file))) {
        localPath = await prepareUpload(task);
        resume = false;
        if (!active()) return;
      }
      if (localPath === "" && task.file) {
        await uploadChunked({
          sessionId: task.sessionId,
          remotePath: task.remotePath,
          source: fileChunkSource(task.file),
          taskId: id,
          attemptId,
        });
      } else {
        await fsApi.upload(task.sessionId, localPath, task.remotePath, resume, id, attemptId);
      }
      resultText = tr("Uploaded to {remotePath}", { remotePath: task.remotePath });
    } else {
      if (task.pack) {
        await fsApi.packDownload(task.sessionId, task.remotePath, task.localPath, id, attemptId);
      } else {
        await fsApi.download(task.sessionId, task.remotePath, task.localPath, resume, id, attemptId);
      }
      if (!active()) return;
      if (isAndroidShell()) {
        useTransferStore.setState((s) => ({ tasks: s.tasks.map((t) => (t.id === id ? { ...t, saving: true } : t)) }));
      }
      let where: string | null;
      if (task.publishName !== undefined) {
        ({ where, share } = await finishFolderFile(task.localPath, task.publishName));
      } else {
        where = await finishSave(task.localPath, task.pack ? `${baseName(task.remotePath)}.tar.gz` : baseName(task.remotePath));
        share = takeDownloadShare(task.localPath);
      }
      if (where) {
        resultText = tr("Downloaded to {where}", { where });
      } else {
        status = "cancelled";
        resultText = tr("Save canceled");
      }
    }
  } catch (e) {
    cancellationRequest = cancellationRequests.get(id);
    let cancellationOutcome: CancellationOutcome = "not_accepted";
    if (transferErrorInfo(e).code === "cancelled") {
      cancellationOutcome = await cancellationAccepted(id, attemptId);
    }
    if (cancellationOutcome === "accepted") {
      status = "cancelled";
      resultText = tr("Canceled: {remotePath}", { remotePath: task.remotePath });
    } else if (cancellationOutcome === "unconfirmed") {
      status = "failed";
      error = tr("The cancellation result for {remotePath} is unconfirmed; check the target state and try again", { remotePath: task.remotePath });
      resultText = error;
    } else if (WEB && running.size > 1 && ["staging_quota", "too_large"].includes(transferErrorInfo(e).reason ?? "") && !current()?.cancelling) {
      // The other transfers give their space on the server back when they end. A file is also too large when they left
      // some space, but less than it needs; one that never fits fails once it runs alone.
      waits = true;
      status = "queued";
      resultText = "";
    } else {
      status = "failed";
      error = describeError(e);
      resultText = tr("{value} failed: {remotePath}: {error}", { value: task.direction === "upload" ? tr("Upload") : tr("Download"), remotePath: task.remotePath, error });
      resumeIssue = resumeIssueFromError(e);
    }
  } finally {
    if (cancellationRequest) {
      clearCancellationRequest(id, cancellationRequest);
    } else {
      clearCancellationTimeout(id);
    }
    const latest = current();
    // A file is kept for a retry until the user clears the task. A copy that can be made again is kept only when the
    // upload continues from it.
    const failed = status === "failed" || status === "cancelled";
    const copied = task.direction === "upload" && (task.document !== undefined || task.file !== undefined);
    const keep =
      active() && (waits || (latest !== undefined && failed && resumeIssue === undefined &&
      (copied ? canResumeTransfer({ ...latest, status, localPath, cancelling: false }) : hasValidLocalPath(latest))));
    if (!keep) {
      await discardLocal({ ...task, status }, localPath);
      if (copied) localPath = "";
    }
  }
  if (!active()) {
    // The account changed: nobody can continue this transfer any more.
    discardPartial({ ...task, attemptId, status });
    return;
  }
  const latest = current();
  if (!latest) return;
  if (waits) {
    waitingForSpace.add(id);
    useTransferStore.setState((s) => ({
      tasks: s.tasks.map((t) => (t.id === id ? { ...requeued(t, resume), localPath } : t)),
    }));
    return;
  }
  const settled: ScopedTransferTask = {
    ...latest,
    localPath,
    status,
    preparing: false,
    cancelling: false,
    cancelAccepted: false,
    resumeIssue,
    restartPreparing: false,
    error,
    resultText,
    share,
    saving: false,
  };
  useTransferStore.setState((s) => ({ tasks: s.tasks.map((t) => (t.id === id ? settled : t)) }));
  for (const fn of settleHandlers) fn(settled);
  if (settled.status === "done") releaseUnusedFolders([settled]);
  batchSettleCheck(latest.batchId);
}

function batchSettleCheck(batchId: string): void {
  const { tasks } = useTransferStore.getState();
  const batch = tasks.filter((t) => t.batchId === batchId);
  if (batch.length === 0) return;
  if (batch.some((t) => t.status === "queued" || t.status === "running")) return;
  const pushToast = useUi.getState().pushToast;
  if (batch.length === 1) {
    const only = batch[0];
    if (only.status === "done") {
      const text = only.resultText ?? tr("Transfer complete");
      const action = shareAction(only.share);
      if (action) pushToast("success", text, action);
      else pushToast("success", text);
    }
    else if (only.status === "failed") pushToast("error", only.resultText ?? tr("Transfer failed"));
    else pushToast("info", only.resultText ?? only.remotePath);
    return;
  }
  const done = batch.filter((t) => t.status === "done").length;
  const failed = batch.filter((t) => t.status === "failed");
  const skipped = batch.filter((t) => t.status === "skipped" || t.status === "cancelled").length;
  const head = batch[0].direction === "upload" ? tr("Upload") : tr("Download");
  const parts = [tr("Completed {done}", { done })];
  if (done > 0 && batch.every((t) => t.status !== "done" || t.share?.published)) {
    parts.push(tr("Saved to {path}", { path: ANDROID_PUBLIC_FOLDER }));
  }
  if (skipped > 0) parts.push(tr("Skipped/canceled {skipped}", { skipped }));
  if (failed.length > 0) parts.push(tr("Failed {length}", { length: failed.length }));
  if (failed.length > 0) {
    pushToast("error", tr("{head} batch finished: {join}. {value}", { head, join: joinPhrases(parts), value: failed[0].resultText ?? "" }));
  } else {
    pushToast(done > 0 ? "success" : "info", tr("{head} batch finished: {join}", { head, join: joinPhrases(parts) }));
  }
}
