import { useEffect } from "react";
import { DESKTOP } from "../ipc/env";
import { ProgressBar } from "../ui/DownloadProgress";
import { IconClose, IconDownload, IconLoader } from "../ui/icons";
import { useUi } from "./store";
import { useUpdate } from "./useUpdate";
import { installPhaseLabel, RESTART_NOTE, restartErrorText } from "./updateText";
import { t } from "../i18n";
import { showSettingsSection } from "../features/settings/settingsNavigation";

const BANNER_CLASS =
  "nx-banner flex min-h-[30px] shrink-0 items-center gap-2 border-b border-neutral-800/60 bg-neutral-900 px-3 text-xs text-neutral-300";

// updateCardInView: the settings card shows the same failure in place, and on a phone a toast would lie on top of it.
function updateCardInView(): boolean {
  const card = document.getElementById("settings-update");
  if (!card || card.checkVisibility?.({ visibilityProperty: true }) === false) return false;
  const box = card.getBoundingClientRect();
  return box.width > 0 && box.height > 0 && box.bottom > 0 && box.top < window.innerHeight;
}

export function UpdateBanner({ onOpenSettings }: { onOpenSettings: () => void }) {
  const {
    status, readyVersion, skippedVersion, dismissedVersion, restartDeferred, install,
    dismissVersion, deferRestart, restart, restarting, restartError, restartFailure, readyApplied,
  } = useUpdate();
  const installError = install.error;
  useEffect(() => {
    if (installError && !updateCardInView()) useUi.getState().pushToast("error", t("Update installation failed: {installError}", { installError }));
  }, [installError]);
  // A restart that discards the package also drops the restart offer, so the reason would otherwise vanish with it.
  useEffect(() => {
    if (restartError && !updateCardInView()) useUi.getState().pushToast("error", restartErrorText(restartFailure, restartError));
  }, [restartError, restartFailure]);
  if (!DESKTOP) return null;
  if (install.active) {
    const percent =
      install.total > 0
        ? Math.min(100, Math.round((install.transferred / install.total) * 100))
        : 0;
    // Verifying and installing have no measurable progress: the bar is indeterminate.
    const measured = install.phase === "download" && install.total > 0;
    return (
      <div className={BANNER_CLASS} role="region" aria-label={t("Software update")}>
        <IconLoader size={13} className="shrink-0 animate-spin text-blue-300" />
        <span className="shrink-0">
          {installPhaseLabel(install.phase)}{" "}
          <span className="font-medium text-neutral-100">v{status?.version || ""}</span>
        </span>
        <ProgressBar className="w-32 shrink-0" label={install.phase === "download" ? t("Download progress") : t("Installation progress")}
          transferred={measured ? install.transferred : 0} total={measured ? install.total : 0} />
        <span className="min-w-0 truncate text-neutral-400">
          {measured ? `${percent}%` : t("Please wait")}
        </span>
      </div>
    );
  }
  const version = status?.available ? status.version : "";
  if (readyVersion) {
    if (restartDeferred) return null;
    return (
      <div className={BANNER_CLASS} role="region" aria-label={t("Software update")}>
        <IconDownload size={13} className="shrink-0 text-green-300" />
        <span className="min-w-0 truncate" title={RESTART_NOTE}>
          {readyApplied
            ? t("v{readyVersion} installed; restart the app to apply", { readyVersion })
            : t("v{readyVersion} downloaded; installs on restart", { readyVersion })}
        </span>
        {restartError && <span className="min-w-0 truncate text-red-300" title={restartError}>{restartErrorText(restartFailure, restartError)}</span>}
        <div className="nx-spacer" />
        <button
          type="button"
          className="nx-btn nx-btn-success nx-btn-sm shrink-0"
          disabled={restarting}
          title={RESTART_NOTE}
          onClick={() => void restart()}
        >
          {restarting ? (readyApplied ? t("Restarting…") : t("Installing and restarting…")) : readyApplied ? t("Restart now") : t("Restart and install now")}
        </button>
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
          disabled={restarting}
          onClick={deferRestart}
        >
          {t("Later")}
        </button>
      </div>
    );
  }
  if (!version || skippedVersion === version || dismissedVersion === version) return null;
  return (
    <div className={BANNER_CLASS} role="region" aria-label={t("Software update")}>
      <IconDownload size={13} className="shrink-0 text-blue-300" />
      <span className="min-w-0 truncate">
        {t("New version available")} <span className="font-medium text-neutral-100">v{version}</span>
        {status?.prerelease ? t(" (RC candidate)") : ""}
        {status?.currentVersion ? t(" · Current v{currentVersion}", { currentVersion: status.currentVersion }) : ""}
      </span>
      <div className="nx-spacer" />
      <button
        type="button"
        className="nx-btn nx-btn-success nx-btn-sm shrink-0"
        onClick={() => {
          onOpenSettings();
          showSettingsSection("settings-update");
        }}
      >
        {t("View update")}
      </button>
      <button
        type="button"
        className="nx-icon-btn nx-icon-btn-sm shrink-0"
        aria-label={t("Don't remind me again until next launch")}
        title={t("Don't remind me again until next launch")}
        onClick={() => dismissVersion(version)}
      >
        <IconClose size={12} />
      </button>
    </div>
  );
}
