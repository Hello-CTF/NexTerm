import { useState } from "react";
import { IconSearch, IconClock, IconHistory, IconChevronUp, IconChevronDown, IconClose, IconRefresh, IconTrash, IconDownload } from "../../../ui/icons";
import { ConversationArchiveDialog } from "../workbench/ConversationArchiveDialog";
import type { AiChatCtx } from "./aiChatCtx";
import { formatDateTime, t } from "../../../i18n";
import { isImeEnter } from "../../../ui/imeEnter";
import { labeled } from "../../../ui/listText";

export function AiChatTopBar({ ctx }: { ctx: AiChatCtx }) {
  const { searchOpen, setSearchOpen, backgroundTaskTotal, tasksOpen, setTasksOpen, historyOpen, toggleHistory, searchQuery, setSearchQuery, jumpToMatch, searchMatches, matchCursor, historyStatus, historyError, loadConversations, conversations, openConversation, runStatusByConv, deleteConversation } = ctx;
  const [archiveOpen, setArchiveOpen] = useState(false);
  // The export starts from this workspace's host, like the workspace's AI history; the dialog can widen it.
  const hostAssetId = ctx.boardWorkspace?.kind === "session" ? ctx.boardWorkspace.assetId ?? null : null;
  return (
    <>
      <div className="nx-panel-head flex h-[32px] shrink-0 items-center gap-1 border-b border-neutral-800/60 px-2 [@media(max-height:480px)]:h-7">
        <div className="nx-spacer" />
        <button
          className={`nx-icon-btn nx-icon-btn-sm ${searchOpen ? "is-active" : ""}`}
          title={t("Search conversation")}
          aria-label={t("Search conversation")}
          aria-expanded={searchOpen}
          onClick={() => setSearchOpen((v) => !v)}
        >
          <IconSearch size={14} />
        </button>
        {/* Always offered, so the panel can explain what will appear there before anything exists. */}
        <button
          className={`nx-btn nx-btn-ghost nx-btn-xs ${tasksOpen ? "is-active" : ""}`}
          title={t("Background tasks created by the AI (scheduled tasks, watches, sub-agents). View and stop them here.")}
          aria-label={
            backgroundTaskTotal > 0 ? t("Background tasks, {backgroundTaskTotal} in total", { backgroundTaskTotal }) : t("Background tasks")
          }
          aria-expanded={tasksOpen}
          onClick={() => setTasksOpen((v) => !v)}
        >
          <IconClock size={13} />
          {t("Background tasks")}
          {backgroundTaskTotal > 0 && <span className="nx-badge nx-badge-amber">{backgroundTaskTotal}</span>}
        </button>
        <button
          className={`nx-btn nx-btn-ghost nx-btn-xs ${historyOpen ? "is-active" : ""}`}
          title={t("Terminal history")}
          aria-expanded={historyOpen}
          onClick={toggleHistory}
        >
          <IconHistory size={13} />
          {t("History")}
        </button>
      </div>

      {searchOpen && (
        <div className="flex shrink-0 items-center gap-1 border-b border-neutral-800/60 px-2 py-1">
          <input
            className="nx-input nx-input-sm min-w-0 flex-1"
            placeholder={t("Search conversation, Enter for next, Shift+Enter for previous")}
            aria-label={t("Search conversation")}
            value={searchQuery}
            autoFocus
            onChange={(e) => setSearchQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !isImeEnter(e)) {
                e.preventDefault();
                jumpToMatch(e.shiftKey ? -1 : 1);
              } else if (e.key === "Escape") {
                e.preventDefault();
                setSearchOpen(false);
              }
            }}
          />
          <span className="shrink-0 font-mono text-[10.5px] text-neutral-500" aria-live="polite">
            {searchQuery.trim()
              ? searchMatches.length > 0
                ? `${matchCursor >= 0 ? matchCursor + 1 : 0}/${searchMatches.length}`
                : t("No matches")
              : ""}
          </span>
          <button
            className="nx-icon-btn shrink-0"
            title={t("Previous match (Shift+Enter)")}
            aria-label={t("Previous match")}
            disabled={searchMatches.length === 0}
            onClick={() => jumpToMatch(-1)}
          >
            <IconChevronUp size={12} />
          </button>
          <button
            className="nx-icon-btn shrink-0"
            title={t("Next match (Enter)")}
            aria-label={t("Next match")}
            disabled={searchMatches.length === 0}
            onClick={() => jumpToMatch(1)}
          >
            <IconChevronDown size={12} />
          </button>
          <button
            className="nx-icon-btn shrink-0"
            title={t("Close search")}
            aria-label={t("Close search")}
            onClick={() => setSearchOpen(false)}
          >
            <IconClose size={11} />
          </button>
        </div>
      )}

      {historyOpen && (
        <div className="max-h-[40%] shrink-0 overflow-y-auto border-b border-neutral-800/60 bg-neutral-900/60 p-1.5">
          <div className="flex justify-end px-1 pb-1">
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-xs"
              title={t("Batch export AI conversations")}
              onClick={() => setArchiveOpen(true)}
            >
              <IconDownload size={11} />
              {t("Export…")}
            </button>
          </div>
          {historyStatus === "loading" ? (
            <div className="nx-hint px-2 py-3 text-center text-[11.5px]">{t("Loading terminal history…")}</div>
          ) : historyStatus === "error" ? (
            <div className="px-2 py-3 text-center">
              <div className="nx-hint text-red-300">{labeled(t("Failed to load terminal history"), historyError ?? "")}</div>
              <button
                className="nx-btn nx-btn-ghost nx-btn-xs mt-1.5"
                onClick={() => void loadConversations()}
              >
                <IconRefresh size={11} />
                {t("Retry")}
              </button>
            </div>
          ) : conversations.length === 0 ? (
            <div className="nx-hint px-2 py-3 text-center text-[11.5px]">{t("No terminal history yet")}</div>
          ) : (
            conversations.map((c) => (
              <div key={c.id} className="flex items-center gap-0.5">
                <button
                  className="nx-menu-item flex-1"
                  title={c.title || t("(unnamed conversation)")}
                  onClick={() => void openConversation(c.id, c.title)}
                >
                  <span className="nx-menu-label">{c.title || t("(unnamed conversation)")}</span>
                  <span className="nx-menu-hint">
                    {c.updatedAt ? formatDateTime(c.updatedAt) : ""}
                  </span>
                </button>
                {runStatusByConv[c.id] && (
                  <span
                    className={`nx-badge shrink-0 ${runStatusByConv[c.id] === "running" ? "nx-badge-amber" : "nx-badge-purple"}`}
                    title={runStatusByConv[c.id] === "running" ? t("This chat has a running AI task") : t("This chat has an interrupted AI task waiting to be resumed")}
                  >
                    {runStatusByConv[c.id] === "running" ? t("Running") : t("Pending resume")}
                  </span>
                )}
                <button
                  className="nx-icon-btn nx-icon-btn-sm shrink-0"
                  title={t("Delete \"{value}\"", { value: c.title || t("(unnamed conversation)") })}
                  aria-label={t("Delete conversation \"{value}\"", { value: c.title || t("(unnamed conversation)") })}
                  onClick={() => void deleteConversation(c)}
                >
                  <IconTrash size={12} />
                </button>
              </div>
            ))
          )}
        </div>
      )}
      {archiveOpen && (
        <ConversationArchiveDialog
          assetId={hostAssetId}
          hostName={hostAssetId ? ctx.boardWorkspace?.title || hostAssetId : ""}
          allowAllHosts
          onClose={() => setArchiveOpen(false)}
        />
      )}
    </>
  );
}
