import { useMemo, useState, type CSSProperties } from "react";
import { aiWorkbenchTab, useUi } from "../../../app/store";
import type { AiConversationFilter } from "../../../ipc/types";
import { IconDownload, IconGlobe, IconRefresh } from "../../../ui/icons";
import { ResizeHandle } from "../../../ui/ResizeHandle";
import { usePaneWidth } from "../../../ui/usePaneWidth";
import { useHostLabeler } from "../../hosts/hostLabel";
import { ConversationArchiveDialog } from "./ConversationArchiveDialog";
import { ConversationList } from "./ConversationList";
import { ConversationPane } from "./ConversationPane";
import { useConversationPages } from "./useConversationPages";
import { useSelectedConversation } from "./useSelectedConversation";
import { t } from "../../../i18n";

const HOST_AI_LIST_WIDTH = { min: 200, max: 560, default: 280 };

// HostAiHistoryPanel is the AI workbench of one host workspace: only the conversations whose scope names this host,
// without filters. "Go to global view" opens the global workbench in the tools workspace with this host preselected.
export function HostAiHistoryPanel({ visible, assetId }: { visible: boolean; assetId?: string }) {
  const label = useHostLabeler();
  const hostName = assetId ? label(assetId) || assetId : "";
  const filter = useMemo<AiConversationFilter | null>(() => (assetId ? { assetId } : null), [assetId]);
  const pages = useConversationPages(filter, visible);
  const selection = useSelectedConversation(pages, visible);
  const [archiveOpen, setArchiveOpen] = useState(false);
  const [listWidth, setListWidth] = usePaneWidth("host-ai-history-list", HOST_AI_LIST_WIDTH);

  const openGlobal = () => useUi.getState().addTab(aiWorkbenchTab(assetId));

  return (
    <div className="flex h-full min-h-0 flex-col" data-testid="host-ai-history">
      <div className="flex shrink-0 items-center gap-1.5 border-b border-neutral-800/60 px-3 py-1.5">
        <span className="min-w-0 flex-1 truncate text-[12.5px] font-medium text-neutral-200">
          {t("AI conversations on {host} ({count})", { host: hostName, count: pages.total })}
        </span>
        <button type="button" className="nx-icon-btn nx-icon-btn-sm" title={t("Refresh")} aria-label={t("Refresh conversation list")} onClick={pages.reload}>
          <IconRefresh size={12} />
        </button>
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-xs"
          title={t("Batch export this host's AI conversations")}
          disabled={!assetId}
          onClick={() => setArchiveOpen(true)}
        >
          <IconDownload size={12} />
          {t("Batch export")}
        </button>
        <button
          type="button"
          className="nx-btn nx-btn-outline nx-btn-xs"
          title={t("Open the global AI workbench to see conversations across all hosts")}
          onClick={openGlobal}
        >
          <IconGlobe size={12} />
          {t("Go to global view")}
        </button>
      </div>
      <div className="flex min-h-0 flex-1 flex-col md:flex-row">
        <div
          className="flex min-h-0 flex-col border-b border-neutral-800/60 max-md:max-h-[45vh] md:w-[min(var(--nx-ai-history-list-w),50%)] md:shrink-0 md:border-b-0 md:border-r"
          style={{ "--nx-ai-history-list-w": `${listWidth}px` } as CSSProperties}
          data-testid="host-ai-history-list"
        >
          <ConversationList
            pages={pages}
            selectedId={selection.summary?.id ?? null}
            onSelect={(item) => selection.select(item)}
            emptyText={t("This host has no AI conversations yet")}
          />
        </div>
        <div className="hidden md:block">
          <ResizeHandle
            side="left"
            width={listWidth}
            min={HOST_AI_LIST_WIDTH.min}
            max={HOST_AI_LIST_WIDTH.max}
            defaultWidth={HOST_AI_LIST_WIDTH.default}
            onChange={setListWidth}
            label={t("Resize conversation list")}
          />
        </div>
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          <ConversationPane summary={selection.summary} hostLabel={hostName} record={selection.record} onDeleted={selection.deleted} />
        </div>
      </div>
      {archiveOpen ? (
        <ConversationArchiveDialog
          assetId={assetId ?? null}
          hostName={hostName}
          allowAllHosts={false}
          onClose={() => setArchiveOpen(false)}
        />
      ) : null}
    </div>
  );
}
