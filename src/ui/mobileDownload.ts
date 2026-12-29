// Finished downloads in the native mobile shells. They have no save dialog: the backend writes into the app download
// directory, which iOS shows in the Files app. Android 11+ hides that directory from file managers, so a finished
// file is also published to the shared Downloads collection and can be handed to another app.

import { WEB } from "../ipc/env";
import { listenWailsEvent } from "../ipc/wails";
import { t } from "../i18n";

// The backend maps this marker, followed by a file name, to that file in the app download directory; the bare marker
// names the directory itself.
export const MOBILE_DOWNLOAD_PREFIX = "nexterm-mobile-download:";

// Where the Android bridge publishes files; the system may rename a file there, so only the folder is named.
export const ANDROID_PUBLIC_FOLDER = "Downloads/NexTerm";

// Ends every publish request the bridge accepted: {requestId, uri}, uri "" when the copy failed.
export const DOWNLOAD_PUBLISHED_EVENT = "common:downloadPublished";

// Requests to the native side (build/android res/raw/wails_bridge.js); each answers with a promise.
interface AndroidFileBridge {
  // Starts copying the file into Downloads/NexTerm in the background; false when the request is refused.
  publishDownload?: (requestId: string, path: string, name: string, mime: string) => Promise<boolean>;
  // Deletes a file of the app download directory and the folders that leaves empty.
  deleteDownload?: (path: string) => Promise<boolean>;
  // Opens the system share sheet; false when nothing could be opened.
  shareFile?: (pathOrUri: string, mime: string) => Promise<boolean>;
}

export interface DownloadShare {
  // The content URI of the published file, or its path in the app download directory when publishing failed.
  source: string;
  mime: string;
  published: boolean;
}

export function isAndroidShell(): boolean {
  return !WEB && typeof navigator !== "undefined" && /Android/i.test(navigator.userAgent);
}

export function isIOSShell(): boolean {
  return (
    !WEB &&
    typeof navigator !== "undefined" &&
    (/iPhone|iPad|iPod/i.test(navigator.userAgent) || (/Macintosh/i.test(navigator.userAgent) && navigator.maxTouchPoints > 1))
  );
}

function androidBridge(): AndroidFileBridge | undefined {
  return (window as unknown as { wails?: AndroidFileBridge }).wails;
}

export function canShareNative(): boolean {
  return typeof androidBridge()?.shareFile === "function" || isIOSShell();
}

const MIME_BY_EXTENSION: Record<string, string> = {
  csv: "text/csv",
  gif: "image/gif",
  gz: "application/gzip",
  htm: "text/html",
  html: "text/html",
  jpeg: "image/jpeg",
  jpg: "image/jpeg",
  json: "application/json",
  mp3: "audio/mpeg",
  mp4: "video/mp4",
  pdf: "application/pdf",
  png: "image/png",
  svg: "image/svg+xml",
  tgz: "application/gzip",
  txt: "text/plain",
  webp: "image/webp",
  xml: "text/xml",
  zip: "application/zip",
};

// Unknown types stay application/octet-stream: Android appends an extension to a name that does not match its type.
export function downloadMime(name: string): string {
  const extension = /\.([^.]+)$/.exec(name)?.[1].toLowerCase() ?? "";
  return Object.hasOwn(MIME_BY_EXTENSION, extension) ? MIME_BY_EXTENSION[extension] : "application/octet-stream";
}

let downloadDir: Promise<string> | null = null;

// mobileDownloadDir is the absolute app download directory, as the backend resolves it.
export function mobileDownloadDir(): Promise<string> {
  downloadDir ??= import("../ipc/commands")
    .then(({ localFileApi }) => localFileApi.authorizeFolder(MOBILE_DOWNLOAD_PREFIX))
    .then((grant) => grant.root)
    .catch((error: unknown) => {
      downloadDir = null;
      throw error;
    });
  return downloadDir;
}

// newMobileSaveTarget marks a new save. Its id keeps it apart from other saves of the same name: on Android it is a
// folder of the app download directory, on iOS the backend picks a free name for it.
export function newMobileSaveTarget(name: string): string {
  const id = Date.now().toString(36) + Array.from(crypto.getRandomValues(new Uint8Array(6)), (byte) => byte.toString(16).padStart(2, "0")).join("");
  return `${MOBILE_DOWNLOAD_PREFIX}dl-${id}/${name}`;
}

async function localFiles(): Promise<typeof import("../ipc/commands")["localFileApi"]> {
  return (await import("../ipc/commands")).localFileApi;
}

// The file name the backend gives a marked target (internal/platform/mobile_download.go).
function targetFileName(target: string): string {
  const name = target.slice(MOBILE_DOWNLOAD_PREFIX.length).split(/[\\/]/).filter(Boolean).pop() ?? "";
  return name === "" || name === "." || name === ".." ? "download" : name;
}

function publishedEvent(payload: unknown): { requestId?: unknown; uri?: unknown } {
  let value = payload;
  if (typeof value === "string") {
    try {
      value = JSON.parse(value) as unknown;
    } catch {
      return {};
    }
  }
  return value && typeof value === "object" ? value : {};
}

let requestSequence = 0;

// requestPublish resolves with the content URI, "" when publishing failed, or null when this device cannot publish
// (Android 8 and 9). There is no timeout: a large file may
// copy for minutes, and the bridge answers every request it accepted. Leaving the page settles it as well.
async function requestPublish(path: string, name: string, mime: string): Promise<string | null> {
  if (typeof androidBridge()?.publishDownload !== "function") return null;
  requestSequence += 1;
  const requestId = `${Date.now().toString(36)}-${requestSequence}`;
  let settle!: (uri: string) => void;
  const result = new Promise<string>((resolve) => {
    settle = resolve;
  });
  const onLeave = () => settle("");
  const off = await listenWailsEvent<unknown>(DOWNLOAD_PUBLISHED_EVENT, (payload) => {
    const event = publishedEvent(payload);
    if (event.requestId === requestId) settle(typeof event.uri === "string" ? event.uri : "");
  });
  window.addEventListener("pagehide", onLeave);
  try {
    if ((await androidBridge()?.publishDownload?.(requestId, path, name, mime)) !== true) return null;
    return await result;
  } finally {
    window.removeEventListener("pagehide", onLeave);
    off();
  }
}

// publishAndroidFile puts a file of the app download directory into Downloads/NexTerm; name may carry subfolders.
// The published copy then replaces the private one, unless keepPrivate says that path is still shown or used.
export async function publishAndroidFile(path: string, name: string, options: { keepPrivate?: boolean } = {}): Promise<DownloadShare> {
  try {
    await (await localFiles()).saveReady(path, name);
  } catch (error) {
    console.warn("[NexTerm] Failed to record a download", error);
  }
  return publishRecordedFile(path, name, options);
}

// publishRecordedFile is publishAndroidFile for a file the backend already lists as ready. The entry goes once the
// outcome is final; a copy that failed or was cut off keeps it, and the next start of the app tries again. Asking
// twice makes no second copy: the native side remembers what it published.
export async function publishRecordedFile(path: string, name: string, options: { keepPrivate?: boolean } = {}): Promise<DownloadShare> {
  const mime = downloadMime(name);
  let uri: string | null = "";
  try {
    uri = await requestPublish(path, name, mime);
  } catch (error) {
    console.warn("[NexTerm] Failed to publish a download", error);
  }
  if (uri && !options.keepPrivate) {
    try {
      await androidBridge()?.deleteDownload?.(path);
    } catch (error) {
      console.warn("[NexTerm] Failed to delete a published download", error);
    }
  }
  if (uri === null && !options.keepPrivate) {
    try {
      const released = await (await localFiles()).releaseSave(path);
      return { source: released.path, mime, published: false };
    } catch (error) {
      console.warn("[NexTerm] Failed to release a download", error);
    }
  } else if (uri !== "") {
    try {
      await (await localFiles()).settleSave(path, Boolean(uri) && !options.keepPrivate);
    } catch (error) {
      console.warn("[NexTerm] Failed to settle a download", error);
    }
  }
  return { source: uri || path, mime, published: Boolean(uri) };
}

const shares = new Map<string, DownloadShare>();

// takeDownloadShare returns, once, what finishMobileDownload learned about a target; undefined outside Android and iOS.
export function takeDownloadShare(target: string): DownloadShare | undefined {
  const share = shares.get(target);
  shares.delete(target);
  return share;
}

// finishMobileDownload completes a written mobile target and returns where the user finds the file.
export async function finishMobileDownload(target: string, name: string, options: { keepPrivate?: boolean } = {}): Promise<string> {
  const fileName = targetFileName(target);
  let path: string;
  try {
    ({ path } = await (await localFiles()).saveReady(target, fileName));
  } catch (error) {
    console.warn("[NexTerm] Failed to locate a finished download", error);
    return t("App downloads folder/{name}", { name });
  }
  // The Files app of iOS shows the file, under a free name when the wanted one was taken.
  if (!isAndroidShell()) {
    if (isIOSShell()) {
      shares.set(target, { source: path, mime: downloadMime(fileName), published: false });
    }
    return t("App downloads folder/{name}", { name: path.split("/").pop() || name });
  }
  const share = await publishRecordedFile(path, fileName, options);
  shares.set(target, share);
  if (share.published) return ANDROID_PUBLIC_FOLDER;
  const shown = share.source === path ? target.slice(MOBILE_DOWNLOAD_PREFIX.length) : share.source.split("/").pop();
  return t("App downloads folder/{name}", { name: shown || name });
}

export function canShareDownload(share: DownloadShare | undefined): share is DownloadShare {
  return share !== undefined && canShareNative();
}

async function pushToast(...args: Parameters<ReturnType<typeof import("../app/store").useUi.getState>["pushToast"]>): Promise<void> {
  const { useUi } = await import("../app/store");
  useUi.getState().pushToast(...args);
}

async function openShareSheet(share: DownloadShare): Promise<boolean> {
  try {
    if (isAndroidShell() && typeof androidBridge()?.shareFile === "function") {
      return (await androidBridge()?.shareFile?.(share.source, share.mime)) === true;
    }
    if (isIOSShell()) {
      return (await (await localFiles()).share(share.source)) === true;
    }
    if (typeof androidBridge()?.shareFile === "function") {
      return (await androidBridge()?.shareFile?.(share.source, share.mime)) === true;
    }
    return false;
  } catch (error) {
    console.warn("[NexTerm] Failed to share a download", error);
    return false;
  }
}

export function shareDownload(share: DownloadShare): void {
  void openShareSheet(share).then((opened) => {
    if (!opened) void pushToast("error", t("Cannot share this file: no app could open it"));
  });
}

// The toast action of a finished download; undefined where the file cannot be shared.
export function shareAction(share: DownloadShare | undefined): { label: string; onSelect: () => void } | undefined {
  return canShareDownload(share) ? { label: t("Share"), onSelect: () => shareDownload(share) } : undefined;
}

// shareMobileTarget completes a written mobile target and opens the native share sheet directly.
export async function shareMobileTarget(target: string, name: string): Promise<string | null> {
  if (!target.startsWith(MOBILE_DOWNLOAD_PREFIX)) return null;
  const path = await finishMobileDownload(target, name);
  const share = takeDownloadShare(target);
  if (!canShareDownload(share) || !(await openShareSheet(share))) {
    await pushToast("error", t("Cannot share this file: no app could open it"));
    return null;
  }
  return path;
}

// announceMobileSave completes a mobile target for a caller whose own message does not name the location. It does
// nothing for the paths a desktop save dialog returns. share: false leaves the share button out, for a file with a secret.
export async function announceMobileSave(target: string, name: string, options: { keepPrivate?: boolean; share?: boolean } = {}): Promise<void> {
  if (!target.startsWith(MOBILE_DOWNLOAD_PREFIX)) return;
  const path = await finishMobileDownload(target, name, options);
  const share = takeDownloadShare(target);
  await pushToast("success", t("Saved to {path}", { path }), options.share === false ? undefined : shareAction(share));
}
