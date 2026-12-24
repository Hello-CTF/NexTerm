import { useSessionSummary } from "../store";
import { IconLock, IconNetwork, IconServer } from "../../ui/icons";
import { type SyncStatusSummary, type VaultStatusSummary } from "./useStatusBarState";
import { t } from "../../i18n";
import { joinNames } from "../../ui/listText";
import { rich } from "../../ui/richText";

export interface StatusBarProps {
  vaultStatus: VaultStatusSummary;
  sync: SyncStatusSummary;
  onOpenVaultProtection: () => void;
  onOpenSyncSettings: () => void;
  onRetryVaultStatus?: () => void;
}

const ITEM = "nx-statusbar-truncate flex items-center gap-1.5 text-amber-300 hover:text-[var(--nx-fg-warning)]";

// The status bar only shows what the user can act on: a healthy vault and a normal sync state render nothing.
export function StatusBar({ vaultStatus, sync, onOpenVaultProtection, onOpenSyncSettings, onRetryVaultStatus }: StatusBarProps) {
  const { total: sessionCount, connected: connectedSessions, idle: idleSessions, background: backgroundSessions, detail } = useSessionSummary();
  const otherNotes = [
    idleSessions > 0 ? t("{idleSessions} idle", { idleSessions }) : "",
    backgroundSessions > 0 ? t("{backgroundSessions} in background", { backgroundSessions }) : "",
  ].filter(Boolean);
  return (
    <footer className="nx-statusbar flex h-[25px] shrink-0 items-center gap-3 border-t border-neutral-800/60 bg-neutral-950 px-3 text-[11px] text-neutral-500">
      <div className="nx-statusbar-info">
        <span className="flex items-center gap-1.5" title={detail || undefined}>
          <IconServer size={11} />
          {rich(t("{sessions} sessions", { count: sessionCount }), { sessions: <strong className="font-medium text-neutral-300">{sessionCount}</strong> })}
          <span className="text-neutral-700">·</span>
          <span
            className={
              connectedSessions > 0
                ? "flex items-center gap-1.5 text-green-300"
                : "flex items-center gap-1.5"
            }
          >
            <span className="nx-dot" />
            {rich(t("{connected} connected", { count: connectedSessions }), { connected: <strong className="font-medium">{connectedSessions}</strong> })}
            {otherNotes.length > 0 ? (
              <span
                className="text-neutral-500"
                title={t("Idle: no open terminals, disconnects automatically after 30 minutes; Background: background sessions are still running")}
              >
                {" "}{t("(also {join})", { join: joinNames(otherNotes) })}</span>
            ) : null}
          </span>
        </span>
        {vaultStatus.attention === "uninitialized" ? (
          <button type="button" className={ITEM} title={t("Turn on password protection in \"Settings → Credential protection\"")} onClick={onOpenVaultProtection}>
            <IconLock size={11} />
            {t("Credential vault not initialized · Turn on protection")}
          </button>
        ) : vaultStatus.attention === "locked" ? (
          <button type="button" className={ITEM} title={t("Enter the protection password to use saved credentials")} onClick={onOpenVaultProtection}>
            <IconLock size={11} />
            {t("Credential vault locked · Unlock")}
          </button>
        ) : vaultStatus.attention === "unknown" && onRetryVaultStatus ? (
          <button type="button" className={ITEM} title={t("Failed to read credential vault status; select to retry")} onClick={onRetryVaultStatus}>
            <IconLock size={11} />
            {t("Credential vault status unknown · Retry")}
          </button>
        ) : null}
      </div>
      <div className="nx-statusbar-side" data-required={sync.signInAgain || sync.showWarnings || undefined}>
        {sync.signInAgain && (
          <button type="button" className={ITEM} title={sync.title} onClick={onOpenSyncSettings}>
            <IconNetwork size={11} />
            {t("Not syncing · Sign in")}
          </button>
        )}
        {sync.failed ? (
          <button
            type="button"
            className="nx-statusbar-truncate flex items-center gap-1.5 text-red-300 hover:text-red-200"
            title={sync.title}
            onClick={onOpenSyncSettings}
          >
            <IconNetwork size={11} />
            {t("Sync failed · View")}
          </button>
        ) : null}
        {sync.showWarnings && (
          <button
            type="button"
            className="nx-badge nx-badge-amber shrink-0"
            title={sync.warnings.join("\n")}
            onClick={onOpenSyncSettings}
          >
            {t("Sync warnings {length}", { length: sync.warnings.length })}
          </button>
        )}
      </div>
    </footer>
  );
}
