import type { AiConversationSummaryDto } from "../../../ipc/types";
import { IconBot, IconDownload, IconPanelRight, IconTrash } from "../../../ui/icons";
import { ConversationReadView } from "./ConversationReadView";
import type { ConversationRecord } from "./useConversationRecord";
import {
  conversationStatusBadge,
  conversationStatusLabel,
  conversationTitle,
  deleteConversationGuarded,
  exportConversationMarkdown,
  openConversationInDock,
  releaseDeletedConversation,
} from "./workbenchShared";
import { t } from "../../../i18n";

// ConversationPane is the read-only middle of the workbench: the selected conversation with its light actions.
// Continuing, confirming and stopping happen in the AI dock.
export function ConversationPane({
  summary,
  hostLabel,
  record,
  onDeleted,
}: {
  summary: AiConversationSummaryDto | null;
  hostLabel: string;
  record: ConversationRecord;
  onDeleted: (id: string) => void;
}) {
  if (!summary) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-2 p-6 text-center">
        <span className="nx-empty-icon">
          <IconBot size={19} />
        </span>
        <div className="nx-hint">{t("Select a conversation on the left to view it")}</div>
      </div>
    );
  }
  const running = summary.status === "running";
  const remove = async () => {
    if (await deleteConversationGuarded(summary)) {
      releaseDeletedConversation(summary.id);
      onDeleted(summary.id);
    }
  };
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col" data-testid="ai-workbench-conversation">
      <div className="flex shrink-0 flex-wrap items-center gap-1.5 border-b border-neutral-800/60 px-3 py-2">
        <div className="min-w-0 flex-1">
          <div className="truncate text-[13px] font-semibold text-neutral-100" title={conversationTitle(summary.title)}>
            {conversationTitle(summary.title)}
          </div>
          <div className="nx-hint flex items-center gap-1.5 truncate">
            <span className={`nx-badge ${conversationStatusBadge(summary.status)}`}>{conversationStatusLabel(summary.status)}</span>
            <span className="truncate">{hostLabel}</span>
          </div>
        </div>
        <button
          type="button"
          className="nx-btn nx-btn-primary nx-btn-xs"
          title={t("Continue this conversation in the AI sidebar")}
          onClick={() => openConversationInDock(summary.id, summary.title)}
        >
          <IconPanelRight size={12} />
          {t("Continue in sidebar")}
        </button>
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-xs"
          title={t("Export this conversation as a Markdown file")}
          onClick={() => void exportConversationMarkdown(summary, hostLabel)}
        >
          <IconDownload size={12} />
          {t("Export Markdown")}
        </button>
        <button
          type="button"
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Delete conversation")}
          aria-label={t("Delete conversation \"{value}\"", { value: conversationTitle(summary.title) })}
          onClick={() => void remove()}
        >
          <IconTrash size={12} />
        </button>
      </div>
      <ConversationReadView record={record} running={running} />
    </div>
  );
}
