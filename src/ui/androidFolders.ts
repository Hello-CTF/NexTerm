// Whole folders in the Android app: the document picker for uploads and the shared Downloads folder for downloads. The
// native side is build/android DocumentFolders.java and DownloadFolders.java.

import { ownError } from "./errorText";
import { ANDROID_PUBLIC_FOLDER, publishAndroidFile, type DownloadShare } from "./mobileDownload";
import { t } from "../i18n";

interface AndroidFolderBridge {
  // {token, name}, null when nothing was picked, {error: "unavailable"} without a picker.
  pickFolder?: () => Promise<unknown>;
  listFolder?: (token: string) => Promise<unknown>;
  // {path} of a copy in the app cache, or {error}.
  copyDocument?: (token: string, index: number) => Promise<unknown>;
  cancelDocument?: (token: string, index: number) => Promise<unknown>;
  releaseFolder?: (token: string) => Promise<unknown>;
  downloadFolderState?: (name: string) => Promise<unknown>;
  createDownloadFolder?: (path: string) => Promise<unknown>;
}

function bridge(): AndroidFolderBridge {
  return (window as unknown as { wails?: AndroidFolderBridge }).wails ?? {};
}

// A file of a picked folder, which has no path until it is copied.
export interface AndroidDocument {
  folder: string;
  index: number;
  name: string;
}

export interface AndroidFolder {
  token: string;
  name: string;
}

export interface AndroidFolderListing {
  files: { document: AndroidDocument; relativePath: string; size: number; mtimeMs: number }[];
  emptyDirs: string[];
  skipped: { path: string; reason: string }[];
}

export async function pickAndroidFolder(): Promise<AndroidFolder | null> {
  const picked = (await bridge().pickFolder?.()) as { token?: unknown; name?: unknown; error?: unknown } | null | undefined;
  if (picked === undefined || picked?.error) throw ownError(t("This device has no folder picker"));
  return typeof picked?.token === "string" && typeof picked.name === "string" ? { token: picked.token, name: picked.name } : null;
}

export async function releaseAndroidFolder(token: string): Promise<void> {
  await bridge().releaseFolder?.(token);
}

// Names come from a document provider, which is another app.
function safeRelativePath(path: string): boolean {
  return path.split("/").every((segment) => segment !== "" && segment !== "." && segment !== ".." && !segment.includes("\0"));
}

function skipReason(reason: unknown): string {
  if (reason === "name") return t("The name cannot be used");
  if (reason === "virtual") return t("The cloud document has no file to upload");
  return t("Could not be read");
}

export async function listAndroidFolder(token: string, maxEntries: number): Promise<AndroidFolderListing> {
  const listed = (await bridge().listFolder?.(token)) as {
    files?: [string, number, number][];
    emptyDirs?: string[];
    skipped?: { path: string; reason: string }[];
    tooMany?: boolean;
  } | null | undefined;
  if (listed?.tooMany) throw ownError(t("The folder has more than {limit} items; upload it in smaller parts", { limit: maxEntries }));
  if (!listed || !Array.isArray(listed.files)) throw ownError(t("Could not be read"));
  const result: AndroidFolderListing = {
    files: [],
    emptyDirs: (listed.emptyDirs ?? []).filter(safeRelativePath),
    skipped: (listed.skipped ?? []).map((item) => ({ path: item.path, reason: skipReason(item.reason) })),
  };
  listed.files.forEach(([path, size, mtimeMs], index) => {
    if (safeRelativePath(path)) {
      result.files.push({ document: { folder: token, index, name: path.slice(path.lastIndexOf("/") + 1) }, relativePath: path, size: Math.max(0, size), mtimeMs });
    } else {
      result.skipped.push({ path, reason: skipReason("name") });
    }
  });
  return result;
}

// copyAndroidDocument copies the document into the app cache; the caller discards the copy. An abort rejects like a
// cancelled transfer.
export async function copyAndroidDocument(document: AndroidDocument, signal: AbortSignal): Promise<string> {
  const cancelled = () => Object.assign(new Error("cancelled"), { code: "cancelled" });
  if (signal.aborted) throw cancelled();
  const abort = () => void bridge().cancelDocument?.(document.folder, document.index);
  signal.addEventListener("abort", abort);
  let copied: { path?: unknown; error?: unknown } | null | undefined;
  try {
    copied = (await bridge().copyDocument?.(document.folder, document.index)) as typeof copied;
  } finally {
    signal.removeEventListener("abort", abort);
  }
  if (typeof copied?.path === "string") return copied.path;
  if (signal.aborted || copied?.error === "cancelled") throw cancelled();
  if (copied?.error === "space") throw ownError(t("Not enough free space on this device to prepare the file"));
  throw ownError(t("The file could not be read; it may have been moved or deleted"));
}

const claimedFolders = new Set<string>();

// planPublicFolder names a downloaded folder in Downloads/NexTerm so that it does not mix with one that is there.
// null says that this device keeps downloads in the app folder.
export async function planPublicFolder(name: string): Promise<string | null> {
  for (let n = 0; n < 1000; n += 1) {
    const candidate = n === 0 ? name : `${name} (${n})`;
    const state = await bridge().downloadFolderState?.(candidate);
    if (state !== "free" && state !== "taken") return null;
    if (state === "free" && !claimedFolders.has(candidate)) {
      claimedFolders.add(candidate);
      return candidate;
    }
  }
  return null;
}

export async function createPublicFolder(path: string): Promise<boolean> {
  return (await bridge().createDownloadFolder?.(path)) === true;
}

// finishFolderFile completes one file of a folder download. An empty publishName keeps it in the app folder.
export async function finishFolderFile(path: string, publishName: string): Promise<{ where: string; share?: DownloadShare }> {
  if (publishName === "") {
    const { localFileApi } = await import("../ipc/commands");
    await localFileApi.settleSave(path, false);
    return { where: path };
  }
  const share = await publishAndroidFile(path, publishName);
  if (!share.published) return { where: share.source, share };
  const folder = publishName.includes("/") ? `/${publishName.slice(0, publishName.lastIndexOf("/"))}` : "";
  return { where: `${ANDROID_PUBLIC_FOLDER}${folder}`, share };
}

// discardFolderFile deletes what an unfinished file of a folder download left.
export async function discardFolderFile(path: string): Promise<void> {
  const { localFileApi } = await import("../ipc/commands");
  await localFileApi.settleSave(path, true);
}
