// Downloading remote files and folders into one picked local folder, keeping their structure. Not on Android,
// whose picker returns no folder path, and not in the browser, which has no writable folder target (WebKitGTK lacks the
// File System Access API): both keep per-file downloads and the tar.gz folder download.

import { isMac, isWindows } from "../../app/platform";
import { useUi } from "../../app/store";
import { fsApi, localFileApi } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import type { FileEntryDto } from "../../ipc/types";
import { askChoice, pickLocalFolder } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { isAndroidShell } from "../../ui/mobileDownload";
import { t } from "../../i18n";
import { takenNames, uniqueRemoteName, type TakenNames } from "./transferQueue";
import { enqueueDownloadBatch, type DownloadItem, type SkippedItem } from "./transferStore";

export type DownloadConflictPolicy = "skip" | "overwrite" | "newer" | "rename";

// The backend accepts 20000 folders per request and the picked folder itself is one of them, so a batch holds at
// most one entry fewer.
export const FOLDER_DOWNLOAD_MAX_ENTRIES = 19999;

interface RemoteFile {
  remotePath: string;
  // Path segments below the picked local folder.
  segments: string[];
  size: number;
  mtime: number;
}

interface RemoteTree {
  files: RemoteFile[];
  // Every folder to create, as segments below the picked local folder (empty folders included).
  dirs: string[][];
  skipped: SkippedItem[];
}

export type FolderDownloadOutcome =
  | { status: "cancelled" }
  | { status: "failed"; error: string }
  | { status: "queued"; queued: number; skipped: number; batchId: string | null };

export function folderDownloadAvailable(): boolean {
  // iOS picks a folder too and keeps its access for as long as the app runs, which the queue does not outlive either.
  return !WEB && !isAndroidShell();
}

function localCaseInsensitive(): boolean {
  return isWindows() || isMac();
}

// A remote name that is not a single plain local path segment would escape or reshape the target folder.
function unusableLocalName(name: string): boolean {
  if (name === "" || name === "." || name === ".." || /[\\/\0]/.test(name)) return true;
  if (isWindows() && (/[<>:"|?*]/.test(name) || /[. ]$/.test(name))) return true;
  if (isWindows() && WINDOWS_RESERVED_STEM.test(name.split(".")[0])) return true;
  return false;
}

// Device names Windows resolves to the device even with an extension (con.txt, NUL.tar.gz).
const WINDOWS_RESERVED_STEM = /^(con|prn|aux|nul|com[1-9\u00b9\u00b2\u00b3]|lpt[1-9\u00b9\u00b2\u00b3])$/i;

function unusableNameReason(name: string): string {
  if (isWindows() && WINDOWS_RESERVED_STEM.test(name.split(".")[0]) && !/[\\/\0<>:"|?*]/.test(name)) {
    return t("The name is a reserved Windows device name");
  }
  return t("Name cannot be used on this computer");
}

function localSeparator(root: string): string {
  return root.includes("\\") && !root.includes("/") ? "\\" : "/";
}

function joinLocal(root: string, segments: string[]): string {
  if (segments.length === 0) return root;
  const sep = localSeparator(root);
  return [root.replace(/[\\/]+$/, ""), ...segments].join(sep);
}

function aborted(signal?: AbortSignal): boolean {
  return signal?.aborted === true;
}

class FolderDownloadAborted extends Error {}

class FolderDownloadTooLarge extends Error {}

async function collectRemoteTree(sessionId: string, entries: FileEntryDto[], signal?: AbortSignal): Promise<RemoteTree> {
  const tree: RemoteTree = { files: [], dirs: [], skipped: [] };
  const skip = (remotePath: string, reason: string) => tree.skipped.push({ remotePath, localPath: "", reason });
  const visit = async (entry: FileEntryDto, prefix: string[]): Promise<void> => {
    if (aborted(signal)) throw new FolderDownloadAborted();
    if (tree.files.length + tree.dirs.length >= FOLDER_DOWNLOAD_MAX_ENTRIES) throw new FolderDownloadTooLarge();
    if (unusableLocalName(entry.name)) {
      skip(entry.path, unusableNameReason(entry.name));
      return;
    }
    const segments = [...prefix, entry.name];
    if (entry.kind === "file") {
      tree.files.push({ remotePath: entry.path, segments, size: entry.size, mtime: entry.mtime });
      return;
    }
    if (entry.kind === "symlink") {
      skip(entry.path, t("Symbolic links are not followed"));
      return;
    }
    if (entry.kind !== "dir") {
      skip(entry.path, t("Not a regular file"));
      return;
    }
    let children: FileEntryDto[];
    try {
      children = await fsApi.list(sessionId, entry.path);
    } catch (error) {
      skip(entry.path, t("Cannot list folder: {value}", { value: describeError(error) }));
      return;
    }
    tree.dirs.push(segments);
    for (const child of children) await visit(child, segments);
  };
  for (const entry of entries) await visit(entry, []);
  return tree;
}

interface LocalEntry {
  name: string;
  kind: string;
  size: number;
  mtimeMs: number;
}

interface LocalDir {
  kind: string;
  entries: LocalEntry[];
}

async function inspectLocalDirs(token: string, paths: string[]): Promise<Map<string, LocalDir>> {
  const listing = await localFileApi.listDirs(token, paths);
  return new Map(listing.dirs.map((dir) => [dir.path, { kind: dir.kind, entries: dir.entries }]));
}

async function askDownloadConflictPolicy(conflicts: number, sample: string): Promise<DownloadConflictPolicy | null> {
  const key = await askChoice(
    conflicts === 1
      ? t("\"{sample}\" already exists in the local folder. What should happen?", { sample })
      : t("{conflicts} items already exist in the local folder (for example \"{sample}\"). How should this download handle them?", { conflicts, sample }),
    {
      title: t("Download conflict"),
      level: "warning",
      choices: [
        { key: "skip", label: t("Skip"), hint: t("Keep the existing local file"), primary: true },
        { key: "newer", label: t("Overwrite if newer or a different size"), hint: t("Replace the local file only when the remote one is newer or a different size") },
        { key: "overwrite", label: t("Overwrite"), hint: t("Replace the local file with the remote one"), danger: true },
        { key: "rename", label: t("Keep both"), hint: t("Rename locally (e.g. a (1).txt) and download") },
      ],
    },
  );
  return key === "skip" || key === "newer" || key === "overwrite" || key === "rename" ? key : null;
}

function findLocal(entries: LocalEntry[] | undefined, name: string, caseInsensitive: boolean): LocalEntry | undefined {
  if (!entries) return undefined;
  const folded = caseInsensitive ? name.toLowerCase() : name;
  return entries.find((entry) => (caseInsensitive ? entry.name.toLowerCase() : entry.name) === folded);
}

// planFolderDownload maps the remote tree onto the picked local folder, settling every conflict with one answer.
async function planFolderDownload(root: string, token: string, tree: RemoteTree): Promise<{ ready: DownloadItem[]; skipped: SkippedItem[]; dirs: string[] } | null> {
  const ci = localCaseInsensitive();
  const skipped = [...tree.skipped];
  const dirPath = (segments: string[]) => joinLocal(root, segments);
  const neededDirs = new Map<string, string[]>();
  neededDirs.set(root, []);
  for (const segments of tree.dirs) {
    for (let depth = 1; depth <= segments.length; depth += 1) {
      const prefix = segments.slice(0, depth);
      neededDirs.set(dirPath(prefix), prefix);
    }
  }
  const local = await inspectLocalDirs(token, [...neededDirs.keys()]);
  // A folder the download needs is occupied by a file (or link) in the local tree: nothing below it can be written.
  const blocked = new Map<string, string>();
  for (const [path] of neededDirs) {
    const kind = local.get(path)?.kind;
    if (kind !== undefined && kind !== "dir" && kind !== "missing") blocked.set(path, kind);
  }
  const blockedAncestor = (segments: string[]) => {
    for (let depth = 0; depth < segments.length; depth += 1) {
      const path = dirPath(segments.slice(0, depth));
      if (blocked.has(path)) return path;
    }
    return null;
  };
  const taken = new Map<string, TakenNames>();
  const takenIn = (dir: string) => {
    let names = taken.get(dir);
    if (!names) {
      names = takenNames(
        (local.get(dir)?.entries ?? []).map((entry) => entry.name),
        ci,
      );
      taken.set(dir, names);
    }
    return names;
  };
  interface Conflict {
    file: RemoteFile;
    dir: string;
    existing: LocalEntry;
  }
  const ready: DownloadItem[] = [];
  const conflicts: Conflict[] = [];
  const claimed = new Map<string, TakenNames>();
  const claimedIn = (dir: string) => {
    let names = claimed.get(dir);
    if (!names) {
      names = takenNames([], ci);
      claimed.set(dir, names);
    }
    return names;
  };
  const claim = (dir: string, name: string) => {
    claimedIn(dir).add(name);
    takenIn(dir).add(name);
  };
  const renameInto = (dir: string, name: string) => {
    const names = takenIn(dir);
    const finalName = uniqueRemoteName(name, names);
    claim(dir, finalName);
    return joinLocal(dir, [finalName]);
  };
  for (const file of tree.files) {
    const parentSegments = file.segments.slice(0, -1);
    const name = file.segments[file.segments.length - 1];
    const dir = dirPath(parentSegments);
    const blocker = blockedAncestor(file.segments);
    if (blocker) {
      const reason = blocked.get(blocker) === "symlink"
        ? t("Local \"{blocker}\" is a symbolic link; nothing is written into it", { blocker })
        : t("Local \"{blocker}\" is not a folder", { blocker });
      skipped.push({ remotePath: file.remotePath, localPath: "", reason });
      continue;
    }
    if (claimedIn(dir).has(name)) {
      // Two remote names that fold to one local name (case-insensitive disk): keep both without asking.
      ready.push({ remotePath: file.remotePath, localPath: renameInto(dir, name) });
      continue;
    }
    const existing = findLocal(local.get(dir)?.entries, name, ci);
    if (existing) {
      conflicts.push({ file, dir, existing });
      claimedIn(dir).add(name);
      continue;
    }
    claim(dir, name);
    ready.push({ remotePath: file.remotePath, localPath: joinLocal(dir, [name]) });
  }
  if (conflicts.length > 0) {
    const policy = await askDownloadConflictPolicy(conflicts.length, conflicts[0].file.segments.join("/"));
    if (!policy) return null;
    for (const { file, dir, existing } of conflicts) {
      const name = file.segments[file.segments.length - 1];
      const target = joinLocal(dir, [name]);
      if (policy === "rename") {
        ready.push({ remotePath: file.remotePath, localPath: renameInto(dir, name) });
        continue;
      }
      if (policy === "skip") {
        skipped.push({ remotePath: file.remotePath, localPath: target, reason: t("Already exists locally") });
        continue;
      }
      if (existing.kind !== "file") {
        skipped.push({ remotePath: file.remotePath, localPath: target, reason: t("The local item with this name is not a regular file") });
        continue;
      }
      if (policy === "newer" && file.mtime <= existing.mtimeMs && file.size === existing.size) {
        skipped.push({ remotePath: file.remotePath, localPath: target, reason: t("Local file is already up to date") });
        continue;
      }
      ready.push({ remotePath: file.remotePath, localPath: joinLocal(dir, [existing.name]) });
    }
  }
  const dirs = [...neededDirs.entries()]
    .filter(([path, segments]) => local.get(path)?.kind !== "dir" && blockedAncestor([...segments, ""]) === null)
    .map(([path]) => path);
  return { ready, skipped, dirs };
}

function parentLocal(path: string): string {
  const index = Math.max(path.lastIndexOf("/"), path.lastIndexOf("\\"));
  return index > 0 ? path.slice(0, index) : path;
}

// downloadToFolder asks for one local folder and queues every selected file, and every file below the selected
// folders, as a download that keeps the remote structure.
export async function downloadToFolder(args: {
  sessionId: string;
  entries: FileEntryDto[];
  signal?: AbortSignal;
  // Offered as the toast button while the remote tree is being listed; it should abort signal.
  onCancel?: () => void;
}): Promise<FolderDownloadOutcome> {
  const pushToast = useUi.getState().pushToast;
  let root: string | null;
  try {
    root = await pickLocalFolder();
  } catch (error) {
    const message = t("Cannot choose a local folder: {value}", { value: describeError(error) });
    pushToast("error", message);
    return { status: "failed", error: message };
  }
  if (!root) return { status: "cancelled" };
  let token: string;
  try {
    const grant = await localFileApi.authorizeFolder(root);
    token = grant.token;
    root = grant.root;
  } catch (error) {
    const message = t("Cannot use the selected local folder: {value}", { value: describeError(error) });
    pushToast("error", message);
    return { status: "failed", error: message };
  }
  pushToast("info", t("Listing files to download…"), args.onCancel ? { label: t("Cancel"), onSelect: args.onCancel } : undefined);
  let tree: RemoteTree;
  try {
    tree = await collectRemoteTree(args.sessionId, args.entries, args.signal);
  } catch (error) {
    if (error instanceof FolderDownloadAborted) {
      pushToast("info", t("Download cancelled; local files are unchanged"));
      return { status: "cancelled" };
    }
    const message = error instanceof FolderDownloadTooLarge
      ? t("The selection has more than {limit} items; download it in smaller batches", { limit: FOLDER_DOWNLOAD_MAX_ENTRIES })
      : t("Failed to list remote files: {value}", { value: describeError(error) });
    pushToast("error", message);
    return { status: "failed", error: message };
  }
  if (aborted(args.signal)) {
    pushToast("info", t("Download cancelled; local files are unchanged"));
    return { status: "cancelled" };
  }
  let plan: Awaited<ReturnType<typeof planFolderDownload>>;
  try {
    plan = await planFolderDownload(root, token, tree);
  } catch (error) {
    const message = t("Cannot read local folder: {value}", { value: describeError(error) });
    pushToast("error", message);
    return { status: "failed", error: message };
  }
  if (!plan || aborted(args.signal)) {
    pushToast("info", t("Download cancelled; local files are unchanged"));
    return { status: "cancelled" };
  }
  let { ready } = plan;
  const skipped = plan.skipped;
  if (plan.dirs.length > 0) {
    let failed: { path: string; error: string }[];
    try {
      failed = (await localFileApi.createDirs(token, plan.dirs)).failed;
    } catch (error) {
      failed = plan.dirs.map((path) => ({ path, error: describeError(error) }));
    }
    if (failed.length > 0) {
      const failedPaths = failed.map((item) => item.path);
      const under = (path: string) => failedPaths.find((dir) => path === dir || path.startsWith(dir + localSeparator(root)));
      ready = ready.filter((item) => {
        const dir = under(parentLocal(item.localPath));
        if (!dir) return true;
        const reason = failed.find((entry) => entry.path === dir)?.error ?? "";
        skipped.push({ ...item, reason: t("Cannot create local folder \"{dir}\": {reason}", { dir, reason }) });
        return false;
      });
      pushToast("error", t("Some local folders could not be created: {value}", { value: failedPaths[0] }));
    }
  }
  if (ready.length === 0 && skipped.length === 0) {
    pushToast("info", t("The selection has no files to download; matching folders were created in {root}", { root }));
    return { status: "queued", queued: 0, skipped: 0, batchId: null };
  }
  const batchId = enqueueDownloadBatch(args.sessionId, ready, skipped);
  if (ready.length > 0) {
    pushToast(
      "success",
      skipped.length > 0
        ? t("Added {queued} downloads to {root}; {skipped}", { queued: ready.length, root, skipped: t("{count} items skipped", { count: skipped.length }) })
        : t("Added {queued} downloads to {root}", { queued: ready.length, root }),
    );
  }
  return { status: "queued", queued: ready.length, skipped: skipped.length, batchId };
}

// startFolderDownload is downloadToFolder with a cancel button on the listing toast, for menu call sites.
export function startFolderDownload(sessionId: string, entries: FileEntryDto[]): Promise<FolderDownloadOutcome> {
  const controller = new AbortController();
  return downloadToFolder({ sessionId, entries, signal: controller.signal, onCancel: () => controller.abort() });
}
