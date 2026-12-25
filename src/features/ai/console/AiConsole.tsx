import { useCallback, useEffect, useLayoutEffect, useReducer, useRef, useState, useSyncExternalStore, type DragEvent as ReactDragEvent, type RefObject } from "react";
import { AI_CONSOLE_BOARD_KEY, useUi, type AiDockTab } from "../../../app/store";
import { aiApi } from "../../../ipc/commands";
import { ContextMenu, type ContextMenuState } from "../../../ui/ContextMenu";
import { IconClose, IconPanelLeft, IconPlus } from "../../../ui/icons";
import { clipText } from "../../../ui/textClip";
import { useAiTabNeedsInput } from "../aiNeedsInput";
import { closeAiTabGuarded } from "../aiTabClose";
import { AiChatTab } from "../panel/AiChatTab";
import { aiTabBusyIds, getAiTabBusyVersion, subscribeAiTabBusy } from "../runOwnership";
import { t as tr } from "../../../i18n";
import { tabListKeys } from "../../../ui/rovingKeys";

const DRAG_AI_ASSISTANT = "application/x-nexterm-ai-assistant";
const MAX_TITLE = 80;

// Below this console width the assistant list leaves the side and becomes a drawer over the chat, so a phone, a folded
// phone's inner screen or a narrow window gives the whole height to the conversation; a tablet in landscape and the
// desktop keep both panes, leaving the chat at least ~480px beside the 240px list.
export const CONSOLE_DRAWER_WIDTH = 720;

// useConsoleNarrow measures the console itself, not the viewport, since docks and the rail take part of the window.
// The width is read in a layout effect when the console mounts or comes into view, so the first frame it paints already
// has the right layout: a ResizeObserver delivers after that frame's layout and its update renders after the paint,
// which showed the side list for one frame on a narrow console. The observer follows later resizes. A hidden console
// measures 0 and keeps its last layout; without ResizeObserver only the visible-time measurement applies.
function useConsoleNarrow<T extends HTMLElement>(visible: boolean): [RefObject<T | null>, boolean] {
  const ref = useRef<T>(null);
  const [narrow, setNarrow] = useState(false);
  const applyWidth = useCallback((width: number) => {
    if (width > 0) setNarrow(width < CONSOLE_DRAWER_WIDTH);
  }, []);
  useLayoutEffect(() => {
    if (visible && ref.current) applyWidth(ref.current.clientWidth);
  }, [visible, applyWidth]);
  useEffect(() => {
    const element = ref.current;
    if (!element || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver((entries) => applyWidth(entries[0]?.contentRect.width ?? element.clientWidth));
    observer.observe(element);
    return () => observer.disconnect();
  }, [applyWidth]);
  return [ref, narrow];
}

interface AssistantRowProps {
  tab: AiDockTab;
  selected: boolean;
  editing: boolean;
  dropEdge: "before" | "after" | null;
  onSelect: () => void;
  onStartRename: () => void;
  onCommitRename: (title: string) => void;
  onCancelRename: () => void;
  onClose: () => void;
  onMenu: (x: number, y: number) => void;
  onDragStart: (e: ReactDragEvent<HTMLElement>) => void;
  onDragOver: (e: ReactDragEvent<HTMLElement>) => void;
  onDragLeave: () => void;
  onDrop: (e: ReactDragEvent<HTMLElement>) => void;
  onDragEnd: () => void;
  onMove: (step: -1 | 1) => void;
  onNeedsYou: (id: string, needsYou: boolean) => void;
}

function AssistantRow(props: AssistantRowProps) {
  const { tab, selected, editing, dropEdge } = props;
  useSyncExternalStore(subscribeAiTabBusy, getAiTabBusyVersion);
  const running = aiTabBusyIds.has(tab.id);
  const needsYou = useAiTabNeedsInput(tab.id);
  const { onNeedsYou } = props;
  useEffect(() => {
    onNeedsYou(tab.id, needsYou);
    return () => onNeedsYou(tab.id, false);
  }, [onNeedsYou, tab.id, needsYou]);
  const [draftTitle, setDraftTitle] = useState(tab.title);
  const settled = useRef(false);
  useEffect(() => {
    if (editing) {
      settled.current = false;
      setDraftTitle(tab.title);
    }
    // The draft starts from the title at the moment editing begins.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [editing]);
  const finish = (commit: boolean) => {
    if (settled.current) return;
    settled.current = true;
    if (commit) props.onCommitRename(draftTitle);
    else props.onCancelRename();
  };
  return (
    <div
      role="tab"
      data-ai-assistant-id={tab.id}
      aria-selected={selected}
      tabIndex={selected ? 0 : -1}
      draggable={!editing}
      title={tab.title}
      className={`nx-ai-assistant flex min-w-0 cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-[12px] ${
        selected ? "bg-neutral-800 text-neutral-100" : "text-neutral-400 hover:bg-neutral-900"
      } ${dropEdge === "before" ? "border-t border-blue-400" : dropEdge === "after" ? "border-b border-blue-400" : ""}`}
      onClick={props.onSelect}
      onDoubleClick={props.onStartRename}
      onKeyDown={(e) => {
        if (editing) return;
        if (e.ctrlKey && e.shiftKey && (e.key === "ArrowUp" || e.key === "ArrowDown")) {
          e.preventDefault();
          props.onMove(e.key === "ArrowUp" ? -1 : 1);
        } else if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          props.onSelect();
        } else if (e.key === "F2") {
          e.preventDefault();
          props.onStartRename();
        }
      }}
      onContextMenu={(e) => {
        e.preventDefault();
        props.onMenu(e.clientX, e.clientY);
      }}
      onDragStart={props.onDragStart}
      onDragOver={props.onDragOver}
      onDragLeave={props.onDragLeave}
      onDrop={props.onDrop}
      onDragEnd={props.onDragEnd}
    >
      <span
        className={`nx-dot shrink-0 ${running ? "text-green-300" : "text-neutral-500"}`}
        role="img"
        aria-label={running ? tr("The AI is replying") : tr("Idle")}
        data-running={running ? "true" : "false"}
      />
      {editing ? (
        <input
          className="nx-input nx-input-sm min-w-0 flex-1"
          aria-label={tr("Assistant name")}
          value={draftTitle}
          maxLength={MAX_TITLE}
          autoFocus
          onFocus={(e) => e.currentTarget.select()}
          onClick={(e) => e.stopPropagation()}
          onDoubleClick={(e) => e.stopPropagation()}
          onChange={(e) => setDraftTitle(e.target.value)}
          onBlur={() => finish(true)}
          onKeyDown={(e) => {
            e.stopPropagation();
            if (e.key === "Enter" && !e.nativeEvent.isComposing) {
              e.preventDefault();
              finish(true);
            } else if (e.key === "Escape") {
              e.preventDefault();
              finish(false);
            }
          }}
        />
      ) : (
        <span className="min-w-0 flex-1 truncate">{tab.title}</span>
      )}
      {needsYou && (
        <span className="nx-badge nx-badge-amber shrink-0" data-ai-assistant-needs-you="true">
          {tr("Needs you")}
        </span>
      )}
      <button
        type="button"
        className="nx-tab-close shrink-0"
        aria-label={tr("Close assistant {title}", { title: tab.title })}
        title={tr("Close assistant")}
        onClick={(e) => {
          e.stopPropagation();
          props.onClose();
        }}
      >
        <IconClose size={10} />
      </button>
    </div>
  );
}

// AiConsole is the content of the AI workspace: a list of assistants on the left and the selected one, a full-size
// chat, in the centre. Every assistant stays mounted (hidden when not selected, or while another workspace is in
// front) so its run keeps applying events, approval cards and completion state without the user watching it.
export function AiConsole({ visible }: { visible: boolean }) {
  const board = useUi((s) => s.aiBoards[AI_CONSOLE_BOARD_KEY]);
  const ensureAiBoard = useUi((s) => s.ensureAiBoard);
  const addAiTab = useUi((s) => s.addAiTab);
  const setActiveAiTab = useUi((s) => s.setActiveAiTab);
  const updateAiTab = useUi((s) => s.updateAiTab);
  const moveAiTab = useUi((s) => s.moveAiTab);
  const aiAccountEpoch = useUi((s) => s.aiAccountEpoch);
  const takeover = useUi((s) => s.takeover);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const [dropTarget, setDropTarget] = useState<{ id: string; before: boolean } | null>(null);
  const [rootRef, narrow] = useConsoleNarrow<HTMLDivElement>(visible);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [needingYou, setNeedingYou] = useState<ReadonlySet<string>>(() => new Set());
  const toggleRef = useRef<HTMLButtonElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  useSyncExternalStore(subscribeAiTabBusy, getAiTabBusyVersion);

  const noteNeedsYou = useCallback((id: string, value: boolean) => {
    setNeedingYou((current) => {
      if (current.has(id) === value) return current;
      const next = new Set(current);
      if (value) next.add(id);
      else next.delete(id);
      return next;
    });
  }, []);

  // A console without its board (after an account switch, or a restored layout that kept the workspace but not the
  // board) creates it before the first paint; otherwise one frame shows an empty list and no chat. The store
  // subscription only starts after that paint, so a local update re-renders with the new board first.
  const [, rerender] = useReducer((n: number) => n + 1, 0);
  useLayoutEffect(() => {
    if (board) return;
    ensureAiBoard(AI_CONSOLE_BOARD_KEY);
    rerender();
  }, [ensureAiBoard, board]);

  const tabs = board?.tabs ?? [];
  const selectedId = board?.activeTabId ?? tabs[tabs.length - 1]?.id ?? null;
  const drawer = narrow && drawerOpen;
  // What the closed drawer hides: another assistant waiting for an answer or still running.
  const othersNeedYou = tabs.some((tab) => tab.id !== selectedId && needingYou.has(tab.id));
  const othersRunning = tabs.some((tab) => tab.id !== selectedId && aiTabBusyIds.has(tab.id));

  useEffect(() => {
    if (!narrow) setDrawerOpen(false);
  }, [narrow]);

  useEffect(() => {
    if (!drawer) return;
    const list = listRef.current;
    (list?.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]') ?? list)?.focus();
  }, [drawer]);

  const closeDrawer = (returnFocus: boolean) => {
    setDrawerOpen(false);
    if (returnFocus) toggleRef.current?.focus();
  };

  const select = (id: string) => {
    setActiveAiTab(AI_CONSOLE_BOARD_KEY, id);
    if (narrow) setDrawerOpen(false);
  };

  const handleNew = () => {
    const blank = tabs.find((tab) => !tab.conversationId && !(tab.draft ?? "").trim() && !aiTabBusyIds.has(tab.id));
    if (blank) setActiveAiTab(AI_CONSOLE_BOARD_KEY, blank.id);
    else addAiTab(AI_CONSOLE_BOARD_KEY);
    if (narrow) setDrawerOpen(false);
  };

  const releaseRename = async (tab: AiDockTab) => {
    const epoch = useUi.getState().aiAccountEpoch;
    let title = tr("New conversation");
    if (tab.conversationId) {
      try {
        const known = (await aiApi.conversationList()).find((item) => item.id === tab.conversationId)?.title?.trim();
        if (known) title = clipText(known, MAX_TITLE);
      } catch {
        // Without the conversation record the default title stands; the next automatic title replaces it.
      }
    }
    const now = useUi.getState();
    // A rename made while the lookup was pending, or an account switch, wins over this release.
    if (now.aiAccountEpoch !== epoch) return;
    const current = now.aiBoards[AI_CONSOLE_BOARD_KEY]?.tabs.find((candidate) => candidate.id === tab.id);
    if (!current || current.title !== tab.title || current.renamedByUser !== tab.renamedByUser) return;
    updateAiTab(AI_CONSOLE_BOARD_KEY, tab.id, { renamedByUser: undefined, title }, epoch);
  };

  const commitRename = (tab: AiDockTab, raw: string) => {
    setEditingId(null);
    const title = clipText(raw.trim(), MAX_TITLE);
    // An empty name gives the title back to automatic titling: the lock goes and the title becomes the
    // conversation's own (or the default for one that has none yet).
    if (!title) void releaseRename(tab);
    else if (title !== tab.title || !tab.renamedByUser) {
      updateAiTab(AI_CONSOLE_BOARD_KEY, tab.id, { title, renamedByUser: true }, aiAccountEpoch);
    }
  };

  const move = (id: string, step: -1 | 1) => {
    const from = tabs.findIndex((tab) => tab.id === id);
    if (from < 0) return;
    moveAiTab(AI_CONSOLE_BOARD_KEY, from, from + step);
  };

  const dropBefore = (e: ReactDragEvent<HTMLElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    return e.clientY < rect.top + rect.height / 2;
  };

  return (
    <div
      ref={rootRef}
      className="relative flex h-full min-h-0 flex-row bg-neutral-950"
      data-ai-console=""
      data-layout={narrow ? "drawer" : "columns"}
    >
      {drawer && (
        <div className="absolute inset-0 z-20 bg-black/50" aria-hidden="true" onClick={() => closeDrawer(false)} />
      )}
      <aside
        id="nx-ai-console-list"
        className={
          narrow
            ? drawer
              ? "absolute inset-y-0 left-0 z-30 flex w-[min(85%,300px)] flex-col border-r border-neutral-800/60 bg-neutral-950 shadow-2xl"
              : "hidden"
            : "flex w-60 shrink-0 flex-col border-r border-neutral-800/60"
        }
        aria-label={tr("AI assistant list")}
        data-open={drawer ? "true" : undefined}
        onKeyDown={(e) => {
          if (!drawer || e.key !== "Escape" || editingId) return;
          e.preventDefault();
          e.stopPropagation();
          closeDrawer(true);
        }}
      >
        <div className="nx-panel-head flex h-[38px] shrink-0 items-center gap-1.5 border-b border-neutral-800/60 px-3">
          <span className="text-[12.5px] font-semibold text-neutral-100">{tr("AI assistant")}</span>
          <div className="nx-spacer" />
          <button
            type="button"
            className="nx-icon-btn nx-icon-btn-sm"
            title={tr("New assistant")}
            aria-label={tr("New assistant")}
            onClick={handleNew}
          >
            <IconPlus size={13} />
          </button>
        </div>
        <div
          ref={listRef}
          role="tablist"
          tabIndex={-1}
          aria-orientation="vertical"
          aria-label={tr("AI assistant list")}
          className="flex min-h-0 flex-1 flex-col gap-0.5 overflow-y-auto p-1.5 outline-none"
          // Opening an assistant closes the drawer, so there the arrows only move the focus.
          onKeyDown={(e) => tabListKeys(e, { activate: !drawer })}
        >
          {tabs.map((tab) => (
            <AssistantRow
              key={tab.id}
              tab={tab}
              selected={tab.id === selectedId}
              editing={editingId === tab.id}
              dropEdge={dropTarget?.id === tab.id ? (dropTarget.before ? "before" : "after") : null}
              onSelect={() => select(tab.id)}
              onNeedsYou={noteNeedsYou}
              onStartRename={() => setEditingId(tab.id)}
              onCommitRename={(title) => commitRename(tab, title)}
              onCancelRename={() => setEditingId(null)}
              onClose={() => void closeAiTabGuarded(AI_CONSOLE_BOARD_KEY, tab)}
              onMove={(step) => move(tab.id, step)}
              onMenu={(x, y) => {
                const index = tabs.findIndex((candidate) => candidate.id === tab.id);
                setMenu({
                  x,
                  y,
                  title: tab.title,
                  items: [
                    { kind: "item", label: tr("Rename"), onSelect: () => setEditingId(tab.id) },
                    {
                      kind: "item",
                      label: tr("Move up"),
                      disabled: index <= 0,
                      onSelect: () => moveAiTab(AI_CONSOLE_BOARD_KEY, index, index - 1),
                    },
                    {
                      kind: "item",
                      label: tr("Move down"),
                      disabled: index < 0 || index >= tabs.length - 1,
                      onSelect: () => moveAiTab(AI_CONSOLE_BOARD_KEY, index, index + 1),
                    },
                    { kind: "separator" },
                    { kind: "item", label: tr("Close"), onSelect: () => void closeAiTabGuarded(AI_CONSOLE_BOARD_KEY, tab) },
                  ],
                });
              }}
              onDragStart={(e) => {
                e.dataTransfer.setData(DRAG_AI_ASSISTANT, tab.id);
                e.dataTransfer.effectAllowed = "move";
              }}
              onDragOver={(e) => {
                if (!e.dataTransfer.types.includes(DRAG_AI_ASSISTANT)) return;
                e.preventDefault();
                e.dataTransfer.dropEffect = "move";
                const before = dropBefore(e);
                setDropTarget((current) =>
                  current?.id === tab.id && current.before === before ? current : { id: tab.id, before },
                );
              }}
              onDragLeave={() => setDropTarget((current) => (current?.id === tab.id ? null : current))}
              onDrop={(e) => {
                if (!e.dataTransfer.types.includes(DRAG_AI_ASSISTANT)) return;
                e.preventDefault();
                setDropTarget(null);
                const dragId = e.dataTransfer.getData(DRAG_AI_ASSISTANT);
                const from = tabs.findIndex((candidate) => candidate.id === dragId);
                const to = tabs.findIndex((candidate) => candidate.id === tab.id);
                if (from < 0 || to < 0 || from === to) return;
                let insert = dropBefore(e) ? to : to + 1;
                if (from < insert) insert -= 1;
                moveAiTab(AI_CONSOLE_BOARD_KEY, from, insert);
              }}
              onDragEnd={() => setDropTarget(null)}
            />
          ))}
        </div>
      </aside>

      <section className="flex min-h-0 min-w-0 flex-1 flex-col" aria-label={tr("AI assistant conversation")}>
        <div className="nx-panel-head flex h-[38px] shrink-0 items-center gap-1.5 border-b border-neutral-800/60 px-3">
          {narrow && (
            <button
              ref={toggleRef}
              type="button"
              className="nx-icon-btn nx-icon-btn-sm relative -ml-1.5 shrink-0"
              title={tr("AI assistant list")}
              aria-label={tr("AI assistant list")}
              aria-expanded={drawer}
              aria-controls="nx-ai-console-list"
              data-ai-console-drawer-toggle=""
              onClick={() => setDrawerOpen((open) => !open)}
            >
              <IconPanelLeft size={13} />
              {othersNeedYou ? (
                <span
                  className="absolute right-0.5 top-0.5 h-2 w-2 rounded-full bg-amber-400"
                  role="img"
                  aria-label={tr("Needs you")}
                  data-ai-console-others="needs-you"
                />
              ) : othersRunning ? (
                <span
                  className="absolute right-0.5 top-0.5 h-2 w-2 rounded-full bg-green-300"
                  role="img"
                  aria-label={tr("The AI is replying")}
                  data-ai-console-others="running"
                />
              ) : null}
            </button>
          )}
          <span className="min-w-0 truncate text-[12.5px] font-semibold text-neutral-100">
            {tabs.find((tab) => tab.id === selectedId)?.title ?? tr("AI assistant")}
          </span>
          <span className="shrink-0 text-[11px] text-neutral-500" title={tr("Can operate all hosts; say in the conversation which host to operate on")}>
            {tr("All hosts")}
          </span>
          {takeover && (
            <span className="nx-badge nx-badge-red">
              <span className="nx-dot nx-dot-pulse" />
              {tr("Taking over")}
            </span>
          )}
          {narrow && (
            <>
              <div className="nx-spacer" />
              <button
                type="button"
                className="nx-icon-btn nx-icon-btn-sm -mr-1.5 shrink-0"
                title={tr("New assistant")}
                aria-label={tr("New assistant")}
                onClick={handleNew}
              >
                <IconPlus size={13} />
              </button>
            </>
          )}
        </div>
        {tabs.map((tab) => {
          const current = tab.id === selectedId;
          return (
            <div key={tab.id} className={current ? "flex min-h-0 flex-1 flex-col" : "hidden"}>
              <AiChatTab
                surface="console"
                boardKey={AI_CONSOLE_BOARD_KEY}
                conversationId={tab.conversationId}
                active={visible && current}
                tabKey={tab.id}
                draft={tab.draft}
                onDraftChange={(v) => updateAiTab(AI_CONSOLE_BOARD_KEY, tab.id, { draft: v }, aiAccountEpoch)}
                onConversationChange={(id, title) =>
                  updateAiTab(
                    AI_CONSOLE_BOARD_KEY,
                    tab.id,
                    id === undefined ? { conversationId: undefined, title: tr("New conversation") } : { conversationId: id, ...(title ? { title } : {}) },
                    aiAccountEpoch,
                  )
                }
                onTitleChange={(title) => updateAiTab(AI_CONSOLE_BOARD_KEY, tab.id, { title }, aiAccountEpoch)}
              />
            </div>
          );
        })}
      </section>
      <ContextMenu state={menu} onClose={() => setMenu(null)} />
    </div>
  );
}
