import type { UpdateInstallPhase } from "./useUpdate";
import { t } from "../i18n";

// A restart quits and relaunches the app: temporary terminals live in the app process and end, while durable
// terminals run in the detached terminal component and keep running.
export const RESTART_NOTE = t("Restarting closes and reopens NexTerm: temporary terminals end, and persistent terminals keep running.");

// restartErrorText words a failed restart by what it left behind: an installed update that only needs the app
// reopened ("relaunch"), or otherwise nothing installed.
export function restartErrorText(failure: "apply" | "relaunch" | null, error: string): string {
  if (failure === "relaunch") return t("Restart failed: {restartError}. Quit and reopen the app manually.", { restartError: error });
  return t("Update not installed: {error}", { error });
}

export function installPhaseLabel(phase: UpdateInstallPhase | null): string {
  if (phase === "verify") return t("Verifying");
  if (phase === "install") return t("Installing");
  return t("Downloading");
}
