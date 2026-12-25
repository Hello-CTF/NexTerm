import type { StoreApi } from "zustand";
import type { assetApi, RecordingStatus, SessionInfo } from "../../ipc/commands";
import type { ConnectProgressEvent, HelperProgressEvent, SessionStatusEvent as BaseSessionStatusEvent } from "../../ipc/events";
import type { RefChip } from "../../features/ai/panel/aiSidebarShared";
import type { HelperOperationKind, HelperOperationState } from "../../features/terminal/helperOperationState";
import type { QuickConnectTarget } from "../quickConnectTarget";
import type { ResolvedTheme, ThemeMode } from "../theme";
import type { ProjectFocus, ProjectInventory } from "../projectFocus";
import type { FocusDirection, SplitNode } from "../splitTree";
import type { PaneEdge } from "../tabDropZone";
import type { WorkspaceClosePreconfirmed } from "./closeActions";

export type PaneKind =
  | "terminal"
  | "files"
  | "log"
  | "mount"
  | "forward"
  | "docker"
  | "db"
  | "credentials"
  | "settings"
  | "audit"
  | "devices"
  | "background"
  | "history"
  | "hostHistory"
  | "aiWorkbench"
  | "hostAiHistory"
  | "execBatch"
  | "host"
  | "remote"
  | "kube"
  | "browser";

// LeftMode is the user's explicit left dock choice, used in the tools area. A host workspace shows its file tree by
// default (see leftView.ts).
export type LeftMode = "assets" | "credentials";

export type DbKind = "mysql" | "postgres" | "redis";

export interface AppTab {
  id: string;
  kind: PaneKind;
  title: string;
  sessionId?: string;
  assetId?: string;
  tabId?: string;
  containerId?: string;
  connId?: string;
  // Hosts a multi-host log tab starts with selected (set when opened from a host workspace; not persisted).
  logSessionIds?: string[];
  dbKind?: DbKind;
  credId?: string;
  path?: string;
  // Address of a browser tab; never persisted (browser tabs are dropped when a layout is saved or restored).
  url?: string;
  shell?: "powershell" | "cmd" | "posix" | "unknown";
  pendingDirectory?: string;
  closable: boolean;
  dead?: boolean;
  exited?: boolean;
  // exitCode is the process exit status once the backend has proof the shell ended; an exited tab without it
  // (and without durableLost) only means the stream stopped, not that the host process is gone.
  exitCode?: number | null;
  // exitConfirmed is set when the backend proved the exit without a numeric status (a clean durable exit).
  exitConfirmed?: boolean;
  // durableLost is set when the backend confirmed the durable terminal no longer exists on its host.
  durableLost?: boolean;
  retainable?: boolean;
  // durable is reported by the backend once the terminal attaches; SSH tabs
  // can only move to the background when they run on the durable helper.
  durable?: boolean;
  // regularReason marks a terminal that was opened as a regular terminal although durable terminals are preferred
  // (the helper was still preparing or unavailable); the tab shows it so the degradation is never silent.
  regularReason?: string;
  // renamedByUser locks the title against OSC updates; customTitleAt is when the title was
  // last decided explicitly (a rename or a clear, by hand, by the AI, or as a backend custom
  // title) and orders those decisions across devices. A lock without a timestamp is a legacy
  // layout entry that may hold an OSC title, so it does not count as a custom title.
  // Times are wall-clock Unix ms from the deciding device (the backend clamps far-future
  // ones), so ordering across devices is best effort and only as good as their clocks.
  renamedByUser?: boolean;
  customTitleAt?: number;
  closeError?: string;
  restorePending?: boolean;
}

export type WorkspaceKind = "session" | "db" | "tools" | "remote" | "ai";

// Where a split puts the new pane relative to the pane being split.
export type SplitDirection = "right" | "down";

export interface Pane {
  id: string;
  tabs: AppTab[];
  activeTabId: string | null;
}

export interface Workspace {
  id: string;
  kind: WorkspaceKind;
  title: string;
  sessionId?: string;
  assetId?: string;
  connId?: string;
  dbKind?: DbKind;
  assetKind?: string;
  quickTarget?: QuickWorkspaceTarget;
  deletedTarget?: boolean;
  restorePending?: boolean;
  // Pane contents; their placement on screen comes from layoutTree.
  panes: Pane[];
  activePaneId: string;
  // Nested split layout over the panes. Absent until the workspace first changes its layout, which
  // reads as the panes stacked top to bottom; workspaceLayoutTree() resolves either form.
  layoutTree?: SplitNode;
  // Wall-clock milliseconds of the last layout change on the device that made it; merges use it to
  // pick a side when two devices reshape the same workspace.
  layoutUpdatedAt?: number;
  closable: boolean;
}

export interface WorkspaceSpec {
  kind: WorkspaceKind;
  title: string;
  sessionId?: string;
  assetId?: string;
  connId?: string;
  dbKind?: DbKind;
  assetKind?: string;
  quickTarget?: QuickWorkspaceTarget;
}

// The target a temporary workspace reconnects with. It is kept in this device's layout only; a key target names
// the key file of the pasted ssh command, never key material.
export interface QuickWorkspaceTarget extends QuickConnectTarget {
  id: string;
  authKind: "agent" | "password" | "key";
}

export interface SqlDraft {
  text: string;
  selection: { from: number; to: number };
  schema: string;
  connId: string;
  dbKind: DbKind;
}

export interface SqlExecutionTarget {
  connId: string;
  dbKind: DbKind;
  title: string;
  assetId?: string;
}

export type SqlExecutionOutcome = "success" | "error" | "unknown";

export interface SqlExecutionRecord {
  id: number;
  generation: number;
  target: SqlExecutionTarget;
  sql: string;
  sqlTruncated: boolean;
  schema: string;
  startedAt: number;
  endedAt: number;
  durationMs: number;
  rowsAffected: number | null;
  error: string | null;
  errorTruncated: boolean;
  outcome: SqlExecutionOutcome;
}

export type SqlExecutionInput = Omit<
  SqlExecutionRecord,
  "id" | "sqlTruncated" | "errorTruncated"
>;

export type WorkspaceProblemSource = "sql-query" | "sql-schemas" | "sql-tables" | "connect";

export interface WorkspaceProblemTarget {
  title: string;
  identity: string;
  kind?: string;
  assetId?: string;
  connId?: string;
  schema?: string;
}

export type WorkspaceProblemConnection =
  | { kind: "asset"; asset: ConnectAssetInput }
  | { kind: "quick"; mode: "temporary" | "save"; target: QuickConnectTarget; label: string };

export interface WorkspaceProblem {
  id: number;
  generation: number;
  resetGeneration?: number;
  createdAt: number;
  source: WorkspaceProblemSource;
  operation: string;
  target: WorkspaceProblemTarget;
  summary: string;
  detail: string;
  detailTruncated: boolean;
  canRetryRead: boolean;
  sql?: string;
  sqlTruncated?: boolean;
  outcome?: SqlExecutionOutcome;
  connection?: WorkspaceProblemConnection;
  connectionKey?: string;
}

export type WorkspaceProblemInput = Omit<
  WorkspaceProblem,
  "id" | "detailTruncated" | "sqlTruncated"
>;

export type ConnectionProblemInput = Omit<
  WorkspaceProblemInput,
  "generation" | "connectionKey"
> & {
  connectionKey: string;
  workspaceId?: string;
};

export interface WorkspaceRuntime {
  generation: number;
  sqlDraft?: SqlDraft;
  sqlExecutionHistory?: SqlExecutionRecord[];
  problems?: WorkspaceProblem[];
}

export type WorkspaceRestoreStatus = "waiting" | "connecting" | "success" | "failed" | "canceled" | "skipped";

export interface WorkspaceRestoreResult {
  status: WorkspaceRestoreStatus;
  detail?: string;
}

export interface SessionReconnectMetadata {
  error?: string | null;
  errorCode?: string | null;
  attempt?: number;
  nextRetryAt?: string | number | null;
  // "suspect" while a connected session's heartbeats go unanswered.
  liveness?: string | null;
  staleConfig?: boolean | null;
}

export type SessionRuntimeInfo = SessionInfo & SessionReconnectMetadata;
export type SessionStatusEvent = BaseSessionStatusEvent & SessionReconnectMetadata;

export interface ToastAction {
  label: string;
  onSelect: () => void;
}

// CloseTabReport tells a caller of closeTab what happened beyond the local close: a kill that could not reach the
// host, so the process still runs and stays listed in Background sessions.
export interface CloseTabReport {
  remoteKillSkipped?: boolean;
}

export interface ToastItem {
  id: number;
  kind: "info" | "warning" | "error" | "success";
  text: string;
  action?: ToastAction;
  // detail is the raw technical text, shown only after the user opens "Details".
  detail?: string;
  // duration is the full auto-dismiss time; remaining is what was left when the timer last started or was held.
  // The countdown bar draws from them, and held freezes it while the timer is paused.
  duration?: number;
  remaining?: number;
  held?: boolean;
  // A persistent toast has no timer and stays until the user dismisses it; newer toasts never push it out.
  persistent?: boolean;
  // The group of a persistent toast: a newer one of the same group replaces it and counts how many there were.
  group?: string;
  repeat?: number;
}

export interface ToastOptions {
  // Keeps the toast until dismissed. At most one persistent toast per group is shown (the text when no group is given),
  // so they cannot fill the stack.
  persistent?: boolean;
  group?: string;
}

export interface TextPromptState {
  message: string;
  value: string;
  multiLine?: boolean;
  secret?: boolean;
  resolve: (v: string | null) => void;
}

export interface AppDialogState {
  kind: "ask" | "confirm" | "message";
  message: string;
  title?: string;
  level: "info" | "warning";
  confirmLabel?: string;
  // Whether the confirm button is red; the warning level decides when unset.
  danger?: boolean;
  resolve: (v: boolean) => void;
}

export interface AppChoiceOption {
  key: string;
  label: string;
  hint?: string;
  danger?: boolean;
  primary?: boolean;
}

export interface AppChoiceState {
  title: string;
  message: string;
  options: AppChoiceOption[];
  level: "info" | "warning";
  rememberLabel?: string;
  focusCancel?: boolean;
  resolve: (v: string | null, remember: boolean) => void;
}

export interface TakeoverState {
  tabId: string;
  jobId?: string;
  token: string;
  task: string;
  allowWrite: boolean;
  startedAt: number;
  /** The backend reported the run paused at a safe point; resume continues the same job. */
  paused?: boolean;
  /** A pause, resume or reclaim request the backend has not settled yet. */
  control?: "pausing" | "resuming" | "reclaiming";
}

// AI board groups by workspace: each workspace gets one tab group, each tab bound to an independent conversation.
export interface AiDockTab {
  id: string;
  title: string;
  conversationId?: string;
  draft?: string;
  // A title the user typed; automatic and regenerated titles never replace it.
  renamedByUser?: boolean;
}

export interface AiBoard {
  tabs: AiDockTab[];
  activeTabId: string | null;
}

export type BroadcastTargetStatus = "pending" | "sent" | "skipped" | "failed";

export interface BroadcastTargetReport {
  status: BroadcastTargetStatus;
  reason: string | null;
}

export interface BroadcastOrigin {
  workspaceId: string;
  storeTabId: string;
}

export interface BroadcastState {
  origin: BroadcastOrigin;
  targetIds: string[];
  generation: number;
  results: Record<string, BroadcastTargetReport>;
}

export interface BroadcastConfig {
  origin: BroadcastOrigin;
  targetIds: string[];
}

export interface BroadcastTargetUpdate extends BroadcastTargetReport {
  targetId: string;
}

// WorkspaceDocks is whether a workspace last showed the left sidebar and the AI dock on this device.
export interface WorkspaceDocks {
  leftOpen: boolean;
  rightOpen: boolean;
}

export interface UiState {
  leftOpen: boolean;
  leftMode: LeftMode;
  // leftOverride is the user's switch of a host workspace sidebar from its file tree to the asset tree or credentials.
  // It stays across workspace switches and work in the main area until the user opens a host (connectFocusRevision) or
  // picks the file tree again from the rail; it is not persisted across restarts.
  leftOverride: LeftMode | null;
  setLeftOverride: (m: LeftMode | null) => void;
  rightOpen: boolean;
  // workspaceDocks remembers leftOpen/rightOpen per workspace id; leftOpen/rightOpen are the active workspace's.
  workspaceDocks: Record<string, WorkspaceDocks>;
  themeMode: ThemeMode;
  resolvedTheme: ResolvedTheme;
  setThemeMode: (m: ThemeMode) => void;
  workspaces: Workspace[];
  activeWorkspaceId: string | null;
  activeProject: ProjectFocus;
  projectInventory: ProjectInventory | null;
  setActiveProject: (focus: ProjectFocus) => void;
  setProjectInventory: (inventory: ProjectInventory) => void;
  sessions: SessionRuntimeInfo[];
  aiBusy: boolean;
  takeover: TakeoverState | null;
  setTakeover: (t: TakeoverState | null) => void;
  aiBoards: Record<string, AiBoard>;
  aiAccountEpoch: number;
  accountEpoch: number;
  advanceAccountEpoch: () => void;
  // knownAssetIds is the last authoritative asset-ID snapshot of the current
  // account epoch; knownAssetsEpoch tracks which epoch it belongs to.
  knownAssetIds: string[];
  knownAssetsEpoch: number;
  workspaceRuntime: Record<string, WorkspaceRuntime>;
  workspaceRuntimeEpoch: number;
  connectionProblems: Record<string, WorkspaceProblem>;
  getWorkspaceRuntime: (workspaceId: string) => WorkspaceRuntime | undefined;
  ensureWorkspaceRuntime: (workspaceId: string) => WorkspaceRuntime | undefined;
  updateSqlDraft: (workspaceId: string, draft: SqlDraft, expectedGeneration?: number) => void;
  recordSqlExecution: (workspaceId: string, record: SqlExecutionInput) => void;
  recordWorkspaceProblem: (workspaceId: string, problem: WorkspaceProblemInput) => void;
  recordConnectionProblem: (problem: ConnectionProblemInput) => void;
  clearConnectionProblem: (connectionKey: string) => void;
  dismissWorkspaceProblem: (workspaceId: string, problemId: number, expectedGeneration?: number) => void;
  clearSqlDraft: (workspaceId: string, expectedGeneration?: number) => void;
  ensureAiBoard: (key: string) => AiBoard;
  addAiTab: (key: string) => string;
  closeAiTab: (key: string, tabId: string, expectedEpoch?: number) => void;
  setActiveAiTab: (key: string, tabId: string) => void;
  moveAiTab: (key: string, fromIndex: number, toIndex: number) => void;
  updateAiTab: (key: string, tabId: string, patch: Partial<AiDockTab>, expectedEpoch?: number) => void;
  resetAiAccount: () => void;
  broadcast: BroadcastState | null;
  setBroadcast: (b: BroadcastConfig | null) => void;
  reportBroadcastTarget: (generation: number, update: BroadcastTargetUpdate) => void;
  modelProfilesRevision: number;
  bumpModelProfilesRevision: () => void;
  connectFocusRevision: number;
  bumpConnectFocusRevision: () => void;
  toasts: ToastItem[];
  textPrompt: TextPromptState | null;
  openTextPrompt: (s: TextPromptState) => void;
  closeTextPrompt: (v: string | null) => void;
  aiPendingRefs: RefChip[];
  // Queues a reference for the visible AI panel to pick up; an id already queued is not added twice.
  queueAiRef: (ref: RefChip) => void;
  // Atomically drains the queue so only one panel receives the references.
  takeAiPendingRefs: () => RefChip[];
  // A prompt for the visible AI composer to prefill (never send); a newer one replaces one not yet taken.
  aiPendingPrompt: string | null;
  queueAiPrompt: (text: string) => void;
  takeAiPendingPrompt: () => string | null;
  aiRulePrefill: string | null;
  setAiRulePrefill: (v: string | null) => void;
  appDialog: AppDialogState | null;
  openAppDialog: (d: AppDialogState) => void;
  closeAppDialog: (v: boolean) => void;
  appChoice: AppChoiceState | null;
  openAppChoice: (c: AppChoiceState) => void;
  closeAppChoice: (v: string | null) => void;
  cancelAccountDialogs: () => void;

  // The sidebar opened last, for this run only: a small tablet docks just that one when both are open (useOverlayDocks).
  lastDocked: "left" | "right";
  setLeftOpen: (v: boolean) => void;
  setLeftMode: (m: LeftMode) => void;
  setRightOpen: (v: boolean) => void;

  leftWidth: number;
  rightWidth: number;
  setLeftWidth: (w: number) => void;
  setRightWidth: (w: number) => void;

  terminalOsc52: boolean;
  setTerminalOsc52: (v: boolean) => void;

  // activate false finds or creates the workspace without making it the active one.
  ensureWorkspace: (spec: WorkspaceSpec, options?: { activate?: boolean }) => string;
  setActiveWorkspace: (id: string) => void;
  // mode "detach" moves every terminal to the background; a preconfirmed batch decision skips the dialog unless the
  // workspace gained something since.
  closeWorkspace: (id: string, mode?: "detach" | WorkspaceClosePreconfirmed) => Promise<boolean>;
  markDeletedAssetWorkspaces: (assetId: string) => void;
  reconcileDeletedTargets: (assets: readonly { id: string }[], epoch: number) => void;

  splitPane: (direction: SplitDirection, paneId?: string, workspaceId?: string) => string | null;
  openInLowerPane: (tab: AppTab, workspaceId?: string) => void;
  closePane: (paneId?: string, workspaceId?: string) => void;
  setActivePane: (paneId: string, workspaceId?: string) => void;
  focusPane: (direction: FocusDirection, workspaceId?: string) => string | null;
  setSplitRatio: (splitId: string, ratio: number, workspaceId?: string) => void;
  /** Workspace id to the pane zoomed to fill it. UI-only: never persisted or synced. */
  zoomedPanes: Record<string, string>;
  /** Zooms the active pane to fill its workspace, or restores the layout; false when there is nothing to zoom. */
  toggleZoomPane: (workspaceId?: string) => boolean;
  /** Restores the layout of a zoomed workspace; no-op when it is not zoomed. */
  clearZoomPane: (workspaceId: string) => void;
  /** Gives panes lined up in the same direction equal shares; false when the layout has no split to change. */
  equalizeSplits: (workspaceId?: string) => boolean;
  /** Moves a tab into another pane of its workspace, at `index` of its tabs (default: the end). */
  moveTabToPane: (tabId: string, paneId: string, index?: number) => void;
  /**
   * Splits `paneId` on `edge` and moves the tab into the new pane in one step; returns the new pane id,
   * or null (with a toast) when the split is refused.
   */
  splitPaneWithTab: (tabId: string, paneId: string, edge: PaneEdge, workspaceId?: string) => string | null;

  setActiveTab: (id: string) => void;
  // focus false adds (or refreshes) the tab without moving the active workspace, pane or tab: background creation,
  // such as an AI run's terminal, must not steal focus even for a moment, since focus subscribers act on it.
  addTab: (tab: AppTab, paneId?: string, options?: { focus?: boolean }) => void;
  closeTab: (
    id: string,
    mode?: "kill" | "detach",
    suppressErrorToast?: boolean,
    report?: CloseTabReport,
  ) => Promise<boolean>;
  updateTab: (id: string, patch: Partial<AppTab>) => void;
  migrateFileEditorLocators: (sessionId: string, from: string, to: string, kind: string) => void;
  resolveUnknownFileEditorRename: (sessionId: string, path: string, renamed: boolean) => void;
  moveTabInPane: (paneId: string, fromIndex: number, toIndex: number) => void;
  /** The workspace moved last, a new object for each move, so that its new position is read out. */
  movedWorkspace: { id: string } | null;
  moveWorkspace: (fromIndex: number, toIndex: number) => void;
  updateWorkspaceSession: (workspaceId: string, sessionId: string) => void;

  recordings: Record<string, RecordingStatus>;
  setRecordingStatus: (status: RecordingStatus) => void;
  resyncRecording: (tabId: string) => Promise<void>;
  setSessions: (s: SessionRuntimeInfo[]) => void;
  resyncSessions: (options?: { silent?: boolean }) => Promise<void>;
  resetSessions: (options?: { clearWorkspaceRuntime?: boolean }) => void;
  resetAccountWorkspaces: () => void;
  sessionResyncFailed: boolean;
  sessionResyncCompleted: boolean;
  layoutSyncCompleted: boolean;
  workspaceRestoreDismissed: boolean;
  workspaceRestoreResults: Record<string, WorkspaceRestoreResult>;
  dismissWorkspaceRestoreBanner: () => void;
  setAiBusy: (v: boolean) => void;
  pushToast: (kind: ToastItem["kind"], text: string, action?: ToastAction, options?: ToastOptions) => void;
  dismissToast: (id: number) => void;
  // Hovering or focusing a toast holds its timer; releasing restarts the remaining time.
  holdToast: (id: number) => void;
  releaseToast: (id: number) => void;

  connectingAssetIds: string[];

  connectProgress: Record<string, ConnectProgressEvent>;
  setConnectProgress: (assetId: string, progress: ConnectProgressEvent | null) => void;
  helperProgress: Record<string, HelperProgressEvent>;
  helperOperations: HelperOperationState;
  helperOperationTabs: Record<string, string>;
  helperOperationIntents: Record<string, { kind: HelperOperationKind; originalTabId?: string; sequence: number }>;
  helperRetries: Record<string, { tabId: string; operationId: string }>;
  registerHelperOperationIntent: (tabId: string, kind: HelperOperationKind, originalTabId?: string) => void;
  setHelperProgress: (progress: HelperProgressEvent | null) => void;
  cancelHelperOperation: (tabId: string) => Promise<void>;
  retryHelperOperation: (tabId: string) => Promise<void>;
  continueHelperOrdinary: (tabId: string, remember?: boolean) => Promise<void>;
  failHelperRestore: (tabId: string, message?: string) => void;
  dismissHelperOperation: (tabId: string, operationId?: string) => void;
}

export interface SessionStatusEvidence {
  version: number;
  status: SessionInfo["status"];
  error: string | null;
  errorCode: string | null;
  attempt: number | undefined;
  nextRetryAt: string | number | null | undefined;
  engagedVersion: number;
}

export interface ConnectAssetInput {
  id: string;
  name: string;
  kind: string;
  credId?: string | null;
}

export interface ConnectAssetOptions {
  silent?: boolean;
  preserveUserFocus?: boolean;
  // openTerminal opens a terminal with the new workspace; quick connections use it, host clicks do not.
  openTerminal?: boolean;
  // newConnection opens another remote desktop workspace for an asset that already has one, instead of showing it.
  newConnection?: boolean;
}

export type ConnectOutcome =
  | { ok: true }
  | { ok: false; error?: string; canceled?: boolean };

export interface RestoreWorkspaceOptions {
  preserveUserFocus?: boolean;
  // The user did not ask for this connection.
  automatic?: boolean;
}

export type SaveQuickConnectOutcome = ConnectOutcome & {
  asset?: Awaited<ReturnType<typeof assetApi.create>>;
  problemKey: string;
};

export interface SessionReconnectError extends Error {
  code?: string;
  attempt?: number;
  nextRetryAt?: string | number | null;
}

export type UiSet = StoreApi<UiState>["setState"];
export type UiGet = StoreApi<UiState>["getState"];
