import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore, type MouseEvent as ReactMouseEvent } from "react";
import { useCollapseOnOverflow } from "./toolbarCollapse";
import { XtermView, type TerminalHandle, type TerminalLinkMenuRequest, type TerminalSearchApi } from "./XtermView";
import { SEARCH_HIGHLIGHT_LIMIT, type TerminalSearchFlags, type TerminalSearchResults } from "./xtermAddons";
import { EARLIER_HISTORY_PANEL_ATTRIBUTE, EarlierHistory } from "./EarlierHistoryPanel";
import { NO_TERMINAL_HISTORY, terminalHistoryInfo, type TerminalHistoryInfo } from "./earlierHistory";
import { cleanTerminalLink, displayTerminalLink, planTerminalLink } from "./terminalLinks";
import type { DetectedTarget } from "./terminalLinkProvider";
import { buildTargetMenu } from "./terminalTargetMenu";
import { hostToolsSupported } from "../explorer/assetKindFields";
import { terminalIntegrations } from "./terminalIntegrations";
import { TerminalLinkPanel } from "./TerminalLinkPanel";
import { registerTerminalLinkSource } from "./terminalLinkRegistry";
import type { ExtractedLink } from "./terminalLinkProvider";
import { AssetEditor } from "../../app/lazyPanels";
import { Lazy } from "../../ui/LazyBoundary";
import { openHostDetail } from "../hosts/hostDetail";
import { TerminalCommandBlocks } from "./TerminalCommandBlocks";
import { SessionSidebar } from "./SessionSidebar";
import { useSessionSidebarHost } from "./sessionSidebarHost";
import { setSessionSidebarOpen, getCtrlVPaste, useSessionSidebarOpen } from "../../app/preferences";
import { FollowerSizeBadge } from "./FollowerSizeBadge";
import { PreviewGuestsBadge } from "./PreviewGuestsBadge";
import type { FollowerScale, FollowerZoomChoice } from "./followerScale";
import { SizeOverrideGuard } from "./sizeOverrideGuard";
import { TerminalKeysBar } from "./TerminalKeysBar";
import { takeTapForComposer } from "./terminalInputMode";
import { Cwd } from "./Cwd";
import { startTerminalQuickSelect } from "./terminalTargets";
import { PersistenceHintBar } from "./PersistenceHintBar";
import { PortDiscoveryBanner } from "../preview/PortDiscoveryBanner";
import { persistenceHint, persistenceHintFailure, persistenceHintKey, persistenceHintMessage, persistenceHintNote } from "./persistenceHint";
import {
  dismissPersistenceHint,
  forgetPersistenceHints,
  prunePersistenceHints,
  publishPersistenceTab,
  usePersistenceDismissals,
} from "./persistenceHintStore";
import { localDurableEnabled, useLocalHelperStatus } from "./localHelperStatus";
import { showSettingsSection } from "../settings/settingsNavigation";
import { HelperOperationDialog } from "./HelperOperationDialog";
import { replacedText } from "./HelperOperationView";
import { resolveWinrmMode } from "./terminalPolicy";
import { splitAllowedForHeight } from "./workspaceLayout";
import {
  BroadcastInputQueue,
  broadcastRiskMessage,
  collectBroadcastCandidates,
  getBroadcastConfirmationChallenge,
  localRemoteMix,
  quickBroadcastIds,
} from "./broadcast";
import { BroadcastStrip } from "./BroadcastPanel";
import { BroadcastPickerModal } from "./BroadcastPickerModal";
import { PreviewShareMenu } from "../sharing/PreviewShareMenu";
import { ProductionConfirmationDialog } from "../execbatch/ProductionConfirmationDialog";
import { ProductionWriteRiskNotice } from "../production/ProductionWarning";
import { useAssetProductionClassification } from "../production/productionSettings";
import type { CommandBlock } from "./commandBlocks";
import { StickyCommandHeader } from "./StickyCommandHeader";
import { FailedCommandChip, failedCommandBlock } from "./FailedCommandChip";
import { AiCommandPrompt, type AiCommandContext } from "./AiCommandPrompt";
import { insertCommandAtPrompt, registerTerminalBufferProbe, type CommandInsertTarget } from "./insertCommand";
import { explainCommandBlock } from "./commandBlockActions";
import { askAiAboutSelection } from "./selectionRef";
import { commandShortcutActive } from "./commandShortcuts";
import { localSessionIsMac, localSessionIsWindows } from "../../app/platform";
import {
  terminalApi,
  fsApi,
  assetApi,
  syncApi,
  type HelperOperationResult,
  type HelperReplaceFailureInfo,
} from "../../ipc/commands";
import type { BroadcastEnvironmentConfirmation, BroadcastProductionChallenge } from "../production/productionChallenge";
import {
  listenEvent,
  EVENTS,
  EventVersionGate,
  type PreviewViewerInfo,
  type TerminalControlEvent,
  type TerminalInputSourceEvent,
  type TerminalThrottledEvent,
} from "../../ipc/events";
import { onEventsResync } from "../../ipc/webTransport";
import { clientId, WEB } from "../../ipc/env";
import { reattachLostTabs } from "./backgroundSessionsAccess";
import { ATTACH_CONFIRM_DELAY_MS, ATTACH_RETRY_DELAYS_MS, isRecoverableAttachCode } from "./attachRecovery";
import { nextTabId, openTerminalTab, takePendingDirectory, sessionStatusText, isSessionSuspect, confirmSuspectReconnect, connectProgressText, reconnectLiveSession, reconnectWorkspaceConnection, requestCloseTab, useUi, fallbackTerminalReason, useKnownDurableReadiness, findTab, isUnconfirmedDurableExit, type AppTab, type BroadcastState, type Workspace } from "../../app/store";
import { applyRemoteTabTitleToView, reconcileBackendTabTitle, resetTerminalView } from "../../app/terminalViewStore";
import { directoryCommandFor } from "../files/pathUtils";
import { formatBinding, matchKeybinding, useKeybindings } from "../../app/keybindings";
import { pasteShortcutLabel } from "./pasteShortcut";
import { disconnectSessionWithConfirm } from "./sessionDisconnect";
import { createOsc52Handler } from "./oscHandlers";
import {
  bytesToBase64,
  displayFileName,
  MAX_PASTE_FILE_BYTES,
  markdownFileLink,
  pasteFileExtension,
  randomizedPasteFileName,
  splitOversizedFiles,
  TERMINAL_CONTROL,
  uniquePasteFileNames,
} from "./imagePaste";
import { DEFAULT_PASTE_DIRS, joinPastePath, pasteDirSettings, terminalPastePath, type PasteDirSettings } from "./pasteUploadDir";
import { fileChunkSource, UPLOAD_CHUNK_SIZE, uploadChunked } from "../files/chunkedUpload";
import { createTransferTaskId } from "../files/transferTaskId";
import { confirmMultilinePaste } from "./terminalPaste";
import {
  THROTTLE_RECOVERED_MS,
  THROTTLE_RESYNC_MS,
  throttleStateFrom,
  throttleView,
  type ThrottleState,
} from "./terminalThrottle";
import type { TerminalStreamBacklog } from "./terminalStream";
import { ask, askChoice, finishSave, pickSavePath, promptText } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { copyText, readText } from "../../ui/clipboard";
import { copyTextWithToast } from "../../ui/copyWithToast";
import { hasActiveOverlay, isEditableTarget, isImeKeyEvent } from "../../ui/DialogHost";
import { clipText } from "../../ui/textClip";
import { ContextMenu, type ContextMenuState, type MenuItem } from "../../ui/ContextMenu";
import {
  IconArrowDown,
  IconArrowUp,
  IconClose,
  IconCommand,
  IconCopy,
  IconEdit,
  IconEye,
  IconGlobe,
  IconList,
  IconPanelRight,
  IconMergeH,
  IconPlug,
  IconSettings,
  IconRefresh,
  IconSave,
  IconSearch,
  IconSparkles,
  IconSplitH,
  IconSplitV,
  IconZap,
} from "../../ui/icons";
import { t as tr } from "../../i18n";

export interface TerminalPaneProps {
  sessionId: string;
  title: string;
  winrm?: boolean;
  containerId?: string;
  storeTabId: string;
  resumeTabId?: string;
  visible?: boolean;
}

const ENCODINGS = ["utf-8", "gbk", "gb18030", "big5", "latin1"];
const SEARCH_DEBOUNCE_MS = 150;
// How long the AI input marker stays after the AI last typed into the terminal.
export const AI_INPUT_MARK_MS = 4_000;

function regexSyntaxError(pattern: string): string | null {
  try {
    new RegExp(pattern, "g");
    return null;
  } catch (e) {
    return describeError(e);
  }
}

function searchCountLabel(results: TerminalSearchResults): string {
  if (results.resultCount === 0) return tr("无结果");
  const total = results.resultCount >= SEARCH_HIGHLIGHT_LIMIT ? `${SEARCH_HIGHLIGHT_LIMIT}+` : String(results.resultCount);
  if (results.resultIndex < 0) return tr("{count} 个匹配", { count: total });
  return `${results.resultIndex + 1}/${total}`;
}

type TerminalRecovery =
  // nextAt is when the next attempt starts, null while one runs.
  | { phase: "retrying"; attempt: number; nextAt: number | null }
  // unlisted: the host's helper answered but did not list the terminal; that is not proof it ended.
  | { phase: "exhausted"; unlisted?: boolean }
  | { phase: "ended" };

function findWorkspacePane(
  workspaces: Workspace[],
  storeTabId: string,
): { wsId: string; paneId: string } | null {
  for (const w of workspaces) {
    for (const p of w.panes) {
      if (p.tabs.some((t) => t.id === storeTabId)) return { wsId: w.id, paneId: p.id };
    }
  }
  return null;
}

function findStoreTab(workspaces: Workspace[], storeTabId: string): AppTab | undefined {
  for (const w of workspaces) {
    for (const p of w.panes) {
      const tab = p.tabs.find((t) => t.id === storeTabId);
      if (tab) return tab;
    }
  }
  return undefined;
}

interface BroadcastContext {
  generation: number;
  targetIds: string[];
}

interface PendingBroadcastConfirmation {
  sequence: number;
  data: string;
  generation: number;
  challenge: BroadcastProductionChallenge;
}

function readBroadcastContext(
  state: {
    workspaces: Workspace[];
    activeWorkspaceId: string | null;
    broadcast: BroadcastState | null;
  },
  storeTabId: string,
): BroadcastContext | null {
  const broadcast = state.broadcast;
  if (
    !broadcast ||
    broadcast.origin.storeTabId !== storeTabId ||
    state.activeWorkspaceId !== broadcast.origin.workspaceId
  ) {
    return null;
  }
  const workspace = state.workspaces.find((item) => item.id === broadcast.origin.workspaceId);
  const pane = workspace?.panes.find((item) => item.id === workspace.activePaneId);
  if (!pane || pane.activeTabId !== storeTabId || !pane.tabs.some((tab) => tab.id === storeTabId)) {
    return null;
  }
  return { generation: broadcast.generation, targetIds: broadcast.targetIds };
}

function canPlaceOverlayFocus(pane: HTMLElement | null): boolean {
  if (hasActiveOverlay()) return false;
  const active = document.activeElement;
  if (!(active instanceof HTMLElement) || active === document.body) return true;
  if (active.closest(".nx-overlay, .nx-menu, .nx-modal, .nx-command-modal")) return false;
  if (isEditableTarget(active)) return false;
  const activePane = active.closest(".nx-pane");
  if (activePane && activePane !== pane) return false;
  return true;
}

function replaceFailureFromError(error: unknown): HelperReplaceFailureInfo | null {
  if (!error || typeof error !== "object") return null;
  if ((error as { code?: unknown }).code !== "helper_replace_failed") return null;
  const detail = (error as { detail?: unknown }).detail;
  if (!detail || typeof detail !== "object") return null;
  const candidate = detail as Partial<HelperReplaceFailureInfo>;
  if (typeof candidate.stage !== "string") return null;
  return {
    stage: candidate.stage,
    stopped: candidate.stopped === true,
    forced: candidate.forced === true,
    rolledBack: candidate.rolledBack === true,
    cause: typeof candidate.cause === "string" ? candidate.cause : undefined,
  };
}

function rollbackResultFromError(error: unknown): HelperOperationResult | null {
  if (!error || typeof error !== "object") return null;
  const detail = (error as { detail?: unknown }).detail;
  if (!detail || typeof detail !== "object") return null;
  const candidate = detail as Partial<HelperOperationResult>;
  if (typeof candidate.sessionId !== "string" || candidate.update?.rolledBack !== true) return null;
  return candidate as HelperOperationResult;
}

// Desktop read-only preview depends on a logged-in server account ("account sync" link): a shared singleton polls
// syncApi.status; the first subscribing TerminalPane starts it and it stops after all unmount; login/disconnect
// reflects in the entry's visibility within at most PREVIEW_STATUS_POLL_MS. TerminalPane's mount environment does not guarantee
// a react-query Provider, so useQuery is not used. Transport has only web/desktop values;
// only WEB is used here (some existing tests' env mocks lack the DESKTOP export). A logged-out desktop
// returns false and TerminalPane does not render the preview menu entry, i.e. the gating formula
// (WEB || (DESKTOP && logged in)) && kernelTabId.
const PREVIEW_STATUS_POLL_MS = 5_000;

let previewStatusLoggedIn = false;
let previewStatusKnown = false;
const previewStatusListeners = new Set<() => void>();
let previewStatusTimer: ReturnType<typeof setInterval> | null = null;

async function pollPreviewStatus(): Promise<void> {
  let loggedIn = false;
  try {
    loggedIn = (await syncApi.status()).loggedIn;
  } catch {
    loggedIn = false;
  }
  if (previewStatusKnown && loggedIn === previewStatusLoggedIn) return;
  previewStatusLoggedIn = loggedIn;
  previewStatusKnown = true;
  for (const listener of previewStatusListeners) listener();
}

function subscribePreviewStatus(listener: () => void): () => void {
  if (WEB) return () => {};
  previewStatusListeners.add(listener);
  if (previewStatusTimer === null) {
    void pollPreviewStatus();
    previewStatusTimer = setInterval(() => void pollPreviewStatus(), PREVIEW_STATUS_POLL_MS);
  }
  return () => {
    previewStatusListeners.delete(listener);
    if (previewStatusListeners.size === 0 && previewStatusTimer !== null) {
      clearInterval(previewStatusTimer);
      previewStatusTimer = null;
    }
  };
}

export function usePreviewShareEnabled(): boolean {
  const loggedIn = useSyncExternalStore(subscribePreviewStatus, () => previewStatusLoggedIn);
  return WEB || loggedIn;
}

// PasteUploadRun tracks one paste upload so the banner can cancel it: the flag stops further files and the current
// transfer attempt is cancelled on the backend.
interface PasteUploadRun {
  cancelled: boolean;
  transfer: { taskId: string; attemptId: string } | null;
}

// randomPasteToken is the unguessable suffix of a file uploaded without a private directory.
function randomPasteToken(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(6)), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

class PasteUploadCancelled extends Error {
  constructor() {
    super("cancelled");
  }
}

export function TerminalPane({
  sessionId,
  title,
  winrm,
  containerId,
  storeTabId,
  resumeTabId,
  visible,
}: TerminalPaneProps) {
  const [kernelTabId, setKernelTabId] = useState<string | null>(null);
  const previewShareEnabled = usePreviewShareEnabled();
  // The overflow menu opens the preview panel by bumping the counter; the active flag keeps sharing visible on the button.
  const [previewOpenRequest, setPreviewOpenRequest] = useState(0);
  const [previewActive, setPreviewActive] = useState(false);
  const [searchOpen, setSearchOpen] = useState(false);
  const [linkPanel, setLinkPanel] = useState<ExtractedLink[] | null>(null);
  const [query, setQuery] = useState("");
  const [searchFlags, setSearchFlags] = useState<TerminalSearchFlags>({ caseSensitive: false, wholeWord: false, regex: false });
  const [searchResults, setSearchResults] = useState<TerminalSearchResults | null>(null);
  // Narrow panes fold the option toggles into one popover so the input keeps its width.
  const [searchOptionsOpen, setSearchOptionsOpen] = useState(false);
  const searchOptionsRef = useRef<HTMLDivElement>(null);
  const [encoding, setEncoding] = useState("utf-8");
  const [blocks, setBlocks] = useState<CommandBlock[]>([]);
  const [blocksOpen, setBlocksOpen] = useState(false);
  // The block pinned at the top while its command line is scrolled away, and the failed block whose chip was closed.
  const [stickyBlockIndex, setStickyBlockIndex] = useState<number | null>(null);
  const [dismissedFailure, setDismissedFailure] = useState<number | null>(null);
  const [aiCommandOpen, setAiCommandOpen] = useState(false);
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const [assetDraft, setAssetDraft] = useState<{ kind: "ssh"; name: string; host: string; port: number } | null>(null);
  const [control, setControl] = useState<{
    sizeOwner: string | null;
    subscribers: number;
    viewers: number;
    exited?: boolean;
  } | null>(null);
  // The preview-link viewers of this tab, the guest client holding input control, and when guests may type again
  // after a take-back; null while nobody watches through a preview link.
  const [previewGuests, setPreviewGuests] = useState<{
    viewers: PreviewViewerInfo[];
    guestControl?: string;
    blockedUntil?: number;
  } | null>(null);
  const [remoteGrid, setRemoteGrid] = useState<{
    cols: number;
    rows: number;
    revision: number;
  } | null>(null);
  const [throttle, setThrottle] = useState<ThrottleState | null>(null);
  // When the AI last typed into this terminal; the marker shows for AI_INPUT_MARK_MS after it.
  const [aiInputAt, setAiInputAt] = useState<number | null>(null);
  // While another device owns the PTY size: how this view scales the grid, and whether it fits the rows only.
  const [followerScale, setFollowerScale] = useState<FollowerScale | null>(null);
  const [followerZoom, setFollowerZoom] = useState<FollowerZoomChoice>("auto");
  const [streamBacklog, setStreamBacklog] = useState<TerminalStreamBacklog | null>(null);
  const [, setThrottleTick] = useState(0);
  const [switching, setSwitching] = useState(false);
  // How this pane restores its terminal while the host session is connected but the attach failed (see
  // attachRecovery): retrying by the same terminal id, out of automatic attempts, or ended on proof from the host.
  // While the host is not connected there is nothing to restore: the pane waits and the workspace bar reconnects.
  const [recovery, setRecovery] = useState<TerminalRecovery | null>(null);
  const recoveryRun = useRef({ attempt: 0, misses: 0, timer: null as number | null, generation: 0 });
  // Set when this pane marked the terminal ended, so a later successful attach takes that mark back.
  const endedByRecovery = useRef(false);
  const attachDead = recovery?.phase === "exhausted" || recovery?.phase === "ended";
  const [recoveryNow, setRecoveryNow] = useState(() => Date.now());
  const [execInterrupted, setExecInterrupted] = useState(false);
  const [reconnecting, setReconnecting] = useState(false);
  const [epoch, setEpoch] = useState(0);
  const [cwd, setCwd] = useState<string | null>(null);
  const [durable, setDurable] = useState(false);
  const [historyInfo, setHistoryInfo] = useState<TerminalHistoryInfo>(NO_TERMINAL_HISTORY);
  const [forceRegular, setForceRegular] = useState(false);
  const [ordinaryStarting, setOrdinaryStarting] = useState(false);
  const [helperActionBusy, setHelperActionBusy] = useState(false);
  const [helperActionLabel, setHelperActionLabel] = useState(tr("正在处理…"));
  const [helperPanelOpen, setHelperPanelOpen] = useState(false);
  const [helperStatusLoading, setHelperStatusLoading] = useState(false);
  const [helperReady, setHelperReady] = useState(false);
  const [helperDetails, setHelperDetails] = useState<HelperOperationResult | null>(null);
  const [replaceFailure, setReplaceFailure] = useState<HelperReplaceFailureInfo | null>(null);
  const [helperPanelError, setHelperPanelError] = useState<string | null>(null);
  const [offlinePath, setOfflinePath] = useState<string | null>(null);
  const [imagePaste, setImagePaste] = useState<{
    phase: "uploading" | "success" | "error";
    message: string;
    cancellable?: boolean;
  } | null>(null);
  const pasteUploadRef = useRef<PasteUploadRun | null>(null);
  const [broadcastPickerOpen, setBroadcastPickerOpen] = useState(false);
  const me = clientId();
  const resumeRef = useRef(resumeTabId);
  const resumePropRef = useRef(resumeTabId);
  if (resumePropRef.current !== resumeTabId) {
    resumePropRef.current = resumeTabId;
    if (resumeTabId !== kernelTabId) resumeRef.current = resumeTabId;
  }
  const resumeAttemptedRef = useRef(false);
  const writeErrorAt = useRef(0);
  const [broadcastQueue] = useState(() => new BroadcastInputQueue());
  const [broadcastConfirmation, setBroadcastConfirmation] = useState<PendingBroadcastConfirmation | null>(null);
  const broadcastConfirmationRef = useRef<PendingBroadcastConfirmation | null>(null);
  const pendingBroadcastConfirmations = useRef<PendingBroadcastConfirmation[]>([]);
  const broadcastConfirmationSequence = useRef(0);
  const broadcastConfirmationEpoch = useRef(0);
  const broadcastConfirmingRef = useRef(false);
  const broadcastVisibleRef = useRef(visible !== false);
  broadcastVisibleRef.current = visible !== false;
  const controlRefreshGen = useRef(0);
  const kernelTabIdRef = useRef<string | null>(null);
  kernelTabIdRef.current = kernelTabId;
  const searchApi = useRef<TerminalSearchApi | null>(null);
  const handleRef = useRef<TerminalHandle | null>(null);
  const composerRef = useRef<HTMLInputElement | null>(null);
  const paneRef = useRef<HTMLDivElement>(null);
  const searchInputRef = useRef<HTMLInputElement>(null);
  const searchRegexError = searchFlags.regex && query ? regexSyntaxError(query) : null;
  // "refresh" re-runs the term from the current match (typing, toggles); next/previous step to another match.
  const runSearch = (direction: "next" | "previous" | "refresh", text = query) => {
    const api = searchApi.current;
    if (!api) return;
    if (!text || (searchFlags.regex && regexSyntaxError(text))) {
      api.clear();
      setSearchResults(null);
      return;
    }
    if (direction === "previous") {
      api.findPrevious(text, searchFlags);
      return;
    }
    if (direction === "refresh") api.clear();
    api.findNext(text, searchFlags);
  };
  const runSearchRef = useRef(runSearch);
  runSearchRef.current = runSearch;
  // Searching for the term already shown steps to its next match; a new term searches as typing does.
  const searchFor = (text: string) => {
    if (searchOpen && text === query) runSearch("next", text);
    else setQuery(text);
    setSearchOpen(true);
  };
  const searchOpenRef = useRef(searchOpen);
  searchOpenRef.current = searchOpen;
  const searchForRef = useRef(searchFor);
  searchForRef.current = searchFor;
  const exitedCloseBtnRef = useRef<HTMLButtonElement>(null);
  const exitedMayRun = useUi((s) => {
    for (const w of s.workspaces) for (const p of w.panes) {
      const t = p.tabs.find((x) => x.id === storeTabId);
      if (t) return isUnconfirmedDurableExit(t) && !t.containerId;
    }
    return false;
  });
  const [reattaching, setReattaching] = useState(false);
  const reattachExited = useCallback(async () => {
    setReattaching(true);
    try {
      const outcome = await reattachLostTabs([storeTabId]);
      if (outcome.waiting > 0) useUi.getState().pushToast("info", tr("主机未连接，请先重新连接再接管"));
      if (outcome.failed > 0) useUi.getState().pushToast("error", tr("未能重新接管：{value}", { value: outcome.error ?? tr("未知错误") }));
    } finally {
      setReattaching(false);
    }
  }, [storeTabId]);
  const openBackgroundSessions = useCallback(() => {
    if (!sessionId) return;
    const found = findTab(storeTabId);
    useUi.getState().addTab({
      id: `background-${found?.ws.id ?? sessionId}`,
      kind: "background",
      title: tr("后台会话"),
      sessionId,
      closable: true,
    });
  }, [sessionId, storeTabId]);
  const reconnectBtnRef = useRef<HTMLButtonElement>(null);
  const reconnectBusyRef = useRef(false);
  const switchingTimerRef = useRef<number | null>(null);
  const wasVisibleRef = useRef(visible !== false);
  const pushToast = useUi((s) => s.pushToast);
  const sessionKind = useUi((s) => s.sessions.find((x) => x.id === sessionId)?.kind);
  const storeTabDurable = useUi((s) => findStoreTab(s.workspaces, storeTabId)?.durable);
  const localHelper = useLocalHelperStatus(sessionKind === "local" && !WEB);
  const sessionAssetId = useUi((s) => s.sessions.find((x) => x.id === sessionId)?.assetId);
  const sessionStatus = useUi((s) => s.sessions.find((x) => x.id === sessionId)?.status);
  const sessionRecordSettled = useUi((s) =>
    s.sessionResyncCompleted && !s.workspaces.find((w) => w.id === findWorkspacePane(s.workspaces, storeTabId)?.wsId)?.restorePending,
  );
  const sessionLiveness = useUi((s) => s.sessions.find((x) => x.id === sessionId)?.liveness);
  const productionClassification = useAssetProductionClassification(sessionAssetId);
  const staleConfig = useUi((s) => s.sessions.find((x) => x.id === sessionId)?.staleConfig === true);
  const execTabAssetId = useUi((s) => s.workspaces.flatMap((w) => w.panes).flatMap((p) => p.tabs).find((tab) => tab.id === storeTabId)?.assetId);
  const execAttachedSessionRef = useRef(sessionId);
  const helperDetailsSessionRef = useRef(sessionId);
  helperDetailsSessionRef.current = sessionId;
  const previousHelperSessionRef = useRef(sessionId);
  const helperRequestGenerationRef = useRef(0);
  const nextHelperRequestGeneration = () => {
    helperRequestGenerationRef.current += 1;
    return helperRequestGenerationRef.current;
  };
  const helperRequestIsCurrent = (generation: number, requestSessionId: string) =>
    helperRequestGenerationRef.current === generation && helperDetailsSessionRef.current === requestSessionId;
  const execTargetAssetRef = useRef(execTabAssetId ?? sessionAssetId);
  if (execTargetAssetRef.current === undefined && sessionAssetId !== undefined) {
    execTargetAssetRef.current = sessionAssetId;
  }
  const execTargetMatches = sessionAssetId !== undefined && sessionAssetId === execTargetAssetRef.current;
  const connectProgress = useUi((s) =>
    sessionAssetId ? s.connectProgress[sessionAssetId] : undefined,
  );
  const helperOperation = useUi((s) => s.helperOperations.operations[storeTabId]);
  const regularReason = useUi((s) => findStoreTab(s.workspaces, storeTabId)?.regularReason);
  const tabShell = useUi((s) => findStoreTab(s.workspaces, storeTabId)?.shell);
  const helperRetryPending = useUi((s) => s.helperRetries[sessionId]?.tabId === storeTabId);
  const sessionName = useUi((s) => s.sessions.find((x) => x.id === sessionId)?.name) ?? title;
  const recording = useUi((s) => (kernelTabId ? s.recordings[kernelTabId] : undefined));
  const workspaceId = useUi(
    (s) => findWorkspacePane(s.workspaces, storeTabId)?.wsId ?? null,
  );
  const sidebarOpen = useSessionSidebarOpen();
  const [paneNarrow, setPaneNarrow] = useState(false);
  const paneNarrowRef = useRef(false);
  paneNarrowRef.current = paneNarrow;
  const myPaneId = useUi(
    (s) => findWorkspacePane(s.workspaces, storeTabId)?.paneId ?? null,
  );
  const paneIsActive = useUi((s) =>
    Boolean(workspaceId && myPaneId && s.workspaces.find((w) => w.id === workspaceId)?.activePaneId === myPaneId),
  );
  const hostPaneId = useSessionSidebarHost((s) => (workspaceId ? (s.hosts[workspaceId] ?? null) : null));
  const hostFits = useSessionSidebarHost((s) => (hostPaneId ? s.reports[hostPaneId]?.wide === true : false));
  const sidebarEligible = visible !== false && !paneNarrow;
  const sidebarShown = sidebarOpen && sidebarEligible && myPaneId !== null && myPaneId === hostPaneId;
  const sidebarCtl = useRef({ shown: false, workspaceId: null as string | null, paneId: null as string | null });
  sidebarCtl.current = { shown: sidebarShown, workspaceId, paneId: myPaneId };
  const broadcastCount = useUi((s) => {
    const wsId = findWorkspacePane(s.workspaces, storeTabId)?.wsId;
    const bc = s.broadcast;
    if (!wsId || !bc || bc.origin.workspaceId !== wsId || bc.origin.storeTabId !== storeTabId) return 0;
    return bc.targetIds.length;
  });
  const memberBroadcastCount = useUi((s) => {
    const found = findWorkspacePane(s.workspaces, storeTabId);
    const bc = s.broadcast;
    if (!found || !bc || bc.origin.workspaceId !== found.wsId || bc.origin.storeTabId !== storeTabId) return 0;
    const members = new Set(bc.targetIds);
    return collectBroadcastCandidates(s.workspaces, s.sessions).filter(
      (candidate) => members.has(candidate.storeTabId) && candidate.eligible,
    ).length;
  });
  const broadcastRevision = useUi(
    (state) => readBroadcastContext(state, storeTabId)?.generation ?? null,
  );
  const [assetEncoding, setAssetEncoding] = useState<string | null>(null);
  useEffect(() => {
    if (!sessionAssetId || typeof assetApi.list !== "function") return;
    let cancelled = false;
    void assetApi
      .list()
      .then((assets) => {
        if (cancelled) return;
        const raw = assets.find((a) => a.id === sessionAssetId)?.options?.encoding;
        if (typeof raw !== "string") return;
        const value = raw.trim().toLowerCase();
        const normalized = value === "utf8" ? "utf-8" : value === "iso-8859-1" ? "latin1" : value;
        if (ENCODINGS.includes(normalized)) setAssetEncoding(normalized);
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [sessionAssetId]);
  const encodingTouchedRef = useRef(false);
  useEffect(() => {
    if (assetEncoding && !encodingTouchedRef.current) setEncoding(assetEncoding);
  }, [assetEncoding]);
  const effectiveWinrm = resolveWinrmMode(winrm, sessionKind);
  const statusText = sessionStatusText(sessionStatus, sessionLiveness);
  const showConnectProgress =
    sessionStatus === "connecting" || sessionStatus === "reconnecting";
  const canReconnect =
    sessionStatus === "disconnected" || sessionStatus === "failed" || sessionStatus === undefined ||
    (staleConfig && sessionStatus === "connected") ||
    isSessionSuspect(sessionStatus, sessionLiveness);
  const canDisconnect =
    sessionStatus === "connected" ||
    sessionStatus === "connecting" ||
    sessionStatus === "reconnecting";
  // While the host is not connected the pane only says so: the workspace bar reconnects, and the view attaches (or
  // resumes) the terminal by itself once the host is back.
  // A session record that is gone counts as disconnected, as in the workspace bar, once the session list has loaded
  // and the workspace is not still being restored; before that the record may simply not have arrived yet.
  const hostWaiting = sessionStatus === "reconnecting" || sessionStatus === "connecting" ||
    (sessionStatus === undefined && !sessionRecordSettled);
  const hostWaitText = containerId || control?.exited || recovery?.phase === "ended" || sessionStatus === "connected"
    ? null
    : sessionStatus === "reconnecting"
      ? tr("主机重新连接中，连上后自动恢复此终端")
      : hostWaiting
        ? tr("等待主机连接…")
        : storeTabDurable === true
          ? tr("主机连接已断开。持久终端仍在主机上运行，重新连接后可继续使用")
          : storeTabDurable === false
            ? tr("主机连接已断开，临时终端已随连接结束")
            : tr("主机连接已断开，重新连接后恢复此终端");
  const blocksSupported = !effectiveWinrm;
  const bindings = useKeybindings();
  const searchBindingLabel = formatBinding(bindings.terminalSearch);
  const sessionNameRef = useRef(sessionName);
  sessionNameRef.current = sessionName;
  const osc52Handler = useRef(
    createOsc52Handler({
      enabled: () => useUi.getState().terminalOsc52,
      writeText: async (text) => copyText(text),
      authorize: async () => {
        const choice = await askChoice(
          tr("「{current}」请求写入剪贴板（OSC 52）。允许该会话写剪贴板？", { current: sessionNameRef.current }),
          {
            title: tr("剪贴板写入请求"),
            level: "warning",
            choices: [
              { key: "once", label: tr("允许本次"), hint: tr("只写入这一次，下次再询问"), primary: true },
              { key: "session", label: tr("本会话允许"), hint: tr("该终端会话内不再询问") },
              { key: "deny", label: tr("拒绝"), hint: tr("本会话内一律忽略写入请求"), danger: true },
            ],
          },
        );
        return choice === "once" || choice === "session" || choice === "deny" ? choice : null;
      },
      onError: (e) =>
        pushToast(
          "error",
          tr("「{current}」写入剪贴板失败：{value}。剪贴板权限可能被浏览器或系统拒绝。", { current: sessionNameRef.current, value: describeError(e) }),
        ),
    }),
  ).current;
  const handleOscTitle = useCallback(
    (t: string) => {
      applyRemoteTabTitleToView(storeTabId, t);
    },
    [storeTabId],
  );

  const controlSupported = !containerId && !effectiveWinrm;
  // Every attached client may type. The PTY follows the size of the client
  // that typed last; the others render the PTY size until they type.
  const ownsSize = !controlSupported || control === null || control.sizeOwner === me;
  // After other devices took the size from this view a few times in a short window, the view stops sending its
  // size, even when the backend hands it back, until the user takes it here on purpose.
  const sizeGuard = useRef(new SizeOverrideGuard()).current;
  const [sizeContended, setSizeContended] = useState(false);
  const controlOwner = control === null ? undefined : control.sizeOwner;
  // A preview guest sizing the PTY on purpose does not count as another device taking the size: it gives the size
  // back when it loses control.
  const guestControl = previewGuests?.guestControl;
  useEffect(() => {
    if (!controlSupported || controlOwner === undefined) return;
    if (sizeGuard.note(controlOwner === me, controlOwner !== null && controlOwner !== guestControl)) setSizeContended(true);
  }, [controlSupported, controlOwner, guestControl, me, sizeGuard]);
  useEffect(() => {
    sizeGuard.reset();
    setSizeContended(false);
  }, [kernelTabId, sizeGuard]);
  const canResize = ownsSize && !sizeContended;
  // Input from a follower makes the backend hand it the size once the owner has been idle for the handoff hold; the
  // control event announcing that can be lost (a sleeping window, a reconnect), which would leave this pane
  // shrunken until a manual resize. One re-read of the control state after the hold catches up.
  const followerRecheckTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const followerRecheckAt = useRef(0);
  const FOLLOWER_RECHECK_MS = 1700;
  // A follower that keeps typing without being handed the size must not poll: re-read at most this often.
  const FOLLOWER_RECHECK_GAP_MS = 5000;
  useEffect(
    () => () => {
      if (followerRecheckTimer.current !== null) clearTimeout(followerRecheckTimer.current);
    },
    [],
  );

  const refreshControl = useCallback(
    async (tabIdArg?: string) => {
      const tabId = tabIdArg ?? kernelTabId;
      if (!tabId) return;
      const gen = ++controlRefreshGen.current;
      try {
        const list = await terminalApi.listLive();
        if (gen !== controlRefreshGen.current) return;
        if (tabId !== kernelTabIdRef.current) return;
        const hit = list.find((t) => t.tabId === tabId);
        if (hit) {
          setControl({
            sizeOwner: hit.sizeOwner,
            subscribers: hit.subscribers,
            viewers: hit.viewers,
            exited: hit.exited,
          });
        } else {
          setControl((c) => (c ? { ...c, exited: undefined } : c));
        }
        useUi.getState().updateTab(storeTabId, { exited: hit?.exited });
      } catch {
      }
    },
    [kernelTabId, storeTabId],
  );

  const takeSize = useCallback(
    async (tabId: string) => {
      // Taking the size on purpose always works and lets this view send its size on its own again.
      sizeGuard.reset();
      setSizeContended(false);
      try {
        await terminalApi.takeSize(tabId);
      } catch (e) {
        pushToast("error", tr("无法改用本机尺寸：{value}", { value: describeError(e) }));
      }
      await refreshControl(tabId);
    },
    [pushToast, refreshControl, sizeGuard],
  );

  const takeBackGuest = useCallback(
    async (tabId: string) => {
      try {
        await terminalApi.takeBackGuest(tabId);
      } catch (e) {
        pushToast("error", tr("无法收回控制：{value}", { value: describeError(e) }));
      }
    },
    [pushToast],
  );

  const kickViewer = useCallback(
    async (tabId: string, viewerId: string) => {
      try {
        await terminalApi.kickViewer(tabId, viewerId);
      } catch (e) {
        pushToast("error", tr("无法踢出访客：{value}", { value: describeError(e) }));
      }
    },
    [pushToast],
  );

  const broadcastContext = useCallback((): BroadcastContext | null => {
    if (visible === false) return null;
    return readBroadcastContext(useUi.getState(), storeTabId);
  }, [storeTabId, visible]);

  useEffect(() => {
    broadcastQueue.sync(broadcastRevision);
  }, [broadcastQueue, broadcastRevision]);

  useEffect(() => {
    if (visible === false) broadcastQueue.reset();
  }, [broadcastQueue, visible]);

  useEffect(() => {
    broadcastQueue.activate();
    return () => broadcastQueue.dispose();
  }, [broadcastQueue]);

  const advanceBroadcastConfirmation = useCallback(() => {
    const next = pendingBroadcastConfirmations.current.shift() ?? null;
    broadcastConfirmationRef.current = next;
    setBroadcastConfirmation(next);
  }, []);

  const queueBroadcastConfirmation = useCallback((pending: Omit<PendingBroadcastConfirmation, "sequence">) => {
    pendingBroadcastConfirmations.current.push({
      ...pending,
      sequence: ++broadcastConfirmationSequence.current,
    });
    if (broadcastConfirmationRef.current === null) advanceBroadcastConfirmation();
  }, [advanceBroadcastConfirmation]);

  const clearBroadcastConfirmations = useCallback((notify: boolean) => {
    const hadPending = broadcastConfirmationRef.current !== null || pendingBroadcastConfirmations.current.length > 0;
    if (notify) broadcastConfirmationEpoch.current += 1;
    pendingBroadcastConfirmations.current = [];
    broadcastConfirmationRef.current = null;
    setBroadcastConfirmation(null);
    if (notify && hadPending) pushToast("info", tr("已取消生产广播，待确认输入未发送"));
  }, [pushToast]);

  useEffect(() => {
    if (broadcastConfirmationRef.current !== null || pendingBroadcastConfirmations.current.length > 0) {
      pushToast("info", tr("广播目标已变化，待确认输入未发送"));
    }
    clearBroadcastConfirmations(false);
  }, [broadcastRevision, clearBroadcastConfirmations, pushToast]);

  const sendData = useCallback(
    async (
      text: string,
      opts?: { fromCommand?: boolean },
      productionConfirmation?: BroadcastEnvironmentConfirmation,
    ): Promise<"sent" | "failed"> => {
      if (containerId && (execInterrupted || useUi.getState().sessions.find((x) => x.id === sessionId)?.status !== "connected")) {
        return "failed";
      }
      if (!kernelTabId) return "failed";
      if (
        controlSupported &&
        !canResize &&
        followerRecheckTimer.current === null &&
        Date.now() - followerRecheckAt.current >= FOLLOWER_RECHECK_GAP_MS
      ) {
        followerRecheckTimer.current = setTimeout(() => {
          followerRecheckTimer.current = null;
          followerRecheckAt.current = Date.now();
          void refreshControl();
        }, FOLLOWER_RECHECK_MS);
      }
      const broadcast = broadcastContext();
      if (broadcast) {
        const state = useUi.getState();
        const confirmationEpoch = broadcastConfirmationEpoch.current;
        try {
          const outcome = await broadcastQueue.enqueue({
            revision: broadcast.generation,
            candidates: collectBroadcastCandidates(state.workspaces, state.sessions),
            targetIds: broadcast.targetIds,
            data: text,
            productionConfirmation,
            prepare: (targetTabIds, bytes) => terminalApi.prepareBroadcast(targetTabIds, bytes, productionConfirmation),
            write: (id, bytes, options) => terminalApi.write(id, bytes, options),
            isCurrent: () =>
              broadcastConfirmationEpoch.current === confirmationEpoch &&
              broadcastVisibleRef.current &&
              readBroadcastContext(useUi.getState(), storeTabId)?.generation === broadcast.generation,
            resolveTarget: (targetId) => {
              const latest = useUi.getState();
              return collectBroadcastCandidates(latest.workspaces, latest.sessions).find(
                (candidate) => candidate.storeTabId === targetId,
              );
            },
            onProgress: (result) => {
              useUi.getState().reportBroadcastTarget(broadcast.generation, result);
            },
          });
          return outcome && outcome.sent > 0 ? "sent" : "failed";
        } catch (cause) {
          const challenge = getBroadcastConfirmationChallenge(cause);
          if (challenge) {
            if (
              broadcastConfirmationEpoch.current === confirmationEpoch &&
              readBroadcastContext(useUi.getState(), storeTabId)?.generation === broadcast.generation
            ) {
              queueBroadcastConfirmation({ data: text, generation: broadcast.generation, challenge });
            }
          } else {
            const now = Date.now();
            if (opts?.fromCommand || now - writeErrorAt.current > 5000) {
              writeErrorAt.current = now;
              pushToast("error", tr("广播写入失败：{value}", { value: describeError(cause) }));
            }
          }
          return "failed";
        }
      }
      broadcastQueue.reset();
      // Keystrokes and key-bar input share the view's ordered input path: separate concurrent writes could reach the
      // server out of order. A typed command still waits for its own write, so it can report the outcome.
      if (!opts?.fromCommand && handleRef.current?.writeInput?.(kernelTabId, text)) return "sent";
      try {
        await terminalApi.write(kernelTabId, new TextEncoder().encode(text));
        return "sent";
      } catch (e) {
        const now = Date.now();
        if (opts?.fromCommand || now - writeErrorAt.current > 5000) {
          writeErrorAt.current = now;
          pushToast("error", tr("写入终端失败：{value}", { value: describeError(e) }));
        }
        return "failed";
      }
    },
    [kernelTabId, pushToast, broadcastContext, broadcastQueue, queueBroadcastConfirmation, containerId, execInterrupted, sessionId, storeTabId, controlSupported, canResize, refreshControl],
  );

  const confirmBroadcastProduction = useCallback((environmentNames?: string[]) => {
    const pending = broadcastConfirmationRef.current;
    if (!pending || broadcastConfirmingRef.current) return;
    broadcastConfirmingRef.current = true;
    void (async () => {
      try {
        const current = readBroadcastContext(useUi.getState(), storeTabId);
        if (current?.generation !== pending.generation) {
          pushToast("info", tr("广播目标已变化，过期生产输入未发送"));
          return;
        }
        await sendData(pending.data, undefined, {
          confirmed: true,
          targetSetHash: pending.challenge.targetSetHash,
          inputHash: pending.challenge.inputHash,
          ...(environmentNames ? { environmentNames } : {}),
        });
      } finally {
        broadcastConfirmingRef.current = false;
        if (broadcastConfirmationRef.current === pending) advanceBroadcastConfirmation();
      }
    })();
  }, [advanceBroadcastConfirmation, pushToast, sendData, storeTabId]);

  useEffect(() => () => {
    if (switchingTimerRef.current !== null) window.clearTimeout(switchingTimerRef.current);
  }, []);

  // Keep tab switches visually stable while xterm is made visible and fitted to the new pane.
  // The terminal remains mounted while its tab is hidden, so this only runs on a hidden -> visible
  // transition and never flashes during the initial mount of the active tab.
  useEffect(() => {
    const nextVisible = visible !== false;
    const wasVisible = wasVisibleRef.current;
    wasVisibleRef.current = nextVisible;
    if (!nextVisible) {
      if (switchingTimerRef.current !== null) {
        window.clearTimeout(switchingTimerRef.current);
        switchingTimerRef.current = null;
      }
      setSwitching(false);
      return;
    }
    if (wasVisible || !kernelTabId || attachDead || control?.exited) return;
    const sizeChanged = handleRef.current?.fit() ?? false;
    if (!sizeChanged) return;
    setSwitching(true);
    if (switchingTimerRef.current !== null) window.clearTimeout(switchingTimerRef.current);
    switchingTimerRef.current = window.setTimeout(() => {
      switchingTimerRef.current = null;
      setSwitching(false);
    }, 650);
  }, [visible, kernelTabId, attachDead, control?.exited]);

  const enableBroadcastScope = useCallback(
    async (scope: "pane" | "all") => {
      const st = useUi.getState();
      const found = findWorkspacePane(st.workspaces, storeTabId);
      if (!found) return;
      const candidates = collectBroadcastCandidates(st.workspaces, st.sessions);
      const ids = quickBroadcastIds(candidates, scope, found.paneId);
      if (ids.length < 2) {
        pushToast(
          "info",
          scope === "pane"
            ? tr("当前分屏的可广播终端不足 2 个")
            : tr("全部已打开工作区的可广播终端不足 2 个"),
        );
        return;
      }
      const mix = localRemoteMix(candidates.filter((candidate) => ids.includes(candidate.storeTabId)));
      const confirmed = await ask(broadcastRiskMessage(ids.length, mix), {
        title: tr("开启命令广播"),
        kind: "warning",
      });
      if (!confirmed) return;
      st.setBroadcast({
        origin: { workspaceId: found.wsId, storeTabId },
        targetIds: ids,
      });
      pushToast("info", tr("广播已开启：输入将发送到 {length} 个终端", { length: ids.length }));
    },
    [storeTabId, pushToast],
  );

  const closeBroadcast = useCallback(() => {
    useUi.getState().setBroadcast(null);
    pushToast("info", tr("广播已关闭，输入只发送到当前终端"));
  }, [pushToast]);

  const controlVersions = useRef(new EventVersionGate());
  const pendingControl = useRef(new Map<string, TerminalControlEvent>());
  const applyControl = useCallback((p: TerminalControlEvent) => {
    if (!controlVersions.current.accept(p.tabId, p.version)) return;
    controlRefreshGen.current += 1;
    setControl({
      sizeOwner: p.sizeOwner,
      subscribers: p.subscribers,
      viewers: p.viewers,
      exited: p.exited,
    });
    setPreviewGuests(
      p.previewViewers && p.previewViewers.length > 0
        ? { viewers: p.previewViewers, guestControl: p.guestControl, blockedUntil: p.guestBlockedUntil }
        : null,
    );
    useUi.getState().updateTab(storeTabId, {
      exited: p.exited,
      ...(p.exitCode !== undefined ? { exitCode: p.exitCode } : {}),
      ...(p.exitConfirmed !== undefined ? { exitConfirmed: p.exitConfirmed } : {}),
      ...(p.durableLost !== undefined ? { durableLost: p.durableLost } : {}),
    });
    if (p.gridRevision > 0) {
      setRemoteGrid({ cols: p.cols, rows: p.rows, revision: p.gridRevision });
    }
    if (p.cwd !== undefined) setCwd(p.cwd || null);
    if (p.durable !== undefined) {
      setDurable(p.durable);
      useUi.getState().updateTab(storeTabId, { durable: p.durable });
    }
    const history = terminalHistoryInfo(p);
    setHistoryInfo((current) =>
      current.base === history.base && current.truncated === history.truncated
        ? current
        : history,
    );
    // Control snapshots never write back (rename is null), so there is no promise.
    void reconcileBackendTabTitle(storeTabId, p, null);
  }, [storeTabId]);
  useEffect(() => {
    setCwd(null);
    setDurable(false);
    setHistoryInfo(NO_TERMINAL_HISTORY);
    setPreviewGuests(null);
    if (!kernelTabId) return;
    const pending = pendingControl.current.get(kernelTabId);
    if (pending) {
      pendingControl.current.delete(kernelTabId);
      applyControl(pending);
    }
  }, [kernelTabId, applyControl]);
  useEffect(() => {
    if (!kernelTabId) return;
    void useUi.getState().resyncRecording(kernelTabId);
  }, [kernelTabId]);
  useEffect(() => {
    if (visible === false) return;
    if (attachDead) {
      if (canPlaceOverlayFocus(paneRef.current)) reconnectBtnRef.current?.focus();
      return;
    }
    if (controlSupported && control?.exited && canPlaceOverlayFocus(paneRef.current)) {
      exitedCloseBtnRef.current?.focus();
    }
  }, [visible, attachDead, controlSupported, control?.exited]);
  useEffect(() => {
    let unlisten: (() => void) | null = null;
    let cancelled = false;
    void listenEvent<TerminalControlEvent>(EVENTS.terminalControl, (p) => {
      if (p.tabId !== kernelTabIdRef.current) {
        // Kept for a tab this pane is about to attach: viewers watching through a preview link are only announced here.
        if (p.cwd !== undefined || p.durable !== undefined || p.previewViewers !== undefined) {
          pendingControl.current.set(p.tabId, p);
          if (pendingControl.current.size > 64) {
            const oldest = pendingControl.current.keys().next().value;
            if (oldest !== undefined) pendingControl.current.delete(oldest);
          }
        }
        return;
      }
      applyControl(p);
      void useUi.getState().resyncRecording(p.tabId);
    }).then((off) => {
      if (cancelled) off();
      else unlisten = off;
    });
    return () => {
      cancelled = true;
      unlisten?.();
    };
  }, [applyControl]);

  const throttleVersions = useRef(new EventVersionGate());
  // This view's output channel: a resync notice concerns only its own view.
  const outputChannelRef = useRef<string | undefined>(undefined);
  useEffect(() => {
    let unlisten: (() => void) | null = null;
    let cancelled = false;
    void listenEvent<TerminalThrottledEvent>(EVENTS.terminalThrottled, (p) => {
      if (p.tabId !== kernelTabIdRef.current) return;
      if (!throttleVersions.current.accept(p.tabId, p.version)) return;
      const own = p.channelId === outputChannelRef.current;
      setThrottle((current) => throttleStateFrom(current, p, Date.now(), own));
    }).then((off) => {
      if (cancelled) off();
      else unlisten = off;
    });
    return () => {
      cancelled = true;
      unlisten?.();
    };
  }, []);

  useEffect(() => {
    let unlisten: (() => void) | null = null;
    let cancelled = false;
    void listenEvent<TerminalInputSourceEvent>(EVENTS.terminalInputSource, (p) => {
      if (p.tabId !== kernelTabIdRef.current || p.source !== "ai") return;
      setAiInputAt(Date.now());
    }).then((off) => {
      if (cancelled) off();
      else unlisten = off;
    });
    return () => {
      cancelled = true;
      unlisten?.();
    };
  }, []);

  useEffect(() => {
    if (aiInputAt === null) return;
    const timer = window.setTimeout(() => setAiInputAt(null), AI_INPUT_MARK_MS);
    return () => window.clearTimeout(timer);
  }, [aiInputAt]);

  useEffect(
    () =>
      onEventsResync(() => {
        throttleVersions.current = new EventVersionGate();
        setThrottle(null);
        setStreamBacklog(null);
        void refreshControl();
        if (kernelTabIdRef.current) void useUi.getState().resyncRecording(kernelTabIdRef.current);
      }),
    [refreshControl],
  );

  // The per-tab view state (OSC title) lives in the root view store: drop this tab's
  // entry on unmount so a closed tab or an account switch never leaves a stale title
  // for precise-selector chrome.
  useEffect(() => () => resetTerminalView(storeTabId), [storeTabId]);

  useEffect(() => {
    if (throttle?.recoveredAt == null && throttle?.resyncAt == null) return;
    const clearTimer = window.setTimeout(
      () => setThrottleTick((n) => n + 1),
      Math.max(THROTTLE_RECOVERED_MS, THROTTLE_RESYNC_MS) + 50,
    );
    return () => {
      window.clearTimeout(clearTimer);
    };
  }, [throttle]);

  const throttleNow = throttleView(throttle, Date.now());

  useEffect(() => {
    const pane = paneRef.current;
    if (!pane) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.repeat || isImeKeyEvent(e)) return;
      if (!matchKeybinding(e, "terminalSearch")) return;
      // The earlier-history replay is not searchable through the live terminal.
      if (e.target instanceof Element && e.target.closest(`[${EARLIER_HISTORY_PANEL_ATTRIBUTE}]`)) return;
      e.preventDefault();
      e.stopPropagation();
      const selected = (handleRef.current?.getSelection() ?? "").trim();
      if (selected) {
        searchForRef.current(selected.split("\n")[0]);
      } else {
        setSearchOpen(true);
      }
      window.setTimeout(() => searchInputRef.current?.focus(), 0);
    };
    pane.addEventListener("keydown", onKey, true);
    return () => pane.removeEventListener("keydown", onKey, true);
  }, []);

  // Asking the AI about the selection works in a full-screen program too: the selection is the view's, not the program's.
  const askSelectionRef = useRef({ storeTabId, title, host: sessionName });
  askSelectionRef.current = { storeTabId, title, host: sessionName };
  useEffect(() => {
    const pane = paneRef.current;
    if (!pane) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.repeat || isImeKeyEvent(e)) return;
      if (!matchKeybinding(e, "askAiSelection")) return;
      if (e.target instanceof Element && e.target.closest(`[${EARLIER_HISTORY_PANEL_ATTRIBUTE}]`)) return;
      e.preventDefault();
      e.stopPropagation();
      askAiAboutSelection((handleRef.current?.getSelection() ?? "").trim(), askSelectionRef.current);
    };
    pane.addEventListener("keydown", onKey, true);
    return () => pane.removeEventListener("keydown", onKey, true);
  }, []);

  // Search as the user types or toggles an option; closing removes the highlights.
  useEffect(() => {
    if (!searchOpen) {
      searchApi.current?.clear();
      setSearchResults(null);
      setSearchOptionsOpen(false);
      return;
    }
    const timer = window.setTimeout(() => runSearchRef.current("refresh", query), SEARCH_DEBOUNCE_MS);
    return () => window.clearTimeout(timer);
  }, [searchOpen, query, searchFlags]);

  useEffect(() => {
    if (!searchOptionsOpen) return;
    const onPointerDown = (e: PointerEvent) => {
      if (e.target instanceof Node && searchOptionsRef.current?.contains(e.target)) return;
      setSearchOptionsOpen(false);
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    return () => document.removeEventListener("pointerdown", onPointerDown, true);
  }, [searchOptionsOpen]);

  const closeSearch = () => {
    setSearchOpen(false);
    handleRef.current?.focus();
  };

  const searchFlagsActive = searchFlags.caseSensitive || searchFlags.wholeWord || searchFlags.regex;
  const searchFlagButtons = (
    [
      ["caseSensitive", "Aa", tr("区分大小写")],
      ["wholeWord", "ab", tr("全字匹配")],
      ["regex", ".*", tr("正则表达式")],
    ] as const
  ).map(([flag, glyph, label]) => (
    <button
      key={flag}
      type="button"
      className={`nx-icon-btn font-mono text-[11px] ${searchFlags[flag] ? "bg-neutral-800 text-neutral-100" : ""}`}
      aria-label={label}
      aria-pressed={searchFlags[flag]}
      title={label}
      onClick={() => setSearchFlags((flags) => ({ ...flags, [flag]: !flags[flag] }))}
    >
      {flag === "wholeWord" ? <span className="underline underline-offset-2">{glyph}</span> : glyph}
    </button>
  ));

  // Closes the sidebar when this pane shows it; otherwise moves it here and keeps it open.
  const toggleSidebarHere = useCallback(() => {
    const { shown, workspaceId: ws, paneId } = sidebarCtl.current;
    if (shown) {
      setSessionSidebarOpen(false);
      return;
    }
    if (ws && paneId) useSessionSidebarHost.getState().setHost(ws, paneId);
    setSessionSidebarOpen(true);
  }, []);

  // Only the visible terminal of a pane reports its fit, and only the same tab may withdraw the report.
  useLayoutEffect(() => {
    if (!myPaneId || visible === false) return;
    const { report, clearReport } = useSessionSidebarHost.getState();
    report(myPaneId, storeTabId, !paneNarrow);
    return () => clearReport(myPaneId, storeTabId);
  }, [myPaneId, storeTabId, visible, paneNarrow]);

  // Focus alone never moves the sidebar; the active pane takes it only when the host pane cannot show it any more.
  useEffect(() => {
    if (!workspaceId || !myPaneId || !sidebarOpen || !paneIsActive || !sidebarEligible) return;
    // Read the store, not the render snapshot: a report written in this same commit must count.
    if (hostPaneId === myPaneId || (hostPaneId !== null && useSessionSidebarHost.getState().reports[hostPaneId]?.wide === true)) return;
    useSessionSidebarHost.getState().setHost(workspaceId, myPaneId);
  }, [workspaceId, myPaneId, sidebarOpen, paneIsActive, sidebarEligible, hostPaneId, hostFits]);

  useEffect(() => {
    const pane = paneRef.current;
    if (!pane) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.repeat || isImeKeyEvent(e)) return;
      if (!matchKeybinding(e, "sessionSidebar")) return;
      if (e.target instanceof Element && e.target.closest(`[${EARLIER_HISTORY_PANEL_ATTRIBUTE}]`)) return;
      e.preventDefault();
      e.stopPropagation();
      if (paneNarrowRef.current) {
        pushToast("info", tr("窗格太窄，无法显示会话侧栏"));
        return;
      }
      toggleSidebarHere();
    };
    pane.addEventListener("keydown", onKey, true);
    return () => pane.removeEventListener("keydown", onKey, true);
  }, [pushToast, toggleSidebarHere]);

  // The sidebar is mounted, not just hidden, so a narrow pane must be known in JS; 560px matches the container query.
  useLayoutEffect(() => {
    const width = paneRef.current?.getBoundingClientRect().width ?? 0;
    setPaneNarrow(width > 0 && width <= 560);
  }, []);

  useEffect(() => {
    const pane = paneRef.current;
    if (!pane || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver((entries) => {
      const width = entries[0]?.contentRect.width ?? 0;
      setPaneNarrow(width > 0 && width <= 560);
    });
    observer.observe(pane);
    return () => observer.disconnect();
  }, []);

  const openLinkPanel = useCallback(() => {
    setLinkPanel(handleRef.current?.extractLinks?.(2000) ?? []);
  }, []);
  const closeLinkPanel = useCallback(() => {
    setLinkPanel(null);
    window.setTimeout(() => handleRef.current?.focus(), 0);
  }, []);

  useEffect(() => {
    const pane = paneRef.current;
    if (!pane) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.repeat || isImeKeyEvent(e)) return;
      if (!matchKeybinding(e, "terminalLinks")) return;
      if (e.target instanceof Element && e.target.closest(`[${EARLIER_HISTORY_PANEL_ATTRIBUTE}]`)) return;
      e.preventDefault();
      e.stopPropagation();
      openLinkPanel();
    };
    pane.addEventListener("keydown", onKey, true);
    return () => pane.removeEventListener("keydown", onKey, true);
  }, [openLinkPanel]);

  const copyLastOutput = useCallback(() => {
    const output = handleRef.current?.selectLastOutput?.();
    if (!output) {
      pushToast("info", tr("没有可复制的命令输出"));
      return;
    }
    void copyText(output.text).then(
      () => pushToast("success", tr("已复制命令 #{index} 的输出", { index: output.index })),
      (e: unknown) => pushToast("error", tr("复制失败：{value}", { value: describeError(e) })),
    );
  }, [pushToast]);

  const blockKeysRef = useRef({ blocksSupported, copyLastOutput });
  blockKeysRef.current = { blocksSupported, copyLastOutput };
  // Command navigation and AI generation shortcuts act only while the terminal itself has focus.
  useEffect(() => {
    const pane = paneRef.current;
    if (!pane) return;
    const onKey = (e: KeyboardEvent) => {
      if (isImeKeyEvent(e)) return;
      if (!(e.target instanceof Element) || !e.target.closest(".xterm")) return;
      if (e.target.closest(`[${EARLIER_HISTORY_PANEL_ATTRIBUTE}]`)) return;
      const { blocksSupported: supported, copyLastOutput: copyOutput } = blockKeysRef.current;
      const actions = {
        generateCommand: () => setAiCommandOpen(true),
        previousPrompt: () => handleRef.current?.navigateBlock("prev"),
        nextPrompt: () => handleRef.current?.navigateBlock("next"),
        copyLastOutput: copyOutput,
      } as const;
      const action = (Object.keys(actions) as Array<keyof typeof actions>).find((id) => matchKeybinding(e, id));
      if (!action) return;
      // An alternate-screen program, or a terminal without command blocks, keeps the chord.
      const state = { normalBuffer: handleRef.current?.bufferType?.() !== "alternate", blocks: supported };
      if (!commandShortcutActive(action, state)) return;
      e.preventDefault();
      e.stopPropagation();
      // Holding the chord repeats prompt navigation only.
      if (e.repeat && action !== "previousPrompt" && action !== "nextPrompt") return;
      actions[action]();
    };
    pane.addEventListener("keydown", onKey, true);
    return () => pane.removeEventListener("keydown", onKey, true);
  }, []);

  // Lets command insertion from outside the pane (AI code blocks) see a full-screen program in front.
  useEffect(() => {
    if (!kernelTabId) return;
    return registerTerminalBufferProbe(kernelTabId, () => handleRef.current?.bufferType?.());
  }, [kernelTabId]);

  useEffect(
    () =>
      registerTerminalLinkSource(storeTabId, {
        extract: () => handleRef.current?.extractLinks?.(2000) ?? [],
        open: (url) => handleRef.current?.openLink(url),
        openPanel: openLinkPanel,
      }),
    [storeTabId, openLinkPanel],
  );

  const sessionStatusRef = useRef(sessionStatus);
  sessionStatusRef.current = sessionStatus;
  const stopRecoveryTimer = useCallback(() => {
    const run = recoveryRun.current;
    run.generation += 1;
    if (run.timer !== null) window.clearTimeout(run.timer);
    run.timer = null;
  }, []);
  useEffect(() => stopRecoveryTimer, [stopRecoveryTimer]);

  // Every change of the host session starts restoring afresh: leaving connected stops the attempts (the view attaches
  // again by itself once the host is back), and each reconnect gets the full set of attempts. Only an ended terminal
  // stays ended.
  const previousSessionStatus = useRef(sessionStatus);
  const previousSessionId = useRef(sessionId);
  useEffect(() => {
    const previous = previousSessionStatus.current;
    const sameSession = previousSessionId.current === sessionId;
    previousSessionStatus.current = sessionStatus;
    previousSessionId.current = sessionId;
    if (sameSession && (previous === "connected") === (sessionStatus === "connected")) return;
    stopRecoveryTimer();
    recoveryRun.current.attempt = 0;
    recoveryRun.current.misses = 0;
    setRecovery((current) => (current?.phase === "ended" ? current : null));
  }, [sessionId, sessionStatus, stopRecoveryTimer]);

  useEffect(() => {
    if (recovery?.phase !== "retrying" || recovery.nextAt === null) return;
    setRecoveryNow(Date.now());
    const timer = window.setInterval(() => setRecoveryNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [recovery]);

  // restartAttach mounts a new view that attaches the same terminal id again; it never connects the host.
  const restartAttach = useCallback((): boolean => {
    const current = findStoreTab(useUi.getState().workspaces, storeTabId);
    if (!current?.tabId) return false;
    resumeRef.current = current.tabId;
    resumeAttemptedRef.current = true;
    setControl(null);
    setRemoteGrid(null);
    setKernelTabId(null);
    setEpoch((value) => value + 1);
    return true;
  }, [storeTabId]);

  const retryAttachNow = useCallback(() => {
    stopRecoveryTimer();
    const run = recoveryRun.current;
    if (recovery?.phase === "exhausted") {
      run.attempt = 0;
      run.misses = 0;
    }
    if (!restartAttach()) return;
    setRecovery({ phase: "retrying", attempt: Math.max(1, run.attempt), nextAt: null });
  }, [recovery, restartAttach, stopRecoveryTimer]);

  const markExecInterrupted = useCallback(() => {
    if (!containerId) return;
    const id = kernelTabIdRef.current;
    kernelTabIdRef.current = null;
    setKernelTabId(null);
    setExecInterrupted(true);
    useUi.getState().updateTab(storeTabId, { exited: true });
    if (id) void terminalApi.closeTab(id, "kill", execAttachedSessionRef.current).catch(() => undefined);
  }, [containerId, storeTabId]);

  const execWasConnected = useRef(sessionStatus === "connected");
  useEffect(() => {
    if (!containerId) return;
    if (sessionStatus === "connected") {
      execWasConnected.current = true;
      return;
    }
    if (!execInterrupted && kernelTabId && (execAttachedSessionRef.current !== sessionId || sessionStatus !== undefined || execWasConnected.current)) {
      markExecInterrupted();
    }
  }, [containerId, execInterrupted, kernelTabId, markExecInterrupted, sessionId, sessionStatus]);

  const restartExec = useCallback(() => {
    if (!containerId || sessionStatus !== "connected" || !execTargetMatches) return;
    resumeRef.current = undefined;
    resumeAttemptedRef.current = false;
    useUi.getState().updateTab(storeTabId, { tabId: undefined, exited: undefined, dead: false });
    setControl(null);
    setExecInterrupted(false);
    setEpoch((value) => value + 1);
  }, [containerId, execTargetMatches, sessionStatus, storeTabId]);

  const handleAttachDead = useCallback(
    (code: string) => {
      if (containerId && (code === "interrupted" || code === "not_found")) {
        markExecInterrupted();
        return;
      }
      if (code === "tab_open_elsewhere") {
        stopRecoveryTimer();
        setRecovery(null);
        // The local session and this machine's device agent reach one helper, so another workspace already shows
        // this durable terminal. This tab never held it: drop its id so closing it cannot end or move that terminal.
        const st = useUi.getState();
        const own = st.workspaces.flatMap((w) => w.panes).flatMap((p) => p.tabs).find((t) => t.id === storeTabId);
        const durableId = own?.tabId;
        st.updateTab(storeTabId, { tabId: undefined });
        setKernelTabId(null);
        let other: { workspaceTitle: string; tabId: string } | undefined;
        for (const w of st.workspaces) {
          const hit = w.panes.flatMap((p) => p.tabs).find((t) => t.id !== storeTabId && t.tabId === durableId);
          if (durableId && hit) {
            other = { workspaceTitle: w.title, tabId: hit.id };
            break;
          }
        }
        if (other) {
          const target = other;
          void useUi.getState().closeTab(storeTabId).then(() => useUi.getState().setActiveTab(target.tabId));
          pushToast("info", tr("该持久终端已在「{workspaceTitle}」工作区打开，已切换过去", { workspaceTitle: target.workspaceTitle }));
        } else {
          pushToast("error", tr("该持久终端已在另一个窗口或设备代理工作区打开，请在那里继续使用，或先将其转入后台"));
        }
        return;
      }
      const st = useUi.getState();
      const tab = findStoreTab(st.workspaces, storeTabId);
      const session = st.sessions.find((x) => x.id === tab?.sessionId);
      if (forceRegular) {
        setOrdinaryStarting(false);
        if (code !== "not_found") {
          if (ordinaryStarting) pushToast("error", tr("无法新建临时终端，原持久终端没有被改动。请稍后重试"));
          return;
        }
        stopRecoveryTimer();
        st.updateTab(storeTabId, { dead: true });
        setKernelTabId(null);
        setRecovery({ phase: "exhausted" });
        pushToast("error", tr("无法新建临时终端：连接已不存在，原持久终端没有被改动。请先重新连接"));
        return;
      }
      // The host is not connected (or its session record is not known yet): nothing can be restored now, the view
      // attaches again once the host connects and the workspace bar offers the reconnect.
      if (session?.status !== "connected") return;
      // A new terminal that could not be opened has no id to restore; the view says why.
      if (!tab?.tabId) return;
      const run = recoveryRun.current;
      const local = session.kind !== "ssh" && session.kind !== "device";
      const replaceLocal = () => {
        stopRecoveryTimer();
        setRecovery(null);
        resumeAttemptedRef.current = false;
        resumeRef.current = undefined;
        useUi.getState().updateTab(storeTabId, { tabId: undefined, dead: false });
        setEpoch((n) => n + 1);
        pushToast("info", tr("原终端已不存在，已为你打开新终端"));
      };
      // Only proof from the host ends a terminal: it reported the process dead, or a 临时终端 lost its connection.
      const end = () => {
        stopRecoveryTimer();
        setRecovery({ phase: "ended" });
        endedByRecovery.current = true;
        useUi.getState().updateTab(storeTabId, { exited: true, exitConfirmed: true });
      };
      const exhaust = (unlisted = false) => {
        stopRecoveryTimer();
        setRecovery({ phase: "exhausted", unlisted });
        useUi.getState().updateTab(storeTabId, { dead: true });
        if (!local) useUi.getState().failHelperRestore(storeTabId, tr("原持久终端未能恢复，主机上的进程可能仍在运行"));
      };
      const schedule = (delay?: number) => {
        run.attempt += 1;
        if (run.attempt > ATTACH_RETRY_DELAYS_MS.length) {
          exhaust();
          return;
        }
        const wait = delay ?? ATTACH_RETRY_DELAYS_MS[run.attempt - 1];
        if (run.timer !== null) window.clearTimeout(run.timer);
        const attempt = run.attempt;
        // dead: no live attachment, so every close path detaches and nothing reads it as running.
        useUi.getState().updateTab(storeTabId, { dead: true });
        setRecovery({ phase: "retrying", attempt, nextAt: Date.now() + wait });
        run.timer = window.setTimeout(() => {
          run.timer = null;
          if (sessionStatusRef.current !== "connected") return;
          if (restartAttach()) setRecovery({ phase: "retrying", attempt, nextAt: null });
          else exhaust();
        }, wait);
      };
      if (!isRecoverableAttachCode(code)) {
        // Needs the user (an upgrade, a refused terminal): an automatic attempt that ends here stops, and the reason is
        // in the terminal.
        if (run.attempt > 0 || run.timer !== null) exhaust();
        return;
      }
      setKernelTabId(null);
      if (code !== "not_found") {
        schedule();
        return;
      }
      // not_found from a connected host: a 临时终端 cannot outlive its connection, so that is proof. A 持久终端 is asked
      // about through the host's listing: reported dead, or missing from a listing twice in a row, it has ended. A
      // listing that fails, or the local helper's empty listing (it lists nothing while it is not running), proves
      // nothing and the terminal is retried.
      if (tab.durable === false) {
        if (local) replaceLocal();
        else end();
        return;
      }
      const generation = run.generation;
      setRecovery({ phase: "retrying", attempt: Math.max(1, run.attempt), nextAt: null });
      // The session record itself may be gone (not_found names a session as well as a terminal); a resync hands that
      // case to the workspace bar.
      void useUi.getState().resyncSessions({ silent: true });
      void terminalApi.listDurable(session.id).then(
        (listing) => listing,
        () => null,
      ).then((listing) => {
        if (recoveryRun.current.generation !== generation) return;
        if (sessionStatusRef.current !== "connected") return;
        const descriptor = listing?.find((item) => item.id === tab.tabId);
        if (descriptor?.dead) {
          if (local) replaceLocal();
          else end();
          return;
        }
        // An empty listing proves nothing: the local helper lists nothing while it is not running, and a helper that
        // was just deployed may not know its terminals yet.
        const missing = listing !== null && !descriptor && listing.length > 0;
        if (!missing) {
          schedule();
          return;
        }
        if (run.misses === 0) {
          run.misses = 1;
          schedule(ATTACH_CONFIRM_DELAY_MS);
          return;
        }
        if (local) replaceLocal();
        else exhaust(true);
      });
    },
    [storeTabId, containerId, markExecInterrupted, pushToast, forceRegular, ordinaryStarting, restartAttach, stopRecoveryTimer],
  );

  // Closing a terminal that is being restored never ends it: a 持久终端 goes to the background sessions (its process
  // may well still run), and only an ended terminal or a 临时终端 takes the regular close.
  const closeRecoveringTab = async () => {
    stopRecoveryTimer();
    const tab = findStoreTab(useUi.getState().workspaces, storeTabId);
    if (recovery?.phase === "ended" || tab?.durable === false) {
      await requestCloseTab(storeTabId);
      return;
    }
    await useUi.getState().closeTab(storeTabId, "detach");
  };

  // reconnectHost reconnects the host session from the terminal menu: a session the backend still has is re-dialed in
  // place, one it no longer has is replaced and the workspace's tabs move to the new session (which then restore their
  // terminals by id).
  const reconnectHost = useCallback(async () => {
    const ws = findTab(storeTabId)?.ws;
    if (!ws) return;
    if (reconnectBusyRef.current) return;
    reconnectBusyRef.current = true;
    setReconnecting(true);
    try {
      await reconnectWorkspaceConnection(ws.id);
    } finally {
      reconnectBusyRef.current = false;
      setReconnecting(false);
    }
  }, [storeTabId]);

  const applyEncoding = async (v: string) => {
    if (!kernelTabId) {
      pushToast("error", tr("终端尚未连接，无法切换编码"));
      return;
    }
    try {
      await terminalApi.switchEncoding(kernelTabId, v);
      encodingTouchedRef.current = true;
      setEncoding(v);
      pushToast("info", tr("编码已切换为 {v}（仅影响后续输出）", { v }));
    } catch (e) {
      pushToast("error", tr("编码切换失败：{value}", { value: describeError(e) }));
    }
  };

  const pasteIntoTerminal = async () => {
    if (!kernelTabId) return;
    try {
      const text = await readText();
      if (text && (await confirmMultilinePaste(text, storeTabId, handleRef.current?.bracketedPasteMode() ?? false))) handleRef.current?.paste(text);
    } catch (e) {
      pushToast("error", tr("未能读取剪贴板：{value}", { value: describeError(e) }));
    }
  };

  const handleSelectionCopy = (_text: string, error: unknown | null) => {
    if (error) {
      const name = (error as { name?: string } | null)?.name;
      const reason = name === "NotAllowedError" ? tr("剪贴板权限被拒绝") : describeError(error);
      pushToast("error", tr("复制选中内容失败：{reason}", { reason }));
      return;
    }
    pushToast("success", tr("已复制选中内容"));
  };

  const disconnectSession = async () => {
    await disconnectSessionWithConfirm(sessionId, sessionName);
  };

  const reconnectSession = async () => {
    if (reconnectBusyRef.current) return;
    reconnectBusyRef.current = true;
    setReconnecting(true);
    try {
      await reconnectSessionOnce();
    } finally {
      reconnectBusyRef.current = false;
      setReconnecting(false);
    }
  };

  const reconnectSessionOnce = async () => {
    const workspace = useUi.getState().workspaces.find((item) =>
      item.panes.some((pane) => pane.tabs.some((tab) => tab.id === storeTabId)),
    );
    try {
      if (isSessionSuspect(sessionStatus, sessionLiveness) && !(await confirmSuspectReconnect(workspace?.id))) return;
      const result = await reconnectLiveSession(sessionId, workspace?.id);
      if (result.kind === "missing") {
        pushToast("error", tr("原连接已失效，请选择「重新连接」"));
        return;
      }
      if (result.kind === "pending") return;
      if (result.kind === "canceled") {
        pushToast("info", tr("已取消重新连接"));
        return;
      }
      const current = useUi
        .getState()
        .workspaces.flatMap((w) => w.panes)
        .flatMap((p) => p.tabs)
        .find((t) => t.id === storeTabId);
      const resumeId = result.session.kind === "ssh" || result.session.kind === "device"
        ? current?.tabId
        : resumeAttemptedRef.current ? undefined : current?.tabId;
      resumeAttemptedRef.current = resumeId !== undefined;
      useUi.getState().updateTab(storeTabId, { tabId: resumeId });
      resumeRef.current = resumeId;
      setControl(null);
      setRemoteGrid(null);
      setForceRegular(false);
      setOrdinaryStarting(false);
      setKernelTabId(null);
      setEpoch((n) => n + 1);
    } catch (e) {
      if ((e as { code?: string } | null)?.code === "not_found") {
        pushToast("error", tr("原连接已失效，请选择「重新连接」"));
        return;
      }
      pushToast("error", tr("重新连接失败：{value}。请检查网络后重试", { value: describeError(e) }));
    }
  };

  const runHelperAction = async (action: () => Promise<void>, generation?: number, label = tr("正在处理…")) => {
    if (helperActionBusy) return;
    setHelperActionBusy(true);
    setHelperStatusLoading(false);
    setHelperActionLabel(label);
    try {
      await action();
    } catch (error) {
      if (helperDetailsSessionRef.current === sessionId && (generation === undefined || helperRequestIsCurrent(generation, sessionId))) {
        setHelperPanelError(describeError(error));
        pushToast("error", tr("持久终端组件操作失败：{value}", { value: describeError(error) }));
      }
    } finally {
      if (helperDetailsSessionRef.current === sessionId && (generation === undefined || helperRequestIsCurrent(generation, sessionId))) {
        setHelperActionBusy(false);
      }
    }
  };

  const retryPersistent = () => runHelperAction(async () => {
    const operation = helperOperation;
    if (!operation) return;
    await useUi.getState().retryHelperOperation(storeTabId);
    if (operation.kind === "reattach" && operation.originalTabId) {
      stopRecoveryTimer();
      recoveryRun.current.attempt = 0;
      recoveryRun.current.misses = 0;
      setRecovery({ phase: "retrying", attempt: 1, nextAt: null });
      resumeRef.current = operation.originalTabId;
      resumeAttemptedRef.current = true;
      setForceRegular(false);
      setOrdinaryStarting(false);
      setKernelTabId(null);
      setEpoch((value) => value + 1);
    }
    closeHelperPanel();
  });

  const continueOrdinary = () => runHelperAction(async () => {
    const operation = helperOperation;
    if (!operation) return;
    await useUi.getState().continueHelperOrdinary(storeTabId, false);
    if (operation.kind === "reattach" && operation.originalTabId) {
      resumeRef.current = undefined;
      resumeAttemptedRef.current = false;
      useUi.getState().updateTab(storeTabId, { tabId: undefined });
      setForceRegular(true);
      setOrdinaryStarting(true);
      setKernelTabId(null);
      setEpoch((value) => value + 1);
    }
    closeHelperPanel();
  });

  const cancelHelper = () => runHelperAction(async () => {
    await useUi.getState().cancelHelperOperation(storeTabId);
    closeHelperPanel();
  });

  const refreshHelperDetails = useCallback(async () => {
    setHelperPanelOpen(true);
    if (helperActionBusy) return;
    const generation = nextHelperRequestGeneration();
    setHelperPanelError(null);
    setHelperStatusLoading(true);
    try {
      const result = await terminalApi.helperOperation(sessionId, "", "status");
      if (!helperRequestIsCurrent(generation, sessionId)) return;
      setHelperDetails(result);
      setOfflinePath(null);
      setReplaceFailure(null);
    } catch (error) {
      if (!helperRequestIsCurrent(generation, sessionId)) return;
      const message = describeError(error);
      setHelperPanelError(message);
      pushToast("error", tr("未能读取持久终端组件状态：{message}", { message }));
    } finally {
      if (helperRequestIsCurrent(generation, sessionId)) setHelperStatusLoading(false);
    }
  }, [sessionId, pushToast, helperActionBusy]);

  useEffect(() => {
    if (previousHelperSessionRef.current === sessionId) return;
    previousHelperSessionRef.current = sessionId;
    helperRequestGenerationRef.current += 1;
    useUi.getState().dismissHelperOperation(storeTabId);
    setHelperPanelOpen(false);
    setHelperActionBusy(false);
    setHelperStatusLoading(false);
    setHelperReady(false);
    setHelperDetails(null);
    setReplaceFailure(null);
    setHelperPanelError(null);
    setOfflinePath(null);
  }, [sessionId, storeTabId]);

  useEffect(() => {
    if (helperOperation?.status !== "succeeded") return;
    useUi.getState().dismissHelperOperation(storeTabId, helperOperation.operationId);
    setHelperPanelOpen(false);
    if (durable) return;
    // This tab started as a regular terminal while the helper deployed; only new tabs become durable.
    setHelperReady(true);
  }, [helperOperation?.operationId, helperOperation?.status, storeTabId, durable]);

  const readiness = useKnownDurableReadiness(sessionId);
  const hint = persistenceHint({
    durable,
    eligible: (sessionKind === "ssh" || sessionKind === "local") && !containerId && !effectiveWinrm,
    local: sessionKind === "local",
    operation: helperOperation && { status: helperOperation.status, kind: helperOperation.kind, message: helperOperation.reason?.message },
    ownedReady: helperReady,
    readiness,
    localHelper,
    regularReason,
  });
  const hintKey = hint ? persistenceHintKey(hint) : null;
  const dismissedHints = usePersistenceDismissals(storeTabId);
  useEffect(() => {
    const live = new Set(useUi.getState().workspaces.flatMap((ws) => ws.panes.flatMap((pane) => pane.tabs.map((tab) => tab.id))));
    prunePersistenceHints(live);
    return () => {
      // Dismissals last for the life of the tab; a remount of a live tab keeps them.
      if (!findStoreTab(useUi.getState().workspaces, storeTabId)) forgetPersistenceHints(storeTabId);
    };
  }, [storeTabId]);
  const hintShown = hint !== null && hintKey !== null && !dismissedHints.has(hintKey);
  const failureKey = hint && hintKey && !hintShown && persistenceHintFailure(hint) ? hintKey : undefined;
  const failureMark = hint && failureKey ? persistenceHintMessage(hint, sessionKind === "local") : undefined;
  const hintNote = hint ? persistenceHintNote(hint) : undefined;
  useEffect(() => {
    // The tab strip names the live state; a dismissed failure that still applies leaves a mark on the tab.
    publishPersistenceTab(storeTabId, { note: hintNote, failureMark, failureKey });
  }, [storeTabId, hintNote, failureMark, failureKey]);
  const hintShownRef = useRef(hintShown);
  hintShownRef.current = hintShown && visible !== false;

  useEffect(() => {
    if (helperOperation?.status !== "awaiting_choice") return;
    // The hint bar already explains a deployment that needs a choice when it is on screen.
    if (helperOperation.kind !== "reattach" && hintShownRef.current) return;
    // A toast instead of opening the dialog keeps focus with whatever the user is typing.
    pushToast(
      helperOperation.kind === "reattach" ? "error" : "info",
      helperOperation.kind === "reattach" ? tr("未能恢复原持久终端，请选择重试或新建临时终端") : tr("暂时无法使用持久终端，该标签页已改用临时终端"),
      { label: tr("查看选项"), onSelect: () => setHelperPanelOpen(true) },
    );
  }, [helperOperation?.operationId, helperOperation?.status, helperOperation?.kind, pushToast]);

  // A new durable terminal next to this one, in the same folder when it is known; this tab stays open.
  const openDurableTerminal = () => {
    const session = useUi.getState().sessions.find((item) => item.id === sessionId);
    if (session) void openTerminalTab(session, undefined, myPaneId ?? undefined, cwd ? { directory: cwd } : undefined);
  };
  const openHelper = () => {
    if (helperOperation) setHelperPanelOpen(true);
    else void refreshHelperDetails();
  };
  const openLocalHelperSettings = () => {
    useUi.getState().addTab({ id: "settings", kind: "settings", title: tr("设置"), closable: true });
    showSettingsSection("settings-terminal");
  };
  // Only sessions served by a durable helper can reopen as durable or manage the helper.
  const durableHelper = sessionKind === "ssh" || (sessionKind === "local" && localDurableEnabled(localHelper));
  // A managed device's helper is managed from the same window: its agent bridges the consent the user gives here.
  const manageHelper = sessionKind === "device" ? openHelper : !durableHelper ? undefined : sessionKind === "local" ? openLocalHelperSettings : openHelper;

  const closeHelperPanel = () => setHelperPanelOpen(false);

  const importOfflineHelper = async () => {
    if (helperActionBusy) return;
    const requestSessionId = sessionId;
    const selected = await promptText(tr("离线组件文件的本地路径（请先核对 SHA-256 与协议，确认前不会用于部署）"), "");
    if (!selected?.trim() || helperDetailsSessionRef.current !== requestSessionId) return;
    const path = selected.trim();
    setHelperPanelOpen(true);
    const generation = nextHelperRequestGeneration();
    await runHelperAction(async () => {
      const result = await terminalApi.helperOffline(sessionId, path);
      if (!helperRequestIsCurrent(generation, sessionId)) return;
      setHelperDetails(result);
      setOfflinePath(path);
      setHelperPanelError(null);
    }, generation);
  };

  const confirmOfflineHelper = () => {
    if (helperActionBusy) return;
    const generation = nextHelperRequestGeneration();
    return runHelperAction(async () => {
      const offline = helperDetails?.offline;
      if (!offlinePath || !offline) return;
      const result = await terminalApi.helperOffline(sessionId, offlinePath, offline.sha256, true);
      if (!helperRequestIsCurrent(generation, sessionId)) return;
      setHelperDetails((current) => current ? { ...current, offline: result.offline } : result);
      if (result.offline?.trusted) {
        closeHelperPanel();
        pushToast("success", tr("已信任所选的离线组件文件，后续连接将使用它"));
      }
    }, generation);
  };

  const updateHelper = (interruptActive: boolean) => {
    if (helperActionBusy) return;
    const generation = nextHelperRequestGeneration();
    return runHelperAction(async () => {
      try {
        if (interruptActive) {
          const confirmed = await ask(tr("更新将结束该主机上所有持久终端中运行的进程，且无法恢复。是否中断并更新？"), {
            title: tr("中断进程并更新"), kind: "warning",
          });
          if (!confirmed || !helperRequestIsCurrent(generation, sessionId)) return;
        }
        const result = await terminalApi.helperUpdate(sessionId, interruptActive);
        if (!helperRequestIsCurrent(generation, sessionId)) return;
        setHelperDetails(result);
        setHelperPanelError(null);
        const status = result.update?.status;
        if (status === "current" || status === "updated" || (status === "interrupted" && result.update?.updated)) {
          setHelperPanelOpen(false);
          pushToast("success", status === "current" ? tr("持久终端组件已是最新版本") : tr("持久终端组件已更新"));
        } else if (status === "deferred") {
          setHelperPanelOpen(false);
          pushToast("info", tr("当前有进程在运行，组件更新已延后"), {
            label: tr("查看"), onSelect: () => {
              if (helperRequestIsCurrent(generation, sessionId)) setHelperPanelOpen(true);
            },
          });
        } else {
          setHelperPanelError(result.update?.detail || tr("暂时无法确认更新结果，请重新检查组件状态"));
        }
      } catch (error) {
        if (!helperRequestIsCurrent(generation, sessionId)) return;
        const rollback = rollbackResultFromError(error);
        if (!rollback) throw error;
        setHelperDetails(rollback);
        setHelperPanelError(describeError(error));
      }
    }, generation, tr("正在更新持久终端组件…"));
  };

  // Ends the older helper the user agreed to in the helper window, with the sessions it showed.
  const replaceLegacyHelper = (consentToken: string) => {
    if (helperActionBusy) return;
    const generation = nextHelperRequestGeneration();
    setReplaceFailure(null);
    return runHelperAction(async () => {
      let result: HelperOperationResult;
      try {
        result = await terminalApi.helperReplaceLegacy(sessionId, consentToken);
      } catch (error) {
        const failure = replaceFailureFromError(error);
        if (!failure) throw error;
        if (!helperRequestIsCurrent(generation, sessionId)) return;
        // The window keeps the failure and its stage; the old helper's detail no longer applies.
        setReplaceFailure(failure);
        setHelperDetails((current) => current ? { ...current, legacy: null } : current);
        setHelperPanelError(null);
        return;
      }
      if (!helperRequestIsCurrent(generation, sessionId)) return;
      setHelperDetails(result);
      setHelperPanelError(null);
      if (result.update?.status === "replaced") {
        setHelperPanelOpen(false);
        const forced = result.update.stopped === true && result.update.forced ? tr("；旧版组件被强制结束，部分后台进程可能仍在运行") : "";
        pushToast(result.update.stopped !== true || result.update.forced ? "info" : "success", `${replacedText(result.update)}${forced}`);
      } else if (result.legacy?.stale) {
        setHelperPanelError(tr("旧版组件的状态已变化，请核对最新的会话数后重新确认"));
      }
    }, generation, tr("正在终止旧版组件并替换为新版…"));
  };

  const deferHelperUpdate = () => {
    setHelperDetails((current) => current?.update ? {
      ...current,
      update: { status: "deferred", detail: tr("已选择稍后更新") },
    } : current);
    closeHelperPanel();
    pushToast("info", tr("暂不更新，下次查看持久终端状态时仍会提示"));
  };

  const startRecording = async () => {
    if (!kernelTabId) return;
    const name = `${title}-${Date.now()}.log`.replace(/[\\/:*?"<>|]/g, "_");
    const path = await pickSavePath(name);
    if (!path) return;
    try {
      await terminalApi.recordStart(kernelTabId, path);
    } catch (e) {
      pushToast("error", tr("无法开始录制：{value}", { value: describeError(e) }));
    } finally {
      await useUi.getState().resyncRecording(kernelTabId);
    }
  };

  const stopRecording = async () => {
    if (!kernelTabId) return;
    try {
      await terminalApi.recordStop(kernelTabId);
    } catch (e) {
      pushToast("error", tr("无法停止录制：{value}", { value: describeError(e) }));
    } finally {
      await useUi.getState().resyncRecording(kernelTabId);
    }
  };

  const saveLogToFile = async () => {
    if (!kernelTabId) return;
    const name = `${title}-${Date.now()}.log`.replace(/[\\/:*?"<>|]/g, "_");
    const path = await pickSavePath(name);
    if (!path) return;
    try {
      await terminalApi.exportLog(kernelTabId, path);
      const where = await finishSave(path, name);
      pushToast(
        where ? "success" : "info",
        where ? tr("已导出到 {where}", { where }) : tr("已取消保存"),
      );
    } catch (e) {
      pushToast("error", tr("导出失败：{value}。请更换保存位置后重试", { value: describeError(e) }));
    }
  };

  const pasteSelectionBack = async () => {
    if (!kernelTabId) return;
    const selected = handleRef.current?.getSelection() ?? "";
    if (!selected) return;
    if (!(await confirmMultilinePaste(selected, storeTabId, handleRef.current?.bracketedPasteMode() ?? false))) return;
    handleRef.current?.paste(selected);
  };

  const handlePasteFiles = useCallback(
    async (files: File[], skippedEntries: string[] = []) => {
      // /tmp and the file channel only make sense for POSIX hosts: WinRM has no /tmp and a 48 KiB write limit,
      // and a container terminal would receive files on the host instead of in the container.
      if (effectiveWinrm || sessionKind === "docker" || containerId) {
        pushToast("info", tr("当前终端类型不支持粘贴上传文件，请在文件面板中上传"));
        return;
      }
      // A Telnet terminal has no file channel at all.
      if (!hostToolsSupported(sessionKind)) {
        pushToast("info", tr("这个终端无法接收文件：Telnet 连接没有文件传输通道"));
        return;
      }
      if (!kernelTabId) return;
      const { accepted, skipped } = splitOversizedFiles(files);
      const notes: string[] = [];
      if (skipped.length > 0) {
        notes.push(
          tr("已跳过超过 {value} MB 的文件：{join}", { value: MAX_PASTE_FILE_BYTES / 1024 / 1024, join: skipped.map((f) => displayFileName(f.name)).join("、") }),
        );
      }
      if (skippedEntries.length > 0) notes.push(tr("已跳过无法上传的条目：{join}", { join: skippedEntries.join("、") }));
      const skippedNote = notes.join("；");
      if (skippedNote) pushToast("info", skippedNote);
      if (accepted.length === 0) {
        setImagePaste({ phase: "error", message: skippedNote || tr("没有可上传的文件") });
        return;
      }
      // Hosts with Windows paths (a local session on a Windows desktop, OpenSSH on Windows) have no /tmp; the private
      // directory below is POSIX-only, so refuse instead of guessing a temp directory.
      let pathStyle: string | undefined;
      try {
        pathStyle = (await fsApi.roots(sessionId)).pathStyle;
      } catch {
        pathStyle = undefined;
      }
      if (pathStyle === "windows") {
        setImagePaste({ phase: "error", message: tr("该主机使用 Windows 路径，没有 /tmp；请改用文件面板上传") });
        return;
      }
      // The asset may map the upload directory (as the file channel sees it) to another path in the shell, for
      // chrooted SFTP accounts. Read it at paste time so an edited asset applies without reconnecting.
      let pasteDirs: PasteDirSettings = DEFAULT_PASTE_DIRS;
      if (sessionAssetId && typeof assetApi.get === "function") {
        let options: Record<string, unknown> | undefined;
        try {
          options = (await assetApi.get(sessionAssetId))?.options as Record<string, unknown> | undefined;
        } catch {
          options = undefined;
        }
        const resolved = pasteDirSettings(options);
        if (!resolved.ok) {
          setImagePaste({ phase: "error", message: tr("资产高级选项中的{error}；请在资产设置中修正", { error: resolved.error }) });
          return;
        }
        pasteDirs = resolved.settings;
        // The NexTerm file channel sees the host as the shell does, so a chrooted SFTP view does not apply to it.
        if (pasteDirs.terminalDir !== pasteDirs.uploadDir && typeof fsApi.roots === "function") {
          const channel = await fsApi.roots(sessionId).then((roots) => roots.channel, () => undefined);
          if (channel === "helper") pasteDirs = { ...pasteDirs, uploadDir: pasteDirs.terminalDir };
        }
      }
      const run: PasteUploadRun = { cancelled: false, transfer: null };
      pasteUploadRef.current = run;
      const totalBytes = accepted.reduce((sum, file) => sum + file.size, 0);
      const uploadingMessage = (done: number) =>
        tr("正在上传 {length} 个文件到该主机的 {terminalDir}…{value}", { length: accepted.length, terminalDir: pasteDirs.terminalDir, value: totalBytes > 0 ? ` ${Math.min(100, Math.floor((done / totalBytes) * 100))}%` : "" });
      setImagePaste({ phase: "uploading", message: uploadingMessage(0), cancellable: true });
      // An unguessable, exclusively created 0700 directory: nobody else on the host can pre-create, link or read it.
      // With the asset option that skips it, files go straight into the upload directory under names with a random
      // suffix, and only those files are cleaned up on failure.
      const flat = pasteDirs.flat;
      const dir = flat ? pasteDirs.uploadDir : joinPastePath(pasteDirs.uploadDir, `nexterm-paste-${crypto.randomUUID()}`);
      let dirCreated = false;
      const uploadedPaths: string[] = [];
      try {
        if (!flat) {
          await fsApi.mkdirPrivate(sessionId, dir);
          dirCreated = true;
        }
        const names = uniquePasteFileNames(
          accepted.map((file) => {
            if (file.name) return file.name;
            return file.type.startsWith("image/") ? `image.${pasteFileExtension(file)}` : "file";
          }),
        );
        const links: string[] = [];
        let doneBytes = 0;
        for (const [index, file] of accepted.entries()) {
          if (run.cancelled) throw new PasteUploadCancelled();
          const name = flat ? randomizedPasteFileName(names[index], randomPasteToken()) : names[index];
          const path = joinPastePath(dir, name);
          if (flat) uploadedPaths.push(path);
          const transfer = { taskId: createTransferTaskId(), attemptId: createTransferTaskId() };
          run.transfer = transfer;
          if (file.size <= UPLOAD_CHUNK_SIZE) {
            const bytes = new Uint8Array(await file.arrayBuffer());
            if (run.cancelled) throw new PasteUploadCancelled();
            await fsApi.write(sessionId, path, bytesToBase64(bytes), false, transfer.taskId, transfer.attemptId);
          } else {
            const before = doneBytes;
            await uploadChunked({
              sessionId,
              remotePath: path,
              source: fileChunkSource(file),
              ...transfer,
              onProgress: (transferred) => {
                if (pasteUploadRef.current === run && !run.cancelled) {
                  setImagePaste({ phase: "uploading", message: uploadingMessage(before + transferred), cancellable: true });
                }
              },
            });
          }
          run.transfer = null;
          doneBytes += file.size;
          if (pasteUploadRef.current === run && !run.cancelled) {
            setImagePaste({ phase: "uploading", message: uploadingMessage(doneBytes), cancellable: true });
          }
          links.push(markdownFileLink(name, terminalPastePath(pasteDirs, path)));
        }
        if (run.cancelled) throw new PasteUploadCancelled();
        const text = links.join(" ");
        // Last line of defence: the link goes straight to the shell, so no control byte may reach it.
        if (TERMINAL_CONTROL.test(text)) throw new Error(tr("生成的链接包含控制字符，已拒绝插入"));
        handleRef.current?.paste(text);
        setImagePaste({
          phase: "success",
          message: tr("已上传 {length} 个文件到该主机的 {terminalDir} 并插入链接{value}", { length: links.length, terminalDir: pasteDirs.terminalDir, value: skippedNote ? `；${skippedNote}` : "" }),
        });
      } catch (e) {
        let cleanupNote = "";
        if (dirCreated) {
          try {
            await fsApi.delete(sessionId, dir, true);
          } catch {
            cleanupNote = tr("；未能清理 {dir}，请手动删除", { dir });
          }
        }
        const leftover: string[] = [];
        for (const path of uploadedPaths) {
          try {
            await fsApi.delete(sessionId, path, false);
          } catch (cleanupError) {
            // A file that was never created is already gone; anything else stays and is named.
            if ((cleanupError as { code?: unknown } | null)?.code !== "not_found") leftover.push(path);
          }
        }
        if (leftover.length > 0) cleanupNote = tr("；未能清理 {join}，请手动删除", { join: leftover.join("、") });
        const message =
          e instanceof PasteUploadCancelled || run.cancelled
            ? tr("已取消上传{cleanupNote}", { cleanupNote })
            : (e as { code?: unknown } | null)?.code === "not_found"
              ? pasteDirs.custom
                ? tr("文件上传到 {uploadDir} 失败：该主机的 SFTP 中没有该目录，请检查资产高级选项中的粘贴上传目录{cleanupNote}", { uploadDir: pasteDirs.uploadDir, cleanupNote })
                : // The SFTP view has no /tmp, typically a chrooted SFTP account.
                  tr("文件上传到 /tmp 失败：该主机的 SFTP 中没有 /tmp（常见于受限的 chroot SFTP 账号），请改用文件面板上传到可写目录，或在资产高级选项中设置粘贴上传目录{cleanupNote}", { cleanupNote })
              : tr("文件上传到 {uploadDir} 失败：{value}{cleanupNote}", { uploadDir: pasteDirs.uploadDir, value: describeError(e), cleanupNote });
        setImagePaste({ phase: "error", message });
      } finally {
        if (pasteUploadRef.current === run) pasteUploadRef.current = null;
      }
    },
    [kernelTabId, pushToast, sessionId, sessionKind, sessionAssetId, containerId, effectiveWinrm],
  );

  const cancelPasteUpload = () => {
    const run = pasteUploadRef.current;
    if (!run) return;
    run.cancelled = true;
    setImagePaste({ phase: "uploading", message: tr("正在取消上传…") });
    if (run.transfer) void fsApi.cancel(run.transfer.taskId, run.transfer.attemptId).catch(() => undefined);
  };

  const pasteImagesFromClipboard = async () => {
    if (!kernelTabId) return;
    const pasteKey = pasteShortcutLabel(getCtrlVPaste());
    const pasteHint = tr("请在终端内按 {pasteKey} 粘贴文件，或将文件拖入终端", { pasteKey });
    if (typeof navigator.clipboard?.read !== "function") {
      handleRef.current?.focus();
      pushToast("info", tr("当前环境不支持直接读取剪贴板图片；{pasteHint}", { pasteHint }));
      return;
    }
    const files: File[] = [];
    try {
      const items = await navigator.clipboard.read();
      for (const item of items) {
        const type = item.types.find((t) => t.startsWith("image/"));
        if (!type) continue;
        const blob = await item.getType(type);
        files.push(new File([blob], `pasted-image.${type.slice("image/".length) || "png"}`, { type }));
      }
    } catch (e) {
      const name = (e as { name?: string } | null)?.name;
      if (name === "NotAllowedError" || name === "SecurityError") {
        handleRef.current?.focus();
        pushToast("info", tr("当前环境未允许直接读取剪贴板图片；{pasteHint}", { pasteHint }));
      } else {
        pushToast("error", tr("未能读取剪贴板图片：{value}", { value: describeError(e) }));
      }
      return;
    }
    if (files.length === 0) {
      pushToast("info", tr("剪贴板中没有图片：请先截图或复制图片文件，再在终端中按 {pasteKey} 或拖入", { pasteKey }));
      return;
    }
    await handlePasteFiles(files);
  };

  useEffect(() => {
    // A finished upload's outcome is transient feedback; only an upload in progress stays on screen.
    if (!imagePaste || imagePaste.phase === "uploading") return;
    const timer = window.setTimeout(() => setImagePaste(null), imagePaste.phase === "error" ? 8000 : 4500);
    return () => window.clearTimeout(timer);
  }, [imagePaste]);

  const inputCommand = async () => {
    if (!kernelTabId) return;
    const cmd = await promptText(tr("要发送到终端的命令（可多行，回车换行）"), "", {
      multiLine: true,
    });
    if (!cmd) return;
    const body = cmd.endsWith("\n") ? cmd : `${cmd}\n`;
    const result = await sendData(body, { fromCommand: true });
    if (result === "sent") pushToast("success", tr("命令已发送"));
  };

  const toggleBlocksPanel = () => {
    setBlocksOpen(!blocksOpen);
  };

  // On narrow panes the toolbar keeps a single row; the status labels that sit in a second row on wide panes are
  // listed here instead, and the menu button shows a dot while any of them needs attention.
  const narrowStatusItems: MenuItem[] = [
    ...(staleConfig
      ? ([
          { kind: "item", label: tr("配置已修改，重连后生效"), disabled: true },
          {
            kind: "item",
            label: tr("使用当前配置重连"),
            disabled: !canReconnect,
            onSelect: () => void reconnectSession(),
          },
        ] satisfies MenuItem[])
      : []),
    ...(effectiveWinrm ? ([{ kind: "item", label: tr("PowerShell 会话（WinRM）"), disabled: true }] satisfies MenuItem[]) : []),
    ...(containerId
      ? ([{ kind: "item", label: execInterrupted ? tr("容器命令已结束") : tr("容器内命令"), disabled: true }] satisfies MenuItem[])
      : []),
    ...(aiInputAt !== null ? ([{ kind: "item", label: tr("AI 正在输入"), disabled: true }] satisfies MenuItem[]) : []),
    ...(throttleNow?.active
      ? ([{ kind: "item", label: tr("输出未及时送达，画面可能有延迟"), disabled: true }] satisfies MenuItem[])
      : []),
    ...(throttleNow?.resyncing
      ? ([{ kind: "item", label: tr("输出过快，正在同步画面"), disabled: true }] satisfies MenuItem[])
      : []),
    ...(streamBacklog
      ? ([{ kind: "item", label: tr("渲染跟不上输出，画面可能有延迟"), disabled: true }] satisfies MenuItem[])
      : []),
    ...(recording?.state === "failed"
      ? ([{ kind: "item", label: tr("录制失败"), hint: recording.safeError || undefined, disabled: true }] satisfies MenuItem[])
      : []),
    ...(cwd
      ? ([
          {
            kind: "item",
            label: tr("复制当前目录"),
            hint: cwd,
            onSelect: () => void copyTextWithToast(cwd),
          },
        ] satisfies MenuItem[])
      : []),
  ];
  const narrowStatusAttention =
    staleConfig ||
    throttleNow?.active === true ||
    throttleNow?.resyncing === true ||
    streamBacklog != null ||
    recording?.state === "failed";

  const buildToolbarOverflowMenu = (): MenuItem[] => [
    ...(narrowStatusItems.length > 0
      ? ([{ kind: "group", label: tr("状态") }, ...narrowStatusItems, { kind: "separator" }] satisfies MenuItem[])
      : []),
    { kind: "group", label: tr("操作") },
    {
      kind: "item",
      label: tr("搜索终端内容"),
      icon: <IconSearch size={13} />,
      accel: searchBindingLabel,
      onSelect: () => {
        if (searchOpen) {
          closeSearch();
          return;
        }
        setSearchOpen(true);
        window.setTimeout(() => searchInputRef.current?.focus(), 0);
      },
    },
    {
      kind: "item",
      label: tr("快速选择"),
      accel: formatBinding(bindings.terminalQuickSelect),
      // After the menu closes, so the overlay's keyboard handling starts with the terminal focused.
      onSelect: () => window.setTimeout(() => startTerminalQuickSelect(storeTabId), 0),
    },
    {
      kind: "item",
      label: tr("会话侧栏"),
      icon: <IconPanelRight size={13} />,
      hint: sidebarShown ? tr("已打开") : undefined,
      accel: formatBinding(bindings.sessionSidebar),
      onSelect: toggleSidebarHere,
    },
    ...(previewShareEnabled && kernelTabId
      ? ([
          {
            kind: "item",
            label: tr("预览链接"),
            icon: <IconGlobe size={13} />,
            hint: previewActive ? tr("分享中") : tr("创建或管理预览链接"),
            onSelect: () => setPreviewOpenRequest((n) => n + 1),
          },
        ] satisfies MenuItem[])
      : []),
    ...(blocksSupported
      ? ([
          { kind: "separator" },
          { kind: "group", label: tr("命令列表") },
          {
            kind: "item",
            label: tr("上一条命令"),
            icon: <IconArrowUp size={13} />,
            disabled: !blocks.length,
            hint: formatBinding(bindings.previousPrompt) || undefined,
            onSelect: () => handleRef.current?.navigateBlock("prev"),
          },
          {
            kind: "item",
            label: tr("下一条命令"),
            icon: <IconArrowDown size={13} />,
            disabled: !blocks.length,
            hint: formatBinding(bindings.nextPrompt) || undefined,
            onSelect: () => handleRef.current?.navigateBlock("next"),
          },
          {
            kind: "item",
            label: tr("复制上一条命令的输出"),
            icon: <IconCopy size={13} />,
            disabled: !blocks.some((b) => b.endedAt !== null),
            hint: formatBinding(bindings.copyLastOutput) || undefined,
            onSelect: copyLastOutput,
          },
          {
            kind: "item",
            label: tr("用 AI 生成命令"),
            icon: <IconSparkles size={13} />,
            disabled: !kernelTabId,
            hint: formatBinding(bindings.generateCommand) || undefined,
            onSelect: () => setAiCommandOpen(true),
          },
          {
            kind: "item",
            label: tr("命令列表"),
            icon: <IconList size={13} />,
            hint: blocks.length > 0 ? tr("{length} 条", { length: blocks.length }) : tr("折叠、复制或定位命令输出"),
            onSelect: toggleBlocksPanel,
          },
        ] satisfies MenuItem[])
      : []),
    { kind: "separator" },
    { kind: "group", label: tr("命令广播") },
    {
      kind: "item",
      label: tr("广播到当前分屏"),
      icon: <IconZap size={13} />,
      hint: tr("同面板全部终端"),
      onSelect: () => void enableBroadcastScope("pane"),
    },
    {
      kind: "item",
      label: tr("广播到全部终端"),
      hint: tr("全部已打开工作区"),
      onSelect: () => void enableBroadcastScope("all"),
    },
    {
      kind: "item",
      label: tr("选择广播目标…"),
      hint: broadcastCount > 0 ? tr("已选 {broadcastCount} 个", { broadcastCount }) : tr("逐个勾选"),
      onSelect: () => setBroadcastPickerOpen(true),
    },
    ...(broadcastCount > 0
      ? ([
          {
            kind: "item",
            label: tr("关闭广播"),
            danger: true,
            onSelect: closeBroadcast,
          },
        ] satisfies MenuItem[])
      : []),
    { kind: "separator" },
    { kind: "group", label: tr("录制") },
    {
      kind: "item",
      label: recording?.state === "running" ? tr("停止录制") : recording?.state === "failed" ? tr("重新开始录制…") : tr("开始录制…"),
      icon: <IconSave size={13} />,
      hint: recording?.state === "running" ? tr("停止并保存当前录制") : tr("录制后续终端输出"),
      disabled: !kernelTabId,
      onSelect: () => void (recording?.state === "running" ? stopRecording() : startRecording()),
    },
    { kind: "separator" },
    {
      kind: "item",
      label: tr("字符编码"),
      submenu: ENCODINGS.map((enc) => ({
        kind: "item",
        label: enc,
        hint: enc === encoding ? tr("当前") : undefined,
        onSelect: () => void applyEncoding(enc),
      })),
    },
    ...(sessionKind === "ssh"
      ? ([
          { kind: "separator" },
          {
            kind: "item",
            label: tr("持久终端组件…"),
            onSelect: () => void refreshHelperDetails(),
          },
          ...(!WEB
            ? ([{ kind: "item", label: tr("导入离线组件文件…"), onSelect: () => void importOfflineHelper() }] satisfies MenuItem[])
            : []),
        ] satisfies MenuItem[])
      : []),
  ];

  const toolbarRef = useRef<HTMLDivElement>(null);
  // A toolbar too narrow for its buttons folds them into the menu button instead of pushing them out of the pane.
  const toolbarCollapsed = useCollapseOnOverflow(toolbarRef);

  const openToolbarOverflow = (e: ReactMouseEvent<HTMLButtonElement>) => {
    e.stopPropagation();
    const r = e.currentTarget.getBoundingClientRect();
    setMenu({ x: r.left, y: r.bottom, title: tr("终端操作"), items: buildToolbarOverflowMenu() });
  };

  // Link actions for the terminal menu: right-click on a hovered link, or a
  // touch long-press on one (touch has no modifier for opening).
  const buildLinkMenu = (uri: string): MenuItem[] => {
    const inApp = terminalIntegrations().openInApp;
    const plan = planTerminalLink(uri);
    const webUrl = plan.kind === "external" && /^https?:/i.test(plan.url) ? plan.url : null;
    return [
    { kind: "group", label: tr("链接") },
    {
      kind: "item",
      label: tr("打开链接"),
      hint: tr("不受修饰键和鼠标捕获影响"),
      onSelect: () => handleRef.current?.openLink(uri),
    },
    ...(inApp && webUrl
      ? [{ kind: "item" as const, label: tr("在 NexTerm 中打开"), onSelect: () => inApp(webUrl) }]
      : []),
    {
      kind: "item",
      label: tr("复制链接"),
      icon: <IconCopy size={13} />,
      onSelect: () =>
        void copyText(cleanTerminalLink(uri)).then(
          () => pushToast("success", tr("已复制链接")),
          (e: unknown) => pushToast("error", tr("复制链接失败：{value}", { value: describeError(e) })),
        ),
    },
    ];
  };

  // Actions for an IP or host:port under the right-click.
  const buildAddressMenu = (target: DetectedTarget): MenuItem[] =>
    buildTargetMenu(target, {
      sessionId,
      listAssets: () => assetApi.list(),
      openHostDetail,
      openAssetDraft: setAssetDraft,
      createLocalForward: terminalIntegrations().createLocalForward,
      forwardSupported: hostToolsSupported(sessionKind),
      openForwardTab: (id) =>
        useUi.getState().addTab({ id: nextTabId(`forward-${id}`), kind: "forward", title: tr("端口转发"), sessionId: id, closable: true }),
      copy: copyText,
      toast: pushToast,
      describeError,
    });

  const openLinkMenu = (request: TerminalLinkMenuRequest) => {
    setMenu({ x: request.x, y: request.y, title: displayTerminalLink(request.uri), items: buildLinkMenu(request.uri) });
  };

  const askAiSelection = (selected: string) => {
    askAiAboutSelection(selected, { storeTabId, title, host: sessionName });
  };

  const buildTerminalMenu = (): MenuItem[] => {
    const selected = (handleRef.current?.getSelection() ?? "").trim();
    const hasSel = selected.length > 0;
    const firstLine = selected.split("\n")[0];
    const st = useUi.getState();
    const ws = st.workspaces.find((w) =>
      w.panes.some((p) => p.tabs.some((t) => t.id === storeTabId)),
    );
    const pane = ws?.panes.find((p) => p.tabs.some((t) => t.id === storeTabId));
    const isSplit = (ws?.panes.length ?? 1) > 1;
    // A session record the backend no longer has is replaced by a fresh connection; a known one is re-dialed.
    const staleSession = sessionStatus === undefined;

    return [
      { kind: "group", label: tr("操作") },
      {
        kind: "item",
        label: tr("复制"),
        icon: <IconCopy size={13} />,
        disabled: !hasSel,
        onSelect: () => void copyTextWithToast(selected),
      },
      {
        kind: "item",
        label: tr("粘贴"),
        disabled: !kernelTabId,
        onSelect: () => void pasteIntoTerminal(),
      },
      {
        kind: "item",
        label: tr("粘贴图片"),
        hint: tr("上传到该主机的 /tmp，插入链接"),
        disabled: !kernelTabId,
        onSelect: () => void pasteImagesFromClipboard(),
      },
      {
        kind: "item",
        label: tr("粘贴选中文本"),
        icon: <IconEdit size={13} />,
        hint: tr("不修改剪贴板"),
        disabled: !hasSel || !kernelTabId,
        onSelect: () => void pasteSelectionBack(),
      },
      {
        kind: "item",
        label: tr("向 AI 询问选中内容"),
        icon: <IconSparkles size={13} />,
        accel: formatBinding(bindings.askAiSelection),
        disabled: !hasSel,
        onSelect: () => askAiSelection(selected),
      },
      {
        kind: "item",
        label: tr("搜索选中内容的首行"),
        icon: <IconSearch size={13} />,
        accel: searchBindingLabel,
        disabled: !hasSel,
        onSelect: () => {
          searchFor(firstLine);
        },
      },
      {
        kind: "item",
        label: tr("命令输入"),
        icon: <IconCommand size={13} />,
        hint: tr("多行，直接执行"),
        disabled: !kernelTabId,
        onSelect: () => void inputCommand(),
      },
      { kind: "separator" },
      { kind: "group", label: tr("终端") },
      {
        kind: "item",
        label: tr("清屏"),
        disabled: !kernelTabId,
        onSelect: () => handleRef.current?.clear(),
      },
      {
        kind: "item",
        label: recording?.state === "running" ? tr("停止录制") : recording?.state === "failed" ? tr("重新开始录制…") : tr("开始录制…"),
        icon: <IconSave size={13} />,
        hint: recording?.state === "running" ? tr("停止并保存当前录制") : tr("录制后续终端输出"),
        disabled: !kernelTabId,
        onSelect: () => void (recording?.state === "running" ? stopRecording() : startRecording()),
      },
      {
        kind: "item",
        label: tr("导出当前输出…"),
        icon: <IconSave size={13} />,
        hint: tr("屏幕与滚动历史"),
        disabled: !kernelTabId,
        onSelect: () => void saveLogToFile(),
      },
      {
        kind: "item",
        label: tr("重新连接"),
        icon: <IconRefresh size={13} />,
        hint: reconnecting ? tr("正在重新连接…") : statusText,
        disabled: reconnecting || (!staleSession && !canReconnect),
        onSelect: () => void (staleSession ? reconnectHost() : reconnectSession()),
      },
      {
        kind: "item",
        label: tr("断开连接"),
        icon: <IconPlug size={13} />,
        danger: true,
        disabled: !canDisconnect,
        hint: canDisconnect ? undefined : statusText,
        onSelect: () => void disconnectSession(),
      },
      { kind: "separator" },
      { kind: "group", label: tr("分屏") },
      ...([
        { direction: "right", label: tr("向右分屏"), icon: <IconSplitV size={13} />, binding: bindings.splitRight },
        { direction: "down", label: tr("向下分屏"), icon: <IconSplitH size={13} />, binding: bindings.splitDown },
      ] as const).map(({ direction, label, icon, binding }): MenuItem => {
        const tooShort = direction === "down" && !splitAllowedForHeight(window.innerHeight);
        return {
          kind: "item",
          label,
          icon,
          accel: formatBinding(binding),
          disabled: !ws || !pane || tooShort,
          hint: tooShort ? tr("窗口高度不足") : undefined,
          onSelect: () => {
            if (ws && pane) useUi.getState().splitPane(direction, pane.id, ws.id);
          },
        };
      }),
      {
        kind: "item",
        label: tr("关闭窗格（保留标签页）"),
        icon: <IconMergeH size={13} />,
        disabled: !isSplit || !pane,
        accel: formatBinding(bindings.closePane),
        hint: isSplit ? tr("标签页移到相邻窗格") : undefined,
        onSelect: () => {
          if (ws && pane) useUi.getState().closePane(pane.id, ws.id);
        },
      },
    ];
  };

  const openTerminalMenu = (e: ReactMouseEvent<HTMLDivElement>) => {
    e.preventDefault();
    const selected = (handleRef.current?.getSelection() ?? "").trim();
    const link = handleRef.current?.hoveredLink?.() ?? null;
    const target = link ? null : (handleRef.current?.hoveredTarget?.() ?? null);
    setMenu({
      x: e.clientX,
      y: e.clientY,
      title: link
        ? displayTerminalLink(link)
        : target
          ? target.text
          : selected
            ? clipText(selected.split("\n")[0], 80)
            : title,
      items: link
        ? [...buildLinkMenu(link), { kind: "separator" }, ...buildTerminalMenu()]
        : target
          ? [...buildAddressMenu(target), { kind: "separator" }, ...buildTerminalMenu()]
          : buildTerminalMenu(),
    });
  };

  const aiCommandContext: AiCommandContext = {
    cwd: cwd ?? undefined,
    host: sessionName,
    shell: tabShell && tabShell !== "unknown" ? tabShell : undefined,
    os:
      tabShell === "powershell" || tabShell === "cmd"
        ? "windows"
        : sessionKind === "local"
          ? localSessionIsWindows()
            ? "windows"
            : localSessionIsMac()
              ? "macos"
              : "linux"
          : undefined,
  };
  const aiCommandTarget: CommandInsertTarget | null =
    kernelTabId && !attachDead && !control?.exited
      ? {
          tabId: kernelTabId,
          hostLabel: sessionName,
          productionEnvironment: productionClassification?.production ? productionClassification.environment : null,
        }
      : null;
  const closeAiCommand = () => {
    setAiCommandOpen(false);
    window.setTimeout(() => handleRef.current?.focus(), 0);
  };
  const stickyBlock = blocksSupported && stickyBlockIndex !== null ? blocks.find((b) => b.index === stickyBlockIndex) : undefined;
  const failedBlock = blocksSupported && !aiCommandOpen ? failedCommandBlock(blocks, dismissedFailure) : null;

  const commandBlockProps = {
    kernelTabId,
    sourceLabel: title,
    blocks,
    getText: (i: number) => handleRef.current?.copyBlock(i) ?? "",
    onLocate: (i: number) => handleRef.current?.scrollToBlock(i),
    onClear: () => handleRef.current?.clearBlocks(),
    onToast: pushToast,
  };

  return (
    <div ref={paneRef} className={`nx-pane nx-terminal-pane bg-term @container/term ${productionClassification?.production ? "nx-pane-production" : ""}`}>
      <div ref={toolbarRef} className={`nx-toolbar nx-term-toolbar${toolbarCollapsed ? " is-collapsed" : ""}`}>
        <span className="nx-toolbar-title" title={title}>{title}</span>
        <span
          className={`nx-badge ${
            sessionStatus === "connected"
              ? sessionLiveness === "suspect" ? "nx-badge-amber" : "nx-badge-green"
              : sessionStatus === "failed"
                ? "nx-badge-red"
                : ""
          }`}
          title={
            showConnectProgress && connectProgress
              ? `${connectProgress.host}:${connectProgress.port}`
              : statusText
          }
          aria-label={tr("连接状态：{statusText}", { statusText })}
        >
          <span className="nx-dot" />
          <span className="nx-term-status-text">
            {showConnectProgress && connectProgress
              ? `${statusText} · ${connectProgressText(connectProgress)}`
              : statusText}
          </span>
        </span>
        <div className="nx-toolbar-extra">
        {staleConfig && (
          <>
            <span className="nx-badge nx-badge-amber" role="status">
              {tr("资产配置已修改，重新连接后生效")}
            </span>
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-sm"
              disabled={!canReconnect || reconnecting}
              title={tr("使用新的资产配置重新连接，保留当前终端")}
              onClick={() => void reconnectSession()}
            >
              {tr("重新连接")}
            </button>
          </>
        )}
        {effectiveWinrm && (
          <span
            className="nx-badge nx-badge-amber"
            title={tr("WinRM PowerShell 会话：变量、模块和当前目录会保留；不支持 vim/top 等全屏界面和等待键盘输入的程序。无法建立会话时改为每条命令单独执行，终端里会提示")}
          >
            {tr("PowerShell 会话")}
          </span>
        )}
        {containerId && (
          <span
            className={`nx-badge ${execInterrupted ? "nx-badge-amber" : "nx-badge-purple"}`}
            title={tr("docker exec 终端：关闭标签页即结束，不能转入后台")}
          >
            {execInterrupted ? tr("容器命令已结束") : tr("容器内命令")}
          </span>
        )}
        {aiInputAt !== null && (
          <span
            className="nx-badge nx-badge-purple"
            role="status"
            data-ai-input-mark=""
            title={tr("AI 刚刚向此终端写入了输入")}
          >
            <IconSparkles size={11} />
            {tr("AI 正在输入")}
          </span>
        )}
        {throttleNow?.active && (
          <span
            className="nx-badge nx-badge-amber"
            title={tr("终端输出未及时送达此窗口（{inflightBytes} 字节排队中），画面可能有延迟", { inflightBytes: throttleNow.inflightBytes })}
          >
            {tr("传输延迟")}
          </span>
        )}
        {throttleNow?.resyncing && (
          <span className="nx-badge" role="status" title={tr("输出速度较快，画面将自动同步，无需操作")}>
            {tr("输出过快，正在同步画面")}
          </span>
        )}
        {throttleNow?.recovered && (
          <span className="nx-badge nx-badge-green" title={tr("终端输出已跟上，画面恢复实时")}>
            {tr("输出已恢复")}
          </span>
        )}
        {streamBacklog && (
          <span
            className="nx-badge nx-badge-amber"
            title={tr("终端渲染跟不上输出（{pendingBytes} 字节待显示），画面可能有延迟", { pendingBytes: streamBacklog.pendingBytes })}
          >
            {tr("渲染延迟")}
          </span>
        )}
        {recording?.state === "running" && (
          <span className="nx-badge nx-badge-red" title={recording.path || tr("正在录制")}>
            <span className="nx-dot nx-dot-pulse" />
            {tr("录制中")}
          </span>
        )}
        <Cwd cwd={cwd} />
        </div>
        {previewShareEnabled && kernelTabId && (
          <PreviewShareMenu
            tabId={kernelTabId}
            sessionName={title}
            openRequest={previewOpenRequest}
            onActiveChange={setPreviewActive}
          />
        )}
        <div className="nx-spacer" />

        <button
          className={`nx-btn nx-btn-ghost nx-btn-sm nx-term-collapsible @max-[560px]:hidden ${searchOpen ? "bg-neutral-800 text-neutral-100" : ""}`}
          title={tr("搜索终端内容 ({searchBindingLabel})", { searchBindingLabel })}
          aria-label={tr("搜索")}
          aria-pressed={searchOpen}
          onClick={() => (searchOpen ? closeSearch() : setSearchOpen(true))}
        >
          <IconSearch size={13} />
          <span className="nx-term-btn-label">{tr("搜索")}</span>
        </button>

        {encoding !== "utf-8" && (
          <span
            className="nx-badge nx-badge-amber font-mono @max-[560px]:order-1"
            title={tr("终端字符编码")}
          >
            {encoding}
          </span>
        )}

        {blocksSupported && (
          <>
            <span className="nx-divider-v nx-term-collapsible @max-[560px]:hidden" />
            <button
              className="nx-icon-btn nx-icon-btn-sm nx-term-collapsible @max-[560px]:hidden"
              disabled={!blocks.length}
              aria-label={tr("上一条命令")}
              title={tr("上一条命令")}
              onClick={() => handleRef.current?.navigateBlock("prev")}
            >
              <IconArrowUp size={13} />
            </button>
            <button
              className="nx-icon-btn nx-icon-btn-sm nx-term-collapsible @max-[560px]:hidden"
              disabled={!blocks.length}
              aria-label={tr("下一条命令")}
              title={tr("下一条命令")}
              onClick={() => handleRef.current?.navigateBlock("next")}
            >
              <IconArrowDown size={13} />
            </button>
            <button
              className={`nx-btn nx-btn-sm nx-term-collapsible @max-[560px]:hidden ${blocksOpen ? "nx-btn-ghost bg-neutral-800 text-neutral-100" : "nx-btn-ghost"}`}
              title={tr("命令列表：按命令查看、复制或定位输出")}
              aria-label={tr("命令列表")}
              onClick={toggleBlocksPanel}
            >
              <IconList size={13} />
              <span className="nx-term-btn-label">{tr("命令列表")}</span>
              {blocks.length > 0 && <span className="nx-count">{blocks.length}</span>}
            </button>
          </>
        )}
        <button
          className={`nx-btn nx-btn-sm nx-term-collapsible @max-[560px]:hidden ${sidebarShown ? "nx-btn-ghost bg-neutral-800 text-neutral-100" : "nx-btn-ghost"}`}
          aria-pressed={sidebarShown}
          aria-label={tr("侧栏")}
          title={tr("会话侧栏 ({value})", { value: formatBinding(bindings.sessionSidebar) })}
          onClick={toggleSidebarHere}
        >
          <IconPanelRight size={13} />
          <span className="nx-term-btn-label">{tr("侧栏")}</span>
        </button>
        {broadcastCount > 0 && (
          <button
            type="button"
            className="nx-badge nx-badge-red shrink-0 cursor-pointer @max-[560px]:order-1"
            title={tr("命令广播已开启（{broadcastCount} 个终端），只读终端会跳过；单击关闭", { broadcastCount })}
            aria-label={tr("关闭命令广播")}
            onClick={closeBroadcast}
          >
            <span className="nx-dot nx-dot-pulse" />
            {tr("广播 {broadcastCount}", { broadcastCount })}
          </button>
        )}
        <button
          className="nx-icon-btn nx-icon-btn-sm nx-term-more"
          title={tr("更多终端操作（搜索 / 编码 / 命令列表）")}
          aria-label={tr("更多终端操作")}
          onClick={openToolbarOverflow}
        >
          ⋯
          {previewActive && (
            <span
              className="nx-dot nx-term-more-dot ml-0.5 align-middle"
              role="img"
              aria-label={tr("预览链接分享中")}
              data-testid="preview-active-dot"
            />
          )}
          {narrowStatusAttention && (
            <span
              className="nx-dot nx-dot-pulse nx-term-more-dot ml-0.5 align-middle"
              role="img"
              aria-label={tr("有提示需要查看，请打开菜单")}
              data-testid="toolbar-status-dot"
            />
          )}
        </button>
      </div>

      {containerId && execInterrupted && (
        <div role="alert" className="flex shrink-0 flex-wrap items-center gap-2 border-b border-amber-800/50 bg-amber-950/30 px-2.5 py-1.5 text-xs text-amber-300">
          <span>{tr("容器内的命令已中断，原进程和输入无法恢复。重新打开将启动新的命令。")}</span>
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm"
            disabled={sessionStatus !== "connected" || !execTargetMatches}
            onClick={restartExec}
          >
            {sessionStatus === "connected" ? tr("重新打开") : tr("等待主机重新连接")}
          </button>
          {!execTargetMatches && <span>{tr("原主机已改变，请从容器列表重新打开。")}</span>}
        </div>
      )}

      {recording?.state === "failed" && (
        <div role="alert" className="flex shrink-0 flex-wrap items-center gap-2 border-b border-red-900/50 bg-red-950/30 px-2.5 py-1.5 text-xs text-red-200">
          <span>{tr("录制失败：{value}", { value: recording.safeError || tr("原因未知") })}</span>
          {recording.path && <span className="font-mono break-all">{tr("路径：{path}", { path: recording.path })}</span>}
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm"
            title={tr("复制录制错误")}
            onClick={() => void copyTextWithToast(recording.safeError || tr("未知错误"))}
          >
            {tr("复制错误")}
          </button>
          {recording.path && (
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-sm"
              title={tr("复制录制路径")}
              onClick={() => void copyTextWithToast(recording.path || "")}
            >
              {tr("复制路径")}
            </button>
          )}
        </div>
      )}

      {productionClassification?.production && (
        <div className="shrink-0 px-2 pt-1.5" data-testid="terminal-production-warning">
          <ProductionWriteRiskNotice
            environment={productionClassification.environment}
            production
            operation={tr("终端")}
          />
        </div>
      )}

      {workspaceId && (
        <BroadcastStrip
          workspaceId={workspaceId}
          myStoreTabId={storeTabId}
          onManage={() => setBroadcastPickerOpen(true)}
        />
      )}

      {searchOpen && (
        <div className="flex shrink-0 items-center gap-1.5 border-b border-neutral-800/60 bg-neutral-900/70 px-2.5 py-1.5">
          <div className="nx-field max-w-[260px] @max-[560px]:min-w-0 @max-[560px]:max-w-none @max-[560px]:flex-1">
            <span className="nx-field-icon">
              <IconSearch size={12} />
            </span>
            <input
              autoFocus
              ref={searchInputRef}
              className="nx-input nx-input-sm"
              placeholder={tr("搜索终端内容…")}
              value={query}
              aria-invalid={searchRegexError ? true : undefined}
              onChange={(e) => setQuery(e.target.value)}
              onKeyDown={(e) => {
                // Enter that commits an IME composition must not jump to a match.
                if (isImeKeyEvent(e)) return;
                if (e.key === "Enter") {
                  e.preventDefault();
                  runSearch(e.shiftKey ? "previous" : "next");
                } else if (e.key === "Escape") {
                  e.preventDefault();
                  closeSearch();
                }
              }}
            />
          </div>
          <div className="flex shrink-0 items-center gap-1.5 @max-[560px]:hidden" data-testid="terminal-search-flags">
            {searchFlagButtons}
          </div>
          <div ref={searchOptionsRef} className="relative hidden shrink-0 @max-[560px]:block">
            <button
              type="button"
              className={`nx-icon-btn ${searchOptionsOpen || searchFlagsActive ? "bg-neutral-800 text-neutral-100" : ""}`}
              aria-label={tr("搜索选项")}
              title={tr("搜索选项")}
              aria-haspopup="true"
              aria-expanded={searchOptionsOpen}
              onClick={() => setSearchOptionsOpen((open) => !open)}
            >
              <IconSettings size={13} />
            </button>
            {searchOptionsOpen && (
              <div
                className="absolute right-0 top-full z-20 mt-1 flex items-center gap-1 rounded-md border border-neutral-800 bg-neutral-900 p-1 shadow-lg"
                data-testid="terminal-search-options"
                onKeyDown={(e) => {
                  if (e.key !== "Escape" || isImeKeyEvent(e)) return;
                  e.preventDefault();
                  e.stopPropagation();
                  setSearchOptionsOpen(false);
                  searchInputRef.current?.focus();
                }}
              >
                {searchFlagButtons}
              </div>
            )}
          </div>
          {query && (
            <span
              className={`min-w-0 shrink truncate whitespace-nowrap text-[11px] tabular-nums ${
                searchRegexError || searchResults?.resultCount === 0 ? "text-red-300" : "text-neutral-400"
              }`}
              role="status"
              aria-live="polite"
              data-testid="terminal-search-status"
              title={searchRegexError ?? undefined}
            >
              {searchRegexError ? tr("正则表达式无效") : searchResults ? searchCountLabel(searchResults) : ""}
            </span>
          )}
          <button
            className="nx-icon-btn"
            aria-label={tr("上一个匹配")}
            title={tr("上一个")}
            onClick={() => runSearch("previous")}
          >
            <IconArrowUp size={13} />
          </button>
          <button
            className="nx-icon-btn"
            aria-label={tr("下一个匹配")}
            title={tr("下一个")}
            onClick={() => runSearch("next")}
          >
            <IconArrowDown size={13} />
          </button>
          <div className="nx-spacer @max-[560px]:hidden" />
          <button className="nx-icon-btn" aria-label={tr("关闭搜索")} title={tr("关闭搜索")} onClick={closeSearch}>
            <IconClose size={12} />
          </button>
        </div>
      )}

      {hintShown && (
        <PersistenceHintBar
          hint={hint}
          local={sessionKind === "local"}
          onOpenDurable={durableHelper ? openDurableTerminal : undefined}
          onManageHelper={manageHelper}
          onDismiss={() => dismissPersistenceHint(storeTabId, hintKey)}
        />
      )}

      {!containerId && <PortDiscoveryBanner sessionId={sessionId} />}

      <div className="nx-terminal-body relative flex min-h-0 flex-1">
        <div className="relative min-h-0 min-w-0 flex-1" onContextMenu={openTerminalMenu}>
          {linkPanel && (
            <TerminalLinkPanel
              links={linkPanel}
              onOpen={(url) => {
                handleRef.current?.openLink(url);
                closeLinkPanel();
              }}
              onClose={closeLinkPanel}
            />
          )}
          <div className="h-full w-full p-1.5">
            <XtermView
              key={epoch}
              sessionId={sessionId}
              tabId={kernelTabId ?? "pending"}
              viewTabId={storeTabId}
              winrm={effectiveWinrm}
              containerId={containerId}
              resumeTabId={resumeRef.current}
              resumeDurable={storeTabDurable}
              forceRegular={forceRegular}
              requestRegular={regularReason !== undefined}
              sessionConnected={sessionStatus === undefined ? undefined : sessionStatus === "connected"}
              canResize={canResize}
              remoteGrid={remoteGrid ?? undefined}
              followerZoom={followerZoom}
              onFollowerScale={setFollowerScale}
              onFollowerPinch={(direction) => setFollowerZoom(direction === "out" ? "height" : "fit")}
              visible={visible}
              onData={(d) => void sendData(d)}
              onAttachFailed={handleAttachDead}
              onAttachInfo={(info) => {
                setThrottle(null);
                setStreamBacklog(null);
                setControl({
                  sizeOwner: info.sizeOwner,
                  subscribers: info.subscribers,
                  viewers: info.viewers,
                  exited: info.exited,
                });
                useUi.getState().updateTab(storeTabId, {
                  shell: info.shell ?? "unknown",
                  retainable: info.retainable === true,
                  ...(info.durable === undefined ? {} : { durable: info.durable }),
                  exited: info.exited,
                  dead: false,
                  closeError: undefined,
                });
                if (info.durable !== undefined) setDurable(info.durable);
                if (
                  info.durable === false && (sessionKind === "ssh" || sessionKind === "local") && !forceRegular && !containerId && !effectiveWinrm &&
                  !findStoreTab(useUi.getState().workspaces, storeTabId)?.regularReason
                ) {
                  // Name why this SSH shell is regular; the backend reports its own fallback only once per connection.
                  void fallbackTerminalReason(sessionId, {
                    fallbackNotice: Boolean(info.fallbackNotice),
                    durableRequested: info.durableRequested,
                    kind: sessionKind,
                  }).then((reason) => {
                    const tab = findStoreTab(useUi.getState().workspaces, storeTabId);
                    if (reason && tab && tab.durable !== true && !tab.regularReason) {
                      useUi.getState().updateTab(storeTabId, { regularReason: reason });
                    }
                  });
                }
                if (info.encoding) setEncoding(info.encoding);
                const titleSync = reconcileBackendTabTitle(
                  storeTabId,
                  info,
                  containerId ? null : (id, title, at) => terminalApi.renameTab(id, title, at),
                );
                // The local custom title stays on the tab strip either way; a failed write-back only
                // leaves other devices and AI tools on the backend's program title until the next attach.
                void titleSync?.catch((error: unknown) => console.warn("terminal title sync failed", error));
              }}
              onAttach={(id) => {
                if (containerId) execAttachedSessionRef.current = sessionId;
                const operation = useUi.getState().helperOperations.operations[storeTabId];
                if (operation?.kind === "reattach") {
                  useUi.getState().dismissHelperOperation(storeTabId, operation.operationId);
                }
                setForceRegular(false);
                setOrdinaryStarting(false);
                setKernelTabId(id);
                stopRecoveryTimer();
                recoveryRun.current.attempt = 0;
                recoveryRun.current.misses = 0;
                setRecovery(null);
                if (endedByRecovery.current) {
                  endedByRecovery.current = false;
                  useUi.getState().updateTab(storeTabId, { exitConfirmed: undefined });
                }
                setThrottle(null);
                setStreamBacklog(null);
                resumeAttemptedRef.current = false;
                useUi.getState().updateTab(storeTabId, { tabId: id, dead: false, closeError: undefined });
                void useUi.getState().resyncSessions({ silent: true });
                const pending = takePendingDirectory(storeTabId);
                if (pending) {
                  const tab = useUi
                    .getState()
                    .workspaces.flatMap((workspace) => workspace.panes)
                    .flatMap((pane) => pane.tabs)
                    .find((candidate) => candidate.id === storeTabId);
                  const { command, failure } = directoryCommandFor(pending, tab?.shell ?? "unknown");
                  if (command) {
                    void terminalApi
                      .write(id, new TextEncoder().encode(`${command}\n`))
                      .catch((e) => pushToast("error", tr("切换目录失败：{value}", { value: describeError(e) })));
                  } else {
                    const reason =
                      failure === "control"
                        ? tr("目录包含控制字符")
                        : failure === "unquotable"
                          ? tr("目录包含 cmd 无法安全引用的字符（\" 或 %）")
                          : failure === "unc"
                            ? tr("cmd 不能把网络路径设为当前目录")
                            : tr("无法确认当前终端 Shell");
                    void copyText(pending)
                      .then(() => {
                        pushToast(
                          failure === "control" ? "error" : "info",
                          tr("{reason}，未发送命令；路径已复制，请手动切换", { reason }),
                        );
                      })
                      .catch((e) => {
                        pushToast(
                          "error",
                          tr("{reason}，未发送命令；复制路径失败：{value}。路径：{pending}", { reason, value: describeError(e), pending }),
                        );
                      });
                  }
                }
                void refreshControl(id);
              }}
              onBlocks={blocksSupported ? setBlocks : undefined}
              onStickyBlock={blocksSupported ? setStickyBlockIndex : undefined}
              onTitle={handleOscTitle}
              onClipboard={osc52Handler}
              onStreamBacklog={setStreamBacklog}
              onChannel={(id) => {
                outputChannelRef.current = id;
              }}
              onPasteFiles={(files, skipped) => void handlePasteFiles(files, skipped)}
              onHandle={(h) => {
                handleRef.current = h;
              }}
              onSelectionCopy={handleSelectionCopy}
              onRequestPaste={() => void pasteIntoTerminal()}
              onTouchTap={() => takeTapForComposer(composerRef.current)}
              onLinkMenu={openLinkMenu}
              registerSearch={(api) => {
                searchApi.current = api;
                // A rebuilt terminal (reconnect, reattach) has no highlights: search its buffer again.
                if (searchOpenRef.current) runSearchRef.current("refresh");
                else setSearchResults(null);
              }}
              onSearchResults={setSearchResults}
            />
          </div>

          {stickyBlock && (
            <StickyCommandHeader block={stickyBlock} onLocate={(index) => handleRef.current?.scrollToBlock(index)} />
          )}
          {failedBlock && (
            <FailedCommandChip
              block={failedBlock}
              onDismiss={(block) => setDismissedFailure(block.index)}
              onExplain={(block) => {
                if (explainCommandBlock(block, handleRef.current?.copyBlock(block.index) ?? "", title)) {
                  setDismissedFailure(block.index);
                }
              }}
            />
          )}
          {aiCommandOpen && (
            <AiCommandPrompt
              context={aiCommandContext}
              target={aiCommandTarget}
              onClose={closeAiCommand}
              onInsert={(command) => (aiCommandTarget ? insertCommandAtPrompt(aiCommandTarget, command) : Promise.resolve(false))}
            />
          )}

          {/* Overlays at the top of the screen: taking layout height would resize the PTY. */}
          {controlSupported && !control?.exited && (
            <div className="pointer-events-none absolute inset-x-0 top-0 z-10 flex flex-col items-end gap-1 px-3 pt-1.5">
              {!canResize && (
                <FollowerSizeBadge
                  scale={followerScale}
                  ownedElsewhere={control?.sizeOwner != null}
                  contended={sizeContended}
                  zoom={followerScale?.zoom ?? (followerZoom === "height" ? "height" : "fit")}
                  onZoom={setFollowerZoom}
                  onTakeSize={kernelTabId && !containerId ? () => void takeSize(kernelTabId) : undefined}
                />
              )}
              {previewGuests && kernelTabId && (
                <PreviewGuestsBadge
                  viewers={previewGuests.viewers}
                  blockedUntil={previewGuests.blockedUntil}
                  onTakeBack={() => void takeBackGuest(kernelTabId)}
                  onKick={(viewerId) => void kickViewer(kernelTabId, viewerId)}
                />
              )}
            </div>
          )}

          {durable && (
            <EarlierHistory
              viewKey={storeTabId}
              tabId={kernelTabId}
              info={historyInfo}
              dimensions={() => handleRef.current?.dimensions()}
              onClosed={() => handleRef.current?.focus()}
            />
          )}

          {switching && !attachDead && !control?.exited && (
            <div
              role="status"
              className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center bg-neutral-950/45 px-6 text-center backdrop-blur-[1px]"
            >
              <span className="rounded-md border border-blue-400/30 bg-neutral-950/75 px-3 py-2 text-xs text-blue-100 shadow-lg">
                {tr("正在切换终端…")}
              </span>
            </div>
          )}

          {controlSupported && control?.exited && (
            <div
              role="alert"
              className="pointer-events-none absolute inset-0 z-10 flex flex-col items-center justify-center gap-2.5 bg-neutral-950/70 px-6 text-center backdrop-blur-[1px]"
            >
              <span className="flex items-center gap-1.5 text-[13px] font-semibold text-neutral-100">
                <IconEye size={15} className="nx-term-overlay-warn text-amber-300" />
                {exitedMayRun ? tr("终端连接已中断") : tr("终端进程已结束")}
              </span>
              <span className="max-w-[440px] text-[11.5px] leading-relaxed text-neutral-200">
                {exitedMayRun
                  ? tr("主机上的进程可能仍在运行。可重新接管该终端，或在后台会话中查看")
                  : tr("只能查看最后的终端输出。请新建终端继续操作")}
              </span>
              <div className="flex flex-wrap items-center justify-center gap-2">
                {exitedMayRun && (
                  <>
                    <button
                      className="nx-btn nx-btn-primary nx-btn-sm pointer-events-auto"
                      disabled={reattaching}
                      onClick={() => void reattachExited()}
                    >
                      <IconRefresh size={13} className={reattaching ? "animate-spin" : undefined} />
                      {tr("重新接管")}
                    </button>
                    <button className="nx-btn nx-btn-ghost nx-btn-sm pointer-events-auto" onClick={openBackgroundSessions}>
                      {tr("在后台会话中查看")}
                    </button>
                  </>
                )}
                <button
                  ref={exitedCloseBtnRef}
                  className="nx-btn nx-btn-ghost nx-btn-sm pointer-events-auto"
                  onClick={() => void requestCloseTab(storeTabId)}
                >
                  <IconClose size={13} />
                  {tr("关闭标签页")}
                </button>
              </div>
            </div>
          )}

          {imagePaste && (
            <div
              role="status"
              aria-live="polite"
              className={`absolute left-1/2 top-3 z-30 flex max-w-[92%] -translate-x-1/2 items-center gap-2 rounded-md border px-3 py-1.5 text-[12px] shadow-lg ${
                imagePaste.phase === "error"
                  ? "border-red-500/50 bg-neutral-900/95 text-red-300"
                  : imagePaste.phase === "success"
                    ? "border-green-500/50 bg-neutral-900/95 text-green-300"
                    : "border-neutral-600/60 bg-neutral-900/95 text-neutral-200"
              }`}
            >
              {imagePaste.phase === "uploading" && (
                <IconRefresh size={13} className="shrink-0 animate-spin" />
              )}
              <span className="min-w-0 break-all">{imagePaste.message}</span>
              {imagePaste.phase === "uploading" && imagePaste.cancellable && (
                <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={cancelPasteUpload}>
                  {tr("取消")}
                </button>
              )}
              <button
                type="button"
                className="nx-icon-btn nx-icon-btn-sm shrink-0"
                aria-label={tr("关闭文件粘贴提示")}
                title={tr("关闭")}
                onClick={() => setImagePaste(null)}
              >
                <IconClose size={12} />
              </button>
            </div>
          )}

          {hostWaitText && (
            <div
              role="status"
              data-testid="terminal-host-wait"
              className="pointer-events-none absolute left-1/2 top-3 z-20 flex max-w-[92%] -translate-x-1/2 items-center gap-2 rounded-md border border-neutral-600/60 bg-neutral-900/95 px-3 py-1.5 text-[12px] text-neutral-200 shadow-lg"
            >
              {hostWaiting && <IconRefresh size={13} className="shrink-0 animate-spin" />}
              <span className="min-w-0 break-words">{hostWaitText}</span>
            </div>
          )}

          {recovery && !ordinaryStarting && (sessionStatus === "connected" || recovery.phase === "ended") && (
            <div
              role={recovery.phase === "retrying" ? "status" : "alert"}
              data-testid="terminal-recovery"
              data-phase={recovery.phase}
              className={`absolute inset-0 z-20 flex flex-col items-center justify-center gap-2.5 px-6 text-center backdrop-blur-[1px] ${
                recovery.phase === "retrying" ? "pointer-events-none bg-neutral-950/55" : "bg-neutral-950/80"
              }`}
            >
              <span className="flex items-center gap-1.5 text-[13px] font-semibold text-neutral-100">
                <IconRefresh
                  size={15}
                  className={recovery.phase === "retrying" ? "animate-spin text-neutral-200" : "nx-term-overlay-warn text-amber-300"}
                />
                {recovery.phase === "ended"
                  ? tr("终端进程已结束")
                  : recovery.phase === "exhausted"
                    ? tr("暂时无法恢复此终端")
                    : recovery.nextAt === null
                      ? tr("正在恢复终端…")
                      : tr("正在恢复终端（第 {attempt} 次，{seconds} 秒后重试）", {
                          attempt: recovery.attempt,
                          seconds: Math.max(0, Math.ceil((recovery.nextAt - recoveryNow) / 1000)),
                        })}
              </span>
              <span className="max-w-[440px] text-[11.5px] leading-relaxed text-neutral-200">
                {recovery.phase === "ended"
                  ? tr("主机上已找不到该终端，进程已结束")
                  : recovery.phase === "exhausted" && recovery.unlisted
                    ? tr("主机上已找不到该终端，进程可能已结束")
                    : tr("主机上的进程可能仍在运行，可稍后重试或在「后台会话」中查看")}
              </span>
              <div className="flex flex-wrap items-center justify-center gap-2">
                {recovery.phase !== "ended" && (
                  <button
                    ref={recovery.phase === "exhausted" ? reconnectBtnRef : undefined}
                    className="nx-btn nx-btn-primary nx-btn-sm pointer-events-auto"
                    disabled={recovery.phase === "retrying" && recovery.nextAt === null}
                    onClick={retryAttachNow}
                  >
                    <IconRefresh size={13} />
                    {tr("立即重试")}
                  </button>
                )}
                {recovery.phase !== "ended" && sessionId && (
                  <button className="nx-btn nx-btn-ghost nx-btn-sm pointer-events-auto" onClick={openBackgroundSessions}>
                    {tr("在后台会话中查看")}
                  </button>
                )}
                <button
                  ref={recovery.phase === "ended" ? reconnectBtnRef : undefined}
                  className="nx-btn nx-btn-ghost nx-btn-sm pointer-events-auto"
                  onClick={() => void closeRecoveringTab()}
                >
                  <IconClose size={13} />
                  {recovery.phase === "ended" ? tr("关闭标签页") : tr("关闭标签页（转入后台）")}
                </button>
              </div>
            </div>
          )}
        </div>
        {blocksSupported && blocksOpen && !sidebarShown && <TerminalCommandBlocks {...commandBlockProps} />}
        {sidebarShown && (
          <SessionSidebar
            workspaceId={workspaceId}
            storeTabId={storeTabId}
            kernelTabId={kernelTabId}
            title={title}
            visible
            commandBlocks={blocksSupported ? <TerminalCommandBlocks {...commandBlockProps} embedded /> : null}
            onClose={() => {
              setSessionSidebarOpen(false);
              window.setTimeout(() => handleRef.current?.focus(), 0);
            }}
          />
        )}
      </div>

      {helperPanelOpen && visible !== false && (
          <HelperOperationDialog
            onClose={closeHelperPanel}
            stage={helperOperation?.stage ?? (helperPanelError ? "failed" : "ready")}
            reason={[helperOperation?.reason?.message, helperOperation?.cleanupFailure?.message, helperPanelError]
              .filter((value): value is string => Boolean(value))
              .join("；") || null}
            operationId={helperOperation?.operationId}
            attempt={helperOperation?.attempt ?? null}
            maxAttempts={helperOperation?.maxAttempts ?? null}
            deadline={helperOperation ? new Date(helperOperation.deadline).toISOString() : null}
            path={helperOperation?.path}
            transport={helperOperation?.transport}
            deviceAgent={sessionKind === "device"}
            localVersion={helperDetails?.local}
            runningVersion={helperDetails?.running}
            compatibility={helperDetails?.compatibility}
            offlineTrust={helperDetails?.offline ?? null}
            update={helperDetails?.update ?? null}
            legacy={helperDetails?.legacy ?? null}
            replaceFailure={replaceFailure}
            onReplaceLegacy={helperDetails?.legacy?.consentToken
              ? () => void replaceLegacyHelper(helperDetails.legacy?.consentToken ?? "")
              : undefined}
            restoreFailure={helperOperation?.kind === "reattach" && helperOperation.originalSession === "not_restored"}
            busyLabel={helperActionBusy ? helperActionLabel : helperStatusLoading ? tr("正在检查持久终端组件…") : helperRetryPending ? tr("正在重试…") : ordinaryStarting ? tr("正在打开临时终端…") : undefined}
            controlsDisabled={helperActionBusy || helperRetryPending || ordinaryStarting}
            onRetryPersistent={helperOperation?.status === "awaiting_choice" ? () => void retryPersistent() : undefined}
            onContinueOrdinary={helperOperation?.status === "awaiting_choice" ? () => void continueOrdinary() : undefined}
            onCancel={helperOperation?.status === "running" || helperOperation?.status === "awaiting_choice"
              ? () => void cancelHelper()
              : undefined}
            onConfirmOfflineTrust={offlinePath && helperDetails?.offline && !helperDetails.offline.trusted
              ? () => void confirmOfflineHelper()
              : undefined}
            onUpdate={helperDetails?.update?.status === "available" ? () => void updateHelper(false) : undefined}
            onDeferUpdate={helperDetails?.update && ["available", "deferred"].includes(helperDetails.update.status) ? deferHelperUpdate : undefined}
            onInterruptAndUpdate={helperDetails?.update && ["available", "deferred"].includes(helperDetails.update.status)
              ? () => void updateHelper(true)
              : undefined}
          />
      )}

      <TerminalKeysBar
        onSend={(data) => {
          if (handleRef.current?.copyModeActive?.()) return;
          void sendData(data);
        }}
        onFocus={() => handleRef.current?.focus()}
        onSendText={(text, submit) => {
          const handle = handleRef.current;
          if (text && handle) handle.paste(text, submit);
          else if (text || submit) void sendData(`${text}${submit ? "\r" : ""}`);
        }}
        composerRef={composerRef}
        broadcastCount={memberBroadcastCount}
      />
      <ContextMenu state={menu} onClose={() => setMenu(null)} />
      {assetDraft && (
        <Lazy fallback="none" overlay>
          <AssetEditor
            kind="asset"
            draft={assetDraft}
            onClose={() => setAssetDraft(null)}
            onSaved={() => {
              setAssetDraft(null);
              pushToast("success", tr("已创建资产"));
            }}
          />
        </Lazy>
      )}
      {broadcastPickerOpen && workspaceId && myPaneId && (
        <BroadcastPickerModal
          workspaceId={workspaceId}
          myPaneId={myPaneId}
          myStoreTabId={storeTabId}
          onClose={() => setBroadcastPickerOpen(false)}
        />
      )}
      {broadcastConfirmation && (
        <ProductionConfirmationDialog
          key={`${broadcastConfirmation.sequence}:${broadcastConfirmation.challenge.targetSetHash}:${broadcastConfirmation.challenge.inputHash}`}
          challenge={broadcastConfirmation.challenge}
          contentHash={broadcastConfirmation.challenge.inputHash}
          command={broadcastConfirmation.data}
          variant="broadcast"
          onCancel={() => clearBroadcastConfirmations(true)}
          onConfirm={confirmBroadcastProduction}
        />
      )}
    </div>
  );
}
