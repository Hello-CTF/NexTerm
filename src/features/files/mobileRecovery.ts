// Work a page of the Android app picks up when it starts: saves the page before it could not finish, and messages of
// the document picker.

import { useUi } from "../../app/store";
import { t } from "../../i18n";
import { localFileApi } from "../../ipc/commands";
import type { MobileSave } from "../../ipc/generated/types";
import { listenWailsEvent } from "../../ipc/wails";
import { formatBytes } from "../../ui/format";
import { joinNames } from "../../ui/listText";
import { ANDROID_PUBLIC_FOLDER, isAndroidShell, publishRecordedFile, shareAction, type DownloadShare } from "../../ui/mobileDownload";
import { resumeRecordingPublish } from "../terminal/recordingPublish";

// The picker (MainActivity.copyUriToCache) copies the chosen documents. {names: [...]} could not be read.
export const PICK_FAILED_EVENT = "common:pickFailed";
// A large document is being copied: {name, size}.
export const PICK_PREPARING_EVENT = "common:pickPreparing";

const RECHECK_MS = 5000;
const MAX_NAMES = 3;

function nameList(names: string[]): string {
  const shown = joinNames(names.slice(0, MAX_NAMES));
  return names.length > MAX_NAMES ? t("{names} and {count} more", { names: shown, count: names.length - MAX_NAMES }) : shown;
}

async function finishSaves(saves: MobileSave[], wereActive: boolean): Promise<void> {
  const pushToast = useUi.getState().pushToast;
  const published: string[] = [];
  const kept: string[] = [];
  const interrupted: string[] = [];
  let share: DownloadShare | undefined;
  for (const save of saves) {
    if (save.state === "recording") {
      resumeRecordingPublish(save.tabId ?? "", save.path, save.name);
    } else if (save.state === "interrupted" || save.state === "failed") {
      // Only the page that started a download can resume it, and that page is gone.
      await localFileApi.settleSave(save.path, true).catch((error: unknown) => console.warn("[NexTerm] Failed to delete an incomplete download", error));
      // The user already knows of a download that failed or was cancelled before this page started.
      if (save.state === "interrupted" || wereActive) interrupted.push(save.name);
    } else {
      share = await publishRecordedFile(save.path, save.name);
      (share.published ? published : kept).push(save.name);
    }
  }
  if (published.length > 0) {
    pushToast("success", t("Finished saving {names} to {folder}", { names: nameList(published), folder: ANDROID_PUBLIC_FOLDER }), saves.length === 1 ? shareAction(share) : undefined);
  }
  if (kept.length > 0) {
    pushToast("error", t("Not copied to {folder}; still in the app folder: {names}", { names: nameList(kept), folder: ANDROID_PUBLIC_FOLDER }), saves.length === 1 ? shareAction(share) : undefined);
  }
  if (interrupted.length > 0) {
    pushToast("error", t("The download of {names} was interrupted when the app closed or reloaded; download it again", { names: nameList(interrupted) }));
  }
}

// recoverMobileSaves finishes the saves an earlier page or process left. It looks only at those present now: the
// ones that begin later belong to this page.
export async function recoverMobileSaves(): Promise<void> {
  let { saves } = await localFileApi.pendingSaves();
  for (let first = true; ; first = false) {
    // The backend may still be writing a file for the page before this one.
    const active = new Set(saves.filter((save) => save.state === "active").map((save) => save.path));
    await finishSaves(saves.filter((save) => save.state !== "active"), !first);
    if (active.size === 0) return;
    await new Promise((resolve) => window.setTimeout(resolve, RECHECK_MS));
    saves = (await localFileApi.pendingSaves()).saves.filter((save) => active.has(save.path));
  }
}

function eventObject(payload: unknown): Record<string, unknown> {
  let value = payload;
  if (typeof value === "string") {
    try {
      value = JSON.parse(value) as unknown;
    } catch {
      return {};
    }
  }
  return value && typeof value === "object" ? (value as Record<string, unknown>) : {};
}

export function installMobileFiles(): void {
  if (!isAndroidShell()) return;
  const pushToast = useUi.getState().pushToast;
  void listenWailsEvent<unknown>(PICK_FAILED_EVENT, (payload) => {
    const { names } = eventObject(payload);
    const failed = Array.isArray(names) ? names.filter((name): name is string => typeof name === "string") : [];
    if (failed.length > 0) pushToast("error", t("Could not read, so left out: {names}", { names: nameList(failed) }));
  }).catch(() => {});
  void listenWailsEvent<unknown>(PICK_PREPARING_EVENT, (payload) => {
    const { name, size } = eventObject(payload);
    if (typeof name === "string" && typeof size === "number") pushToast("info", t("Preparing {name} ({size})…", { name, size: formatBytes(size) }));
  }).catch(() => {});
  void recoverMobileSaves().catch((error: unknown) => console.warn("[NexTerm] Failed to finish earlier downloads", error));
}
