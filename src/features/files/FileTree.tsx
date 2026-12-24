import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type DragEvent as ReactDragEvent, type KeyboardEvent as ReactKeyboardEvent, type MouseEvent as ReactMouseEvent, type PointerEvent as ReactPointerEvent } from "react";
import { defaultRangeExtractor, useVirtualizer, type Range } from "@tanstack/react-virtual";
import { useQueries, useQuery, useQueryClient, type QueryClient, type UseQueryResult } from "@tanstack/react-query";
import type { FileEntryDto } from "../../ipc/types";
import { fsApi, sessionApi, terminalApi } from "../../ipc/commands";
import {
  ask,
  askChoice,
  discardStaged,
  isNativeMobileShell,
  pickLocalFile,
  pickDownloadTarget,
  promptText,
} from "../../ui/dialogs";
import { pickMultiFileUpload } from "./transferActions";
import { ContextMenu, type ContextMenuState, type MenuItem } from "../../ui/ContextMenu";
import { isImeKeyEvent } from "../../ui/DialogHost";
import { describeError } from "../../ui/errorText";
import { copyText } from "../../ui/clipboard";
import "../../ui/skeleton.css";
import {
  findWritableTerminal,
  openFileTab,
  openFileTabInSplit,
  openLogTab,
  openTerminalTab,
  reconnectDeadHost,
  useUi,
} from "../../app/store";
import { useCoarsePointer } from "../../app/shell";
import { isMac } from "../../app/platform";
import { noteFsRoots } from "../../ipc/fsRootsCache";
import {
  MAX_PREVIEW_BYTES,
  entryIsBrokenLink,
  entryIsDir,
  fileVisual,
  isEditableFile,
  isExtractableArchive,
  isOpenableFile,
  previewKind,
} from "./fileTypes";
import {
  HOME,
  baseName,
  crumbsOf,
  directoryCommandFor,
  type DirectoryCommandFailure,
  type TerminalShell,
  fsErrorResource,
  isRoot,
  joinPath,
  norm,
  fsPathStyle,
  resolveTypedPath,
  parentOf,
} from "./pathUtils";
import { TransferPanel } from "./TransferPanel";
import { useFileOps } from "./useFileOps";
import { useLongPress, useMultiSelect } from "./useMultiSelect";
import { chmodSupport, extractSupported, packDownloadSupported, validateEntryName, windowsReadOnly } from "./fileOps";
import { checkUploadOverwrite } from "./uploadConfirm";
import { askAiAboutFile } from "./fileAiRef";
import { conflictCaseInsensitive, findConflict } from "./transferQueue";
import { pickFollowedTabId, useCwdFollow, type CwdFollowControl } from "./cwdFollow";
import { terminalBufferInFront } from "../terminal/insertCommand";
import { tabAwareness } from "../../app/sessionAwarenessStore";
import { dropFolderUpload, pickFolderUpload } from "./folderUpload";
import { folderDownloadAvailable, startFolderDownload } from "./folderDownload";
import { noteHtml5Drop, useNativeFileDrop } from "./nativeDrop";
import { enqueueDownload, enqueuePackDownload, enqueueUploads } from "./transferStore";
import {
  IconArchive,
  IconArrowUp,
  IconChevronDown,
  IconChevronRight,
  IconClose,
  IconDownload,
  IconDrive,
  IconEdit,
  IconEye,
  IconEyeOff,
  IconFilePlus,
  IconFoldAll,
  IconFolderPlus,
  IconHome,
  IconLocate,
  IconLock,
  IconMore,
  IconRefresh,
  IconShieldCheck,
  IconSparkles,
  IconTerminal,
  IconTrash,
  IconUpload,
  IconXCircle,
} from "../../ui/icons";
import { t, translateMessage } from "../../i18n";
import { ROOTS, abortReads, abortableRead } from "./fsReads";
import { subscribeFsChanged, useFsWatch, type FsWatchStatus } from "./fsWatch";
import { joinClauses, withNote } from "../../ui/listText";
import { formatBytes } from "../../ui/format";

// localeCompare with locale options builds a collator per comparison, which costs hundreds of milliseconds on
// directories with thousands of entries; one shared collator gives the same order.
const entryCollator = new Intl.Collator("en", { numeric: true });
// Listings keep their reference until refetched, so each one is sorted once instead of on every render.
const sortedListings = new WeakMap<FileEntryDto[], FileEntryDto[]>();

function sortEntries(list: FileEntryDto[]): FileEntryDto[] {
  const cached = sortedListings.get(list);
  if (cached) return cached;
  const sorted = [...list].sort((a, b) => {
    const ad = entryIsDir(a) ? 0 : 1;
    const bd = entryIsDir(b) ? 0 : 1;
    if (ad !== bd) return ad - bd;
    return entryCollator.compare(a.name, b.name);
  });
  sortedListings.set(list, sorted);
  return sorted;
}

// A stable combined result keeps the directory map and rows memoized across unrelated re-renders.
function combineListings(list: UseQueryResult<FileEntryDto[]>[]) {
  return list.map((result) => ({ data: result.data, error: result.error, isLoading: result.isLoading }));
}

const LISTING_STALE_MS = 30_000;
// Listings outlive the tree's unmount (another workspace in front) long enough to be shown again without a remote read.
const LISTING_GC_MS = 30 * 60_000;

// The view a tree had when its workspace was left, by session: showing the workspace again restores it instead of starting at home.
// Views live beside the query cache whose listings they show again.
interface TreeView {
  root: string | null;
  expanded: string[];
  selected: string | null;
  showHidden?: boolean;
}
const treeViewsByClient = new WeakMap<QueryClient, Map<string, TreeView>>();

function treeViews(client: QueryClient): Map<string, TreeView> {
  let views = treeViewsByClient.get(client);
  if (!views) {
    views = new Map();
    treeViewsByClient.set(client, views);
  }
  return views;
}

function saveTreeView(client: QueryClient, sessionId: string, view: TreeView) {
  const views = treeViews(client);
  const live = new Set(useUi.getState().sessions.map((session) => session.id));
  for (const id of views.keys()) if (!live.has(id)) views.delete(id);
  views.set(sessionId, view);
}
const TREE_ROW_HEIGHT = 28;
// Rows just outside the viewport that stay mounted; the window is the visible rows plus a few on each side.
const TREE_OVERSCAN = 4;
const ERROR_ROW_HEIGHT = 56;
const TREE_VIRTUALIZE_THRESHOLD = 60;

type TreeRowActions = {
  toggle: (path: string) => void;
  select: (path: string) => void;
  toggleSelect: (path: string) => void;
  rangeSelect: (path: string) => void;
  pressStart: (event: ReactPointerEvent<HTMLElement>, path: string, rootEntry?: boolean) => void;
  pressMove: (event: ReactPointerEvent<HTMLElement>) => void;
  pressEnd: () => void;
  consumeClick: () => boolean;
  selectAll: () => void;
  clearSelection: () => boolean;
  deleteFrom: (path: string) => void;
  enterDir: (path: string) => void;
  openFile: (entry: FileEntryDto) => void;
  openRowMenuAt: (entry: FileEntryDto, listKey: string, x: number, y: number, rootEntry?: boolean) => void;
  openRowMenu: (e: ReactMouseEvent<HTMLDivElement>, entry: FileEntryDto, listKey: string, rootEntry?: boolean) => void;
  download: (path: string) => Promise<void>;
  remove: (path: string) => Promise<void>;
  retryDir: (dir: string) => void;
  reconnect: () => void;
  navigate: (event: ReactKeyboardEvent<HTMLElement>, path: string) => void;
  noteFocus: (path: string) => void;
  goParent: () => void;
  renameFrom: (entry: FileEntryDto, listKey: string) => void;
  refresh: () => void;
};

// Delete everywhere, and Cmd+Backspace on macOS where the keyboard has no forward Delete key.
function isDeleteKey(e: ReactKeyboardEvent<HTMLElement>): boolean {
  return e.key === "Delete" || (e.key === "Backspace" && e.metaKey && isMac());
}

function isParentKey(e: ReactKeyboardEvent<HTMLElement>): boolean {
  if (e.key === "Backspace") return !e.metaKey && !e.ctrlKey && !e.altKey && !e.shiftKey;
  return e.key === "ArrowUp" && e.altKey && !e.metaKey && !e.ctrlKey && !e.shiftKey;
}

type TreeRowProps = {
  entry?: FileEntryDto;
  depth: number;
  error?: { message: string; gone: boolean };
  dir: string;
  rootEntry?: boolean;
  open: boolean;
  isSel: boolean;
  multiMode: boolean;
  coarse: boolean;
  reconnecting: boolean;
  setSize: number;
  posInSet: number;
  // The folder row a file drag would upload into.
  dropTarget: boolean;
  actions: TreeRowActions;
};

// Memoized so a selection or expand change only re-renders the rows whose own props changed.
const TreeRow = memo(function TreeRow({
  entry,
  depth,
  error,
  dir,
  rootEntry,
  open,
  isSel,
  multiMode,
  coarse,
  reconnecting,
  setSize,
  posInSet,
  dropTarget,
  actions,
}: TreeRowProps) {
  if (error) {
    return (
      <div
        className="mx-1 my-0.5 flex items-start gap-1.5 rounded border border-red-500/30 bg-red-950/30 px-2 py-1.5"
        style={{ marginLeft: 2 + depth * 12 }}
      >
        <IconXCircle size={12} className="mt-0.5 shrink-0 text-red-300" />
        <div className="min-w-0 flex-1 text-[11px] leading-relaxed text-red-200">
          <div className="break-words">
            {error.gone
              ? t("The connection is no longer valid. Reconnect to this host to continue browsing")
              : error.message}
          </div>
          <div className="flex gap-2">
            {!error.gone && (
              <button className="nx-link mt-0.5 text-[11px]" onClick={() => actions.retryDir(dir)}>
                {t("Retry")}
              </button>
            )}
            {error.gone && (
              <button
                className="nx-link mt-0.5 text-[11px]"
                disabled={reconnecting}
                onClick={() => actions.reconnect()}
              >
                {reconnecting ? t("Reconnecting…") : t("Reconnect to this host")}
              </button>
            )}
          </div>
        </div>
      </div>
    );
  }
  if (!entry) return null;
  const isDir = entryIsDir(entry);
  const { Icon, tone } = fileVisual(entry.name, entry.kind, entry.targetKind);
  const title =
    entry.kind !== "symlink"
      ? entry.path
      : entryIsBrokenLink(entry)
        ? t("{path} → {target} (link target cannot be resolved; it may be broken)", { path: entry.path, target: entry.symlinkTarget ?? t("Unknown target") })
        : `${entry.path} → ${entry.symlinkTarget}`;
  return (
    <div
      role="treeitem"
      aria-level={depth + 1}
      aria-expanded={isDir ? open : undefined}
      aria-selected={isSel}
      aria-setsize={setSize}
      aria-posinset={posInSet}
      data-row-path={entry.path}
      tabIndex={0}
      data-drop-path={isDir ? entry.path : dir}
      data-drop-target={dropTarget ? "" : undefined}
      className={`nx-row nx-row-oneline nx-row-reserve-actions nx-ftree-row ${isSel ? "is-selected" : ""} ${dropTarget ? "bg-blue-500/10 ring-1 ring-inset ring-blue-500/40" : ""}`}
      style={{ paddingLeft: 2 + depth * 12 }}
      onClick={(e) => {
        if (actions.consumeClick()) return;
        if (!rootEntry && (multiMode || e.ctrlKey || e.metaKey)) {
          actions.toggleSelect(entry.path);
          return;
        }
        if (!rootEntry && e.shiftKey) {
          actions.rangeSelect(entry.path);
          return;
        }
        actions.select(entry.path);
        // The second click of a double-click belongs to the double-click, which enters the folder instead.
        if (isDir && e.detail < 2) actions.toggle(entry.path);
      }}
      onDoubleClick={() => {
        if (multiMode) return;
        if (isDir) actions.enterDir(entry.path);
        else actions.openFile(entry);
      }}
      onPointerDown={(e) => actions.pressStart(e, entry.path, rootEntry)}
      onPointerMove={actions.pressMove}
      onPointerUp={actions.pressEnd}
      onPointerCancel={actions.pressEnd}
      onPointerLeave={actions.pressEnd}
      onKeyDown={(e) => {
        if (e.target !== e.currentTarget) return;
        if (!rootEntry && (e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "a") {
          e.preventDefault();
          e.stopPropagation();
          actions.selectAll();
          return;
        }
        if (e.key === "Escape" && actions.clearSelection()) {
          e.preventDefault();
          e.stopPropagation();
          return;
        }
        if (!rootEntry && isDeleteKey(e)) {
          e.preventDefault();
          e.stopPropagation();
          actions.deleteFrom(entry.path);
          return;
        }
        if (isParentKey(e)) {
          e.preventDefault();
          e.stopPropagation();
          actions.goParent();
          return;
        }
        if (e.key === "F2" && !rootEntry) {
          e.preventDefault();
          e.stopPropagation();
          actions.renameFrom(entry, dir);
          return;
        }
        if (e.key === "F5") {
          e.preventDefault();
          e.stopPropagation();
          actions.refresh();
          return;
        }
        if (e.key === "Enter") {
          e.preventDefault();
          e.stopPropagation();
          if (isDir) actions.enterDir(entry.path);
          else actions.openFile(entry);
          return;
        }
        if (e.key === " ") {
          e.preventDefault();
          e.stopPropagation();
          if (!rootEntry && (multiMode || e.ctrlKey || e.metaKey)) {
            actions.toggleSelect(entry.path);
            return;
          }
          actions.select(entry.path);
          if (isDir) actions.toggle(entry.path);
          return;
        }
        if ((e.key === "F10" && e.shiftKey) || e.key === "ContextMenu") {
          e.preventDefault();
          e.stopPropagation();
          const r = e.currentTarget.getBoundingClientRect();
          actions.openRowMenuAt(entry, dir, r.left, r.bottom, rootEntry);
          return;
        }
        if (e.key === "ArrowRight" && isDir && !open) {
          e.preventDefault();
          e.stopPropagation();
          actions.toggle(entry.path);
          return;
        }
        if (e.key === "ArrowLeft" && isDir && open) {
          e.preventDefault();
          e.stopPropagation();
          actions.toggle(entry.path);
          return;
        }
        actions.navigate(e, entry.path);
      }}
      onFocus={() => actions.noteFocus(entry.path)}
      onContextMenu={(e) => actions.openRowMenu(e, entry, dir, rootEntry)}
      title={title}
      data-broken-link={entryIsBrokenLink(entry) ? "" : undefined}
    >
      {multiMode && !rootEntry && (
        <input
          type="checkbox"
          className="shrink-0"
          checked={isSel}
          tabIndex={-1}
          aria-label={t("Select {name}", { name: entry.name })}
          onChange={() => {}}
        />
      )}
      {isDir ? (
        <button
          className="nx-tree-caret"
          onClick={(e) => {
            e.stopPropagation();
            actions.toggle(entry.path);
          }}
          title={open ? t("Collapse") : t("Expand")}
          aria-label={`${open ? t("Collapse") : t("Expand")} ${entry.name}`}
          aria-expanded={open}
        >
          {open ? <IconChevronDown size={11} /> : <IconChevronRight size={11} />}
        </button>
      ) : (
        <span className="w-[14px] shrink-0" />
      )}
      {rootEntry ? (
        <IconDrive size={13} className={`shrink-0 ${tone}`} />
      ) : (
        <Icon size={13} className={`shrink-0 ${tone}`} />
      )}
      <span
        className={`nx-row-name min-w-0 flex-auto truncate text-[12.5px]${entryIsBrokenLink(entry) ? " italic text-neutral-500" : ""}`}
      >
        {entry.name}
      </span>
      {entryIsBrokenLink(entry) && <span className="nx-sr-only">{t(" (link target cannot be resolved)")}</span>}
      {coarse ? (
        multiMode ? null : <button
          className="nx-icon-btn nx-icon-btn-sm nx-row-more"
          title={t("More actions for {name}", { name: entry.name })}
          aria-label={t("More actions for {name}", { name: entry.name })}
          onClick={(e) => {
            e.stopPropagation();
            const r = e.currentTarget.getBoundingClientRect();
            actions.openRowMenuAt(entry, dir, r.left, r.bottom, rootEntry);
          }}
          onDoubleClick={(e) => e.stopPropagation()}
        >
          ⋯
        </button>
      ) : multiMode ? null : (
        <span className="nx-row-actions">
          {!isDir && (
            <button
              className="nx-icon-btn nx-icon-btn-sm"
              title={t("Download")}
              aria-label={t("Download {name}", { name: entry.name })}
              onClick={(e) => {
                e.stopPropagation();
                void actions.download(entry.path);
              }}
            >
              <IconDownload size={11} />
            </button>
          )}
          {!rootEntry && (
            <button
              className="nx-icon-btn nx-icon-btn-sm is-danger"
              title={t("Delete")}
              aria-label={t("Delete {name}", { name: entry.name })}
              onClick={(e) => {
                e.stopPropagation();
                void actions.remove(entry.path);
              }}
            >
              <IconTrash size={11} />
            </button>
          )}
          <button
            className="nx-icon-btn nx-icon-btn-sm"
            title={t("More actions for {name}", { name: entry.name })}
            aria-label={t("More actions for {name}", { name: entry.name })}
            onClick={(e) => {
              e.stopPropagation();
              const r = e.currentTarget.getBoundingClientRect();
              actions.openRowMenuAt(entry, dir, r.left, r.bottom, rootEntry);
            }}
          >
            ⋯
          </button>
        </span>
      )}
    </div>
  );
});

export interface FileTreeProps {
  sessionId: string;
  // follow hands the terminal-directory follow to an owner instead of the device-wide preference.
  follow?: CwdFollowControl;
  // embedded fills its container instead of sizing itself as the left dock.
  embedded?: boolean;
}

// FsWatchBadge is a dot telling whether changes made on the host show up by themselves (green) or on a
// timer (amber); the hover text names the channel and why.
function FsWatchBadge({ status }: { status: FsWatchStatus }) {
  const live = status.mode === "push";
  const channel = fileChannelLabel(status.channel);
  const mode = live ? t("Syncs file changes in real time") : t("Checks for file changes periodically");
  const summary = [channel, mode].filter(Boolean).join(" · ");
  const title = summary + (status.reason ? `\n${translateMessage(status.reason)}` : "");
  return (
    <span
      className="flex shrink-0 items-center px-1.5 py-1"
      title={title}
      role="img"
      aria-label={summary}
      data-testid="fs-watch-badge"
      data-mode={status.mode}
    >
      <span className={`inline-block h-2 w-2 rounded-full ${live ? "bg-emerald-500" : "bg-amber-500"}`} aria-hidden />
    </span>
  );
}

function fileChannelLabel(channel: string | undefined): string {
  switch (channel) {
    case "helper":
      return t("NexTerm file channel");
    case "sftp":
      return "SFTP";
    case "device":
      return t("Device agent");
    case "local":
      return t("This computer");
    case "winrm":
      return "WinRM";
    default:
      return "";
  }
}

export function FileTree(props: FileTreeProps) {
  return <FileTreeInner {...props} />;
}

function FileTreeInner({ sessionId, follow: followControl, embedded = false }: FileTreeProps) {
  const qc = useQueryClient();
  const pushToast = useUi((s) => s.pushToast);
  const leftOpen = useUi((s) => s.leftOpen);
  const leftWidth = useUi((s) => s.leftWidth);
  const sessionKind = useUi((s) => s.sessions.find((x) => x.id === sessionId)?.kind);
  const sessionStatus = useUi((s) => s.sessions.find((x) => x.id === sessionId)?.status);
  const [initialView] = useState(() => treeViews(qc).get(sessionId));
  const [showHidden, setShowHidden] = useState(initialView?.showHidden ?? false);
  const [rootChoice, setRoot] = useState<string | null>(initialView?.root ?? null);
  const [expanded, setExpanded] = useState<string[]>(initialView?.expanded ?? []);
  const multi = useMultiSelect(initialView?.selected ?? null);
  const { sel, multiMode, setSelected } = multi;
  const selected = sel.primary;
  const batchBusy = useRef(false);
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState("");
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const crumbRef = useRef<HTMLDivElement>(null);
  const fileOps = useFileOps(sessionId);
  const coarse = useCoarsePointer();
  const rootsQuery = useQuery({
    queryKey: ["fsRoots", sessionId],
    queryFn: async () => {
      const roots = await abortableRead(sessionId, ROOTS, (signal) => fsApi.roots(sessionId, signal));
      noteFsRoots(sessionId, roots);
      return roots;
    },
    staleTime: LISTING_STALE_MS,
    gcTime: LISTING_GC_MS,
    refetchOnMount: initialView === undefined,
    // A restored workspace may name a session before session_list or session_connect has established it.
    enabled: typeof fsApi.roots === "function" && sessionStatus === "connected",
    refetchOnWindowFocus: false,
    retry: false,
  });
  const rootsData = rootsQuery.data;
  const pathStyle = fsPathStyle(rootsData?.pathStyle);
  const capabilities = rootsData?.capabilities ?? null;
  const packHidden =
    (sessionKind !== undefined || capabilities !== null) && !packDownloadSupported(sessionKind ?? "", capabilities);
  const canExtract = extractSupported(capabilities);
  const chmodMode = chmodSupport(capabilities);
  const windowsComputer = rootsData?.supported === true && pathStyle === "windows";
  const environmentSettled =
    typeof fsApi.roots !== "function" || rootsQuery.isSuccess || rootsQuery.isError;
  const rootsSessionGone = fsErrorResource(rootsQuery.error) === "session";
  // The roots are only read while connected, so without them a session that is down would load forever.
  const offline =
    !environmentSettled && !rootsQuery.data && (sessionStatus === "disconnected" || sessionStatus === "failed");
  const root = rootChoice ?? (windowsComputer ? null : sessionKind === "winrm" ? "/" : HOME);
  const computer = root === null && windowsComputer;
  const homeTarget = rootsData?.homePath ?? HOME;
  const homeSupported = sessionKind !== "winrm" || rootsData?.homePath != null;
  const follow = useCwdFollow(
    sessionId,
    root ?? "\u0000",
    followControl ? null : `tree:${sessionId}`,
    (next) => {
      setExpanded([]);
      setSelected(null);
      setRoot(next);
    },
    followControl,
  );

  useEffect(() => {
    const el = crumbRef.current;
    if (el) el.scrollLeft = el.scrollWidth;
  }, [root, editing]);

  useEffect(() => {
    if (sessionKind !== "winrm" || root !== HOME || windowsComputer) return;
    setExpanded([]);
    setSelected(null);
    setRoot("/");
  }, [sessionKind, root, windowsComputer, setSelected]);

  const beginEdit = () => {
    setDraft(root ?? "");
    setEditing(true);
  };

  const commitEdit = () => {
    const resolved = resolveTypedPath(draft, root, pathStyle, rootsData?.homePath ?? null);
    setEditing(false);
    if (!resolved) return;
    if (!resolved.ok) {
      pushToast(
        "error",
        resolved.reason === "driveRelative"
          ? t("A relative path on a Windows drive cannot be jumped to directly; an absolute path is required (such as D:/Projects)")
          : t("Relative paths cannot be entered under \"This PC\"; enter an absolute path (such as D:/Projects)"),
      );
      return;
    }
    const next = resolved.path;
    if (next === root) return;
    follow.noteUserNavigation();
    setExpanded([]);
    setSelected(null);
    setRoot(next);
  };

  const dirs = useMemo(() => {
    if (!environmentSettled || rootsSessionGone) return [];
    if (computer) return expanded;
    if (!root) return [];
    return [root, ...expanded.filter((d) => d !== root)];
  }, [computer, environmentSettled, expanded, root, rootsSessionGone]);

  useEffect(() => {
    saveTreeView(qc, sessionId, { root: rootChoice, expanded, selected, showHidden });
  }, [qc, sessionId, rootChoice, expanded, selected, showHidden]);

  // Directories the restored view shows keep their cached listing when the tree mounts again; a directory the user navigates
  // to, or collapses and expands again, reads as usual. Declared before useQueries so the set is current when its observers subscribe.
  const restoredDirs = useRef<Set<string> | null>(initialView ? null : new Set());
  useEffect(() => {
    if (!environmentSettled) return;
    if (restoredDirs.current === null) {
      restoredDirs.current = new Set(dirs);
      return;
    }
    for (const dir of restoredDirs.current) if (!dirs.includes(dir)) restoredDirs.current.delete(dir);
  }, [dirs, environmentSettled]);

  const results = useQueries({
    queries: dirs.map((dir) => ({
      queryKey: ["fs", sessionId, dir],
      queryFn: () => abortableRead(sessionId, dir, (signal) => fsApi.list(sessionId, dir, signal)),
      // Remounting the panel reuses a fresh listing; invalidateQueries ignores staleTime, so refresh and file operations still refetch.
      staleTime: LISTING_STALE_MS,
      gcTime: LISTING_GC_MS,
      refetchOnMount: () => restoredDirs.current !== null && !restoredDirs.current.has(dir),
      refetchOnWindowFocus: false,
      retry: false,
    })),
    combine: combineListings,
  });

  // Directories the tree shows are followed while the panel is open; a change refetches that listing.
  const watchStatus = useFsWatch(sessionId, dirs, embedded || leftOpen);
  const changedTimers = useRef(new Map<string, number>());
  useEffect(() => {
    const timers = changedTimers.current;
    const off = subscribeFsChanged((event) => {
      if (event.sessionId !== sessionId || timers.has(event.dir)) return;
      timers.set(
        event.dir,
        window.setTimeout(() => {
          timers.delete(event.dir);
          void qc.invalidateQueries({ queryKey: ["fs", sessionId, event.dir], exact: true });
        }, 150),
      );
    });
    return () => {
      off();
      timers.forEach((timer) => window.clearTimeout(timer));
      timers.clear();
    };
  }, [qc, sessionId]);

  const dirMap = useMemo(() => {
    const map = new Map<string, FileEntryDto[]>();
    dirs.forEach((dir, i) => {
      const data = results[i]?.data;
      if (data) map.set(dir, sortEntries(data));
    });
    return map;
  }, [dirs, results]);

  // Hidden entries leave the rows only; conflict checks and lookups keep the complete listing.
  const visibleDirMap = useMemo(() => {
    if (showHidden) return dirMap;
    const map = new Map<string, FileEntryDto[]>();
    for (const [dir, list] of dirMap) map.set(dir, list.some((e) => e.hidden) ? list.filter((e) => !e.hidden) : list);
    return map;
  }, [dirMap, showHidden]);

  const dirErrors = useMemo(() => {
    const map = new Map<string, { message: string; gone: boolean }>();
    dirs.forEach((dir, i) => {
      const err = results[i]?.error;
      if (err) {
        const resource = fsErrorResource(err);
        map.set(dir, {
          message: describeError(err),
          gone: resource === "session",
        });
      }
    });
    return map;
  }, [dirs, results]);

  const refusedSession =
    rootsSessionGone || results.some((result) => fsErrorResource(result.error) === "session");
  const sessionGone = refusedSession || offline;
  const goneHint = t("The connection is no longer valid. Reconnect to this host");
  const [reconnecting, setReconnecting] = useState(false);

  const reconnectHost = useCallback(async () => {
    const ws = useUi.getState().workspaces.find((w) => w.sessionId === sessionId);
    if (!ws) {
      pushToast("error", t("Could not find host information for this workspace. Connect manually from the asset tree on the left"));
      return;
    }
    setReconnecting(true);
    try {
      const s = await reconnectDeadHost(ws);
      if (!s) {
        pushToast("info", t("Reconnect canceled"));
        return;
      }
      const list = useUi.getState().sessions;
      useUi.getState().setSessions([
        ...list.filter((x) => x.id !== sessionId && x.id !== s.id),
        s,
      ]);
      useUi.getState().updateWorkspaceSession(ws.id, s.id);
      pushToast("info", t("Reconnected; reloading the file list"));
    } catch (e) {
      pushToast("error", t("Reconnect failed: {value}", { value: describeError(e) }));
    } finally {
      setReconnecting(false);
    }
  }, [sessionId, pushToast]);

  const autoReconnectRef = useRef<string | null>(null);
  useEffect(() => {
    // A session known to be down waits for the user or the app's own reconnect; only a refused read reconnects by itself.
    if (!refusedSession) {
      autoReconnectRef.current = null;
      return;
    }
    if (autoReconnectRef.current === sessionId) return;
    autoReconnectRef.current = sessionId;
    void reconnectHost();
  }, [refusedSession, sessionId, reconnectHost]);

  const rows = useMemo(() => {
    const out: {
      entry?: FileEntryDto;
      depth: number;
      error?: { message: string; gone: boolean };
      dir: string;
      rootEntry?: boolean;
      setSize: number;
      posInSet: number;
    }[] = [];
    const open = new Set(expanded);
    const walk = (dir: string, depth: number) => {
      const list = visibleDirMap.get(dir) ?? [];
      list.forEach((entry, i) => {
        out.push({ entry, depth, dir, setSize: list.length, posInSet: i + 1 });
        if (entryIsDir(entry) && open.has(entry.path)) {
          walk(entry.path, depth + 1);
        }
      });
      const err = dirErrors.get(dir);
      if (err) out.push({ depth, error: err, dir, setSize: 1, posInSet: 1 });
    };
    if (computer) {
      const realRoots = rootsData?.roots ?? [];
      realRoots.forEach((realRoot, i) => {
        const entry: FileEntryDto = {
          name: realRoot.label || realRoot.path,
          path: realRoot.path,
          kind: "dir",
          size: 0,
          mode: "",
          owner: null,
          group: null,
          mtime: 0,
          symlinkTarget: null,
        };
        out.push({ entry, depth: 0, dir: realRoot.path, rootEntry: true, setSize: realRoots.length, posInSet: i + 1 });
        if (open.has(realRoot.path)) walk(realRoot.path, 1);
      });
    } else if (root) {
      walk(root, 0);
    }
    return out;
  }, [computer, visibleDirMap, root, expanded, dirErrors, rootsData]);

  // Selected rows that left the visible listing (deleted elsewhere, collapsed, refreshed away) are forgotten once listings settle.
  const listingsSettled =
    environmentSettled && dirErrors.size === 0 && !results.some((result) => result.isLoading);
  const { prune } = multi;
  useEffect(() => {
    if (!listingsSettled || computer) return;
    const live = new Set<string>();
    for (const list of visibleDirMap.values()) for (const entry of list) live.add(entry.path);
    prune(live);
  }, [listingsSettled, computer, visibleDirMap, prune]);

  // Visible entries in row order: the order Shift ranges and Select all follow.
  const orderedPaths = useMemo(
    () => rows.flatMap((r) => (r.entry && !r.rootEntry ? [r.entry.path] : [])),
    [rows],
  );
  const pickedEntries = useMemo(
    () => rows.flatMap((r) => (r.entry && !r.rootEntry && sel.paths.has(r.entry.path) ? [r.entry] : [])),
    [rows, sel.paths],
  );
  const pickedHasDir = pickedEntries.some((e) => entryIsDir(e));

  const retryDir = (dir: string) => {
    void qc.invalidateQueries({ queryKey: ["fs", sessionId, dir] });
  };

  const findEntry = (path: string): FileEntryDto | undefined => {
    for (const list of dirMap.values()) {
      const hit = list.find((e) => e.path === path);
      if (hit) return hit;
    }
    return undefined;
  };

  const selectedEntry = selected ? findEntry(selected) : undefined;

  const navigateRoot = (next: string | null) => {
    follow.noteUserNavigation();
    setSelected(null);
    if (next === null) {
      setExpanded([]);
      setRoot(null);
      return;
    }
    const normalized = norm(next, pathStyle);
    const prefix = normalized.endsWith("/") ? normalized : `${normalized}/`;
    setExpanded((prev) =>
      prev.filter((path) => {
        const candidate = norm(path, pathStyle);
        return candidate === normalized || candidate.startsWith(prefix);
      }),
    );
    setRoot(next);
  };

  const refresh = () => {
    // Invalidating joins a first read that is still running, which may be one the host never answers.
    const cancelled = [["fsRoots", sessionId], ...dirs.map((dir) => ["fs", sessionId, dir])].map((queryKey) =>
      qc.cancelQueries({ queryKey, exact: true }),
    );
    abortReads(sessionId, [ROOTS, ...dirs]);
    void Promise.all(cancelled).then(() => {
      void qc.invalidateQueries({ queryKey: ["fsRoots", sessionId] });
      void qc.invalidateQueries({ queryKey: ["fs", sessionId] });
    });
  };

  const toggle = (path: string) =>
    setExpanded((prev) =>
      prev.includes(path) ? prev.filter((p) => p !== path) : [...prev, path],
    );

  const openFile = (entry: FileEntryDto) => {
    if (entryIsBrokenLink(entry)) {
      pushToast("error", t("The link target does not exist or cannot be accessed: {path}", { path: entry.path }));
      return;
    }
    if (!isOpenableFile(entry.name)) {
      pushToast("info", t("“{name}” cannot be opened in the app; you can download it and open it locally", { name: entry.name }), {
        label: t("Download"),
        onSelect: () => void download(entry.path),
      });
      return;
    }
    if (previewKind(entry.name) && entry.size > MAX_PREVIEW_BYTES) {
      pushToast(
        "info",
        t("“{name}” is {size}, above the {limit} preview limit; you can download it and open it locally", {
          name: entry.name,
          size: formatBytes(entry.size),
          limit: formatBytes(MAX_PREVIEW_BYTES),
        }),
        { label: t("Download"), onSelect: () => void download(entry.path) },
      );
      return;
    }
    openFileTab(sessionId, entry.path);
  };

  const targetDir = (): string => {
    if (selectedEntry) {
      if (entryIsDir(selectedEntry)) return selectedEntry.path;
      return parentOf(selectedEntry.path) ?? root ?? "";
    }
    return root ?? "";
  };

  // A drop on a folder row goes into that folder, on a file row next to the file, and anywhere else into the folder
  // the tree shows; the selection does not redirect it.
  const dropDirAt = (target: EventTarget | null): string =>
    (target instanceof Element ? target.closest<HTMLElement>("[data-drop-path]")?.dataset.dropPath : undefined) ?? root ?? "";
  const [dropDir, setDropDir] = useState<string | null>(null);
  const announceDrop = (dir: string) => {
    setDropDir(null);
    if (dir) pushToast("info", t("Upload to {dir}", { dir }));
  };

  const treeDropRef = useRef<HTMLDivElement>(null);
  useNativeFileDrop(sessionId, {
    surface: treeDropRef,
    fallbackDir: () => root ?? "",
    knownSiblings: (dir) => dirMap.get(dir),
    onSettled: () => refresh(),
    onDrop: announceDrop,
  });

  const existingNameMessage = (name: string) =>
    t("Cannot create: \"{name}\" already exists and its content was left unchanged. Choose a different name.", { name });

  // rejectExistingName refuses a name the loaded listing already holds, using the session's case rules.
  const rejectExistingName = (dir: string, name: string): boolean => {
    const conflict = findConflict(name, dirMap.get(dir) ?? [], conflictCaseInsensitive(sessionKind ?? ""));
    if (!conflict) return false;
    pushToast("error", existingNameMessage(conflict.name));
    return true;
  };

  const newFileIn = async (dir: string) => {
    const name = await promptText(t("New file name"), "");
    if (name === null) return;
    const problem = validateEntryName(name, pathStyle);
    if (problem) {
      pushToast("error", t("Cannot create: {problem}", { problem }));
      return;
    }
    if (rejectExistingName(dir, name)) return;
    const path = joinPath(dir, name);
    try {
      // fs_create refuses an existing path atomically, so a name the listing has not shown yet is never truncated.
      await fsApi.create(sessionId, path);
      refresh();
      pushToast("success", t("Created {path}", { path }));
    } catch (e) {
      if ((e as { code?: unknown } | null)?.code === "conflict") {
        refresh();
        pushToast("error", existingNameMessage(name));
        return;
      }
      pushToast("error", t("Failed to create: {value}", { value: describeError(e) }));
    }
  };

  const newDirIn = async (dir: string) => {
    const name = await promptText(t("New folder name"), "");
    if (name === null) return;
    const problem = validateEntryName(name, pathStyle);
    if (problem) {
      pushToast("error", t("Cannot create: {problem}", { problem }));
      return;
    }
    if (rejectExistingName(dir, name)) return;
    const path = joinPath(dir, name);
    try {
      await fsApi.mkdir(sessionId, path);
      refresh();
      if (dir !== root && !expanded.includes(dir)) toggle(dir);
      pushToast("success", t("Created {path}", { path }));
    } catch (e) {
      pushToast("error", t("Failed to create: {value}", { value: describeError(e) }));
    }
  };

  const uploadTo = async (dir: string) => {
    if (isNativeMobileShell()) {
      await pickMultiFileUpload({ sessionId, dir, knownSiblings: dirMap.get(dir) });
      return;
    }
    const file = await pickLocalFile();
    if (!file) return;
    const remote = joinPath(dir, baseName(file));
    let handed = false;
    try {
      const check = await checkUploadOverwrite(sessionId, dir, remote);
      if (check === "cancelled") {
        pushToast("info", t("Upload canceled; {remote} left unchanged", { remote }));
        return;
      }
      pushToast("info", t("Starting upload…"));
      handed = true;
      enqueueUploads(sessionId, [{ localPath: file, remotePath: remote }], dir);
    } catch (e) {
      pushToast("error", t("Upload failed: {value}", { value: describeError(e) }));
    } finally {
      if (!handed) await discardStaged(file);
    }
  };

  const uploadFolderTo = async (dir: string) => {
    await pickFolderUpload({
      sessionId,
      dir,
      knownSiblings: dirMap.get(dir),
      onSettled: refresh,
    });
  };

  // The native mobile shells have no save dialog; surface that instead of failing silently.
  const pickTarget = async (name: string): Promise<string | null> => {
    try {
      return await pickDownloadTarget(name);
    } catch (e) {
      pushToast("error", t("Cannot choose a save location: {value}", { value: describeError(e) }));
      return null;
    }
  };

  const download = async (path: string) => {
    const target = await pickTarget(baseName(path));
    if (!target) return;
    pushToast("info", t("Starting download…"));
    enqueueDownload(sessionId, { remotePath: path, localPath: target });
  };

  const dropUpload = (event: ReactDragEvent<HTMLDivElement>) => {
    if (!event.dataTransfer.types.includes("Files")) return;
    event.preventDefault();
    noteHtml5Drop();
    const dir = dropDirAt(event.target);
    if (!dir) {
      setDropDir(null);
      pushToast("info", t("Choose an actual directory before uploading"));
      return;
    }
    announceDrop(dir);
    void dropFolderUpload({
      sessionId,
      dir,
      dataTransfer: event.dataTransfer,
      knownSiblings: dirMap.get(dir),
      onSettled: refresh,
    });
  };

  const remove = async (path: string) => {
    const entry = findEntry(path);
    // Only a real directory is deleted recursively; a link, even one to a directory, is removed by itself.
    const isDir = entry?.kind === "dir";
    const tip = isDir
      ? t("\n\nThe directory will be deleted recursively and cannot be recovered.")
      : entry?.kind === "symlink"
        ? t("\n\nOnly the link itself is deleted; its target is not affected.")
        : "";
    if (!(await ask(t("Delete {path}? {tip}", { path, tip }), { kind: "warning" }))) return;
    try {
      await fsApi.delete(sessionId, path, isDir);
      multi.drop([path]);
      setExpanded((prev) => prev.filter((p) => p !== path));
      refresh();
      pushToast("success", t("Deleted"));
    } catch (e) {
      pushToast("error", t("Delete failed: {value}", { value: describeError(e) }));
    }
  };

  const batchDownload = async (files: FileEntryDto[]) => {
    // The desktop picks one local folder for the whole selection instead of asking once per file.
    if (folderDownloadAvailable()) {
      void startFolderDownload(sessionId, files);
      return;
    }
    if (batchBusy.current || files.some((f) => entryIsDir(f))) return;
    batchBusy.current = true;
    try {
      let queued = 0;
      for (const file of files) {
        const target = await pickTarget(baseName(file.path));
        if (!target) continue;
        enqueueDownload(sessionId, { remotePath: file.path, localPath: target });
        queued += 1;
      }
      const skipped = files.length - queued;
      if (queued === 0) pushToast("info", t("No download tasks were added"));
      else
        pushToast(
          "success",
          skipped > 0 ? t("Queued {queued} download tasks, {skipped} canceled", { queued, skipped }) : t("Queued {queued} download tasks", { queued }),
        );
    } finally {
      batchBusy.current = false;
    }
  };

  const batchDelete = async (items: FileEntryDto[]) => {
    if (batchBusy.current || items.length === 0) return;
    const hasDir = items.some((x) => x.kind === "dir");
    const hasLink = items.some((x) => x.kind === "symlink");
    const tip =
      (hasDir ? t("\n\nIt contains directories, which will be deleted recursively and cannot be recovered.") : "") +
      (hasLink ? t("\n\nLinks among them are removed by themselves; their targets are not affected.") : "");
    if (!(await ask(t("Delete the {length} selected items? {tip}", { length: items.length, tip }), { kind: "warning" }))) return;
    batchBusy.current = true;
    const deleted: string[] = [];
    const failed: string[] = [];
    try {
      for (const item of items) {
        try {
          await fsApi.delete(sessionId, item.path, item.kind === "dir");
          deleted.push(item.path);
        } catch (e) {
          failed.push(withNote(item.name, describeError(e)));
        }
      }
      multi.drop(deleted);
      setExpanded((prev) => prev.filter((p) => !deleted.includes(p)));
      refresh();
      if (failed.length === 0) pushToast("success", t("Deleted {length} items", { length: deleted.length }));
      else pushToast("error", t("Deleted {length} items, {length2} failed: {join}", { length: deleted.length, length2: failed.length, join: joinClauses(failed) }));
    } finally {
      batchBusy.current = false;
    }
  };

  const enterDir = (path: string) => {
    if (path === root) return;
    follow.noteUserNavigation();
    setExpanded([]);
    setSelected(null);
    setRoot(path);
  };

  const packDownload = async (dir: string) => {
    const target = await pickTarget(`${baseName(dir)}.tar.gz`);
    if (!target) return;
    pushToast("info", t("Packaging on the host; the download starts when it finishes…"));
    enqueuePackDownload(sessionId, { remotePath: dir, localPath: target });
  };

  const extractHere = async (archive: string) => {
    pushToast("info", t("Extracting…"));
    try {
      const target = await fsApi.extract(sessionId, archive);
      const parent = parentOf(target) ?? root ?? HOME;
      if (parent !== root) {
        setExpanded((prev) => (prev.includes(parent) ? prev : [...prev, parent]));
      }
      void qc.invalidateQueries({ queryKey: ["fs", sessionId, parent] });
      void qc.invalidateQueries({ queryKey: ["fs", sessionId, target] });
      pushToast("success", t("Extracted to {target}", { target }));
    } catch (e) {
      pushToast("error", t("Extraction failed: {value}", { value: describeError(e) }));
    }
  };

  const notifyDirectoryFailure = (dir: string, failure: DirectoryCommandFailure | null) => {
    const reason =
      failure === "control"
        ? t("The directory contains control characters")
        : failure === "unquotable"
          ? t("The directory contains characters cmd cannot quote safely (\" or %)")
          : failure === "unc"
            ? t("cmd cannot make a network path its current directory")
            : t("Cannot confirm the current terminal shell");
    void copyText(dir)
      .then(() => {
        pushToast(
          failure === "control" ? "error" : "info",
          t("{reason}; command not sent; the path was copied, switch manually", { reason }),
        );
      })
      .catch((e) => {
        pushToast(
          "error",
          t("{reason}; command not sent; failed to copy the path: {value}. Path: {dir}", { reason, value: describeError(e), dir }),
        );
      });
  };

  const openTerminalAt = (dir: string) => {
    const session = useUi.getState().sessions.find((s) => s.id === sessionId);
    if (!session) {
      pushToast("error", t("The current session is disconnected, so the terminal cannot be opened"));
      return;
    }
    if (sessionKind !== "winrm") {
      void openTerminalTab(session, undefined, undefined, { directory: dir });
      return;
    }
    const { command, failure } = directoryCommandFor(dir, "powershell");
    if (!command) {
      notifyDirectoryFailure(dir, failure);
      return;
    }
    const previous = new Set(
      useUi
        .getState()
        .workspaces.flatMap((workspace) => workspace.panes)
        .flatMap((pane) => pane.tabs)
        .filter((tab) => tab.kind === "terminal" && tab.sessionId === sessionId)
        .map((tab) => tab.id),
    );
    void openTerminalTab(session)
      .then(() => {
        const created = useUi
          .getState()
          .workspaces.flatMap((workspace) => workspace.panes)
          .flatMap((pane) => pane.tabs)
          .find(
            (tab) =>
              tab.kind === "terminal" && tab.sessionId === sessionId && !previous.has(tab.id),
          );
        if (!created) {
          pushToast("error", t("Failed to create a new terminal, so the directory cannot be changed"));
          return;
        }
        let finished = false;
        let unsubscribe = () => {};
        const execute = () => {
          if (finished) return;
          const tab = useUi
            .getState()
            .workspaces.flatMap((workspace) => workspace.panes)
            .flatMap((pane) => pane.tabs)
            .find((candidate) => candidate.id === created.id);
          if (!tab?.tabId) return;
          finished = true;
          window.clearTimeout(timeout);
          unsubscribe();
          void sessionApi
            .lineExec(tab.tabId, command)
            .catch((e) => pushToast("error", t("Failed to change directory: {value}", { value: describeError(e) })));
        };
        const timeout = window.setTimeout(() => {
          if (finished) return;
          finished = true;
          unsubscribe();
          pushToast("error", t("The new terminal is not ready yet, so the directory cannot be changed"));
        }, 10000);
        unsubscribe = useUi.subscribe(execute);
        execute();
      })
      .catch((e) => pushToast("error", t("Failed to open terminal: {value}", { value: describeError(e) })));
  };

  // An SSH terminal opened before the file browser probed its host does not know its shell yet; the backend may know
  // it by now, so ask once before giving up.
  const currentShell = async (target: { tabId: string; shell: TerminalShell }): Promise<TerminalShell> => {
    if (target.shell !== "unknown" || sessionKind !== "ssh") return target.shell;
    let shell: TerminalShell = "unknown";
    try {
      shell = (await terminalApi.listLive()).find((tab) => tab.tabId === target.tabId)?.shell ?? "unknown";
    } catch {
      // Without the listing the shell stays unknown and the path is copied instead.
    }
    if (shell !== "unknown") {
      const storeTab = useUi
        .getState()
        .workspaces.flatMap((workspace) => workspace.panes)
        .flatMap((pane) => pane.tabs)
        .find((tab) => tab.tabId === target.tabId);
      if (storeTab) useUi.getState().updateTab(storeTab.id, { shell });
    }
    return shell;
  };

  // The terminal the file view follows (the focused pane's terminal first) when it can still take input, otherwise the
  // first live terminal of the session in focus order.
  const currentTerminal = () => {
    const st = useUi.getState();
    const followed = pickFollowedTabId(st.workspaces, sessionId);
    if (followed) {
      const tab = st.workspaces
        .filter((workspace) => workspace.sessionId === sessionId)
        .flatMap((workspace) => workspace.panes)
        .flatMap((pane) => pane.tabs)
        .find((candidate) => candidate.kind === "terminal" && candidate.tabId === followed);
      if (tab && !tab.dead && !tab.exited) return { id: tab.id, tabId: followed, shell: tab.shell ?? "unknown" };
    }
    return findWritableTerminal(sessionId);
  };

  const showTerminal = (storeTabId: string) => {
    useUi.getState().setActiveTab(storeTabId);
    // Focusing the terminal on a touch device would raise the on-screen keyboard.
    if (coarse) return;
    window.setTimeout(() => {
      for (const workspace of useUi.getState().workspaces) {
        const pane = workspace.panes.find((candidate) => candidate.tabs.some((tab) => tab.id === storeTabId));
        if (!pane) continue;
        document
          .getElementById(`nx-tab-panel-${workspace.id}-${pane.id}-${storeTabId}`)
          ?.querySelector<HTMLElement>(".xterm-helper-textarea")
          ?.focus();
        return;
      }
    }, 0);
  };

  const cdTerminalTo = async (dir: string) => {
    const target = currentTerminal();
    if (!target) {
      pushToast("info", t("The current workspace had no available terminal, so a new one was created"));
      openTerminalAt(dir);
      return;
    }
    // Text typed into a full-screen program or a running command would be read as its input, not as a shell command.
    const openNew = { label: t("Open in new terminal"), onSelect: () => openTerminalAt(dir) };
    if (terminalBufferInFront(target.tabId) === "alternate") {
      showTerminal(target.id);
      pushToast("info", t("A full-screen program is running in the terminal, so the directory was not changed; exit it and try again"), openNew);
      return;
    }
    const awareness = tabAwareness(target.tabId);
    if (awareness?.state === "running" && awareness.reason === "command_start") {
      showTerminal(target.id);
      pushToast("info", t("A command is running in the terminal, so the directory was not changed; wait for it to finish and try again"), openNew);
      return;
    }
    // The busy check above relies on shell integration. A remote terminal whose state is unknown may be running a
    // program such as tail -f that would read the command as input, so the user decides.
    if (sessionKind !== "local" && (!awareness || awareness.state === "unknown")) {
      showTerminal(target.id);
      const choice = await askChoice(t("Cannot confirm the terminal is idle: a running program (such as tail -f) would receive the change-directory command as input."), {
        title: t("Open in the current terminal"),
        level: "warning",
        choices: [
          { key: "current", label: t("Open in the current terminal") },
          { key: "new", label: t("Open in new terminal"), primary: true },
        ],
      });
      if (choice === "new") openTerminalAt(dir);
      if (choice !== "current") return;
    }
    const { command, failure } = directoryCommandFor(
      dir,
      sessionKind === "winrm" ? "powershell" : await currentShell(target),
    );
    if (!command) {
      notifyDirectoryFailure(dir, failure);
      return;
    }
    showTerminal(target.id);
    if (sessionKind === "winrm") {
      void sessionApi
        .lineExec(target.tabId, command)
        .catch((e) => pushToast("error", t("Failed to change directory: {value}", { value: describeError(e) })));
      return;
    }
    void terminalApi
      .write(target.tabId, new TextEncoder().encode(`${command}\n`))
      .catch((e) => pushToast("error", t("Failed to change directory: {value}", { value: describeError(e) })));
  };

  const remapAfterRename = (from: string, to: string) => {
    const fromN = norm(from, pathStyle);
    const toN = norm(to, pathStyle);
    // A backslash in a path written with Windows separators is kept in that style; on POSIX it is part of a name.
    const windowsWritten = (p: string) =>
      p.includes("\\") && norm(p, pathStyle) !== p;
    const styled = (target: string, styleOf: string) =>
      windowsWritten(styleOf) ? target.replace(/\//g, "\\") : target;
    const remap = (p: string) => {
      const pn = norm(p, pathStyle);
      if (pn === fromN) return styled(toN, p);
      if (pn.startsWith(`${fromN}/`)) return styled(`${toN}${pn.slice(fromN.length)}`, p);
      return p;
    };
    multi.remap(remap);
    setExpanded((prev) => prev.map(remap));
    const rootN = root ? norm(root, pathStyle) : null;
    if (root && rootN !== null && (rootN === fromN || rootN.startsWith(`${fromN}/`))) {
      setRoot(remap(root));
    }
  };

  const siblingsOf = (dir: string): FileEntryDto[] => dirMap.get(dir) ?? [];

  const renameFrom = (entry: FileEntryDto, listKey: string) => {
    if (fileOps.busy !== null) return;
    void fileOps.renameEntry(entry, siblingsOf(listKey), listKey, remapAfterRename);
  };

  const goParent = () => {
    if (root === null) return;
    const up = parentOf(root);
    if (!up && !(windowsComputer && isRoot(root))) return;
    // Keep keyboard focus on the directory just left once the parent listing shows it.
    pendingFocusRef.current = { path: root, at: Date.now() };
    navigateRoot(up);
  };

  const openBatchMenuAt = (x: number, y: number, items: FileEntryDto[]) => {
    const hasDir = items.some((item) => entryIsDir(item));
    setMenu({
      x,
      y,
      title: t("{length} selected", { length: items.length }),
      items: [
        { kind: "group", label: t("{length} selected", { length: items.length }) },
        folderDownloadAvailable()
          ? {
              kind: "item" as const,
              label: t("Download to folder…"),
              icon: <IconDownload size={13} />,
              hint: t("Keeps the folder structure"),
              disabled: sessionGone,
              onSelect: () => void startFolderDownload(sessionId, items),
            }
          : {
              kind: "item" as const,
              label: t("Download {length} files", { length: items.length }),
              icon: <IconDownload size={13} />,
              hint: hasDir ? t("Download directories as a package separately") : undefined,
              disabled: hasDir || sessionGone,
              onSelect: () => void batchDownload(items),
            },
        { kind: "separator" },
        { kind: "group", label: t("Dangerous operations") },
        {
          kind: "item",
          label: t("Delete {length} items...", { length: items.length }),
          icon: <IconTrash size={13} />,
          danger: true,
          disabled: sessionGone,
          onSelect: () => void batchDelete(items),
        },
        { kind: "separator" },
        { kind: "item", label: t("Deselect"), onSelect: multi.clear },
      ],
    });
  };

  const openRowMenuAt = (
    entry: FileEntryDto,
    listKey: string,
    x: number,
    y: number,
    rootEntry = false,
  ) => {
    if (!rootEntry && pickedEntries.length > 1 && sel.paths.has(entry.path)) {
      openBatchMenuAt(x, y, pickedEntries);
      return;
    }
    setSelected(entry.path);
    if (rootEntry) {
      setMenu({
        x,
        y,
        title: entry.path,
        items: [
          { kind: "group", label: t("Disk") },
          { kind: "item", label: t("Open this disk"), onSelect: () => enterDir(entry.path) },
        ],
      });
      return;
    }
    const isDir = entryIsDir(entry);
    const dir = isDir ? entry.path : (parentOf(entry.path) ?? root ?? HOME);
    const readOnly = chmodMode === "readonly" ? windowsReadOnly(entry.mode) === true : false;
    const items: MenuItem[] = [
      { kind: "group", label: t("Terminal") },
      {
        kind: "item",
        label: t("Open in the current terminal"),
        icon: <IconTerminal size={13} />,
        hint: t("Existing terminal"),
        onSelect: () => void cdTerminalTo(dir),
      },
      {
        kind: "item",
        label: t("Open in new terminal"),
        icon: <IconTerminal size={13} />,
        hint: t("New tab"),
        onSelect: () => openTerminalAt(dir),
      },
      { kind: "separator" },
      { kind: "group", label: isDir ? t("Directory") : t("Files") },
    ];
    if (isDir) {
      if (folderDownloadAvailable()) {
        items.push({
          kind: "item",
          label: t("Download to folder…"),
          icon: <IconDownload size={13} />,
          hint: t("Keeps the folder structure"),
          onSelect: () => void startFolderDownload(sessionId, [entry]),
        });
      }
      // Packing a link would archive the link, not the directory it points at.
      if (!packHidden && entry.kind === "dir") {
        items.push({
          kind: "item",
          label: t("Download current directory as archive"),
          icon: <IconArchive size={13} />,
          hint: "tar.gz",
          onSelect: () => void packDownload(entry.path),
        });
      }
    } else {
      items.push({
        kind: "item",
        label: previewKind(entry.name) ? t("Open below") : t("Edit below"),
        icon: <IconEdit size={13} />,
        disabled: !isOpenableFile(entry.name),
        onSelect: () => openFileTabInSplit(sessionId, entry.path),
      });
      items.push({
        kind: "item",
        label: t("View logs"),
        icon: <IconEye size={13} />,
        hint: t("Read-only"),
        disabled: !isEditableFile(entry.name),
        onSelect: () => openLogTab(sessionId, entry.path),
      });
      if (canExtract && isExtractableArchive(entry.name)) {
        items.push({
          kind: "item",
          label: t("Extract"),
          icon: <IconArchive size={13} />,
          hint: t("To the directory with the same name"),
          onSelect: () => void extractHere(entry.path),
        });
      }
      items.push({
        kind: "item",
        label: t("Download current file"),
        icon: <IconDownload size={13} />,
        onSelect: () => void download(entry.path),
      });
      items.push({
        kind: "item",
        label: t("Reference in AI"),
        icon: <IconSparkles size={13} />,
        disabled: !isEditableFile(entry.name),
        onSelect: () => askAiAboutFile(sessionId, entry.path),
      });
    }
    items.push({
      kind: "item",
      label: t("Rename"),
      icon: <IconEdit size={13} />,
      accel: "F2",
      disabled: fileOps.busy !== null,
      onSelect: () => renameFrom(entry, listKey),
    });
    if (chmodMode === "posix") {
      items.push({
        kind: "item",
        label: t("Permissions…"),
        icon: <IconLock size={13} />,
        hint: "chmod",
        disabled: fileOps.busy !== null,
        onSelect: () => void fileOps.chmodEntry(entry, listKey),
      });
    } else if (chmodMode === "readonly" && entry.kind !== "symlink") {
      // The attribute change would follow a link to its target, so links get no read-only toggle.
      items.push({
        kind: "item",
        label: readOnly ? t("Clear read-only") : t("Make read-only"),
        icon: <IconLock size={13} />,
        hint: readOnly ? t("Currently read-only") : undefined,
        disabled: fileOps.busy !== null,
        onSelect: () => void fileOps.setReadOnlyEntry(entry, listKey, !readOnly),
      });
    }
    if (!isDir) {
      items.push({
        kind: "item",
        label: t("Checksum…"),
        icon: <IconShieldCheck size={13} />,
        hint: "md5/sha256",
        disabled: fileOps.busy !== null,
        onSelect: () => void fileOps.checksumEntry(entry),
      });
    }
    items.push(
      { kind: "separator" },
      { kind: "group", label: t("Dangerous operations") },
      {
        kind: "item",
        label: t("Delete"),
        icon: <IconTrash size={13} />,
        danger: true,
        hint: sessionGone ? goneHint : undefined,
        disabled: sessionGone,
        onSelect: () => void remove(entry.path),
      },
    );
    setMenu({ x, y, title: entry.path, items });
  };

  const openRowMenu = (
    e: ReactMouseEvent<HTMLDivElement>,
    entry: FileEntryDto,
    listKey: string,
    rootEntry = false,
  ) => {
    e.preventDefault();
    e.stopPropagation();
    // Touch opens the menu from the row's ⋯ button; the long-press contextmenu would fight the multi-select gesture.
    if (coarse) return;
    openRowMenuAt(entry, listKey, e.clientX, e.clientY, rootEntry);
  };

  const openBlankMenu = (e: ReactMouseEvent<HTMLDivElement>) => {
    e.preventDefault();
    if (root === null) {
      setMenu({
        x: e.clientX,
        y: e.clientY,
        title: windowsComputer ? t("This PC") : t("Files"),
        items: [
          { kind: "group", label: windowsComputer ? t("This PC") : t("Files") },
          {
            kind: "item",
            label: t("Refresh"),
            icon: <IconRefresh size={13} />,
            onSelect: refresh,
          },
        ],
      });
      return;
    }
    const gone = sessionGone
      ? { hint: t("Session deleted"), disabled: true }
      : { hint: undefined, disabled: false };
    const items: MenuItem[] = [
      { kind: "group", label: t("Current directory") },
      {
        kind: "item",
        label: t("Upload to current directory"),
        icon: <IconUpload size={13} />,
        hint: gone.hint,
        disabled: gone.disabled,
        onSelect: () => void uploadTo(root),
      },
      {
        kind: "item",
        label: t("Upload folder to current directory"),
        icon: <IconFolderPlus size={13} />,
        hint: gone.hint,
        disabled: gone.disabled,
        onSelect: () => void uploadFolderTo(root),
      },
      {
        kind: "item",
        label: t("New folder"),
        icon: <IconFolderPlus size={13} />,
        hint: gone.hint,
        disabled: gone.disabled,
        onSelect: () => void newDirIn(root),
      },
      {
        kind: "item",
        label: t("New file"),
        icon: <IconFilePlus size={13} />,
        hint: gone.hint,
        disabled: gone.disabled,
        onSelect: () => void newFileIn(root),
      },
      {
        kind: "item",
        label: t("Refresh"),
        icon: <IconRefresh size={13} />,
        hint: gone.hint,
        disabled: gone.disabled,
        onSelect: refresh,
      },
    ];
    setMenu({ x: e.clientX, y: e.clientY, title: root, items });
  };

  const expandedSet = useMemo(() => new Set(expanded), [expanded]);
  const entryCount = useMemo(() => rows.reduce((n, r) => n + (r.entry ? 1 : 0), 0), [rows]);

  // Small trees render every row; only large directories (a home folder can hold thousands) pay for windowing.
  const virtualized = rows.length > TREE_VIRTUALIZE_THRESHOLD;
  const listRef = useRef<HTMLDivElement>(null);
  const [listOffset, setListOffset] = useState(0);
  const rowsRef = useRef(rows);
  rowsRef.current = rows;
  const focusedPathRef = useRef<string | null>(null);
  const pendingFocusRef = useRef<{ path: string; at: number } | null>(null);

  // Keep the focused row mounted while it is scrolled out so keyboard focus is not dropped.
  const rangeExtractor = useCallback((range: Range) => {
    const indexes = defaultRangeExtractor(range);
    const path = focusedPathRef.current;
    if (!path) return indexes;
    const at = rowsRef.current.findIndex((r) => r.entry?.path === path);
    if (at < 0 || indexes.includes(at)) return indexes;
    return [...indexes, at].sort((a, b) => a - b);
  }, []);

  // Entry rows are one line of identical height, so it is measured once from a real row instead of observing every
  // mounted row; touch layouts make rows taller than the desktop default.
  const [entryRowHeight, setEntryRowHeight] = useState(TREE_ROW_HEIGHT);
  const virtualizer = useVirtualizer({
    count: rows.length,
    getScrollElement: () => treeDropRef.current,
    estimateSize: (index) => (rowsRef.current[index]?.error ? ERROR_ROW_HEIGHT : entryRowHeight),
    overscan: TREE_OVERSCAN,
    enabled: virtualized,
    scrollMargin: listOffset,
    initialRect: { width: 260, height: 600 },
    getItemKey: (index) => {
      const r = rowsRef.current[index];
      return r ? (r.entry ? r.entry.path : `err:${r.dir}`) : index;
    },
    rangeExtractor,
  });

  useLayoutEffect(() => {
    const el = listRef.current;
    if (!el || !virtualized) return;
    const row = el.querySelector<HTMLElement>('[role="treeitem"]');
    if (!row) return;
    const measure = () => {
      const next = Math.round(row.getBoundingClientRect().height);
      if (next > 0) setEntryRowHeight((cur) => (Math.abs(cur - next) < 1 ? cur : next));
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(row);
    return () => observer.disconnect();
  }, [virtualized, rows.length]);

  useEffect(() => {
    if (virtualized) virtualizer.measure();
  }, [virtualized, entryRowHeight, virtualizer]);

  // The root-listing error banner sits above the rows inside the same scroller.
  useLayoutEffect(() => {
    const el = listRef.current;
    if (!el || !virtualized) return;
    const next = el.offsetTop;
    setListOffset((cur) => (cur === next ? cur : next));
  }, [virtualized, rows.length]);

  const focusPendingRow = () => {
    const pending = pendingFocusRef.current;
    if (!pending) return;
    if (Date.now() - pending.at > 1500) {
      pendingFocusRef.current = null;
      return;
    }
    const target = [...(treeDropRef.current?.querySelectorAll<HTMLElement>("[data-row-path]") ?? [])].find(
      (el) => el.dataset.rowPath === pending.path,
    );
    if (!target) return;
    pendingFocusRef.current = null;
    target.focus({ preventScroll: true });
  };
  useLayoutEffect(focusPendingRow);

  const navigateRows = (event: ReactKeyboardEvent<HTMLElement>, path: string) => {
    const key = event.key;
    if (key !== "ArrowDown" && key !== "ArrowUp" && key !== "Home" && key !== "End") return;
    const list = rowsRef.current;
    const from = list.findIndex((r) => r.entry?.path === path);
    if (from < 0) return;
    let to = -1;
    if (key === "ArrowDown") {
      for (let i = from + 1; i < list.length; i++) if (list[i].entry) { to = i; break; }
    } else if (key === "ArrowUp") {
      for (let i = from - 1; i >= 0; i--) if (list[i].entry) { to = i; break; }
    } else if (key === "Home") {
      to = list.findIndex((r) => r.entry);
    } else {
      for (let i = list.length - 1; i >= 0; i--) if (list[i].entry) { to = i; break; }
    }
    if (to < 0) return;
    event.preventDefault();
    event.stopPropagation();
    if (to === from) return;
    const targetPath = list[to].entry!.path;
    pendingFocusRef.current = { path: targetPath, at: Date.now() };
    if (virtualized) virtualizer.scrollToIndex(to);
    focusPendingRow();
  };

  const longPress = useLongPress((path) => multi.enterMulti(path));
  const actionsRef = useRef<TreeRowActions | null>(null);
  actionsRef.current = {
    toggle,
    select: setSelected,
    toggleSelect: multi.toggle,
    rangeSelect: (path) => multi.range(path, orderedPaths),
    pressStart: (event, path, rootEntry) => {
      if (coarse && !computer && !rootEntry) longPress.start(event, path);
    },
    pressMove: longPress.move,
    pressEnd: longPress.cancel,
    consumeClick: longPress.consumeClick,
    selectAll: () => {
      if (!computer) multi.selectAll(orderedPaths);
    },
    clearSelection: () => {
      if (sel.paths.size <= 1 && !multiMode) return false;
      multi.clear();
      return true;
    },
    deleteFrom: (path) => {
      if (sessionGone) {
        pushToast("info", goneHint);
        return;
      }
      if (pickedEntries.length > 1 && sel.paths.has(path)) void batchDelete(pickedEntries);
      else void remove(path);
    },
    enterDir,
    openFile,
    openRowMenuAt,
    openRowMenu,
    download,
    remove,
    retryDir,
    reconnect: () => void reconnectHost(),
    navigate: navigateRows,
    noteFocus: (path) => {
      focusedPathRef.current = path;
    },
    goParent,
    renameFrom,
    refresh,
  };
  // Stable proxies keep memoized rows from re-rendering when only parent closures change.
  const rowActions = useMemo<TreeRowActions>(() => {
    const call = <K extends keyof TreeRowActions>(name: K) =>
      ((...args: unknown[]) =>
        (actionsRef.current![name] as (...a: unknown[]) => unknown)(...args)) as TreeRowActions[K];
    return {
      toggle: call("toggle"),
      select: call("select"),
      toggleSelect: call("toggleSelect"),
      rangeSelect: call("rangeSelect"),
      pressStart: call("pressStart"),
      pressMove: call("pressMove"),
      pressEnd: call("pressEnd"),
      consumeClick: call("consumeClick"),
      selectAll: call("selectAll"),
      clearSelection: call("clearSelection"),
      deleteFrom: call("deleteFrom"),
      enterDir: call("enterDir"),
      openFile: call("openFile"),
      openRowMenuAt: call("openRowMenuAt"),
      openRowMenu: call("openRowMenu"),
      download: call("download"),
      remove: call("remove"),
      retryDir: call("retryDir"),
      reconnect: call("reconnect"),
      navigate: call("navigate"),
      noteFocus: call("noteFocus"),
      goParent: call("goParent"),
      renameFrom: call("renameFrom"),
      refresh: call("refresh"),
    };
  }, []);

  const renderRow = (index: number) => {
    const r = rows[index];
    if (!r) return null;
    return (
      <TreeRow
        entry={r.entry}
        depth={r.depth}
        error={r.error}
        dir={r.dir}
        rootEntry={r.rootEntry}
        open={r.entry ? expandedSet.has(r.entry.path) : false}
        isSel={r.entry ? sel.paths.has(r.entry.path) : false}
        multiMode={multiMode}
        coarse={coarse}
        reconnecting={reconnecting}
        setSize={r.setSize}
        posInSet={r.posInSet}
        dropTarget={Boolean(r.entry && dropDir !== null && entryIsDir(r.entry) && r.entry.path === dropDir)}
        actions={rowActions}
      />
    );
  };

  if (!leftOpen && !embedded) return null;

  const crumbs = root ? crumbsOf(root) : [];
  const parent = root ? parentOf(root) : null;
  const upToComputer = root !== null && parent === null && windowsComputer && isRoot(root);
  const up = parent ?? (upToComputer ? t("This PC") : null);
  const loading = (!environmentSettled && !offline) || dirs.some((_, i) => results[i]?.isLoading);

  // barMenuItems are the file bar actions kept out of its row; a narrow bar also folds upload and follow in here.
  const barMenuItems = (): MenuItem[] => {
    const needsDir = sessionGone ? goneHint : computer ? t("Choose an actual directory") : undefined;
    const items: MenuItem[] = [
      { kind: "item", label: t("New file"), icon: <IconFilePlus size={13} />, hint: needsDir, disabled: sessionGone || computer, onSelect: () => void newFileIn(targetDir()) },
      { kind: "item", label: t("New folder"), icon: <IconFolderPlus size={13} />, hint: needsDir, disabled: sessionGone || computer, onSelect: () => void newDirIn(targetDir()) },
      { kind: "separator" },
      { kind: "item", label: t("Upload files…"), icon: <IconUpload size={13} />, hint: needsDir, disabled: sessionGone || computer, onSelect: () => void uploadTo(targetDir()) },
      { kind: "item", label: t("Upload folder…"), icon: <IconUpload size={13} />, hint: needsDir, disabled: sessionGone || computer, onSelect: () => void uploadFolderTo(targetDir()) },
      { kind: "separator" },
      {
        kind: "item",
        label: t("Show hidden files"),
        icon: showHidden ? <IconEye size={13} /> : <IconEyeOff size={13} />,
        hint: showHidden ? t("On") : t("Off"),
        onSelect: () => setShowHidden((value) => !value),
      },
    ];
    if (follow.supported) {
      items.push({
        kind: "item",
        label: t("Follow terminal directory"),
        icon: <IconLocate size={13} />,
        hint: follow.enabled ? t("On") : t("Off"),
        onSelect: follow.toggle,
      });
    }
    items.push({
      kind: "item",
      label: t("Collapse all directories"),
      icon: <IconFoldAll size={13} />,
      onSelect: () => {
        setExpanded([]);
        setSelected(null);
      },
    });
    return items;
  };

  return (
    <aside
      className={`nx-files-pane @container/files flex h-full flex-col bg-neutral-950 ${
        embedded ? "min-h-0 w-full min-w-0" : "shrink-0 border-r border-neutral-800/60"
      }`}
      style={embedded ? undefined : { width: leftWidth }}
    >
      <div className="nx-files-bar flex h-[34px] shrink-0 items-center gap-0.5 px-2">
        <span className="shrink-0 text-xs font-semibold tracking-wide text-neutral-200">
          {t("Files")}
        </span>
        {watchStatus && !sessionGone && <FsWatchBadge status={watchStatus} />}
        <div className="nx-spacer" />
        <button
          className="nx-icon-btn nx-icon-btn-sm hidden @min-[15rem]/files:inline-flex"
          title={sessionGone ? goneHint : computer ? t("Choose an actual directory") : t("Upload to current directory")}
          aria-label={t("Upload to current directory")}
          disabled={sessionGone || computer}
          onClick={() => void uploadTo(targetDir())}
        >
          <IconUpload size={14} />
        </button>
        {follow.supported && (
          <button
            className={`nx-icon-btn nx-icon-btn-sm hidden @min-[15rem]/files:inline-flex${follow.enabled ? " is-active" : ""}`}
            title={
              follow.enabled
                ? t("Follow terminal directory: on. The file tree follows when the terminal changes directory.")
                : t("Follow terminal directory: off. Click to turn on auto-follow.")
            }
            aria-label={t("Follow terminal directory")}
            aria-pressed={follow.enabled}
            onClick={follow.toggle}
          >
            <IconLocate size={14} />
          </button>
        )}
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={sessionGone ? goneHint : t("Refresh")}
          aria-label={t("Refresh file list")}
          disabled={sessionGone}
          onClick={refresh}
        >
          <IconRefresh size={14} />
        </button>
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("More file actions")}
          aria-label={t("More file actions")}
          aria-haspopup="menu"
          onClick={(e) => {
            const rect = e.currentTarget.getBoundingClientRect();
            setMenu({ x: rect.left, y: rect.bottom + 2, title: t("Files"), items: barMenuItems() });
          }}
        >
          <IconMore size={14} />
        </button>
      </div>

      <div className="nx-pathbar">
        <button
          className="nx-tree-caret"
          title={up ? t("Parent: {up}", { up }) : computer ? t("Already on This PC") : t("Already at the root directory")}
          aria-label={up ? t("Parent directory {up}", { up }) : computer ? t("Already on This PC") : t("Already at the root directory")}
          disabled={!up}
          onClick={() => {
            if (parent) navigateRoot(parent);
            else if (upToComputer) navigateRoot(null);
          }}
        >
          <IconArrowUp size={12} />
        </button>
        {editing ? (
          <input
            className="nx-input nx-input-sm min-w-0 flex-1 font-mono"
            autoFocus
            spellCheck={false}
            value={draft}
            placeholder={t("Enter a path and press Enter (~ and C:/ supported)")}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !isImeKeyEvent(e)) {
                e.preventDefault();
                void commitEdit();
              } else if (e.key === "Escape") {
                e.preventDefault();
                setEditing(false);
              }
            }}
            onBlur={() => setEditing(false)}
          />
        ) : (
          <div
            ref={crumbRef}
            className="flex min-w-0 flex-1 items-center gap-0.5 overflow-x-auto"
            onClick={(e) => {
              if (e.target === e.currentTarget) beginEdit();
            }}
            title={t("Click a blank area to type a path directly")}
          >
            {computer ? (
              <span className="nx-path-crumb is-current" aria-current="location">
                {t("This PC")}
              </span>
            ) : (
              <>
                {windowsComputer && (
                  <span className="flex shrink-0 items-center gap-0.5">
                    <button className="nx-path-crumb" onClick={() => navigateRoot(null)}>
                      {t("This PC")}
                    </button>
                    <span className="text-neutral-600">/</span>
                  </span>
                )}
                {crumbs.map((c, i) => (
                  <span key={c.path} className="flex shrink-0 items-center gap-0.5">
                    {i > 0 && crumbs[i - 1].label !== "/" && (
                      <span className="text-neutral-600">/</span>
                    )}
                    <button
                      className={`nx-path-crumb ${i === crumbs.length - 1 ? "is-current" : ""}`}
                      aria-current={i === crumbs.length - 1 ? "location" : undefined}
                      onClick={() => navigateRoot(c.path)}
                      title={c.path}
                    >
                      {c.label}
                    </button>
                  </span>
                ))}
              </>
            )}
          </div>
        )}
        <button
          className="nx-tree-caret"
          title={editing ? t("Cancel editing (Esc)") : t("Go to path")}
          aria-label={editing ? t("Cancel path editing") : t("Go to path")}
          onClick={() => (editing ? setEditing(false) : beginEdit())}
        >
          {editing ? <IconClose size={11} /> : <IconEdit size={11} />}
        </button>
        <button
          className="nx-tree-caret"
          title={homeSupported ? t("Go to home directory (~)") : t("WinRM hosts do not support ~ (home directory)")}
          aria-label={homeSupported ? t("Go to home directory (~)") : t("WinRM hosts do not support ~ (home directory)")}
          disabled={!homeSupported || root === homeTarget}
          onClick={() => {
            if (homeSupported) navigateRoot(homeTarget);
          }}
        >
          <IconHome size={12} />
        </button>
      </div>

      {multiMode && (
        <div
          className="flex shrink-0 flex-wrap items-center gap-1 border-b border-neutral-800/60 bg-blue-500/[0.08] px-2 py-1 text-[12px]"
          role="toolbar"
          aria-label={t("Multi-select actions")}
        >
          <span className="shrink-0 whitespace-nowrap">{t("{length} selected", { length: pickedEntries.length })}</span>
          <span className="flex-1" />
          <button className="nx-btn nx-btn-sm" onClick={() => multi.selectAll(orderedPaths)}>
            {t("Select all")}
          </button>
          <button
            className="nx-btn nx-btn-sm"
            disabled={(pickedHasDir && !folderDownloadAvailable()) || sessionGone || pickedEntries.length === 0}
            title={folderDownloadAvailable() ? t("Download to folder…") : pickedHasDir ? t("Download directories as a package separately") : t("Download selected files")}
            onClick={() => void batchDownload(pickedEntries)}
          >
            <IconDownload size={13} />
            {t("Download")}
          </button>
          <button
            className="nx-btn nx-btn-danger nx-btn-sm"
            disabled={sessionGone || pickedEntries.length === 0}
            title={t("Delete selected items")}
            onClick={() => void batchDelete(pickedEntries)}
          >
            <IconTrash size={13} />
            {t("Delete")}
          </button>
          <button className="nx-btn nx-btn-sm" onClick={multi.clear}>
            {t("Cancel")}
          </button>
        </div>
      )}

      <div
        role="tree"
        aria-label={t("Files")}
        ref={treeDropRef}
        className="relative min-h-0 flex-1 overflow-y-auto overflow-x-hidden px-1 py-1"
        data-file-drop-target={computer ? undefined : ""}
        onContextMenu={openBlankMenu}
        onDragOver={(e) => {
          if (computer || !e.dataTransfer.types.includes("Files")) return;
          e.preventDefault();
          e.dataTransfer.dropEffect = "copy";
          const dir = dropDirAt(e.target);
          setDropDir((current) => (current === dir ? current : dir));
        }}
        onDragLeave={(e) => {
          if (!(e.relatedTarget instanceof Node && e.currentTarget.contains(e.relatedTarget))) setDropDir(null);
        }}
        onDrop={dropUpload}
      >
        {(rootsQuery.isError || offline) && (
          <div className="mx-1 my-0.5 flex items-start gap-1.5 rounded border border-red-500/30 bg-red-950/30 px-2 py-1.5">
            <IconXCircle size={12} className="mt-0.5 shrink-0 text-red-300" />
            <div className="min-w-0 flex-1 text-[11px] leading-relaxed text-red-200">
              <div className="break-words">
                {rootsSessionGone || offline
                  ? t("The connection is no longer valid. Reconnect to this host to continue browsing")
                  : t("Cannot read disk root information: {value}", { value: describeError(rootsQuery.error) })}
              </div>
              <div className="flex gap-2">
                {!rootsSessionGone && !offline && (
                  <button
                    className="nx-link mt-0.5 text-[11px]"
                    onClick={() => void qc.invalidateQueries({ queryKey: ["fsRoots", sessionId] })}
                  >
                    {t("Retry")}
                  </button>
                )}
                {(rootsSessionGone || offline) && (
                  <button
                    className="nx-link mt-0.5 text-[11px]"
                    disabled={reconnecting}
                    onClick={() => void reconnectHost()}
                  >
                    {reconnecting ? t("Reconnecting…") : t("Reconnect to this host")}
                  </button>
                )}
              </div>
            </div>
          </div>
        )}
        {virtualized ? (
          <div ref={listRef} className="relative w-full" style={{ height: virtualizer.getTotalSize() }}>
            {virtualizer.getVirtualItems().map((item) => (
              <div
                key={item.key}
                role="none"
                data-index={item.index}
                // Only error rows have a variable height; every other row uses the single measured height.
                ref={rows[item.index]?.error ? virtualizer.measureElement : undefined}
                className="absolute left-0 top-0 w-full"
                style={{ transform: `translateY(${item.start - listOffset}px)`, contain: "layout style" }}
              >
                {renderRow(item.index)}
              </div>
            ))}
          </div>
        ) : (
          <div ref={listRef}>
            {rows.map((r, index) => (
              <div key={r.entry ? r.entry.path : `err:${r.dir}`} role="none">
                {renderRow(index)}
              </div>
            ))}
          </div>
        )}

        {loading && rows.length === 0 && (
          <div role="status" aria-label={t("Loading")}>
            {Array.from({ length: 8 }, (_, i) => (
              <div key={i} className="nx-skeleton-row" aria-hidden="true">
                <span className="nx-skeleton nx-skeleton-icon" />
                <span className="nx-skeleton min-w-0 flex-1" />
              </div>
            ))}
            <span className="nx-sr-only">{t("Loading…")}</span>
          </div>
        )}
        {!loading && rows.length === 0 && dirErrors.size === 0 && !rootsQuery.isError && !offline && (
          <div className="nx-hint px-2 py-6 text-center">{computer ? t("No disks available") : t("This directory is empty")}</div>
        )}
      </div>

      <div className="flex h-[24px] shrink-0 items-center gap-2 border-t border-neutral-800/60 px-2.5 text-[10.5px] text-neutral-500">
        {dropDir ? (
          <span className="min-w-0 flex-1 truncate text-blue-300" role="status" title={dropDir}>
            {t("Upload to {dir}", { dir: dropDir })}
          </span>
        ) : (
          <span>{t("{entryCount} items", { entryCount })}</span>
        )}
        {!dropDir && pickedEntries.length > 1 && (
          <>
            <span className="text-neutral-700">|</span>
            <span className="shrink-0 whitespace-nowrap">{t("{length} selected", { length: pickedEntries.length })}</span>
          </>
        )}
        {!dropDir && pickedEntries.length <= 1 && selectedEntry && (
          <>
            <span className="text-neutral-700">|</span>
            <span className="min-w-0 flex-1 truncate" title={selectedEntry.path}>
              {entryIsDir(selectedEntry) ? t("Directory") : formatBytes(selectedEntry.size)}
            </span>
          </>
        )}
      </div>

      <TransferPanel key={sessionId} sessionId={sessionId} />

      <ContextMenu state={menu} onClose={() => setMenu(null)} />
    </aside>
  );
}
