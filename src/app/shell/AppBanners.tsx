import { useEffect, useState } from "react";
import { useUi, type Workspace } from "../store";
import { layoutRestoreStatus, reviewPendingLayoutRestore, subscribeLayoutRestore } from "../layout";
import { useNewerLayoutNotice } from "../newerLayoutNotice";
import { TakeoverBanner } from "../TakeoverBanner";
import { UpdateBanner } from "../UpdateBanner";
import { DekUnlockBanner } from "../DekUnlockBanner";
import { WorkspaceRestoreBanner } from "../../features/terminal/WorkspaceRestoreBanner";
import { t } from "../../i18n";

export interface AppBannersProps {
  ws: Workspace | null | undefined;
  onOpenSettings: () => void;
  onPickOtherAsset: () => void;
}

// AppBanners stacks the account, update, restore and deleted-target notices under the workspace strip.
export function AppBanners({ ws, onOpenSettings, onPickOtherAsset }: AppBannersProps) {
  const closeWorkspace = useUi((s) => s.closeWorkspace);
  const [layoutRestore, setLayoutRestore] = useState(layoutRestoreStatus);
  useEffect(() => subscribeLayoutRestore(() => setLayoutRestore(layoutRestoreStatus())), []);
  const newerLayout = useNewerLayoutNotice();
  return (
    <>
      <TakeoverBanner />
      <UpdateBanner onOpenSettings={onOpenSettings} />
      <DekUnlockBanner />
      {layoutRestore.pending && !layoutRestore.preview && (
        <div role="status" className="flex shrink-0 flex-wrap items-center gap-2 border-b border-blue-500/30 bg-blue-950/30 px-4 py-2 text-xs text-blue-100">
          <span>{t("{count} workspaces in the account are waiting for restore confirmation; this machine will not overwrite the server layout for now.", { count: layoutRestore.count })}</span>
          <button type="button" className="nx-btn-ghost" onClick={() => void reviewPendingLayoutRestore()}>
            {t("View and restore")}
          </button>
        </div>
      )}
      {newerLayout !== null && (
        <div role="alert" className="flex shrink-0 flex-wrap items-center gap-2 border-b border-amber-500/30 bg-amber-950/30 px-4 py-2 text-xs text-amber-300">
          <span>
            {t("The account layout was saved by a newer version (format v{newerLayout}), so layout sync is paused. Please upgrade NexTerm.", { newerLayout })}
          </span>
        </div>
      )}
      {/* The slot gives the restore notice a class that does not depend on the interface language, for the compact
          and hidden layouts in mobile-shell.css. */}
      <div className="nx-restore-banner contents">
        <WorkspaceRestoreBanner />
      </div>
      {ws?.deletedTarget && (
        <div role="alert" className="flex shrink-0 flex-wrap items-center gap-2 border-b border-amber-500/30 bg-amber-950/30 px-4 py-2 text-xs text-amber-300">
          <span>{t("The asset for \"{title}\" has been deleted. Existing tabs can still be viewed, but this workspace cannot reconnect.", { title: ws.title })}</span>
          <button type="button" className="nx-btn-ghost" onClick={onPickOtherAsset}>
            {t("Choose another asset")}
          </button>
          <button type="button" className="nx-btn-ghost" onClick={() => void closeWorkspace(ws.id)}>
            {t("Close workspace")}
          </button>
        </div>
      )}
    </>
  );
}
