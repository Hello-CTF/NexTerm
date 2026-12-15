import { DESKTOP } from "../ipc/env";
import { askChoice } from "../ui/dialogs";
import { getUpdateState, useUpdateStore } from "./useUpdate";
import { t } from "../i18n";

// Never prompt when the current version is not trustworthy: for dev builds (Version="dev") and the CI placeholder (0.0.0),
// the backend isNewerVersion is always true, so without this guard every startup would prompt.
export function isReleaseVersion(version: string): boolean {
  const value = version.trim().replace(/^v/, "");
  if (!value || value === "dev" || value === "0.0.0") return false;
  return /^\d+(\.\d+){0,2}(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$/.test(
    value,
  );
}

// promptUpdateIfNeeded runs only after the startup check: later periodic checks surface an update through the
// banner alone, so a dialog never interrupts work in progress. An update the app cannot install itself is left to
// the banner and settings, which explain why and link the package.
export async function promptUpdateIfNeeded(): Promise<void> {
  if (!DESKTOP) return;
  const state = getUpdateState();
  const status = state.status;
  if (!status?.available || !status.version || !status.canInstall) return;
  if (state.install.active || state.readyVersion) return;
  if (!isReleaseVersion(status.currentVersion)) return;
  if (status.version === state.skippedVersion) return;
  if (status.version === state.remindedVersion) return;
  // Record before prompting: re-entry during await will not prompt twice for the same version; only one prompt per launch.
  useUpdateStore.setState({ remindedVersion: status.version });
  const choice = await askChoice(
    status.prerelease
      ? t("New version available v{version} (RC release candidate, current v{currentVersion})", { version: status.version, currentVersion: status.currentVersion })
      : t("New version available v{version} (current v{currentVersion})", { version: status.version, currentVersion: status.currentVersion }),
    {
      title: t("Software update"),
      level: "info",
      choices: [
        { key: "update", label: t("Update"), hint: t("Download v{version} and install on restart", { version: status.version }), primary: true },
        { key: "skip", label: t("Skip this version"), hint: t("Do not remind me about this version") },
        { key: "later", label: t("Remind me later") },
      ],
    },
  );
  // "later" is equivalent to null (Esc/cancel): closes only this time, writes no preference.
  if (choice === "update") void getUpdateState().installUpdate();
  else if (choice === "skip") getUpdateState().skipVersion(status.version);
}
