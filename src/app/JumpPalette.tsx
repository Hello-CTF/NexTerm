import { Fragment, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ComponentProps, type KeyboardEvent as ReactKeyboardEvent, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { defaultRangeExtractor, useVirtualizer, type Range } from "@tanstack/react-virtual";
import {
  assetConnectionProblemKey,
  connectAsset,
  connectDevice,
  connectQuickTarget,
  dbKindOf,
  quickConnectionProblemKey,
  saveQuickConnectAsset,
  useConnectionProblem,
  useUi,
  useWorkspaceList,
  type ConnectAssetInput,
  type ConnectOutcome,
  type WorkspaceProblem,
} from "./store";
import { ConnectionProblemNotice } from "../features/problems/WorkspaceProblems";
import { assetApi, type Asset } from "../ipc/commands";
import { WEB } from "../ipc/env";
import { describeError } from "../ui/errorText";
import { isEditableTarget, isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../ui/DialogHost";
import { isImeEnter } from "../ui/imeEnter";
import { useAssetVisibility } from "../features/explorer/assetVisibility";
import { quickConnectScore, useConnectHistory } from "../features/explorer/connectHistory";
import { useAssetReachability } from "../features/explorer/assetReachability";
import { ReachabilityDot } from "../features/explorer/ReachabilityDot";
import { isInventoryOnlyKind } from "../features/explorer/inventory";
import { AssetEditor } from "../features/explorer/AssetTree";
import { SshImportDialog } from "../features/explorer/SshImportDialog";
import { useCoarsePointer, useShell } from "./shell";
import { isSinglePaneViewport } from "./shell/shellMode";
import { workspaceLayoutTree } from "./paneLayout";
import { resolveActivePane } from "./splitTree";
import { ProgressRing, TabAttentionBadge } from "./workspace/tabStrip";
import { awarenessBadge, useTabAwareness } from "./sessionAwarenessStore";
import { hideMobileHome } from "./shell/mobileHome";
import { isMac } from "./platform";
import { IconDownload, IconLoader, IconPlus, IconSave, IconSearch, IconSettings, IconSparkles, IconSplitV, IconTerminal, assetIcon } from "../ui/icons";
import {
  formatQuickConnectTarget,
  isSshCommandQuery,
  parseQuickConnectTarget,
  parseSshCommand,
  type QuickConnectTarget,
  type SshCommandJump,
} from "./quickConnectTarget";
import {
  freezeOrder,
  hostCandidates,
  jumpMatchRanges,
  jumpMatchTier,
  rankJumpItems,
  type JumpAttention,
  type JumpCandidate,
} from "./jump/jumpRanking";
import { commandRecencyScores, recordCommandUse } from "./jump/commandRecency";
import { SETTINGS_SECTIONS, searchSettings, type SettingsSearchResult } from "../features/settings/settingsIndex";
import { showSettingsSection } from "../features/settings/settingsNavigation";
import {
  backgroundSessionEntries,
  jumpToSession,
  openTabSessions,
  useBackgroundJumpSessions,
  type JumpSessionEntry,
} from "./jump/jumpSessions";
import { useJumpCommands, type JumpCommand } from "./jump/useJumpCommands";
import { CommandHistorySearch, type CommandHistoryKeyHandler } from "./jump/CommandHistorySearch";
import { historyQueryText } from "./jump/commandHistoryQuery";
import { t } from "../i18n";

const PROBE_DEBOUNCE_MS = 250;
const PROBE_VISIBLE_LIMIT = 24;
const SETTINGS_RESULT_LIMIT = 6;
// Longer lists render only the rows in view; short ones render whole, which keeps them simple to inspect.
const VIRTUALIZE_AFTER = 60;
const FALLBACK_WINDOW = 24;
const PAGE_ROWS = 8;
const VIRTUAL_INITIAL_RECT = { width: 560, height: 340 };
// A query whose best row matched only as a fuzzy subsequence, or nothing, also offers asking AI.
const STRONG_MATCH_TIER = 2;

// JumpScope picks what the palette lists: everything, hosts only (quick connect) or database assets only.
export type JumpScope = "all" | "hosts" | "database";

// review: the target came from a pasted ssh command, so saving opens the asset editor filled in from it.
type QuickRow = { kind: "quick"; mode: "temporary" | "save"; target: QuickConnectTarget; label: string; review?: boolean };
type SettingRow = { kind: "setting"; result: SettingsSearchResult };
type AskAiRow = { kind: "ai"; text: string };
type JumpRow =
  | QuickRow
  | SettingRow
  | AskAiRow
  | { kind: "asset"; asset: Asset }
  | { kind: "session"; entry: JumpSessionEntry }
  | { kind: "command"; command: JumpCommand };

type RankedRow = JumpCandidate & { row: Exclude<JumpRow, QuickRow | SettingRow | AskAiRow> };

type ListEntry =
  | { type: "header"; key: string; label: string }
  | { type: "row"; key: string; row: JumpRow; index: number };

function estimateEntrySize(entry: ListEntry | undefined): number {
  if (!entry || entry.type === "header") return 26;
  return entry.row.kind === "asset" && entry.row.asset.host ? 46 : 34;
}

// MatchText marks the parts of text that the query matched, by the palette's own ranking rules.
function MatchText({ text, query, keywords }: { text: string; query: string; keywords?: readonly (string | null | undefined)[] }) {
  const ranges = query.trim() ? jumpMatchRanges({ label: text, keywords }, query) : [];
  if (ranges.length === 0) return <>{text}</>;
  const parts: ReactNode[] = [];
  let at = 0;
  for (const [start, end] of ranges) {
    if (start > at) parts.push(text.slice(at, start));
    parts.push(<mark key={start} className="nx-command-match">{text.slice(start, end)}</mark>);
    at = end;
  }
  if (at < text.length) parts.push(text.slice(at));
  return <>{parts}</>;
}

// The Alt+N row shortcut as the platform writes it: the Option glyph on macOS, "Alt+" elsewhere.
function altDigitHint(digit: number): string {
  return isMac() ? `⌥${digit}` : `Alt+${digit}`;
}

// findJumpAsset picks the saved SSH asset that stands for an ssh -J hop: one at the hop's host and port, or one whose
// name is the hop's alias, with the hop's user if it names one.
export function findJumpAsset(assets: readonly Asset[], jump: SshCommandJump): Asset | null {
  const host = jump.host.toLowerCase();
  return (
    assets.find((asset) => {
      if (asset.kind !== "ssh" || asset.deletedAt) return false;
      if (jump.username && (asset.username ?? "").trim() !== jump.username) return false;
      const assetPort = asset.port ?? 22;
      if ((asset.host ?? "").trim().toLowerCase() === host) return assetPort === jump.port;
      return asset.name.trim().toLowerCase() === host && (!jump.explicitPort || assetPort === jump.port);
    }) ?? null
  );
}

// sshCommandDraft fills the asset editor from a pasted ssh command.
type AssetDraft = NonNullable<ComponentProps<typeof AssetEditor>["draft"]>;

function sshCommandDraft(target: QuickConnectTarget): AssetDraft {
  const options: Record<string, unknown> = {};
  if (target.jumpAssetId) options.jumpAssetId = target.jumpAssetId;
  if (target.proxyCommand) options.proxyCommand = target.proxyCommand;
  if (target.forwardAgent) options.forwardAgent = true;
  if (target.agentSocket) options.agentSocket = target.agentSocket;
  if (target.certPath) options.certPath = target.certPath;
  return {
    kind: "ssh",
    name: formatQuickConnectTarget(target),
    host: target.host,
    port: target.port,
    username: target.username ?? "",
    authKind: target.keyPath ? "key" : "password",
    ...(target.keyPath ? { keyPath: target.keyPath } : {}),
    options,
  };
}

function rowKey(row: JumpRow): string {
  switch (row.kind) {
    case "quick":
      return `quick-${row.mode}`;
    case "asset":
      return `asset-${row.asset.id}`;
    case "session":
      return row.entry.key;
    case "command":
      return `command-${row.command.id}`;
    case "setting":
      return `setting-${row.result.key}`;
    case "ai":
      return "ask-ai";
  }
}

function sectionLabel(row: JumpRow): string {
  switch (row.kind) {
    case "quick":
    case "asset":
      return t("Host");
    case "session":
      return t("Sessions");
    case "command":
      return row.command.section ?? t("Commands");
    case "setting":
      return t("Settings");
    case "ai":
      return "AI";
  }
}

const SCOPE_TEXT: Record<JumpScope, { title: string; input: string; placeholder: string; list: string }> = {
  all: {
    title: t("Jump palette"),
    input: t("Search sessions, hosts or commands"),
    placeholder: t("Search sessions, hosts or commands, or enter user@host:port"),
    list: t("Jump results"),
  },
  hosts: {
    title: t("Quick connect"),
    input: t("Asset search"),
    placeholder: t("Search assets, or enter user@host:port to connect quickly"),
    list: t("Asset connections"),
  },
  database: {
    title: t("Choose database"),
    input: t("Search database assets"),
    placeholder: t("Search database assets"),
    list: t("Connect to database asset"),
  },
};

// SessionAttentionBadge follows one session row's awareness state and progress live; the row order stays frozen.
function SessionAttentionBadge({ terminalId }: { terminalId: string | null }) {
  const awareness = useTabAwareness(terminalId ?? undefined);
  return (
    <>
      <TabAttentionBadge badge={awarenessBadge(awareness)} />
      <ProgressRing progress={awareness?.progress} />
    </>
  );
}

// JumpPalette is the single keyboard-first palette for open and background sessions, hosts and commands.
// The hosts scope is the former quick connect; Tab switches between it and the full list.
export function JumpPalette({
  onClose,
  scope: initialScope = "all",
  onEditAsset,
  attentionOf,
  onOpenAi,
}: {
  onClose: () => void;
  scope?: JumpScope;
  onEditAsset?: (asset: Asset) => void;
  // attentionOf ranks sessions by attention state once the session awareness store provides it.
  attentionOf?: (session: JumpSessionEntry) => JumpAttention | undefined;
  // onOpenAi opens the AI sidebar through the shell's docks, so an overlay layout shows it as its drawer.
  onOpenAi?: () => void;
}) {
  const [scope, setScope] = useState<JumpScope>(initialScope);
  const showAll = scope === "all";
  const databaseOnly = scope === "database";
  const assetsQuery = useQuery({
    queryKey: ["assets"],
    queryFn: () => assetApi.list(),
    refetchOnWindowFocus: false,
    retry: false,
  });
  const snippetsQuery = useQuery({
    queryKey: ["snippets"],
    queryFn: () => assetApi.snippetList(),
    retry: false,
    enabled: showAll,
  });
  const { hiddenIds, showHidden, setShowHidden } = useAssetVisibility();
  const historyEntries = useConnectHistory((s) => s.entries);
  const connectingIds = useUi((s) => s.connectingAssetIds);
  const workspaces = useWorkspaceList();
  const activeWorkspaceId = useUi((s) => s.activeWorkspaceId);
  const reachEntries = useAssetReachability((s) => s.entries);
  const batchError = useAssetReachability((s) => s.batchError);
  const background = useBackgroundJumpSessions(showAll);
  const [query, setQuery] = useState("");
  const [cursor, setCursor] = useState(0);
  const [connectError, setConnectError] = useState<{
    label: string;
    message: string;
    retry: () => void;
  } | null>(null);
  const [pendingQuick, setPendingQuick] = useState<"temporary" | "save" | null>(null);
  const [problemKey, setProblemKey] = useState<string | null>(null);
  const [creating, setCreating] = useState(false);
  const [creatingDraft, setCreatingDraft] = useState<AssetDraft | undefined>(undefined);
  const [importing, setImporting] = useState(false);
  const quickPendingRef = useRef(false);
  const inputRef = useRef<HTMLInputElement>(null);
  const modalRef = useRef<HTMLDivElement>(null);
  const closedRef = useRef(false);
  const probeSeq = useRef(0);
  const orderRef = useRef<{ token: string; keys: string[] } | null>(null);
  const historyKeyRef = useRef<CommandHistoryKeyHandler | null>(null);
  const [historyActiveId, setHistoryActiveId] = useState<string | undefined>(undefined);
  const [announcement, setAnnouncement] = useState("");
  const queryClient = useQueryClient();
  const listId = useId();
  const titleId = useId();
  const helpId = useId();
  const layer = useOverlayFocus(true, modalRef, { initialFocus: () => inputRef.current });
  const listRef = useRef<HTMLDivElement>(null);
  // Command use is read once per opening; the order freezes while the palette is open anyway.
  const [commandScore] = useState(commandRecencyScores);

  const assets = useMemo(() => assetsQuery.data ?? [], [assetsQuery.data]);
  const snippets = useMemo(() => snippetsQuery.data ?? [], [snippetsQuery.data]);
  const hiddenDatabaseCount = assets.filter(
    (asset) => dbKindOf(asset.kind) !== null && hiddenIds.includes(asset.id),
  ).length;
  const mobile = useShell() === "mobile";
  const coarse = useCoarsePointer();
  const text = SCOPE_TEXT[scope];

  const changeScope = useCallback((next: JumpScope) => {
    setScope(next);
    setConnectError(null);
    setAnnouncement(next === "hosts" ? t("Hosts only") : t("Show all sessions, hosts and commands"));
  }, []);
  const showHosts = useCallback(() => {
    changeScope("hosts");
    setQuery("");
    setCursor(0);
  }, [changeScope]);
  const commands = useJumpCommands({ assets, snippets, onEditAsset, onShowHosts: showHosts });

  const hostAssets = useMemo(
    () =>
      assets
        .filter(
          (a) =>
            !isInventoryOnlyKind(a.kind) &&
            (!databaseOnly || dbKindOf(a.kind) !== null) &&
            (!mobile || a.kind !== "local") &&
            (showHidden || !hiddenIds.includes(a.id)),
        ),
    [assets, hiddenIds, showHidden, mobile, databaseOnly],
  );

  const sessions = useMemo(
    () => [...openTabSessions(workspaces, activeWorkspaceId), ...backgroundSessionEntries(background.tabs)],
    [workspaces, activeWorkspaceId, background.tabs],
  );

  // The order is snapshot when the palette opens and when the query or scope changes; later updates such as a
  // renamed tab or a newly listed background terminal change rows in place or append them, never reorder.
  const orderToken = `${scope}\n${query}`;
  const grouped = !query.trim();
  // Host candidates are sorted by name once per asset or history change, not on every keystroke.
  const hostRows = useMemo(() => {
    const now = Date.now();
    return hostCandidates(hostAssets, (item) => quickConnectScore(historyEntries[item.id], now));
  }, [hostAssets, historyEntries]);
  const { ranked, bestTier } = useMemo(() => {
    const items: RankedRow[] = [];
    if (showAll) {
      for (const entry of sessions) {
        items.push({
          section: "session",
          label: entry.label,
          keywords: entry.keywords,
          recency: entry.recency,
          row: { kind: "session", entry },
        });
      }
    }
    for (const { asset, ...candidate } of hostRows) {
      items.push({ ...candidate, row: { kind: "asset", asset } });
    }
    if (showAll) {
      for (const command of commands) {
        items.push({
          section: "command",
          label: command.label,
          keywords: [command.section, command.hint],
          recency: commandScore(command.id),
          row: { kind: "command", command },
        });
      }
    }
    const rankedItems = rankJumpItems(items, query, {
      attentionOf: attentionOf
        ? (item) => (item.row.kind === "session" ? attentionOf(item.row.entry) : undefined)
        : undefined,
    });
    // With a query the ranking puts the best match first.
    const best = !grouped && rankedItems.length > 0 ? jumpMatchTier(rankedItems[0], query) : null;
    const fresh = rankedItems.map((item) => item.row);
    const previous = orderRef.current?.token === orderToken ? orderRef.current.keys : null;
    const byKey = new Map(fresh.map((row) => [rowKey(row), row]));
    // Without a query each section freezes on its own, so rows that arrive late stay in their section.
    // Command recency only reorders commands within their own section, so each section keeps one header.
    const groups = grouped
      ? (["session", "asset", "command"] as const).map((kind) => {
          const group = fresh.filter((row) => row.kind === kind);
          if (kind !== "command") return group;
          const sectionOrder = new Map<string | undefined, number>();
          for (const command of commands) if (!sectionOrder.has(command.section)) sectionOrder.set(command.section, sectionOrder.size);
          const orderOf = (row: JumpRow) => (row.kind === "command" ? (sectionOrder.get(row.command.section) ?? 0) : 0);
          return [...group].sort((a, b) => orderOf(a) - orderOf(b));
        })
      : [fresh];
    return {
      ranked: groups.flatMap((group) =>
        freezeOrder(previous, group.map(rowKey)).map((key) => byKey.get(key)!),
      ),
      bestTier: best,
    };
  }, [showAll, sessions, hostRows, commands, commandScore, query, attentionOf, orderToken, grouped]);
  useLayoutEffect(() => {
    orderRef.current = { token: orderToken, keys: ranked.map(rowKey) };
  }, [orderToken, ranked]);

  // Probe targets depend only on the hosts and the query, so unrelated updates do not probe again.
  const probeHosts = useMemo(() => hostCandidates(hostAssets, () => 0), [hostAssets]);
  const probeKey = useMemo(
    () =>
      rankJumpItems(probeHosts, query)
        .flatMap((candidate) => (candidate.asset.host ? [candidate.asset.id] : []))
        .slice(0, PROBE_VISIBLE_LIMIT)
        .join("\n"),
    [probeHosts, query],
  );

  useEffect(() => {
    if (!probeKey) return;
    const seq = ++probeSeq.current;
    const timer = window.setTimeout(() => {
      if (seq === probeSeq.current) void useAssetReachability.getState().probe(probeKey.split("\n"));
    }, PROBE_DEBOUNCE_MS);
    return () => window.clearTimeout(timer);
  }, [probeKey]);

  const sshCommand = useMemo(
    () => (databaseOnly || !isSshCommandQuery(query) ? null : parseSshCommand(query)),
    [query, databaseOnly],
  );
  const sshJumpAsset = useMemo(
    () => (sshCommand?.jump ? findJumpAsset(assets, sshCommand.jump) : null),
    [sshCommand, assets],
  );
  const sshJumpMissing = Boolean(sshCommand?.jump && !sshJumpAsset);
  const quickTarget = useMemo<QuickConnectTarget | null>(() => {
    if (databaseOnly) return null;
    if (sshCommand) return sshJumpAsset ? { ...sshCommand.target, jumpAssetId: sshJumpAsset.id } : sshCommand.target;
    return parseQuickConnectTarget(query);
  }, [query, databaseOnly, sshCommand, sshJumpAsset]);
  useEffect(() => {
    setCursor(0);
  }, [quickTarget, scope]);
  const firstConnect =
    scope === "hosts" &&
    assetsQuery.isSuccess &&
    !query.trim() &&
    !assets.some((asset) => asset.kind !== "local");
  const settingRows = useMemo<SettingRow[]>(
    () =>
      showAll && query.trim() && !quickTarget
        ? searchSettings(query, SETTINGS_SECTIONS)
            .slice(0, SETTINGS_RESULT_LIMIT)
            .map((result) => ({ kind: "setting", result }))
        : [],
    [showAll, query, quickTarget],
  );
  const trimmedQuery = query.trim();
  const strongMatch =
    (bestTier !== null && bestTier <= STRONG_MATCH_TIER) ||
    settingRows.some((row) => row.result.label.toLowerCase().includes(trimmedQuery.toLowerCase()));
  const askAiText = showAll && !quickTarget && trimmedQuery && !strongMatch ? trimmedQuery : null;
  const rows = useMemo<JumpRow[]>(() => {
    const list: JumpRow[] = [];
    if (firstConnect) return list;
    if (quickTarget) {
      const label = formatQuickConnectTarget(quickTarget);
      // The server assembly disabled session_connect_quick (prevent pivoting through the server); web mode only offers "save as asset".
      // A remote desktop has no temporary form: its ticket belongs to a saved asset.
      // A jump host that is not a saved asset cannot be dialed through, so a temporary connection is not offered.
      if (!WEB && !quickTarget.protocol && !sshJumpMissing) list.push({ kind: "quick", mode: "temporary", target: quickTarget, label });
      list.push({ kind: "quick", mode: "save", target: quickTarget, label, ...(sshCommand ? { review: true } : {}) });
    }
    list.push(...ranked, ...settingRows);
    if (askAiText) list.push({ kind: "ai", text: askAiText });
    return list;
  }, [quickTarget, ranked, settingRows, askAiText, firstConnect, sshJumpMissing, sshCommand]);
  const localAsset =
    assets.find(
      (asset) =>
        asset.kind === "local" &&
        !mobile &&
        (showHidden || !hiddenIds.includes(asset.id)),
    ) ?? null;
  // The ask-AI row is an offer, not a match, so the empty state still says nothing matched.
  const showConnectionActions = assetsQuery.isSuccess && rows.every((row) => row.kind === "ai");

  const activeIndex = rows.length > 0 ? Math.min(cursor, rows.length - 1) : 0;
  const activeRow = rows[activeIndex];
  const targetProblemKey = quickTarget
    ? quickConnectionProblemKey(quickTarget)
    : query.trim() && activeRow?.kind === "asset"
      ? assetConnectionProblemKey(activeRow.asset.id)
      : null;
  const connectionProblem = useConnectionProblem(
    problemKey ?? targetProblemKey,
    !problemKey && !query.trim(),
  );
  const activeOptionId = activeRow ? `${listId}-option-${activeIndex}` : undefined;

  // Section headers sit in the list between rows. Without a query every section has one; with a query the
  // rows are one ranked list and only the settings results that follow it get a header.
  const { entries, entryOfRow } = useMemo(() => {
    const list: ListEntry[] = [];
    const positions: number[] = [];
    rows.forEach((row, index) => {
      const section = sectionLabel(row);
      const sectioned = grouped || row.kind === "setting";
      if (showAll && sectioned && (index === 0 || sectionLabel(rows[index - 1]) !== section)) {
        list.push({ type: "header", key: `header-${rowKey(row)}`, label: section });
      }
      positions.push(list.length);
      list.push({ type: "row", key: rowKey(row), row, index });
    });
    return { entries: list, entryOfRow: positions };
  }, [rows, grouped, showAll]);
  const virtualized = entries.length > VIRTUALIZE_AFTER;
  const activeEntry = activeRow ? (entryOfRow[activeIndex] ?? -1) : -1;
  // Stable callbacks: the virtualizer rebuilds its measurements whenever getItemKey changes identity.
  const getScrollElement = useCallback(() => listRef.current, []);
  const estimateSize = useCallback((index: number) => estimateEntrySize(entries[index]), [entries]);
  const getItemKey = useCallback((index: number) => entries[index]?.key ?? index, [entries]);
  // The active row always renders, so aria-activedescendant resolves and scrollIntoView can bring it into view.
  const rangeExtractor = useCallback(
    (range: Range) => {
      const indexes = defaultRangeExtractor(range);
      if (activeEntry < 0 || indexes.includes(activeEntry)) return indexes;
      return [...indexes, activeEntry].sort((a, b) => a - b);
    },
    [activeEntry],
  );
  const virtualizer = useVirtualizer({
    count: entries.length,
    getScrollElement,
    estimateSize,
    overscan: 8,
    enabled: virtualized,
    getItemKey,
    initialRect: VIRTUAL_INITIAL_RECT,
    rangeExtractor,
  });
  const virtualItems = virtualized ? virtualizer.getVirtualItems() : [];
  useEffect(() => {
    if (!activeOptionId) return;
    const option = document.getElementById(activeOptionId);
    if (typeof option?.scrollIntoView === "function") option.scrollIntoView({ block: "nearest" });
  }, [activeOptionId]);

  const closeOverlay = () => {
    if (closedRef.current) return;
    closedRef.current = true;
    onClose();
  };

  const refocusInput = () => {
    const active = document.activeElement;
    if (
      active instanceof HTMLElement &&
      active !== inputRef.current &&
      modalRef.current?.contains(active)
    ) {
      inputRef.current?.focus({ preventScroll: true });
    }
  };

  const connect = async (asset: ConnectAssetInput) => {
    if (databaseOnly && dbKindOf(asset.kind) === null) {
      useUi.getState().pushToast("info", t("Only database assets can be connected here"));
      return;
    }
    if (mobile && asset.kind === "local") {
      useUi.getState().pushToast("info", t("Local terminals are not supported on mobile. Double-tap an asset to connect to a remote host."));
      return;
    }
    if (useUi.getState().connectingAssetIds.includes(asset.id)) return;
    setProblemKey(assetConnectionProblemKey(asset.id));
    setConnectError(null);
    refocusInput();
    const outcome = asset.kind === "device" && asset.id.startsWith("device/")
      ? await connectDevice({ id: asset.id.slice("device/".length), name: asset.name }, { silent: true })
      : await connectAsset(asset, { silent: true });
    if (closedRef.current) return;
    if (outcome.ok) {
      closeOverlay();
      return;
    }
    if (outcome.canceled) return;
    setConnectError({
      label: asset.name,
      message: outcome.error ?? t("Connection failed"),
      retry: () => void connect(asset),
    });
  };

  const onAssetSaved = (asset?: Asset) => {
    setCreating(false);
    setCreatingDraft(undefined);
    void queryClient.invalidateQueries({ queryKey: ["assets"] });
    void queryClient.invalidateQueries({ queryKey: ["asset-search"] });
    void queryClient.invalidateQueries({ queryKey: ["groups"] });
    void queryClient.invalidateQueries({ queryKey: ["credentials"] });
    if (!asset) return;
    setQuery("");
    void connect(asset);
  };

  const runQuick = async (row: QuickRow) => {
    if (databaseOnly) return;
    if (row.mode === "save" && row.review) {
      // A pasted ssh command carries more than a user@host target, so its asset is reviewed in the editor before
      // it is saved; saving there connects, as the other save rows do.
      setCreatingDraft(sshCommandDraft(row.target));
      setCreating(true);
      return;
    }
    if (quickPendingRef.current) return;
    quickPendingRef.current = true;
    setProblemKey(quickConnectionProblemKey(row.target));
    setConnectError(null);
    refocusInput();
    setPendingQuick(row.mode);
    try {
      let outcome: ConnectOutcome;
      let retryAsset: Asset | undefined;
      if (row.mode === "temporary") {
        outcome = await connectQuickTarget(row.target, { silent: true });
      } else {
        const saved = await saveQuickConnectAsset(row.target, { silent: true });
        outcome = saved;
        retryAsset = saved.asset;
        if (saved.asset) {
          void queryClient.invalidateQueries({ queryKey: ["assets"] });
          void queryClient.invalidateQueries({ queryKey: ["asset-search"] });
        }
        if (!closedRef.current) setProblemKey(saved.problemKey);
      }
      if (closedRef.current) return;
      if (outcome.ok) {
        closeOverlay();
        return;
      }
      if (outcome.canceled) return;
      setConnectError({
        label: row.label,
        message: outcome.error ?? t("Connection failed"),
        retry: () => retryAsset ? void connect(retryAsset) : void runQuick(row),
      });
    } finally {
      quickPendingRef.current = false;
      if (!closedRef.current) setPendingQuick(null);
    }
  };

  const reconnectProblem = (problem: WorkspaceProblem) => {
    const connection = problem.connection;
    if (!connection) return;
    if (connection.kind === "asset") {
      if (!problemTargetAvailable(problem)) return;
      void connect(connection.asset);
    } else {
      void runQuick({
        kind: "quick",
        mode: connection.mode,
        target: connection.target,
        label: connection.label,
      });
    }
  };

  const problemTargetAvailable = (problem: WorkspaceProblem): boolean => {
    const connection = problem.connection;
    if (connection?.kind !== "asset") return true;
    if (connection.asset.kind === "device" && connection.asset.id.startsWith("device/")) return true;
    return assets.some((asset) => asset.id === connection.asset.id);
  };

  const openSetting = (result: SettingsSearchResult) => {
    if (closedRef.current) return;
    closeOverlay();
    hideMobileHome();
    useUi.getState().addTab({ id: "settings", kind: "settings", title: t("Settings"), closable: true });
    showSettingsSection(result.sectionId, result.kind === "item" ? result.itemId : undefined);
  };

  // Asking AI only fills in the composer and opens the AI sidebar; the user reviews and sends it.
  const askAi = (text: string) => {
    if (closedRef.current) return;
    closeOverlay();
    useUi.getState().queueAiPrompt(text);
    if (onOpenAi) onOpenAi();
    else useUi.getState().setRightOpen(true);
  };

  const runCommand = (command: JumpCommand) => {
    if (closedRef.current) return;
    if (command.keepOpen) {
      command.run();
      refocusInput();
      return;
    }
    closedRef.current = true;
    try {
      command.run();
    } finally {
      onClose();
    }
  };

  // Panes belong to one host, so only the active workspace's own sessions and host can split to the right of the
  // current pane; for anything else this is null.
  const splitAction = (row: JumpRow): (() => void) | null => {
    const st = useUi.getState();
    const current = st.workspaces.find((item) => item.id === st.activeWorkspaceId);
    const tree = current ? workspaceLayoutTree(current) : null;
    const paneId = current && tree ? resolveActivePane(tree, current.activePaneId) : null;
    if (!current || !paneId) return null;
    if (row.kind === "session" && row.entry.target.source === "tab" && row.entry.target.workspaceId === current.id) {
      const { tabId } = row.entry.target;
      return () => st.splitPaneWithTab(tabId, paneId, "right", current.id);
    }
    if (row.kind === "asset" && current.kind === "session" && current.assetId === row.asset.id && current.sessionId) {
      return () => st.splitPane("right", paneId, current.id);
    }
    return null;
  };

  // Shift+Enter: put the session or host to the right of the current pane; what cannot split opens normally and says so.
  const openInSplit = (row: JumpRow) => {
    if (closedRef.current) return;
    const split = splitAction(row);
    if (split) {
      closeOverlay();
      split();
      return;
    }
    if (row.kind === "session" || row.kind === "asset") {
      useUi.getState().pushToast("info", t("Only terminals in the current workspace or on the same host can be split to the right, so it was opened directly"));
    }
    activate(row);
  };

  const activate = (row: JumpRow, split = false) => {
    if (split && (row.kind === "session" || row.kind === "asset")) {
      openInSplit(row);
      return;
    }
    switch (row.kind) {
      case "asset":
        void connect(row.asset);
        return;
      case "quick":
        void runQuick(row);
        return;
      case "session":
        if (closedRef.current) return;
        closeOverlay();
        hideMobileHome();
        void jumpToSession(row.entry.target);
        return;
      case "command":
        if (!row.command.ephemeral) recordCommandUse(row.command.id);
        runCommand(row.command);
        return;
      case "setting":
        openSetting(row.result);
        return;
      case "ai":
        askAi(row.text);
        return;
    }
  };

  // Tab switches scope only while the panel has nothing else to reach; otherwise it moves between controls.
  const panelHasControls =
    Boolean(connectError) ||
    Boolean(!databaseOnly && connectionProblem) ||
    Boolean(!connectError && batchError) ||
    assetsQuery.isError ||
    (showAll && snippetsQuery.isError) ||
    showConnectionActions;
  // An input starting with ">" switches the palette body to command history search (not in the database picker).
  const historyText = databaseOnly ? null : historyQueryText(query);
  const historyMode = historyText !== null;
  const tabSwitchesScope = !databaseOnly && !panelHasControls && !historyMode;

  const moveCursor = (next: number) => {
    if (rows.length > 0) setCursor((next + rows.length) % rows.length);
  };
  const onOverlayKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    event.stopPropagation();
    if (!layer.isTopmost()) return;
    if (event.key === "Tab") {
      // Tab in the search field switches between all results and hosts; elsewhere it keeps focus in the dialog.
      const plainTab = !event.shiftKey && !event.altKey && !event.ctrlKey && !event.metaKey;
      if (plainTab && tabSwitchesScope && event.target === inputRef.current && !isImeKeyEvent(event)) {
        event.preventDefault();
        changeScope(scope === "all" ? "hosts" : "all");
        return;
      }
      trapOverlayTab(event, modalRef.current);
      return;
    }
    if (isImeEnter(event)) return;
    if (historyMode && event.key !== "Escape") {
      historyKeyRef.current?.(event);
      return;
    }
    if (event.key === "Escape" && !event.repeat) {
      event.preventDefault();
      closeOverlay();
    } else if (event.key === "ArrowDown") {
      event.preventDefault();
      moveCursor(activeIndex + 1);
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      moveCursor(activeIndex - 1);
    } else if (event.key === "Home") {
      event.preventDefault();
      moveCursor(0);
    } else if (event.key === "End") {
      event.preventDefault();
      moveCursor(rows.length - 1);
    } else if (event.key === "PageDown" || event.key === "PageUp") {
      // A page moves a fixed number of rows and stops at either end instead of wrapping.
      event.preventDefault();
      const step = event.key === "PageDown" ? PAGE_ROWS : -PAGE_ROWS;
      if (rows.length > 0) setCursor(Math.max(0, Math.min(rows.length - 1, activeIndex + step)));
    } else if (event.key === "Enter" && !event.repeat && rows[activeIndex]) {
      if (isEditableTarget(event.target)) {
        event.preventDefault();
        activate(rows[activeIndex], event.shiftKey);
      }
    } else if (event.altKey && !event.ctrlKey && !event.metaKey && !event.shiftKey && !event.repeat) {
      // Alt+1..9 opens the Nth row as shown, whether or not the search box has text; plain digits stay text so
      // host names and addresses such as 10.0.0.8 can still be typed. event.code, since Alt changes event.key on macOS.
      const digit = /^(?:Digit|Numpad)([1-9])$/.exec(event.code)?.[1];
      const row = digit ? rows[Number(digit) - 1] : undefined;
      if (row) {
        event.preventDefault();
        activate(row);
      }
    }
  };

  const renderRow = (row: JumpRow, index: number) => {
    const optionId = `${listId}-option-${index}`;
    const optionProps = {
      id: optionId,
      type: "button" as const,
      role: "option",
      "aria-selected": index === activeIndex,
      tabIndex: -1,
      className: `nx-command-item ${index === activeIndex ? "is-active" : ""}`,
      onMouseEnter: () => setCursor(index),
      onMouseDown: (event: { preventDefault: () => void }) => event.preventDefault(),
      onClick: (event: { shiftKey: boolean }) => activate(row, event.shiftKey),
      "aria-keyshortcuts": index < 9 ? `Alt+${index + 1}` : undefined,
      "aria-setsize": virtualized ? rows.length : undefined,
      "aria-posinset": virtualized ? index + 1 : undefined,
    };
    const numberHint = index < 9 ? <span aria-hidden="true" className="nx-command-hint shrink-0 text-[10.5px]">{altDigitHint(index + 1)}</span> : null;
    if (row.kind === "setting") {
      return (
        <button {...optionProps}>
          <IconSettings size={15} className="shrink-0 text-neutral-400" />
          <span className="min-w-0 flex-1 truncate">
            <MatchText text={row.result.label} query={query} />
          </span>
          {row.result.detail && <span className="nx-command-hint min-w-0 shrink truncate text-[11px]">{row.result.detail}</span>}
          {numberHint}
        </button>
      );
    }
    if (row.kind === "ai") {
      return (
        <button {...optionProps}>
          <IconSparkles size={15} className="shrink-0 text-neutral-400" />
          <span className="min-w-0 flex-1 truncate">{t("Ask AI: {query}", { query: row.text })}</span>
          <span className="nx-command-hint shrink-0 text-[11px]">{t("Fill in the AI composer")}</span>
          {numberHint}
        </button>
      );
    }
    if (row.kind === "quick") {
      const Icon = row.mode === "temporary" ? IconTerminal : IconSave;
      const pending = pendingQuick === row.mode;
      return (
        <button {...optionProps}>
          <Icon size={15} className="shrink-0 text-neutral-400" />
          <span className="min-w-0 flex-1 truncate">
            {row.mode === "temporary" ? t("Temporary connection {label}", { label: row.label }) : t("Save as asset and connect {label}", { label: row.label })}
          </span>
          {pending ? (
            <span className="flex shrink-0 items-center gap-1 text-[11px] text-neutral-400">
              <IconLoader size={11} className="animate-spin" />
              {t("Connecting…")}
            </span>
          ) : (
            <span className="nx-command-hint shrink-0 text-[11px]">
              {row.mode === "temporary" ? t("Do not save asset") : row.review ? t("Review in the asset editor") : t("Save to asset tree")}
            </span>
          )}
          {numberHint}
        </button>
      );
    }
    if (row.kind === "session") {
      return (
        <button {...optionProps}>
          <IconTerminal size={15} className="shrink-0 text-neutral-400" />
          <span className="min-w-0 flex-1 truncate">
            <MatchText text={row.entry.label} query={query} keywords={row.entry.keywords} />
          </span>
          <SessionAttentionBadge terminalId={row.entry.terminalId} />
          {row.entry.hint && <span className="nx-command-hint min-w-0 shrink truncate text-[11px]">{row.entry.hint}</span>}
          {numberHint}
        </button>
      );
    }
    if (row.kind === "command") {
      const Icon = row.command.icon;
      return (
        <button {...optionProps}>
          <Icon size={15} className="shrink-0 text-neutral-400" />
          <span className="min-w-0 flex-1 truncate">
            <MatchText text={row.command.label} query={query} keywords={[row.command.section, row.command.hint]} />
          </span>
          {row.command.hint && <span className="nx-command-hint min-w-0 max-w-[45%] shrink truncate text-[11px]" title={row.command.hint}>{row.command.hint}</span>}
          {numberHint}
        </button>
      );
    }
    const asset = row.asset;
    const connecting = connectingIds.includes(asset.id);
    const target = asset.host ? `${asset.host}${asset.port ? `:${asset.port}` : ""}` : "";
    const identity = target
      ? `${asset.username?.trim() ? `${asset.username.trim()}@` : ""}${target}`
      : "";
    const Icon = assetIcon(asset.kind, typeof asset.options?.icon === "string" ? asset.options.icon : undefined);
    return (
      <button {...optionProps}>
        <Icon size={15} className="shrink-0 text-neutral-400" />
        <span className="min-w-0 flex-1">
          <span className="block truncate">
            <MatchText text={asset.name} query={query} keywords={[asset.host, asset.username, asset.tags, asset.kind]} />
          </span>
          {identity && <span className="block break-all text-[11px] leading-tight text-neutral-400">{identity}</span>}
        </span>
        {asset.kind === "local" || asset.builtin ? (
          <span className="nx-badge nx-badge-blue shrink-0">{t("This computer")}</span>
        ) : (
          <ReachabilityDot entry={reachEntries[asset.id]} />
        )}
        {connecting ? (
          <span className="flex shrink-0 items-center gap-1 text-[11px] text-neutral-400">
            <IconLoader size={11} className="animate-spin" />
            {t("Connecting…")}
          </span>
        ) : null}
        {numberHint}
      </button>
    );
  };

  // A finger has no Shift+Enter, so on a tablet a row that can split carries a button for it.
  const splitButtons = coarse && !isSinglePaneViewport();
  const withSplitButton = (row: JumpRow, option: ReactNode) => {
    if (!splitButtons || !splitAction(row)) return option;
    const name = row.kind === "session" ? row.entry.label : row.kind === "asset" ? row.asset.name : "";
    return (
      <div role="presentation" className="flex items-center gap-1 [&>[role=option]]:min-w-0 [&>[role=option]]:flex-1">
        {option}
        <button
          type="button"
          className="nx-icon-btn min-h-11 min-w-11 shrink-0"
          aria-label={t("Split {name} to the right", { name })}
          onMouseDown={(event) => event.preventDefault()}
          onClick={() => openInSplit(row)}
        >
          <IconSplitV size={15} />
        </button>
      </div>
    );
  };

  const renderEntry = (entry: ListEntry) =>
    entry.type === "header" ? (
      <div role="presentation" className="px-3 pb-1 pt-2 text-[10.5px] font-medium text-neutral-500" data-command-section={entry.label}>
        {entry.label}
      </div>
    ) : (
      withSplitButton(entry.row, renderRow(entry.row, entry.index))
    );

  const errorBanner = (message: string, onRetry: () => void, key?: string) => (
    <div key={key} className="nx-command-error" role="alert">
      <span className="min-w-0 flex-1 truncate" title={message}>{message}</span>
      <button
        type="button"
        className="nx-link shrink-0"
        onClick={() => {
          refocusInput();
          onRetry();
        }}
      >
        {t("Retry")}
      </button>
    </div>
  );

  return (
    <>
    <div className="nx-overlay nx-jump-overlay items-start justify-center" onClick={closeOverlay}>
      <div
        ref={modalRef}
        className="nx-modal nx-command-modal w-[560px] overflow-hidden p-0"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        aria-describedby={helpId}
        tabIndex={-1}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={onOverlayKeyDown}
      >
        <h2 id={titleId} className="nx-sr-only">{text.title}</h2>
        <div className="flex items-center gap-2.5 border-b border-neutral-800/70 px-4">
          <IconSearch size={15} className="shrink-0 text-neutral-400" />
          <input
            ref={inputRef}
            className="nx-command-input border-none px-0"
            placeholder={text.placeholder}
            aria-label={text.input}
            role="combobox"
            aria-autocomplete="list"
            aria-expanded="true"
            aria-controls={listId}
            aria-activedescendant={historyMode ? historyActiveId : activeOptionId}
            value={query}
            onChange={(event) => {
              setQuery(event.target.value);
              setCursor(0);
            }}
          />
          {!databaseOnly && (
            <div className="flex shrink-0 items-center gap-1" role="group" aria-label={t("Jump scope")}>
              {(["all", "hosts"] as const).map((value) => (
                <button
                  key={value}
                  type="button"
                  tabIndex={-1}
                  className={`nx-btn ${mobile ? "nx-btn-sm min-h-[44px] min-w-[44px]" : "nx-btn-xs"} ${scope === value ? "nx-btn-primary" : "nx-btn-ghost"}`}
                  aria-pressed={scope === value}
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={() => {
                    if (value !== scope) changeScope(value);
                    inputRef.current?.focus({ preventScroll: true });
                  }}
                >
                  {value === "all" ? t("All") : t("Host")}
                </button>
              ))}
            </div>
          )}
        </div>
        {historyMode && (
          <CommandHistorySearch
            text={historyText}
            assets={assets}
            listId={listId}
            helpId={helpId}
            keyRef={historyKeyRef}
            onActiveChange={setHistoryActiveId}
            onClose={closeOverlay}
          />
        )}
        {!historyMode && (<>
        <div ref={listRef} id={listId} className="max-h-[340px] overflow-y-auto p-1.5" role="listbox" aria-label={text.list} tabIndex={-1}>
          {virtualized && virtualItems.length === 0 ? (
            // No measured viewport yet (a hidden or not-yet-laid-out list): show the first window and the active row.
            entries
              .filter((_, index) => index < FALLBACK_WINDOW || index === activeEntry)
              .map((entry) => <Fragment key={entry.key}>{renderEntry(entry)}</Fragment>)
          ) : virtualized ? (
            <div role="presentation" className="relative w-full" style={{ height: virtualizer.getTotalSize() }}>
              {virtualItems.map((item) => {
                const entry = entries[item.index];
                if (!entry) return null;
                return (
                  <div
                    key={item.key}
                    ref={virtualizer.measureElement}
                    data-index={item.index}
                    role="presentation"
                    className="absolute top-0 left-0 w-full"
                    style={{ transform: `translateY(${item.start}px)` }}
                  >
                    {renderEntry(entry)}
                  </div>
                );
              })}
            </div>
          ) : (
            entries.map((entry) => <Fragment key={entry.key}>{renderEntry(entry)}</Fragment>)
          )}
          {showConnectionActions && (
            <div className="nx-command-empty px-4 py-8 text-center text-xs">
              <div role="status">
                {firstConnect
                  ? t("No remote assets yet. Choose a way to get started.")
                  : databaseOnly
                    ? query.trim()
                      ? t("No matching database assets")
                      : hiddenDatabaseCount > 0 && !showHidden
                        ? t("Database asset is hidden")
                        : t("No database assets yet. Create one in the asset tree first.")
                  : showAll
                    ? t("No matching sessions, hosts or commands")
                  : query.trim()
                    ? t("No matching assets")
                    : t("No assets to connect to")}
              </div>
              {databaseOnly && hiddenDatabaseCount > 0 && (
                <button
                  type="button"
                  className="nx-btn nx-btn-outline nx-btn-sm mt-4"
                  onClick={() => setShowHidden(!showHidden)}
                >
                  {showHidden ? t("Collapse hidden assets") : t("Show hidden assets ({hiddenDatabaseCount})", { hiddenDatabaseCount })}
                </button>
              )}
              {scope === "hosts" && (
              <div className="mt-4 flex flex-wrap items-center justify-center gap-2" role="group" aria-label={t("Connection actions")}>
                <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" onClick={() => setCreating(true)}>
                  <IconPlus size={13} />
                  {t("New connection")}
                </button>
                <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => setImporting(true)}>
                  <IconDownload size={13} />
                  {t("Import SSH config")}
                </button>
                {localAsset && (
                  <button
                    type="button"
                    className="nx-btn nx-btn-outline nx-btn-sm"
                    disabled={connectingIds.includes(localAsset.id)}
                    onClick={() => void connect(localAsset)}
                  >
                    {connectingIds.includes(localAsset.id) ? (
                      <IconLoader size={13} className="animate-spin" />
                    ) : (
                      <IconTerminal size={13} />
                    )}
                    {connectingIds.includes(localAsset.id) ? t("Connecting…") : t("Open local terminal")}
                  </button>
                )}
              </div>
              )}
            </div>
          )}
        </div>
        </>)}
        {connectError && (
          <div className="nx-command-error" role="alert">
            <span className="min-w-0 flex-1 truncate" title={connectError.message}>
              {t("Failed to connect to \"{label}\": {message}", { label: connectError.label, message: connectError.message })}
            </span>
            <button
              type="button"
              className="nx-link shrink-0"
              onClick={() => void connectError.retry()}
            >
              {t("Retry")}
            </button>
          </div>
        )}
        {!databaseOnly && connectionProblem && (
          <ConnectionProblemNotice
            problem={connectionProblem}
            onReconnect={reconnectProblem}
            targetAvailable={problemTargetAvailable}
          />
        )}
        {!connectError && batchError &&
          errorBanner(t("Reachability check failed: {batchError}", { batchError }), () => void useAssetReachability.getState().probe(probeKey.split("\n")))}
        {assetsQuery.isError &&
          errorBanner(t("Failed to load the asset list: {value}", { value: describeError(assetsQuery.error) }), () => void assetsQuery.refetch())}
        {showAll && snippetsQuery.isError &&
          errorBanner(t("Failed to load snippet list: {value}", { value: describeError(snippetsQuery.error) }), () => void snippetsQuery.refetch())}
        {sshCommand && sshCommand.ignored.length > 0 && (
          <div className="nx-command-error" role="status">
            <span className="min-w-0 flex-1 break-all">
              {t("Not used from the ssh command: {options}", { options: sshCommand.ignored.join("  ") })}
            </span>
          </div>
        )}
        {sshCommand?.target.proxyCommand && (
          // A proxy command runs on this computer when the connection starts, so it is shown before Enter.
          <div className="nx-command-error" role="status">
            <span className="min-w-0 flex-1 break-all">
              {t("Runs this proxy command on this computer to connect: {command}", { command: sshCommand.target.proxyCommand })}
            </span>
          </div>
        )}
        {sshCommand?.jump && sshJumpAsset && (
          <div className="nx-command-error" role="status">
            <span className="min-w-0 flex-1 truncate">
              {t("Jump host: the saved asset \"{name}\"", { name: sshJumpAsset.name })}
            </span>
          </div>
        )}
        {sshCommand?.jump && sshJumpMissing && (
          <div className="nx-command-error" role="status">
            <span className="min-w-0 flex-1 break-all">
              {t("Jump host {host} is not a saved SSH asset. Add it to the asset tree first, then choose it as the jump host when saving; a temporary connection is not offered.", { host: sshCommand.jump.raw })}
            </span>
          </div>
        )}
        {showAll && background.unlisted > 0 && (
          <div className="nx-command-error" role="status">
            <span className="min-w-0 flex-1 truncate">
              {t("{unlisted} background session locations could not be listed; see the \"Background sessions\" page for the reason", { unlisted: background.unlisted })}
            </span>
          </div>
        )}
        <div className="nx-sr-only" aria-live="polite" aria-atomic="true">{announcement}</div>
        {!historyMode && (
        <div id={helpId} className="nx-command-help flex flex-wrap items-center gap-x-3 gap-y-1 border-t border-neutral-800/70 bg-neutral-950/40 px-4 py-2 text-[10.5px]">
          <span className="flex items-center gap-1.5 pointer-coarse:hidden">
            <span className="nx-kbd">↑</span>
            <span className="nx-kbd">↓</span> {t("Select")}
          </span>
          <span className="flex items-center gap-1.5 pointer-coarse:hidden">
            <span className="nx-kbd">Enter</span> {showAll ? t("Open") : t("Connect")}
          </span>
          {tabSwitchesScope && (
            <span className="flex items-center gap-1.5 pointer-coarse:hidden">
              <span className="nx-kbd">Tab</span> {showAll ? t("Hosts only") : t("All")}
            </span>
          )}
          <span className="flex items-center gap-1.5 pointer-coarse:hidden">
            <span className="nx-kbd">{isMac() ? "⌥" : "Alt"}</span>
            <span className="nx-kbd">1-9</span> {t("Go to")}
          </span>
          <span className="flex items-center gap-1.5 pointer-coarse:hidden">
            <span className="nx-kbd">Shift</span>
            <span className="nx-kbd">Enter</span> {t("Split to the right")}
          </span>
          <span className="flex items-center gap-1.5 pointer-coarse:hidden">
            <span className="nx-kbd">Esc</span> {t("Close")}
          </span>
          {showAll && (
            <span className="flex items-center gap-1.5">
              <span className="nx-kbd">&gt;</span> {t("Search command history")}
            </span>
          )}
        </div>
        )}
      </div>
    </div>
    {creating && (
      <AssetEditor
        kind="asset"
        draft={creatingDraft}
        onClose={() => {
          setCreating(false);
          setCreatingDraft(undefined);
        }}
        onSaved={onAssetSaved}
      />
    )}
    {importing && <SshImportDialog onClose={() => setImporting(false)} />}
    </>
  );
}
