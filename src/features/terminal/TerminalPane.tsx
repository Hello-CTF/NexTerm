import { useCallback, useEffect, useLayoutEffect, useRef, useState, type MouseEvent as ReactMouseEvent } from "react";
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
  type HelperOperationResult,
} from "../../ipc/commands";
import { useDesktopSyncLoggedIn } from "../auth/syncStatusAccess";
import type { BroadcastEnvironmentConfirmation, BroadcastProductionChallenge } from "../production/productionChallenge";
import {
  EventVersionGate,
  type PreviewViewerInfo,
  type TerminalControlEvent,
} from "../../ipc/events";
import { onEventsResync } from "../../ipc/webTransport";
import { clientId, WEB } from "../../ipc/env";
import { reattachLostTabs } from "./backgroundSessionsAccess";
import { attachTerminalEvents, pendingTerminalControl } from "./terminalEventFanout";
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
import { helperSessionCount } from "./helperSessionCount";
import { useTerminalVoice } from "../voice/TerminalVoice";
import { IconMic } from "../voice/voiceIcon";
import { voiceShortcutLabel } from "../voice/voiceShortcut";
import { joinClauses, joinNames } from "../../ui/listText";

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
  if (results.resultCount === 0) return tr("No results");
  const total = results.resultCount >= SEARCH_HIGHLIGHT_LIMIT ? `${SEARCH_HIGHLIGHT_LIMIT}+` : String(results.resultCount);
  if (results.resultIndex < 0) return tr("{count} matches", { count: total });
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

function rollbackResultFromError(error: unknown): HelperOperationResult | null {
  if (!error || typeof error !== "object") return null;
  const detail = (error as { detail?: unknown }).detail;
  if (!detail || typeof detail !== "object") return null;
  const candidate = detail as Partial<HelperOperationResult>;
  if (typeof candidate.sessionId !== "string" || candidate.update?.rolledBack !== true) return null;
  return candidate as HelperOperationResult;
}

// Desktop read-only preview depends on a logged-in server account ("account sync" link), read through the shared
// desktop sync status subscription (TerminalPane's mount environment does not guarantee a react-query Provider).
// A logged-out desktop returns false and TerminalPane does not render the preview menu entry, i.e. the gating formula
// (WEB || (DESKTOP && logged in)) && kernelTabId.
export function usePreviewShareEnabled(): boolean {
  const loggedIn = useDesktopSyncLoggedIn();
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
  const [helperActionLabel, setHelperActionLabel] = useState(tr("Working…"));
  const [helperPanelOpen, setHelperPanelOpen] = useState(false);
  const [helperStatusLoading, setHelperStatusLoading] = useState(false);
  const [helperReady, setHelperReady] = useState(false);
  const [helperDetails, setHelperDetails] = useState<HelperOperationResult | null>(null);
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
  // Advances on every accepted control snapshot for this tab, so a follower whose event stream is live does not
  // re-read the whole live list to learn a handoff that already arrives as an event.
  const controlEventSeq = useRef(0);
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
      if (outcome.waiting > 0) useUi.getState().pushToast("info", tr("The host is not connected. Reconnect before taking over"));
      if (outcome.failed > 0) useUi.getState().pushToast("error", tr("Failed to take over again: {value}", { value: outcome.error ?? tr("Unknown error") }));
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
      title: tr("Background sessions"),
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
      ? tr("Reconnecting to the host; this terminal resumes once it is back")
      : hostWaiting
        ? tr("Waiting for the host to connect…")
        : storeTabDurable === true
          ? tr("Disconnected from the host. The persistent terminal keeps running there; reconnect to continue")
          : storeTabDurable === false
            ? tr("Disconnected from the host; the temporary terminal ended with the connection")
            : tr("Disconnected from the host; this terminal resumes after reconnecting");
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
          tr("\"{current}\" requests to write to the clipboard (OSC 52). Allow this session to write to the clipboard?", { current: sessionNameRef.current }),
          {
            title: tr("Clipboard write request"),
            level: "warning",
            choices: [
              { key: "once", label: tr("Allow this time"), hint: tr("Write this one time only; ask again next time"), primary: true },
              { key: "session", label: tr("Allow for this session"), hint: tr("Do not ask again in this terminal session") },
              { key: "deny", label: tr("Deny"), hint: tr("Ignore all write requests in this session"), danger: true },
            ],
          },
        );
        return choice === "once" || choice === "session" || choice === "deny" ? choice : null;
      },
      onError: (e) =>
        pushToast(
          "error",
          tr("Failed to write \"{current}\" to the clipboard: {value}. Clipboard permission may have been denied by the browser or system.", { current: sessionNameRef.current, value: describeError(e) }),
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
        pushToast("error", tr("Cannot switch to this device's size: {value}", { value: describeError(e) }));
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
        pushToast("error", tr("Could not take back control: {value}", { value: describeError(e) }));
      }
    },
    [pushToast],
  );

  const kickViewer = useCallback(
    async (tabId: string, viewerId: string) => {
      try {
        await terminalApi.kickViewer(tabId, viewerId);
      } catch (e) {
        pushToast("error", tr("Could not remove the guest: {value}", { value: describeError(e) }));
      }
    },
    [pushToast],
  );

  const broadcastContext = useCallback((): BroadcastContext | null => {
    if (visible === false) return null;
    return readBroadcastContext(useUi.getState(), storeTabId);
  }, [storeTabId, visible]);

  // Voice input types into this terminal through its paste path; see features/voice/TerminalVoice.
  const terminalVoice = useTerminalVoice({
    paneRef,
    handleRef,
    kernelTabId: kernelTabId ?? "",
    storeTabId,
    broadcastActive: () => broadcastContext() !== null,
    // The same conditions under which sendData drops input, plus a terminal whose program has ended.
    inputClosed: () =>
      attachDead ||
      !!control?.exited ||
      (!!containerId && (execInterrupted || useUi.getState().sessions.find((x) => x.id === sessionId)?.status !== "connected")),
  });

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
    if (notify && hadPending) pushToast("info", tr("Production broadcast canceled; the pending input was not sent"));
  }, [pushToast]);

  useEffect(() => {
    if (broadcastConfirmationRef.current !== null || pendingBroadcastConfirmations.current.length > 0) {
      pushToast("info", tr("The broadcast targets changed; the pending input was not sent"));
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
        const seqAtInput = controlEventSeq.current;
        followerRecheckTimer.current = setTimeout(() => {
          followerRecheckTimer.current = null;
          followerRecheckAt.current = Date.now();
          if (controlEventSeq.current !== seqAtInput) return;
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
              pushToast("error", tr("Broadcast write failed: {value}", { value: describeError(cause) }));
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
          pushToast("error", tr("Failed to write to the terminal: {value}", { value: describeError(e) }));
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
          pushToast("info", tr("The broadcast targets changed; the outdated production input was not sent"));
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
            ? tr("Fewer than 2 broadcastable terminals in the current split pane")
            : tr("Fewer than 2 broadcastable terminals across all open workspaces"),
        );
        return;
      }
      const mix = localRemoteMix(candidates.filter((candidate) => ids.includes(candidate.storeTabId)));
      const confirmed = await ask(broadcastRiskMessage(ids.length, mix), {
        title: tr("Turn on command broadcast"),
        kind: "warning",
      });
      if (!confirmed) return;
      st.setBroadcast({
        origin: { workspaceId: found.wsId, storeTabId },
        targetIds: ids,
      });
      pushToast("info", tr("Broadcast is on: input will be sent to {length} terminal(s)", { length: ids.length }));
    },
    [storeTabId, pushToast],
  );

  const closeBroadcast = useCallback(() => {
    useUi.getState().setBroadcast(null);
    pushToast("info", tr("Broadcast is off; input goes only to the current terminal"));
  }, [pushToast]);

  const controlVersions = useRef(new EventVersionGate());
  const applyControl = useCallback((p: TerminalControlEvent) => {
    if (!controlVersions.current.accept(p.tabId, p.version)) return;
    controlRefreshGen.current += 1;
    controlEventSeq.current += 1;
    if (p.sizeOwner === me && followerRecheckTimer.current !== null) {
      clearTimeout(followerRecheckTimer.current);
      followerRecheckTimer.current = null;
    }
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
  }, [storeTabId, me]);
  useEffect(() => {
    setCwd(null);
    setDurable(false);
    setHistoryInfo(NO_TERMINAL_HISTORY);
    setPreviewGuests(null);
    if (!kernelTabId) return;
    const pending = pendingTerminalControl(kernelTabId);
    if (pending) applyControl(pending);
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
  const throttleVersions = useRef(new EventVersionGate());
  // This view's output channel: a resync notice concerns only its own view.
  const outputChannelRef = useRef<string | undefined>(undefined);
  const applyControlRef = useRef(applyControl);
  applyControlRef.current = applyControl;
  // Control, throttle and input-source events reach this pane through the shared fan-out, which also rereads the
  // recording status only for the control events that can carry a recording change.
  useEffect(
    () =>
      attachTerminalEvents({
        tabId: () => kernelTabIdRef.current,
        control: (p) => applyControlRef.current(p),
        throttled: (p) => {
          if (!throttleVersions.current.accept(p.tabId, p.version)) return;
          const own = p.channelId === outputChannelRef.current;
          setThrottle((current) => throttleStateFrom(current, p, Date.now(), own));
        },
        inputSource: (p) => {
          if (p.source === "ai") setAiInputAt(Date.now());
        },
      }),
    [],
  );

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
      ["caseSensitive", "Aa", tr("Case-sensitive")],
      ["wholeWord", "ab", tr("Match whole word")],
      ["regex", ".*", tr("Regular expression")],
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
        pushToast("info", tr("The pane is too narrow to show the session sidebar"));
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
      pushToast("info", tr("No command output to copy"));
      return;
    }
    void copyText(output.text).then(
      () => pushToast("success", tr("Copied output of command #{index}", { index: output.index })),
      (e: unknown) => pushToast("error", tr("Copy failed: {value}", { value: describeError(e) })),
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
          pushToast("info", tr("This persistent terminal is already open in workspace \"{workspaceTitle}\"; switched to it", { workspaceTitle: target.workspaceTitle }));
        } else {
          pushToast("error", tr("This persistent terminal is already open in another window or device agent workspace. Keep using it there, or move it to the background first."));
        }
        return;
      }
      const st = useUi.getState();
      const tab = findStoreTab(st.workspaces, storeTabId);
      const session = st.sessions.find((x) => x.id === tab?.sessionId);
      if (forceRegular) {
        setOrdinaryStarting(false);
        if (code !== "not_found") {
          if (ordinaryStarting) pushToast("error", tr("Cannot create a temporary terminal. The original persistent terminal was not changed. Try again later."));
          return;
        }
        stopRecoveryTimer();
        st.updateTab(storeTabId, { dead: true });
        setKernelTabId(null);
        setRecovery({ phase: "exhausted" });
        pushToast("error", tr("Cannot create a temporary terminal: the connection no longer exists. The original persistent terminal was not changed. Reconnect first."));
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
        pushToast("info", tr("The original terminal no longer exists; a new terminal was opened for you"));
      };
      // Only proof from the host ends a terminal: it reported the process dead, or a Temporary terminal lost its connection.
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
        if (!local) useUi.getState().failHelperRestore(storeTabId, tr("The original persistent terminal could not be restored; its process may still be running on the host"));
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
      // not_found from a connected host: a Temporary terminal cannot outlive its connection, so that is proof. A Persistent terminal is asked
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

  // Closing a terminal that is being restored never ends it: a Persistent terminal goes to the background sessions (its process
  // may well still run), and only an ended terminal or a Temporary terminal takes the regular close.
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
      pushToast("error", tr("The terminal is not connected yet, so the encoding cannot be changed"));
      return;
    }
    try {
      await terminalApi.switchEncoding(kernelTabId, v);
      encodingTouchedRef.current = true;
      setEncoding(v);
      pushToast("info", tr("Encoding switched to {v} (affects later output only)", { v }));
    } catch (e) {
      pushToast("error", tr("Failed to switch encoding: {value}", { value: describeError(e) }));
    }
  };

  const pasteIntoTerminal = async () => {
    if (!kernelTabId) return;
    try {
      const text = await readText();
      if (text && (await confirmMultilinePaste(text, storeTabId, handleRef.current?.bracketedPasteMode() ?? false))) handleRef.current?.paste(text);
    } catch (e) {
      pushToast("error", tr("Failed to read clipboard: {value}", { value: describeError(e) }));
    }
  };

  const handleSelectionCopy = (_text: string, error: unknown | null) => {
    if (error) {
      const name = (error as { name?: string } | null)?.name;
      const reason = name === "NotAllowedError" ? tr("Clipboard permission denied") : describeError(error);
      pushToast("error", tr("Failed to copy selection: {reason}", { reason }));
      return;
    }
    pushToast("success", tr("Selection copied"));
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
        pushToast("error", tr("The original connection is no longer valid. Choose \"Reconnect\""));
        return;
      }
      if (result.kind === "pending") return;
      if (result.kind === "canceled") {
        pushToast("info", tr("Reconnect canceled"));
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
        pushToast("error", tr("The original connection is no longer valid. Choose \"Reconnect\""));
        return;
      }
      pushToast("error", tr("Reconnect failed: {value}. Check your network and try again.", { value: describeError(e) }));
    }
  };

  const runHelperAction = async (action: () => Promise<void>, generation?: number, label = tr("Working…")) => {
    if (helperActionBusy) return;
    setHelperActionBusy(true);
    setHelperStatusLoading(false);
    setHelperActionLabel(label);
    try {
      await action();
    } catch (error) {
      if (helperDetailsSessionRef.current === sessionId && (generation === undefined || helperRequestIsCurrent(generation, sessionId))) {
        setHelperPanelError(describeError(error));
        pushToast("error", tr("Persistent terminal component operation failed: {value}", { value: describeError(error) }));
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
    } catch (error) {
      if (!helperRequestIsCurrent(generation, sessionId)) return;
      const message = describeError(error);
      setHelperPanelError(message);
      pushToast("error", tr("Failed to read the persistent terminal component status: {message}", { message }));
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
      helperOperation.kind === "reattach" ? tr("Failed to restore the original persistent terminal. Choose retry or create a temporary terminal.") : tr("Persistent terminals are temporarily unavailable, so this tab now uses a temporary terminal"),
      { label: tr("View options"), onSelect: () => setHelperPanelOpen(true) },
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
    useUi.getState().addTab({ id: "settings", kind: "settings", title: tr("Settings"), closable: true });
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
    const selected = await promptText(tr("Local path of the offline component file (verify the SHA-256 and protocol first; it will not be used for deployment until confirmed)"), "");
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
        pushToast("success", tr("Trusted the selected offline component file; later connections will use it"));
      }
    }, generation);
  };

  const updateHelper = (interruptActive: boolean) => {
    if (helperActionBusy) return;
    const generation = nextHelperRequestGeneration();
    return runHelperAction(async () => {
      try {
        // The session count comes from the last status or update that read it; without one it is unknown.
        const checked = helperDetails?.update;
        const agreed = checked?.activityKnown === true && typeof checked.activeSessions === "number" ? checked.activeSessions : -1;
        if (interruptActive) {
          const sessions = helperSessionCount(checked?.activeSessions, checked?.activityKnown);
          const confirmed = await ask(tr("Updating ends the {sessions} running in persistent terminals on this host; they cannot be recovered and unsaved work is lost. Interrupt them and update?", { sessions }), {
            title: tr("Interrupt the process and update"), kind: "warning",
          });
          if (!confirmed || !helperRequestIsCurrent(generation, sessionId)) return;
        }
        const result = await terminalApi.helperUpdate(sessionId, interruptActive, agreed);
        if (!helperRequestIsCurrent(generation, sessionId)) return;
        setHelperDetails(result);
        setHelperPanelError(null);
        const status = result.update?.status;
        if (status === "current" || status === "updated" || (status === "interrupted" && result.update?.updated)) {
          setHelperPanelOpen(false);
          pushToast("success", status === "current" ? tr("The persistent terminal component is up to date") : tr("Persistent terminal component updated"));
        } else if (status === "deferred") {
          setHelperPanelOpen(false);
          pushToast("info", tr("Processes are running, so the component update was postponed"), {
            label: tr("View"), onSelect: () => {
              if (helperRequestIsCurrent(generation, sessionId)) setHelperPanelOpen(true);
            },
          });
        } else {
          setHelperPanelError(result.update?.detail || tr("Cannot confirm the update result right now. Check the component status again."));
        }
      } catch (error) {
        if (!helperRequestIsCurrent(generation, sessionId)) return;
        const rollback = rollbackResultFromError(error);
        if (!rollback) throw error;
        setHelperDetails(rollback);
        setHelperPanelError(describeError(error));
      }
    }, generation, tr("Updating persistent terminal component…"));
  };

  const endUnreachableHelper = () => {
    if (helperActionBusy) return;
    const unreachable = helperDetails?.unreachable;
    if (!unreachable?.consentToken) return;
    const generation = nextHelperRequestGeneration();
    return runHelperAction(async () => {
      const sessions = helperSessionCount(unreachable.sessions, unreachable.sessionsKnown);
      const confirmed = await ask(tr("The persistent terminal component on this host cannot be reached. Ending it ends its running {sessions}; they cannot be recovered and unsaved work is lost.\nA new component starts afterward. End it?", { sessions }), {
        title: tr("End unreachable persistent terminal component"), kind: "warning",
      });
      if (!confirmed || !helperRequestIsCurrent(generation, sessionId)) return;
      const result = await terminalApi.helperEndUnreachable(sessionId, unreachable.consentToken!);
      if (!helperRequestIsCurrent(generation, sessionId)) return;
      setHelperDetails(result);
      setHelperPanelError(null);
      if (!result.unreachable) pushToast("info", tr("The unreachable persistent terminal component was ended"));
    }, generation);
  };

  const deferHelperUpdate = () => {
    setHelperDetails((current) => current?.update ? {
      ...current,
      update: { status: "deferred", detail: tr("Update postponed") },
    } : current);
    closeHelperPanel();
    pushToast("info", tr("Do not update now. You will be prompted again the next time you check the persistent terminal status."));
  };

  const startRecording = async () => {
    if (!kernelTabId) return;
    const name = `${title}-${Date.now()}.log`.replace(/[\\/:*?"<>|]/g, "_");
    const path = await pickSavePath(name);
    if (!path) return;
    try {
      await terminalApi.recordStart(kernelTabId, path);
    } catch (e) {
      pushToast("error", tr("Cannot start recording: {value}", { value: describeError(e) }));
    } finally {
      await useUi.getState().resyncRecording(kernelTabId);
    }
  };

  const stopRecording = async () => {
    if (!kernelTabId) return;
    try {
      await terminalApi.recordStop(kernelTabId);
    } catch (e) {
      pushToast("error", tr("Cannot stop recording: {value}", { value: describeError(e) }));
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
        where ? tr("Exported to {where}", { where }) : tr("Save canceled"),
      );
    } catch (e) {
      pushToast("error", tr("Export failed: {value}", { value: describeError(e) }));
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
        pushToast("info", tr("This terminal type does not support pasting to upload files. Upload them in the file panel"));
        return;
      }
      // A Telnet terminal has no file channel at all.
      if (!hostToolsSupported(sessionKind)) {
        pushToast("info", tr("This terminal cannot receive files: a Telnet connection has no file transfer channel"));
        return;
      }
      if (!kernelTabId) return;
      const { accepted, skipped } = splitOversizedFiles(files);
      const notes: string[] = [];
      if (skipped.length > 0) {
        notes.push(
          tr("Skipped files larger than {value} MB: {join}", { value: MAX_PASTE_FILE_BYTES / 1024 / 1024, join: joinNames(skipped.map((f) => displayFileName(f.name))) }),
        );
      }
      if (skippedEntries.length > 0) notes.push(tr("Skipped items that cannot be uploaded: {join}", { join: joinNames(skippedEntries) }));
      const skippedNote = joinClauses(notes);
      if (skippedNote) pushToast("info", skippedNote);
      if (accepted.length === 0) {
        setImagePaste({ phase: "error", message: skippedNote || tr("No files to upload") });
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
        setImagePaste({ phase: "error", message: tr("This host uses Windows paths and has no /tmp. Upload from the files panel instead.") });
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
          setImagePaste({ phase: "error", message: tr("{error} in the asset's advanced options; fix it in the asset settings", { error: resolved.error }) });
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
        totalBytes > 0
          ? tr("Uploading {length} files to {terminalDir} on this host… {percent}%", { length: accepted.length, terminalDir: pasteDirs.terminalDir, percent: Math.min(100, Math.floor((done / totalBytes) * 100)) })
          : tr("Uploading {length} files to {terminalDir} on this host…", { length: accepted.length, terminalDir: pasteDirs.terminalDir });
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
        if (TERMINAL_CONTROL.test(text)) throw new Error(tr("The generated link contains control characters and was not inserted"));
        handleRef.current?.paste(text);
        setImagePaste({
          phase: "success",
          message: skippedNote
            ? tr("Uploaded {length} files to {terminalDir} on this host and inserted the links; {skippedNote}", { length: links.length, terminalDir: pasteDirs.terminalDir, skippedNote })
            : tr("Uploaded {length} files to {terminalDir} on this host and inserted the links", { length: links.length, terminalDir: pasteDirs.terminalDir }),
        });
      } catch (e) {
        let cleanupNote = "";
        if (dirCreated) {
          try {
            await fsApi.delete(sessionId, dir, true);
          } catch {
            cleanupNote = tr("; could not clean up {dir}; delete it manually", { dir });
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
        if (leftover.length > 0) cleanupNote = tr("; could not clean up {join}; delete them manually", { join: joinNames(leftover) });
        const message =
          e instanceof PasteUploadCancelled || run.cancelled
            ? tr("Upload canceled{cleanupNote}", { cleanupNote })
            : (e as { code?: unknown } | null)?.code === "not_found"
              ? pasteDirs.custom
                ? tr("Failed to upload the file to {uploadDir}: this directory does not exist in the host's SFTP. Check the paste upload directory in the asset's advanced options.{cleanupNote}", { uploadDir: pasteDirs.uploadDir, cleanupNote })
                : // The SFTP view has no /tmp, typically a chrooted SFTP account.
                  tr("Failed to upload the file to /tmp: /tmp does not exist in this host's SFTP (common with restricted chroot SFTP accounts). Upload to a writable directory from the file panel instead, or set a paste upload directory in the asset's advanced options.{cleanupNote}", { cleanupNote })
              : tr("Failed to upload the file to {uploadDir}: {value}{cleanupNote}", { uploadDir: pasteDirs.uploadDir, value: describeError(e), cleanupNote });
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
    setImagePaste({ phase: "uploading", message: tr("Canceling upload…") });
    if (run.transfer) void fsApi.cancel(run.transfer.taskId, run.transfer.attemptId).catch(() => undefined);
  };

  const pasteImagesFromClipboard = async () => {
    if (!kernelTabId) return;
    const pasteKey = pasteShortcutLabel(getCtrlVPaste());
    const pasteHint = tr("Press {pasteKey} in the terminal to paste a file, or drag the file into the terminal", { pasteKey });
    if (typeof navigator.clipboard?.read !== "function") {
      handleRef.current?.focus();
      pushToast("info", tr("This environment does not support reading clipboard images directly; {pasteHint}", { pasteHint }));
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
        pushToast("info", tr("This environment has not allowed reading clipboard images directly; {pasteHint}", { pasteHint }));
      } else {
        pushToast("error", tr("Failed to read clipboard image: {value}", { value: describeError(e) }));
      }
      return;
    }
    if (files.length === 0) {
      pushToast("info", tr("There is no image on the clipboard: take a screenshot or copy an image file first, then press {pasteKey} in the terminal or drag it in", { pasteKey }));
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
    const cmd = await promptText(tr("Command to send to the terminal (multiple lines allowed; Enter adds a new line)"), "", {
      multiLine: true,
    });
    if (!cmd) return;
    const body = cmd.endsWith("\n") ? cmd : `${cmd}\n`;
    const result = await sendData(body, { fromCommand: true });
    if (result === "sent") pushToast("success", tr("Command sent"));
  };

  const toggleBlocksPanel = () => {
    setBlocksOpen(!blocksOpen);
  };

  // On narrow panes the toolbar keeps a single row; the status labels that sit in a second row on wide panes are
  // listed here instead, and the menu button shows a dot while any of them needs attention.
  const narrowStatusItems: MenuItem[] = [
    ...(staleConfig
      ? ([
          { kind: "item", label: tr("The configuration was changed and takes effect after reconnecting"), disabled: true },
          {
            kind: "item",
            label: tr("Reconnect with the current configuration"),
            disabled: !canReconnect,
            onSelect: () => void reconnectSession(),
          },
        ] satisfies MenuItem[])
      : []),
    ...(effectiveWinrm ? ([{ kind: "item", label: tr("PowerShell session (WinRM)"), disabled: true }] satisfies MenuItem[]) : []),
    ...(containerId
      ? ([{ kind: "item", label: execInterrupted ? tr("Container command ended") : tr("In-container command"), disabled: true }] satisfies MenuItem[])
      : []),
    ...(aiInputAt !== null ? ([{ kind: "item", label: tr("AI typing"), disabled: true }] satisfies MenuItem[]) : []),
    ...(throttleNow?.active
      ? ([{ kind: "item", label: tr("Output is not reaching this window in time; the display may lag"), disabled: true }] satisfies MenuItem[])
      : []),
    ...(throttleNow?.resyncing
      ? ([{ kind: "item", label: tr("Output is too fast; syncing the display"), disabled: true }] satisfies MenuItem[])
      : []),
    ...(streamBacklog
      ? ([{ kind: "item", label: tr("Rendering cannot keep up with the output; the display may lag"), disabled: true }] satisfies MenuItem[])
      : []),
    ...(recording?.state === "failed"
      ? ([{ kind: "item", label: tr("Recording failed"), hint: recording.safeError || undefined, disabled: true }] satisfies MenuItem[])
      : []),
    ...(cwd
      ? ([
          {
            kind: "item",
            label: tr("Copy current directory"),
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
      ? ([{ kind: "group", label: tr("Status") }, ...narrowStatusItems, { kind: "separator" }] satisfies MenuItem[])
      : []),
    { kind: "group", label: tr("Actions") },
    {
      kind: "item",
      label: tr("Search terminal content"),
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
      label: tr("Quick select"),
      accel: formatBinding(bindings.terminalQuickSelect),
      // After the menu closes, so the overlay's keyboard handling starts with the terminal focused.
      onSelect: () => window.setTimeout(() => startTerminalQuickSelect(storeTabId), 0),
    },
    {
      kind: "item",
      label: tr("Voice input"),
      icon: <IconMic size={13} />,
      accel: voiceShortcutLabel(),
      disabled: !kernelTabId,
      // After the menu closes, so the recording overlay appears over a focused terminal.
      onSelect: () => window.setTimeout(() => terminalVoice.start(), 0),
    },
    {
      kind: "item",
      label: tr("Session sidebar"),
      icon: <IconPanelRight size={13} />,
      hint: sidebarShown ? tr("Opened") : undefined,
      accel: formatBinding(bindings.sessionSidebar),
      onSelect: toggleSidebarHere,
    },
    ...(previewShareEnabled && kernelTabId
      ? ([
          {
            kind: "item",
            label: tr("Preview link"),
            icon: <IconGlobe size={13} />,
            hint: previewActive ? tr("Sharing") : tr("Create or manage preview links"),
            onSelect: () => setPreviewOpenRequest((n) => n + 1),
          },
        ] satisfies MenuItem[])
      : []),
    ...(blocksSupported
      ? ([
          { kind: "separator" },
          { kind: "group", label: tr("Command list") },
          {
            kind: "item",
            label: tr("Previous command"),
            icon: <IconArrowUp size={13} />,
            disabled: !blocks.length,
            hint: formatBinding(bindings.previousPrompt) || undefined,
            onSelect: () => handleRef.current?.navigateBlock("prev"),
          },
          {
            kind: "item",
            label: tr("Next command"),
            icon: <IconArrowDown size={13} />,
            disabled: !blocks.length,
            hint: formatBinding(bindings.nextPrompt) || undefined,
            onSelect: () => handleRef.current?.navigateBlock("next"),
          },
          {
            kind: "item",
            label: tr("Copy output of last command"),
            icon: <IconCopy size={13} />,
            disabled: !blocks.some((b) => b.endedAt !== null),
            hint: formatBinding(bindings.copyLastOutput) || undefined,
            onSelect: copyLastOutput,
          },
          {
            kind: "item",
            label: tr("Generate command with AI"),
            icon: <IconSparkles size={13} />,
            disabled: !kernelTabId,
            hint: formatBinding(bindings.generateCommand) || undefined,
            onSelect: () => setAiCommandOpen(true),
          },
          {
            kind: "item",
            label: tr("Command list"),
            icon: <IconList size={13} />,
            hint: blocks.length > 0 ? tr("{length} entries", { length: blocks.length }) : tr("Fold, copy or locate command output"),
            onSelect: toggleBlocksPanel,
          },
        ] satisfies MenuItem[])
      : []),
    { kind: "separator" },
    { kind: "group", label: tr("Command broadcast") },
    {
      kind: "item",
      label: tr("Broadcast to the current split panes"),
      icon: <IconZap size={13} />,
      hint: tr("All terminals in this pane"),
      onSelect: () => void enableBroadcastScope("pane"),
    },
    {
      kind: "item",
      label: tr("Broadcast to all terminals"),
      hint: tr("All open workspaces"),
      onSelect: () => void enableBroadcastScope("all"),
    },
    {
      kind: "item",
      label: tr("Choose broadcast targets…"),
      hint: broadcastCount > 0 ? tr("{broadcastCount} selected", { broadcastCount }) : tr("Pick individually"),
      onSelect: () => setBroadcastPickerOpen(true),
    },
    ...(broadcastCount > 0
      ? ([
          {
            kind: "item",
            label: tr("Turn off broadcast"),
            danger: true,
            onSelect: closeBroadcast,
          },
        ] satisfies MenuItem[])
      : []),
    { kind: "separator" },
    { kind: "group", label: tr("Record") },
    {
      kind: "item",
      label: recording?.state === "running" ? tr("Stop recording") : recording?.state === "failed" ? tr("Restart recording…") : tr("Starting recording…"),
      icon: <IconSave size={13} />,
      hint: recording?.state === "running" ? tr("Stop and save the current recording") : tr("Record subsequent terminal output"),
      disabled: !kernelTabId,
      onSelect: () => void (recording?.state === "running" ? stopRecording() : startRecording()),
    },
    { kind: "separator" },
    {
      kind: "item",
      label: tr("Character encoding"),
      submenu: ENCODINGS.map((enc) => ({
        kind: "item",
        label: enc,
        hint: enc === encoding ? tr("Current") : undefined,
        onSelect: () => void applyEncoding(enc),
      })),
    },
    ...(sessionKind === "ssh"
      ? ([
          { kind: "separator" },
          {
            kind: "item",
            label: tr("Persistent terminal component…"),
            onSelect: () => void refreshHelperDetails(),
          },
          ...(!WEB
            ? ([{ kind: "item", label: tr("Import offline component file…"), onSelect: () => void importOfflineHelper() }] satisfies MenuItem[])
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
    setMenu({ x: r.left, y: r.bottom, title: tr("Terminal actions"), items: buildToolbarOverflowMenu() });
  };

  // Link actions for the terminal menu: right-click on a hovered link, or a
  // touch long-press on one (touch has no modifier for opening).
  const buildLinkMenu = (uri: string): MenuItem[] => {
    const inApp = terminalIntegrations().openInApp;
    const plan = planTerminalLink(uri);
    const webUrl = plan.kind === "external" && /^https?:/i.test(plan.url) ? plan.url : null;
    return [
    { kind: "group", label: tr("Links") },
    {
      kind: "item",
      label: tr("Open link"),
      hint: tr("Not affected by modifier keys or mouse capture"),
      onSelect: () => handleRef.current?.openLink(uri),
    },
    ...(inApp && webUrl
      ? [{ kind: "item" as const, label: tr("Open in NexTerm"), onSelect: () => inApp(webUrl) }]
      : []),
    {
      kind: "item",
      label: tr("Copy link"),
      icon: <IconCopy size={13} />,
      onSelect: () =>
        void copyText(cleanTerminalLink(uri)).then(
          () => pushToast("success", tr("Link copied")),
          (e: unknown) => pushToast("error", tr("Failed to copy link: {value}", { value: describeError(e) })),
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
        useUi.getState().addTab({ id: nextTabId(`forward-${id}`), kind: "forward", title: tr("Port forwarding"), sessionId: id, closable: true }),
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
      { kind: "group", label: tr("Actions") },
      {
        kind: "item",
        label: tr("Copy"),
        icon: <IconCopy size={13} />,
        disabled: !hasSel,
        onSelect: () => void copyTextWithToast(selected),
      },
      {
        kind: "item",
        label: tr("Paste"),
        disabled: !kernelTabId,
        onSelect: () => void pasteIntoTerminal(),
      },
      {
        kind: "item",
        label: tr("Paste image"),
        hint: tr("Upload to /tmp on this host and insert the link"),
        disabled: !kernelTabId,
        onSelect: () => void pasteImagesFromClipboard(),
      },
      {
        kind: "item",
        label: tr("Paste selected text"),
        icon: <IconEdit size={13} />,
        hint: tr("Do not change the clipboard"),
        disabled: !hasSel || !kernelTabId,
        onSelect: () => void pasteSelectionBack(),
      },
      {
        kind: "item",
        label: tr("Ask AI about selection"),
        icon: <IconSparkles size={13} />,
        accel: formatBinding(bindings.askAiSelection),
        disabled: !hasSel,
        onSelect: () => askAiSelection(selected),
      },
      {
        kind: "item",
        label: tr("Search for the first line of the selection"),
        icon: <IconSearch size={13} />,
        accel: searchBindingLabel,
        disabled: !hasSel,
        onSelect: () => {
          searchFor(firstLine);
        },
      },
      {
        kind: "item",
        label: tr("Command input"),
        icon: <IconCommand size={13} />,
        hint: tr("Multiple lines, run directly"),
        disabled: !kernelTabId,
        onSelect: () => void inputCommand(),
      },
      { kind: "separator" },
      { kind: "group", label: tr("Terminal") },
      {
        kind: "item",
        label: tr("Clear screen"),
        disabled: !kernelTabId,
        onSelect: () => handleRef.current?.clear(),
      },
      {
        kind: "item",
        label: recording?.state === "running" ? tr("Stop recording") : recording?.state === "failed" ? tr("Restart recording…") : tr("Starting recording…"),
        icon: <IconSave size={13} />,
        hint: recording?.state === "running" ? tr("Stop and save the current recording") : tr("Record subsequent terminal output"),
        disabled: !kernelTabId,
        onSelect: () => void (recording?.state === "running" ? stopRecording() : startRecording()),
      },
      {
        kind: "item",
        label: tr("Export current output…"),
        icon: <IconSave size={13} />,
        hint: tr("Screen and scrollback"),
        disabled: !kernelTabId,
        onSelect: () => void saveLogToFile(),
      },
      {
        kind: "item",
        label: tr("Reconnect"),
        icon: <IconRefresh size={13} />,
        hint: reconnecting ? tr("Reconnecting…") : statusText,
        disabled: reconnecting || (!staleSession && !canReconnect),
        onSelect: () => void (staleSession ? reconnectHost() : reconnectSession()),
      },
      {
        kind: "item",
        label: tr("Disconnect"),
        icon: <IconPlug size={13} />,
        danger: true,
        disabled: !canDisconnect,
        hint: canDisconnect ? undefined : statusText,
        onSelect: () => void disconnectSession(),
      },
      { kind: "separator" },
      { kind: "group", label: tr("Split panes") },
      ...([
        { direction: "right", label: tr("Split right"), icon: <IconSplitV size={13} />, binding: bindings.splitRight },
        { direction: "down", label: tr("Split down"), icon: <IconSplitH size={13} />, binding: bindings.splitDown },
      ] as const).map(({ direction, label, icon, binding }): MenuItem => {
        const tooShort = direction === "down" && !splitAllowedForHeight(window.innerHeight);
        return {
          kind: "item",
          label,
          icon,
          accel: formatBinding(binding),
          disabled: !ws || !pane || tooShort,
          hint: tooShort ? tr("Window height is too small") : undefined,
          onSelect: () => {
            if (ws && pane) useUi.getState().splitPane(direction, pane.id, ws.id);
          },
        };
      }),
      {
        kind: "item",
        label: tr("Close pane (keep tabs)"),
        icon: <IconMergeH size={13} />,
        disabled: !isSplit || !pane,
        accel: formatBinding(bindings.closePane),
        hint: isSplit ? tr("Move tab to the adjacent pane") : undefined,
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
          aria-label={tr("Connection status: {statusText}", { statusText })}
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
              {tr("The asset configuration was changed and takes effect after reconnecting")}
            </span>
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-sm"
              disabled={!canReconnect || reconnecting}
              title={tr("Reconnect with the new asset configuration and keep the current terminal")}
              onClick={() => void reconnectSession()}
            >
              {tr("Reconnect")}
            </button>
          </>
        )}
        {effectiveWinrm && (
          <span
            className="nx-badge nx-badge-amber"
            title={tr("WinRM PowerShell session: variables, modules, and the current directory are kept; full-screen interfaces such as vim/top and programs that wait for keyboard input are not supported. If the session cannot be established, each command runs on its own instead, and the terminal shows a notice")}
          >
            {tr("PowerShell session")}
          </span>
        )}
        {containerId && (
          <span
            className={`nx-badge ${execInterrupted ? "nx-badge-amber" : "nx-badge-purple"}`}
            title={tr("docker exec terminal: closing the tab ends it, and it cannot be moved to the background")}
          >
            {execInterrupted ? tr("Container command ended") : tr("In-container command")}
          </span>
        )}
        {aiInputAt !== null && (
          <span
            className="nx-badge nx-badge-purple"
            role="status"
            data-ai-input-mark=""
            title={tr("The AI just typed input into this terminal")}
          >
            <IconSparkles size={11} />
            {tr("AI typing")}
          </span>
        )}
        {throttleNow?.active && (
          <span
            className="nx-badge nx-badge-amber"
            title={tr("Terminal output is not reaching this window in time ({inflightBytes} bytes queued); the display may lag", { inflightBytes: throttleNow.inflightBytes })}
          >
            {tr("Delivery delay")}
          </span>
        )}
        {throttleNow?.resyncing && (
          <span className="nx-badge" role="status" title={tr("Output is fast. The display will sync automatically; no action needed.")}>
            {tr("Output is too fast; syncing the display")}
          </span>
        )}
        {throttleNow?.recovered && (
          <span className="nx-badge nx-badge-green" title={tr("Terminal output has caught up and the display is live again")}>
            {tr("Output restored")}
          </span>
        )}
        {streamBacklog && (
          <span
            className="nx-badge nx-badge-amber"
            title={tr("Terminal rendering cannot keep up with the output ({pendingBytes} bytes waiting to be shown); the display may lag", { pendingBytes: streamBacklog.pendingBytes })}
          >
            {tr("Rendering delay")}
          </span>
        )}
        {recording?.state === "running" && (
          <span className="nx-badge nx-badge-red" title={recording.path || tr("Recording")}>
            <span className="nx-dot nx-dot-pulse" />
            {tr("Recording")}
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
            viewerCount={previewGuests?.viewers.length ?? 0}
          />
        )}
        <div className="nx-spacer" />

        <button
          className={`nx-btn nx-btn-ghost nx-btn-sm nx-term-collapsible @max-[560px]:hidden ${searchOpen ? "bg-neutral-800 text-neutral-100" : ""}`}
          title={tr("Search terminal content ({searchBindingLabel})", { searchBindingLabel })}
          aria-label={tr("Search")}
          aria-pressed={searchOpen}
          onClick={() => (searchOpen ? closeSearch() : setSearchOpen(true))}
        >
          <IconSearch size={13} />
          <span className="nx-term-btn-label">{tr("Search")}</span>
        </button>

        {encoding !== "utf-8" && (
          <span
            className="nx-badge nx-badge-amber font-mono @max-[560px]:order-1"
            title={tr("Terminal character encoding")}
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
              aria-label={tr("Previous command")}
              title={tr("Previous command")}
              onClick={() => handleRef.current?.navigateBlock("prev")}
            >
              <IconArrowUp size={13} />
            </button>
            <button
              className="nx-icon-btn nx-icon-btn-sm nx-term-collapsible @max-[560px]:hidden"
              disabled={!blocks.length}
              aria-label={tr("Next command")}
              title={tr("Next command")}
              onClick={() => handleRef.current?.navigateBlock("next")}
            >
              <IconArrowDown size={13} />
            </button>
            <button
              className={`nx-btn nx-btn-sm nx-term-collapsible @max-[560px]:hidden ${blocksOpen ? "nx-btn-ghost bg-neutral-800 text-neutral-100" : "nx-btn-ghost"}`}
              title={tr("Command list: view, copy or locate output by command")}
              aria-label={tr("Command list")}
              onClick={toggleBlocksPanel}
            >
              <IconList size={13} />
              <span className="nx-term-btn-label">{tr("Command list")}</span>
              {blocks.length > 0 && <span className="nx-count">{blocks.length}</span>}
            </button>
          </>
        )}
        <button
          className={`nx-btn nx-btn-sm nx-term-collapsible @max-[560px]:hidden ${sidebarShown ? "nx-btn-ghost bg-neutral-800 text-neutral-100" : "nx-btn-ghost"}`}
          aria-pressed={sidebarShown}
          aria-label={tr("Sidebar")}
          title={tr("Session sidebar ({value})", { value: formatBinding(bindings.sessionSidebar) })}
          onClick={toggleSidebarHere}
        >
          <IconPanelRight size={13} />
          <span className="nx-term-btn-label">{tr("Sidebar")}</span>
        </button>
        {broadcastCount > 0 && (
          <button
            type="button"
            className="nx-badge nx-badge-red shrink-0 cursor-pointer @max-[560px]:order-1"
            title={tr("Command broadcast is on ({broadcastCount} terminals); read-only terminals are skipped. Click to turn it off", { broadcastCount })}
            aria-label={tr("Turn off command broadcast")}
            onClick={closeBroadcast}
          >
            <span className="nx-dot nx-dot-pulse" />
            {tr("Broadcast {broadcastCount}", { broadcastCount })}
          </button>
        )}
        <button
          className="nx-icon-btn nx-icon-btn-sm nx-term-more"
          title={tr("More terminal actions (search / encoding / command list)")}
          aria-label={tr("More terminal actions")}
          onClick={openToolbarOverflow}
        >
          ⋯
          {previewActive && (
            <span
              className="nx-dot nx-term-more-dot ml-0.5 align-middle"
              role="img"
              aria-label={tr("Preview link being shared")}
              data-testid="preview-active-dot"
            />
          )}
          {narrowStatusAttention && (
            <span
              className="nx-dot nx-dot-pulse nx-term-more-dot ml-0.5 align-middle"
              role="img"
              aria-label={tr("There are hints to review. Open the menu.")}
              data-testid="toolbar-status-dot"
            />
          )}
        </button>
      </div>

      {containerId && execInterrupted && (
        <div role="alert" className="flex shrink-0 flex-wrap items-center gap-2 border-b border-amber-800/50 bg-amber-950/30 px-2.5 py-1.5 text-xs text-amber-300">
          <span>{tr("The command in the container was interrupted, and the original process and input cannot be recovered. Reopening starts a new command.")}</span>
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm"
            disabled={sessionStatus !== "connected" || !execTargetMatches}
            onClick={restartExec}
          >
            {sessionStatus === "connected" ? tr("Reopen") : tr("Waiting for the host to reconnect")}
          </button>
          {!execTargetMatches && <span>{tr("The original host has changed; reopen it from the container list.")}</span>}
        </div>
      )}

      {recording?.state === "failed" && (
        <div role="alert" className="flex shrink-0 flex-wrap items-center gap-2 border-b border-red-900/50 bg-red-950/30 px-2.5 py-1.5 text-xs text-red-200">
          <span>{tr("Recording failed: {value}", { value: recording.safeError || tr("Reason unknown") })}</span>
          {recording.path && <span className="font-mono break-all">{tr("Path: {path}", { path: recording.path })}</span>}
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm"
            title={tr("Copy recording error")}
            onClick={() => void copyTextWithToast(recording.safeError || tr("Unknown error"))}
          >
            {tr("Copy error")}
          </button>
          {recording.path && (
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-sm"
              title={tr("Copy recording path")}
              onClick={() => void copyTextWithToast(recording.path || "")}
            >
              {tr("Copy path")}
            </button>
          )}
        </div>
      )}

      {productionClassification?.production && (
        <div className="shrink-0 px-2 pt-1.5" data-testid="terminal-production-warning">
          <ProductionWriteRiskNotice
            environment={productionClassification.environment}
            production
            operation={tr("Terminal")}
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
              placeholder={tr("Search terminal content…")}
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
              aria-label={tr("Search options")}
              title={tr("Search options")}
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
              {searchRegexError ? tr("Invalid regular expression") : searchResults ? searchCountLabel(searchResults) : ""}
            </span>
          )}
          <button
            className="nx-icon-btn"
            aria-label={tr("Previous match")}
            title={tr("Previous")}
            onClick={() => runSearch("previous")}
          >
            <IconArrowUp size={13} />
          </button>
          <button
            className="nx-icon-btn"
            aria-label={tr("Next match")}
            title={tr("Next")}
            onClick={() => runSearch("next")}
          >
            <IconArrowDown size={13} />
          </button>
          <div className="nx-spacer @max-[560px]:hidden" />
          <button className="nx-icon-btn" aria-label={tr("Close search")} title={tr("Close search")} onClick={closeSearch}>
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
              // Until session_list confirms this session exists and is connected, attaching only hits not_found.
              sessionConnected={sessionStatus === "connected"}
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
                      .catch((e) => pushToast("error", tr("Failed to change directory: {value}", { value: describeError(e) })));
                  } else {
                    const reason =
                      failure === "control"
                        ? tr("The directory contains control characters")
                        : failure === "unquotable"
                          ? tr("The directory contains characters cmd cannot quote safely (\" or %)")
                          : failure === "unc"
                            ? tr("cmd cannot make a network path its current directory")
                            : tr("Cannot confirm the current terminal shell");
                    void copyText(pending)
                      .then(() => {
                        pushToast(
                          failure === "control" ? "error" : "info",
                          tr("{reason}; command not sent; the path was copied, switch manually", { reason }),
                        );
                      })
                      .catch((e) => {
                        pushToast(
                          "error",
                          tr("{reason}; command not sent; failed to copy the path: {value}. Path: {pending}", { reason, value: describeError(e), pending }),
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
          {terminalVoice.overlay}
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
                {tr("Switching terminal…")}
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
                {exitedMayRun ? tr("The terminal connection was interrupted") : tr("The terminal process has ended")}
              </span>
              <span className="max-w-[440px] text-[11.5px] leading-relaxed text-neutral-200">
                {exitedMayRun
                  ? tr("The process on the host may still be running. You can take the terminal over again or check it in background sessions")
                  : tr("Only the last terminal output can be viewed. Create a new terminal to continue")}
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
                      {tr("Take over again")}
                    </button>
                    <button className="nx-btn nx-btn-ghost nx-btn-sm pointer-events-auto" onClick={openBackgroundSessions}>
                      {tr("View in background sessions")}
                    </button>
                  </>
                )}
                <button
                  ref={exitedCloseBtnRef}
                  className="nx-btn nx-btn-ghost nx-btn-sm pointer-events-auto"
                  onClick={() => void requestCloseTab(storeTabId)}
                >
                  <IconClose size={13} />
                  {tr("Close tab")}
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
                  {tr("Cancel")}
                </button>
              )}
              <button
                type="button"
                className="nx-icon-btn nx-icon-btn-sm shrink-0"
                aria-label={tr("Dismiss file paste hint")}
                title={tr("Close")}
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
                  ? tr("The terminal process has ended")
                  : recovery.phase === "exhausted"
                    ? tr("This terminal cannot be restored right now")
                    : recovery.nextAt === null
                      ? tr("Restoring terminal…")
                      : tr("Restoring terminal (attempt {attempt}, retrying in {seconds}s)", {
                          attempt: recovery.attempt,
                          seconds: Math.max(0, Math.ceil((recovery.nextAt - recoveryNow) / 1000)),
                        })}
              </span>
              <span className="max-w-[440px] text-[11.5px] leading-relaxed text-neutral-200">
                {recovery.phase === "ended"
                  ? tr("The host no longer has this terminal; its process has ended")
                  : recovery.phase === "exhausted" && recovery.unlisted
                    ? tr("This terminal can no longer be found on the host; the process may have ended")
                    : tr("The process may still be running on the host. Try again later or check Background sessions")}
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
                    {tr("Retry now")}
                  </button>
                )}
                {recovery.phase !== "ended" && sessionId && (
                  <button className="nx-btn nx-btn-ghost nx-btn-sm pointer-events-auto" onClick={openBackgroundSessions}>
                    {tr("View in background sessions")}
                  </button>
                )}
                <button
                  ref={recovery.phase === "ended" ? reconnectBtnRef : undefined}
                  className="nx-btn nx-btn-ghost nx-btn-sm pointer-events-auto"
                  onClick={() => void closeRecoveringTab()}
                >
                  <IconClose size={13} />
                  {recovery.phase === "ended" ? tr("Close tab") : tr("Close tab (move to background)")}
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
            reason={joinClauses([helperOperation?.reason?.message, helperOperation?.cleanupFailure?.message, helperPanelError]
              .filter((value): value is string => Boolean(value))) || null}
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
            restoreFailure={helperOperation?.kind === "reattach" && helperOperation.originalSession === "not_restored"}
            busyLabel={helperActionBusy ? helperActionLabel : helperStatusLoading ? tr("Checking persistent terminal component…") : helperRetryPending ? tr("Retrying…") : ordinaryStarting ? tr("Opening temporary terminal…") : undefined}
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
            unreachable={helperDetails?.unreachable
              ? { reason: helperDetails.unreachable.reason, sessions: helperSessionCount(helperDetails.unreachable.sessions, helperDetails.unreachable.sessionsKnown) }
              : null}
            onEndUnreachable={helperDetails?.unreachable?.consentToken ? () => void endUnreachableHelper() : undefined}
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
        voiceButton={terminalVoice.button}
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
              pushToast("success", tr("Asset created"));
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
