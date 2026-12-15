import { t } from "../../i18n";
// SyncScopeBadge marks where a setting is kept: "sync" follows the signed-in account to its other devices, "local"
// stays on this device. It replaces per-setting sentences saying the same thing.
export function SyncScopeBadge({ scope }: { scope: "sync" | "local" }) {
  return scope === "sync" ? (
    <span className="nx-badge" title={t("Syncs to other devices after sign-in")} data-sync-scope="sync">
      {t("Sync")}
    </span>
  ) : (
    <span className="nx-badge" title={t("Saved on this machine only; not synced with the account")} data-sync-scope="local">
      {t("This computer")}
    </span>
  );
}
