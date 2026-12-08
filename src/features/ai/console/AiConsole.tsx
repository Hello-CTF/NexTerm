import { useEffect, useRef, useState, useSyncExternalStore, type DragEvent as ReactDragEvent } from "react";
import { AI_CONSOLE_BOARD_KEY, useUi, type AiDockTab } from "../../../app/store";
import { aiApi } from "../../../ipc/commands";
import { ContextMenu, type ContextMenuState } from "../../../ui/ContextMenu";
import { IconClose, IconPlus } from "../../../ui/icons";
import { clipText } from "../../../ui/textClip";
import { useAiTabNeedsInput } from "../aiNeedsInput";
import { closeAiTabGuarded } from "../aiTabClose";
import { AiChatTab } from "../panel/AiChatTab";
import { aiTabBusyIds, getAiTabBusyVersion, subscribeAiTabBusy } from "../runOwnership";
import { t as tr } from "../../../i18n";

const DRAG_AI_ASSISTANT = "application/x-nexterm-ai-assistant";
const MAX_TITLE = 80;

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
}

function AssistantRow(props: AssistantRowProps) {
  const { tab, selected, editing, dropEdge } = props;
  useSyncExternalStore(subscribeAiTabBusy, getAiTabBusyVersion);
  const running = aiTabBusyIds.has(tab.id);
  const needsYou = useAiTabNeedsInput(tab.id);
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
        aria-label={running ? tr("AI 正在回答") : tr("空闲")}
        data-running={running ? "true" : "false"}
      />
      {editing ? (
        <input
          className="nx-input nx-input-sm min-w-0 flex-1"
          aria-label={tr("助手名称")}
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
          {tr("需要你")}
        </span>
      )}
      <button
        type="button"
        className="nx-tab-close shrink-0"
        aria-label={tr("关闭助手 {title}", { title: tab.title })}
        title={tr("关闭助手")}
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
  useSyncExternalStore(subscribeAiTabBusy, getAiTabBusyVersion);

  useEffect(() => {
    ensureAiBoard(AI_CONSOLE_BOARD_KEY);
  }, [ensureAiBoard, board]);

  const tabs = board?.tabs ?? [];
  const selectedId = board?.activeTabId ?? tabs[tabs.length - 1]?.id ?? null;

  const handleNew = () => {
    const blank = tabs.find((tab) => !tab.conversationId && !(tab.draft ?? "").trim() && !aiTabBusyIds.has(tab.id));
    if (blank) setActiveAiTab(AI_CONSOLE_BOARD_KEY, blank.id);
    else addAiTab(AI_CONSOLE_BOARD_KEY);
  };

  const releaseRename = async (tab: AiDockTab) => {
    const epoch = useUi.getState().aiAccountEpoch;
    let title = tr("新对话");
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
    <div className="flex h-full min-h-0 flex-col bg-neutral-950 sm:flex-row" data-ai-console="">
      <aside
        className="flex shrink-0 flex-col border-b border-neutral-800/60 sm:w-60 sm:border-b-0 sm:border-r"
        aria-label={tr("AI 助手列表")}
      >
        <div className="nx-panel-head flex h-[38px] shrink-0 items-center gap-1.5 border-b border-neutral-800/60 px-3">
          <span className="text-[12.5px] font-semibold text-neutral-100">{tr("AI 助手")}</span>
          <div className="nx-spacer" />
          <button
            type="button"
            className="nx-icon-btn nx-icon-btn-sm"
            title={tr("新建助手")}
            aria-label={tr("新建助手")}
            onClick={handleNew}
          >
            <IconPlus size={13} />
          </button>
        </div>
        <div
          role="tablist"
          aria-orientation="vertical"
          aria-label={tr("AI 助手列表")}
          className="flex max-h-40 min-h-0 flex-1 flex-col gap-0.5 overflow-y-auto p-1.5 sm:max-h-none"
        >
          {tabs.map((tab) => (
            <AssistantRow
              key={tab.id}
              tab={tab}
              selected={tab.id === selectedId}
              editing={editingId === tab.id}
              dropEdge={dropTarget?.id === tab.id ? (dropTarget.before ? "before" : "after") : null}
              onSelect={() => setActiveAiTab(AI_CONSOLE_BOARD_KEY, tab.id)}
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
                    { kind: "item", label: tr("重命名"), onSelect: () => setEditingId(tab.id) },
                    {
                      kind: "item",
                      label: tr("上移"),
                      disabled: index <= 0,
                      onSelect: () => moveAiTab(AI_CONSOLE_BOARD_KEY, index, index - 1),
                    },
                    {
                      kind: "item",
                      label: tr("下移"),
                      disabled: index < 0 || index >= tabs.length - 1,
                      onSelect: () => moveAiTab(AI_CONSOLE_BOARD_KEY, index, index + 1),
                    },
                    { kind: "separator" },
                    { kind: "item", label: tr("关闭"), onSelect: () => void closeAiTabGuarded(AI_CONSOLE_BOARD_KEY, tab) },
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

      <section className="flex min-h-0 min-w-0 flex-1 flex-col" aria-label={tr("AI 助手对话")}>
        <div className="nx-panel-head flex h-[38px] shrink-0 items-center gap-1.5 border-b border-neutral-800/60 px-3">
          <span className="min-w-0 truncate text-[12.5px] font-semibold text-neutral-100">
            {tabs.find((tab) => tab.id === selectedId)?.title ?? tr("AI 助手")}
          </span>
          <span className="shrink-0 text-[11px] text-neutral-500" title={tr("可操作所有主机；请在对话中说明要操作哪台主机")}>
            {tr("所有主机")}
          </span>
          {takeover && (
            <span className="nx-badge nx-badge-red">
              <span className="nx-dot nx-dot-pulse" />
              {tr("接管中")}
            </span>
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
                    id === undefined ? { conversationId: undefined, title: tr("新对话") } : { conversationId: id, ...(title ? { title } : {}) },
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
