import { DESKTOP } from "../../ipc/env";
import { WEB } from "../../ipc/env";
import { confirmDialog } from "../../ui/dialogs";
import { DownloadProgress } from "../../ui/DownloadProgress";
import { formatBytes } from "../../ui/format";
import {
  IconCheckCircle,
  IconDownload,
  IconLoader,
  IconRefresh,
  IconRestart,
  IconXCircle,
} from "../../ui/icons";
import type { UpdateReleaseChannel } from "../../ipc/types";
import { RESTART_NOTE, restartErrorText } from "../../app/updateText";
import { UpdateLink } from "../../app/UpdateLink";
import {
  effectiveReleaseChannel,
  releasePageURL,
  updateInstallAllowed,
  updateVerdict,
  useUpdate,
  type UpdateVerdict,
} from "../../app/useUpdate";
import { t, translateMessage } from "../../i18n";

const CHANNEL_OPTIONS: ReadonlyArray<{ value: UpdateReleaseChannel; label: string }> = [
  { value: "stable", label: t("Stable") },
  { value: "rc", label: "RC" },
];

const RELEASES_PAGE = releasePageURL(null);

const RC_RISK_NOTE =
  t("RC builds are release candidates and may contain undiscovered bugs. This setting applies to this device only and is not synced. Switching back to stable does not downgrade; you stay on the current version until a newer stable release. Switch to the RC channel?");

function verdictBadge(verdict: UpdateVerdict): { text: string; tone: string } {
  switch (verdict) {
    case "checking":
      return { text: t("Checking"), tone: "" };
    case "uptodate":
      return { text: t("Up to date"), tone: "nx-badge-green" };
    case "available":
      return { text: t("Update available"), tone: "nx-badge-green" };
    case "unavailable":
      return { text: t("Update available · cannot be installed"), tone: "nx-badge-amber" };
    case "external":
      return { text: t("In-app updates are not supported"), tone: "" };
    case "check-failed":
      return { text: t("Check failed"), tone: "nx-badge-red" };
    default:
      return { text: t("Not checked"), tone: "" };
  }
}

// externalChannelNote says where updates come from on platforms that cannot install them inside the app.
function externalChannelNote(channel: string | undefined): string {
  if (channel === "app-store") return t("On iOS / iPadOS, updates come through TestFlight or the App Store.");
  return t("In-app updates aren't supported on this platform. Download the installer from the Releases page.");
}

export function UpdateCard() {
  const update = useUpdate();
  const { status, checking, checkError, install, readyVersion, restarting, restartError, restartFailure, readyApplied } =
    update;
  const verdict = updateVerdict(update);

  const envReason = WEB
    ? t("Server mode does not support in-app installation. Download manually from the Releases page.")
    : null;
  const installAllowed = updateInstallAllowed(status);
  const blockReason =
    (verdict === "available" || verdict === "unavailable") && !installAllowed
      ? (status?.unavailableReason ? translateMessage(status.unavailableReason) : null) || envReason || t("This environment does not support in-app installation")
      : null;
  const showInstall =
    verdict === "available" && installAllowed && !install.active && !readyVersion;
  const failReason = checkError || (status?.unavailableReason ? translateMessage(status.unavailableReason) : "") || t("Reason unknown");
  const releasePage = releasePageURL(status);
  // Android is told about a release like a desktop, but the user downloads and opens the APK outside the app.
  const apkURL = verdict === "unavailable" && status?.assetName.endsWith(".apk") ? status.downloadUrl : undefined;
  const hasUpdate = (verdict === "available" || verdict === "unavailable") && Boolean(status?.version);
  const badge = verdictBadge(apkURL ? "available" : verdict);
  const skipped = hasUpdate && status?.version === update.skippedVersion;
  const notes = hasUpdate ? status?.notes?.trim() ?? "" : "";
  const pendingVersion = verdict !== "external" ? status?.pendingVersion : undefined;
  const incompleteVersion = verdict !== "external" ? status?.incompleteVersion : undefined;
  const channel = effectiveReleaseChannel(update);
  // The channel only applies where the app itself checks for releases: not in server mode, not on iOS.
  const showChannel = DESKTOP && verdict !== "external";
  const runningRC = status?.runningPrerelease === true;

  const chooseChannel = async (next: UpdateReleaseChannel) => {
    if (next === channel || update.channelSaving) return;
    if (next === "rc" && !(await confirmDialog(RC_RISK_NOTE))) return;
    await update.setReleaseChannel(next);
  };

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconDownload size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Software update")}</span>
        <span className={`nx-badge ${badge.tone}`}>{badge.text}</span>
      </div>

      <p className="nx-hint mb-3">
        {verdict === "uptodate"
          ? t("Current version {version} · Already up to date", { version: status?.currentVersion ? `v${status.currentVersion}` : "…" })
          : t("Current version {version}", { version: status?.currentVersion ? `v${status.currentVersion}` : "…" })}
        {" · "}
        <a href="/THIRD_PARTY_NOTICES.txt" target="_blank" rel="noreferrer" className="underline">{t("Third-party licenses")}</a>
      </p>

      {showChannel && (
        <div className="mb-3" data-setting="update-channel">
          <div className="mb-1 flex flex-wrap items-center gap-2">
            <span className="text-[12.5px] text-neutral-200">{t("Update channel")}</span>
            <div className="nx-segment" role="group" aria-label={t("Update channel")}>
              {CHANNEL_OPTIONS.map((option) => (
                <button
                  key={option.value}
                  type="button"
                  className={`nx-segment-item ${channel === option.value ? "is-active" : ""}`}
                  aria-pressed={channel === option.value}
                  disabled={update.channelSaving}
                  onClick={() => void chooseChannel(option.value)}
                >
                  {option.label}
                </button>
              ))}
            </div>
          </div>
          <p className="nx-hint">
            {channel === "rc"
              ? t("The RC channel receives release candidates and stable releases. This device only.")
              : t("The stable channel receives official releases only. This device only.")}
          </p>
          {channel === "stable" && runningRC && (
            <p className="nx-hint mt-1 text-amber-300">
              {t("You are on an RC build. Choosing stable does not downgrade; you stay on this version until a newer stable release.")}
            </p>
          )}
          {update.channelError && (
            <p className="mt-1 text-[12px] text-red-300">{t("Failed to save the update channel: {channelError}", { channelError: update.channelError })}</p>
          )}
        </div>
      )}

      {(verdict === "available" || apkURL) && status && (
        <p className="mb-2 text-[12.5px] text-neutral-200">
          {t("New version v{version} available", { version: status.version })}
          {status.assetSize > 0 && <> · {t("Installer {size}", { size: formatBytes(status.assetSize) })}</>}
          {status.prerelease && <> · {t("RC candidate")}</>}
        </p>
      )}
      {hasUpdate && (
        <div className="mb-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-[12px] text-neutral-400">
          <UpdateLink href={releasePage}>{t("GitHub release page")}</UpdateLink>
          {skipped && (
            <span>
              {t("This version was skipped; you will not be reminded again")}{" "}
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" onClick={update.unskipVersion}>{t("Resume reminders")}</button>
            </span>
          )}
        </div>
      )}
      {notes && (
        <details className="mb-2 text-[12px] text-neutral-300" data-testid="update-notes">
          <summary className="cursor-pointer select-none text-neutral-400">{t("Release notes")}</summary>
          <div className="mt-1 max-h-48 overflow-auto whitespace-pre-wrap break-words rounded border border-neutral-800/60 p-2">{notes}</div>
        </details>
      )}
      {incompleteVersion && (
        <p className="mb-2 text-[12px] text-neutral-400">
          {t("v{incompleteVersion} has no installer for this platform.", { incompleteVersion })}
        </p>
      )}
      {pendingVersion && (
        <p className="mb-2 text-[12px] text-neutral-400">
          {t("v{pendingVersion} has been released, but the installer for this platform is still uploading. Check again later.", { pendingVersion })}
        </p>
      )}
      {verdict === "external" && (
        <p className="mb-2 text-[12.5px] text-neutral-300">
          {externalChannelNote(status?.channel)}
          {status?.channel !== "app-store" && <> <UpdateLink href={RELEASES_PAGE}>{t("Open the Releases page")}</UpdateLink></>}
        </p>
      )}
      {blockReason && (
        <p className={`mb-2 text-[12px] ${apkURL ? "text-neutral-300" : "text-amber-300"}`}>
          {blockReason}
          {!apkURL && (status?.downloadUrl || WEB) && (
            <>
              {" "}
              {/* In a browser the server's own package is not the user's: link the release page instead. */}
              {status?.downloadUrl && !WEB
                ? <UpdateLink href={status.downloadUrl}>{t("Download installer")}</UpdateLink>
                : <UpdateLink href={releasePage}>{t("Open the Releases page")}</UpdateLink>}
            </>
          )}
        </p>
      )}
      {verdict === "check-failed" && (
        <div className="nx-alert nx-alert-danger mb-2 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{t("Could not check for updates: {failReason}. Check your network, then choose \"Check now\".", { failReason })}</span>
        </div>
      )}

      <div className="flex flex-wrap items-center gap-2">
        {verdict !== "external" && (
          <button
            type="button"
            className="nx-btn nx-btn-outline nx-btn-sm"
            disabled={checking}
            aria-busy={checking}
            title={checking ? t("Checking for updates") : undefined}
            onClick={() => void update.check()}
          >
            {checking ? (
              <IconLoader size={12} className="animate-spin" />
            ) : (
              <IconRefresh size={12} />
            )}
            {checking ? t("Checking…") : t("Check now")}
          </button>
        )}
        {apkURL && (
          <UpdateLink href={apkURL} className="nx-btn nx-btn-success nx-btn-sm">
            <IconDownload size={12} />
            {t("Download APK")}
          </UpdateLink>
        )}
        {showInstall && (
          <button
            type="button"
            className="nx-btn nx-btn-success nx-btn-sm"
            onClick={() => void update.installUpdate()}
          >
            <IconDownload size={12} />
            {t("Download update")}
          </button>
        )}
        {hasUpdate && !skipped && !install.active && !readyVersion && status && (
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm"
            onClick={() => update.skipVersion(status.version)}
          >
            {t("Skip this version")}
          </button>
        )}
      </div>
      {showInstall && <p className="nx-hint mt-2">{t("After download and verification the app doesn't restart on its own; the update installs on restart. Restart and install now, or later.")}</p>}

      {install.active && (
        <>
          <DownloadProgress className="mt-3" label={install.phase === "install" ? t("Installing…") : install.phase === "verify" ? t("Verifying…") : t("Downloading…")}
            transferred={install.phase === "download" ? install.transferred : 0} total={install.phase === "download" ? install.total : 0} />
          {install.phase === "install" && <p className="nx-hint mt-1">{t("Replacing program files. Do not quit the app.")}</p>}
        </>
      )}

      {install.error && (
        <div className="nx-alert nx-alert-danger mt-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">
            {t("Install failed: {error}. Try \"Retry\"; if it still fails, download manually from the Releases page.", { error: install.error })}{" "}
            <UpdateLink href={releasePage}>{t("Open the Releases page")}</UpdateLink>
          </span>
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
            onClick={() => void update.installUpdate()}
          >
            {t("Retry")}
          </button>
        </div>
      )}

      {readyVersion && (
        <div className="nx-alert nx-alert-success mt-3 flex items-start gap-2">
          <IconCheckCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1">
            {readyApplied
              ? t("v{readyVersion} is installed. Restart the app to apply it.", { readyVersion })
              : t("v{readyVersion} has been downloaded and will be installed on restart.", { readyVersion })}
            <span className="mt-0.5 block text-neutral-400">{RESTART_NOTE}</span>
            {restartError && <span className="mt-0.5 block text-red-300">{restartErrorText(restartFailure, restartError)}</span>}
          </span>
          {DESKTOP && (
            <button
              type="button"
              className="nx-btn nx-btn-success nx-btn-sm shrink-0"
              disabled={restarting || install.active}
              aria-busy={restarting}
              onClick={() => void update.restart()}
            >
              <IconRestart size={12} />
              {restarting ? (readyApplied ? t("Restarting…") : t("Installing and restarting…")) : readyApplied ? t("Restart now") : t("Restart and install now")}
            </button>
          )}
        </div>
      )}
      {restartError && !readyVersion && (
        <div className="nx-alert nx-alert-danger mt-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{restartErrorText(restartFailure, restartError)}</span>
        </div>
      )}
    </section>
  );
}
