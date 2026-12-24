import { askChoice, pickLocalFolder } from "../../ui/dialogs";
import { WEB } from "../../ipc/env";
import { localFileApi, type LocalFolderListDto } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { listAndroidFolder, pickAndroidFolder, releaseAndroidFolder, type AndroidDocument, type AndroidFolder } from "../../ui/androidFolders";
import { isAndroidShell } from "../../ui/mobileDownload";
import { describeError } from "../../ui/errorText";
import type { FileEntryDto } from "../../ipc/types";
import { packExtractSupported, packUploadAndExtract } from "./folderPackUpload";
import { dropLocalFiles, dropUploadFiles, enqueueFolderUpload, sessionConflictCaseInsensitive } from "./transferActions";
import { takenNames, uniqueRemoteName, type TakenNames } from "./transferQueue";
import { t } from "../../i18n";
import { joinNames } from "../../ui/listText";
import { formatBytes } from "../../ui/format";

export interface FolderFileEntry {
  // file is present when the entry came from browser File APIs (drop / webkitdirectory picker);
  // native-picker entries carry only localPath and read their bytes through localFileApi.
  file?: File;
  // document is a file of a folder picked on Android, which has no path until its upload starts.
  document?: AndroidDocument;
  // relativePath is below the folder root (e.g. "sub/a.txt"); the upload target is
  // joinPath(dir, folderName) + relativePath, and folderPackUpload tar entries use it as-is.
  relativePath: string;
  localPath: string;
  size: number;
  mtimeMs: number;
}

export interface FolderSelection {
  folderName: string;
  files: FolderFileEntry[];
  // relative to the folder root, same convention as FolderFileEntry.relativePath
  emptyDirs: string[];
  // Entries that cannot be uploaded, with the reason.
  skipped?: { path: string; reason: string }[];
}

// The limit of DocumentFolders.java, the same as for a folder download.
const FOLDER_UPLOAD_MAX_ENTRIES = 19999;

interface PendingFolderFile {
  file: File;
  relativePath: string;
}

interface PendingFolder {
  folderName: string;
  files: PendingFolderFile[];
  emptyDirs: string[];
}

interface FolderFlowArgs {
  sessionId: string;
  dir: string;
  knownSiblings?: FileEntryDto[];
  onSettled?: () => void;
}

async function readAllEntries(dir: FileSystemDirectoryEntry): Promise<FileSystemEntry[]> {
  const reader = dir.createReader();
  const all: FileSystemEntry[] = [];
  for (;;) {
    const batch = await new Promise<FileSystemEntry[]>((resolve, reject) =>
      reader.readEntries(resolve, reject),
    );
    if (batch.length === 0) return all;
    all.push(...batch);
  }
}

async function walkEntry(
  entry: FileSystemEntry,
  prefix: string,
  files: PendingFolderFile[],
  emptyDirs: string[],
): Promise<void> {
  if (entry.isFile) {
    const file = await new Promise<File>((resolve, reject) =>
      (entry as FileSystemFileEntry).file(resolve, reject),
    );
    files.push({ file, relativePath: prefix + entry.name });
    return;
  }
  if (!entry.isDirectory) return;
  const rel = prefix + entry.name;
  const children = await readAllEntries(entry as FileSystemDirectoryEntry);
  for (const child of children) await walkEntry(child, `${rel}/`, files, emptyDirs);
  if (children.length === 0) emptyDirs.push(rel);
}

async function pendingFoldersFromDrop(
  dt: DataTransfer,
): Promise<{ folders: PendingFolder[]; looseFiles: File[] } | null> {
  const items = Array.from(dt.items ?? []);
  if (items.length === 0) return null;
  // DataTransfer items go stale once the drop handler returns; read them synchronously here.
  const extracted = items.map((item) => ({
    entry: typeof item.webkitGetAsEntry === "function" ? item.webkitGetAsEntry() : null,
    file: typeof item.getAsFile === "function" ? item.getAsFile() : null,
  }));
  if (!extracted.some((x) => x.entry?.isDirectory)) {
    // Without webkitGetAsEntry (WebKitGTK) a dropped folder surfaces only as a 0-byte typeless
    // File named after it, indistinguishable from a real empty file; skip those and name them.
    if (items.some((item) => typeof item.webkitGetAsEntry !== "function")) {
      const files = extracted.map((x) => x.file).filter((file): file is File => file !== null);
      const skipped = files.filter((file) => file.size === 0 && file.type === "");
      if (skipped.length > 0) {
        const shown = skipped.slice(0, 3).map((file) => file.name);
        if (skipped.length > 3) shown.push(t("and {length} more", { length: skipped.length }));
        useUi.getState().pushToast(
          "info",
          t("Skipped {length} unrecognized items ({join}): this platform does not support dragging folders, so use \"Upload folder\"", { length: skipped.length, join: joinNames(shown) }),
        );
        return { folders: [], looseFiles: files.filter((file) => file.size > 0 || file.type !== "") };
      }
    }
    return null;
  }
  const folders: PendingFolder[] = [];
  const looseFiles: File[] = [];
  for (const { entry, file } of extracted) {
    if (entry?.isDirectory) {
      const files: PendingFolderFile[] = [];
      const emptyDirs: string[] = [];
      await walkEntry(entry, "", files, emptyDirs);
      folders.push({ folderName: entry.name, files, emptyDirs });
    } else if (file) {
      looseFiles.push(file);
    }
  }
  return { folders, looseFiles };
}

function pendingFolderFromPicker(files: File[]): PendingFolder | null {
  let root: string | null = null;
  const out: PendingFolderFile[] = [];
  for (const file of files) {
    const rel = file.webkitRelativePath || "";
    const slash = rel.indexOf("/");
    if (slash <= 0) return null;
    const segment = rel.slice(0, slash);
    if (root === null) root = segment;
    if (segment !== root) return null;
    out.push({ file, relativePath: rel });
  }
  return root ? { folderName: root, files: out, emptyDirs: [] } : null;
}

function pickFolderInput(): Promise<File[] | null> {
  if (typeof document === "undefined") return Promise.resolve(null);
  return new Promise((resolve) => {
    const input = document.createElement("input");
    input.type = "file";
    input.setAttribute("webkitdirectory", "");
    input.style.position = "fixed";
    input.style.left = "-9999px";
    input.style.width = "1px";
    input.style.height = "1px";
    document.body.appendChild(input);

    let settled = false;
    const finish = (files: File[] | null) => {
      if (settled) return;
      settled = true;
      window.removeEventListener("focus", onFocus);
      input.remove();
      resolve(files);
    };

    input.addEventListener("change", () =>
      finish(input.files && input.files.length > 0 ? Array.from(input.files) : null),
    );

    const onFocus = () => {
      window.setTimeout(() => {
        if (!input.files || input.files.length === 0) finish(null);
      }, 800);
    };
    window.addEventListener("focus", onFocus);

    input.click();
  });
}

// Neither the browser nor a desktop webview exposes paths of picked or dropped files; entries keep their File, whose
// content each upload sends (or stages, in the browser) when its turn comes, and pack mode reads bytes from it.
function materializeFolder(pending: PendingFolder): FolderSelection {
  const stripRoot = (rel: string) => rel.slice(pending.folderName.length + 1);
  const emptyDirs = pending.emptyDirs.map(stripRoot).filter((rel) => rel.length > 0);
  const files: FolderFileEntry[] = pending.files.map(({ file, relativePath }) => ({
    file,
    relativePath: stripRoot(relativePath),
    localPath: "",
    size: file.size,
    mtimeMs: file.lastModified,
  }));
  return { folderName: pending.folderName, files, emptyDirs };
}

function packProgressToast(folderName: string): (transferred: number, total: number) => void {
  const pushToast = useUi.getState().pushToast;
  let last = 0;
  return (transferred, total) => {
    if (total <= 0) return;
    const pct = Math.floor((transferred / total) * 100);
    if (pct >= 100 || pct < last + 25) return;
    last = pct;
    pushToast(
      "info",
      t("Packaged upload of \"{folderName}\": {pct}% ({value} / {value2})", { folderName, pct, value: formatBytes(transferred), value2: formatBytes(total) }),
    );
  };
}

async function chooseUploadMode(
  sessionId: string,
  selection: FolderSelection,
): Promise<"perFile" | "pack" | null> {
  const total = selection.files.reduce((sum, f) => sum + f.size, 0);
  const kind = useUi.getState().sessions.find((s) => s.id === sessionId)?.kind ?? "";
  const key = await askChoice(
    t("Upload folder \"{folderName}\": {length} files, {value} in total", { folderName: selection.folderName, length: selection.files.length, value: formatBytes(total) }),
    {
      title: t("Upload folder"),
      choices: [
        {
          key: "perFile",
          label: t("Upload file by file"),
          hint: t("Default method; failed tasks can be retried individually"),
          primary: true,
        },
        ...(packExtractSupported(kind) && !selection.files.some((f) => f.document)
          ? [
              {
                key: "pack",
                label: t("Pack as tar, upload and extract automatically"),
                hint: t("Faster. Files with the same name are overwritten, and a file and a directory with the same name replace each other (tar semantics). Requires tar on the remote side."),
              },
            ]
          : []),
      ],
    },
  );
  return key === "perFile" || key === "pack" ? key : null;
}

// uploadFolderSelection reports whether the queue took the files over.
async function uploadFolderSelection(
  args: FolderFlowArgs & { selection: FolderSelection },
): Promise<boolean> {
  const { selection } = args;
  const pushToast = useUi.getState().pushToast;
  const kind = useUi.getState().sessions.find((s) => s.id === args.sessionId)?.kind ?? "";
  if (kind === "winrm") {
    const bad = [
      selection.folderName,
      ...selection.files.map((f) => f.relativePath),
      ...selection.emptyDirs,
    ].find((n) => n.includes("\\"));
    if (bad) {
      pushToast(
        "error",
        t("Cannot upload to a Windows session: the name \"{bad}\" contains a backslash, which the remote side treats as a path separator. Rename it and upload again.", { bad }),
      );
      return false;
    }
  }

  if (selection.files.length > 0) {
    const mode = await chooseUploadMode(args.sessionId, selection);
    if (!mode) {
      pushToast("info", t("Upload canceled; all files left unchanged"));
      return false;
    }
    if (mode === "pack") {
      try {
        pushToast("info", t("Packing and uploading \"{folderName}\"…", { folderName: selection.folderName }));
        const target = await packUploadAndExtract({
          sessionId: args.sessionId,
          dir: args.dir,
          folderName: selection.folderName,
          files: selection.files,
          emptyDirs: selection.emptyDirs,
          onProgress: packProgressToast(selection.folderName),
        });
        pushToast(
          "success",
          t("Uploaded and extracted to {target} ({length} files)", { target, length: selection.files.length }),
        );
      } catch (e) {
        pushToast("error", t("Packaged upload failed: {value}", { value: describeError(e) }));
      } finally {
        args.onSettled?.();
      }
      return false;
    }
  }

  try {
    return await enqueueFolderUpload({
      sessionId: args.sessionId,
      dir: args.dir,
      folderName: selection.folderName,
      files: selection.files,
      emptyDirs: selection.emptyDirs,
      skipped: selection.skipped,
      knownSiblings: args.knownSiblings,
    });
  } catch (e) {
    pushToast("error", t("Upload failed: {value}", { value: describeError(e) }));
  } finally {
    args.onSettled?.();
  }
  return false;
}

// Desktop folder upload from a known local path, shared by the native folder picker and the
// native OS drop: the backend walks the folder so per-file upload gets real localPaths.
export async function dropNativeFolderUpload(
  args: FolderFlowArgs & { folderPath: string },
): Promise<void> {
  const { folderPath, ...flow } = args;
  let listing: LocalFolderListDto;
  try {
    listing = await localFileApi.listFolder(folderPath);
  } catch (e) {
    useUi.getState().pushToast("error", t("Failed to read local folder: {value}", { value: describeError(e) }));
    return;
  }
  const selection: FolderSelection = {
    folderName: listing.name,
    files: listing.files.map((f) => ({
      relativePath: f.relativePath,
      localPath: f.localPath,
      size: f.size,
      mtimeMs: f.mtimeMs,
    })),
    emptyDirs: listing.emptyDirs,
  };
  await uploadFolderSelection({ ...flow, selection });
}

// Desktop folder picking goes through the native folder dialog plus the local_folder_list IPC:
// the webview never exposes OS paths of picked files, so the backend walks the picked folder and
// per-file upload gets real localPaths end to end. Returns false when the native dialog is
// unavailable (e.g. mobile shells), falling back to the webkitdirectory picker whose File objects
// upload by content.
async function pickNativeFolderUpload(args: FolderFlowArgs): Promise<boolean> {
  let picked: string | null;
  try {
    picked = await pickLocalFolder();
  } catch {
    return false;
  }
  if (!picked) return true;
  await dropNativeFolderUpload({ ...args, folderPath: picked });
  return true;
}

// Two entries of one folder may have the same name in a document provider, or on a host that ignores case; the later
// one would replace the earlier.
function separateNames(files: FolderFileEntry[], caseInsensitive: boolean): FolderFileEntry[] {
  const taken = new Map<string, TakenNames>();
  return files.map((file) => {
    const slash = file.relativePath.lastIndexOf("/") + 1;
    const dir = file.relativePath.slice(0, slash);
    const name = file.relativePath.slice(slash);
    const folded = caseInsensitive ? dir.toLowerCase() : dir;
    let names = taken.get(folded);
    if (!names) taken.set(folded, (names = takenNames([], caseInsensitive)));
    const free = names.has(name) ? uniqueRemoteName(name, names) : name;
    names.add(free);
    return free === name ? file : { ...file, relativePath: dir + free };
  });
}

async function pickAndroidFolderUpload(args: FolderFlowArgs): Promise<void> {
  const pushToast = useUi.getState().pushToast;
  let folder: AndroidFolder | null = null;
  let queued = false;
  try {
    folder = await pickAndroidFolder();
    if (!folder) return;
    const { token } = folder;
    pushToast("info", t("Reading \"{folderName}\"…", { folderName: folder.name }), {
      label: t("Cancel"),
      onSelect: () => void releaseAndroidFolder(token),
    });
    const listing = await listAndroidFolder(token, FOLDER_UPLOAD_MAX_ENTRIES);
    const files = listing.files.map(({ document, relativePath, size, mtimeMs }) => ({ document, relativePath, size, mtimeMs, localPath: "" }));
    queued = await uploadFolderSelection({
      ...args,
      selection: {
        folderName: folder.name,
        files: separateNames(files, sessionConflictCaseInsensitive(args.sessionId)),
        emptyDirs: listing.emptyDirs,
        skipped: listing.skipped,
      },
    });
    if (listing.skipped.length > 0 && queued) {
      pushToast("error", t("{count} items of the folder cannot be uploaded; the transfer list shows why", { count: listing.skipped.length }));
    }
  } catch (e) {
    pushToast("error", t("Failed to read local folder: {value}", { value: describeError(e) }));
  } finally {
    if (folder && !queued) await releaseAndroidFolder(folder.token);
  }
}

export async function pickFolderUpload(args: FolderFlowArgs): Promise<void> {
  if (isAndroidShell()) {
    await pickAndroidFolderUpload(args);
    return;
  }
  if (!WEB && (await pickNativeFolderUpload(args))) return;
  const picked = await pickFolderInput();
  if (!picked) return;
  const pending = pendingFolderFromPicker(picked);
  if (!pending) {
    useUi.getState().pushToast("info", t("Selecting a folder is not supported on this platform. Drag a folder to upload it instead"));
    return;
  }
  const selection = materializeFolder(pending);
  if (selection.files.length === 0) {
    useUi.getState().pushToast("info", t("The selected folder has no files to upload"));
    return;
  }
  await uploadFolderSelection({ ...args, selection });
}

export async function dropFolderUpload(
  args: FolderFlowArgs & { dataTransfer: DataTransfer },
): Promise<void> {
  const extracted = await pendingFoldersFromDrop(args.dataTransfer);
  if (!extracted) {
    await dropUploadFiles(args);
    return;
  }
  for (const pending of extracted.folders) {
    await uploadFolderSelection({ ...args, selection: materializeFolder(pending) });
  }
  if (extracted.looseFiles.length > 0) {
    await dropLocalFiles({ ...args, files: extracted.looseFiles });
  }
}
