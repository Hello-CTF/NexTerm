import { askChoice, pickLocalFiles } from "../../ui/dialogs";
import { fsApi } from "../../ipc/commands";
import { cachedFsRoots } from "../../ipc/fsRootsCache";
import { WEB } from "../../ipc/env";
import { dropStaged, stageFile } from "../../ipc/webFiles";
import { useUi } from "../../app/store";
import { describeError } from "../../ui/errorText";
import type { FileEntryDto } from "../../ipc/types";
import { mapLimit } from "./mapLimit";
import { baseName, joinPath, parentOf } from "./pathUtils";
import {
  conflictCaseInsensitive,
  findConflict,
  takenNames,
  uniqueRemoteName,
  type ConflictPolicy,
  type TakenNames,
} from "./transferQueue";
import { enqueueUploadBatch, type SkippedItem, type UploadItem } from "./transferStore";
import type { FolderFileEntry } from "./folderUpload";
import { t } from "../../i18n";
import { formatBytes } from "../../ui/format";

interface PolicyAnswer {
  kind: ConflictPolicy;
  applyAll: boolean;
}

function sessionKindOf(sessionId: string): string {
  return useUi.getState().sessions.find((s) => s.id === sessionId)?.kind ?? "";
}

// sessionConflictCaseInsensitive follows what the session's fs_roots reported, falling back to the session kind.
export function sessionConflictCaseInsensitive(sessionId: string): boolean {
  return conflictCaseInsensitive(sessionKindOf(sessionId), cachedFsRoots(sessionId));
}

async function askConflictPolicy(
  name: string,
  conflict: FileEntryDto,
  moreComing: boolean,
): Promise<PolicyAnswer | null> {
  const detail = conflict.kind === "dir" ? t("Directory") : t("Files · {value}", { value: formatBytes(conflict.size) });
  const key = await askChoice(t("\"{name}\" already exists in the target directory ({detail}). How do you want to resolve this conflict?", { name, detail }), {
    title: t("Upload conflict"),
    level: "warning",
    choices: [
      { key: "skip", label: t("Skip"), hint: t("Keep the existing remote content and do not upload this file"), primary: true },
      { key: "overwrite", label: t("Overwrite"), hint: t("Replace the existing remote content with the local file"), danger: true },
      { key: "keepBoth", label: t("Keep both"), hint: t("Upload after the remote side auto-renames it (such as a (1).txt)") },
      ...(moreComing
        ? [
            { key: "skip-all", label: t("Skip and apply to this queue"), hint: t("Skip all remaining conflicts in this queue too") },
            {
              key: "overwrite-all",
              label: t("Overwrite and apply to this queue"),
              hint: t("Overwrite all remaining conflicts in this queue too"),
              danger: true,
            },
            {
              key: "keepBoth-all",
              label: t("Keep both and apply to this queue"),
              hint: t("Automatically rename all remaining conflicts in this queue too"),
            },
          ]
        : []),
    ],
  });
  if (!key) return null;
  const applyAll = key.endsWith("-all");
  const kind = (applyAll ? key.slice(0, -"-all".length) : key) as ConflictPolicy;
  return { kind, applyAll };
}

export interface UploadSource {
  name: string;
  localPath: string;
  // file uploads content instead of a local path (desktop drops expose no OS path); see UploadItem.
  file?: File;
}

export async function enqueueUploadWithConflicts(args: {
  sessionId: string;
  dir: string;
  items: UploadSource[];
  knownSiblings?: FileEntryDto[];
  refreshDir?: string;
}): Promise<boolean> {
  const siblings = args.knownSiblings ?? (await fsApi.list(args.sessionId, args.dir));
  const ci = sessionConflictCaseInsensitive(args.sessionId);
  const taken = takenNames(
    siblings.map((e) => e.name),
    ci,
  );
  const pushToast = useUi.getState().pushToast;
  let batchPolicy: ConflictPolicy | null = null;
  const uploads: UploadItem[] = [];
  const skipped: UploadItem[] = [];
  for (const [i, item] of args.items.entries()) {
    const name = item.name;
    if (!taken.has(name)) {
      taken.add(name);
      uploads.push({ localPath: item.localPath, remotePath: joinPath(args.dir, name), file: item.file });
      continue;
    }
    let answer: PolicyAnswer | null;
    if (batchPolicy) {
      answer = { kind: batchPolicy, applyAll: true };
    } else {
      const conflict = findConflict(name, siblings, ci);
      if (!conflict) {
        // Taken only by an earlier item in this batch: keep both without prompting.
        const finalName = uniqueRemoteName(name, taken);
        taken.add(finalName);
        uploads.push({
          localPath: item.localPath,
          remotePath: joinPath(args.dir, finalName),
          file: item.file,
        });
        continue;
      }
      const moreComing = args.items
        .slice(i + 1)
        .map((x) => x.name)
        .some((n) => taken.has(n));
      answer = await askConflictPolicy(name, conflict, moreComing);
    }
    if (!answer) {
      pushToast("info", t("Upload canceled; all files left unchanged"));
      return false;
    }
    if (answer.applyAll) batchPolicy = answer.kind;
    if (answer.kind === "skip") {
      skipped.push({ localPath: item.localPath, remotePath: joinPath(args.dir, name) });
      continue;
    }
    const finalName = answer.kind === "keepBoth" ? uniqueRemoteName(name, taken) : name;
    taken.add(finalName);
    uploads.push({ localPath: item.localPath, remotePath: joinPath(args.dir, finalName), file: item.file });
  }
  for (const s of skipped) if (s.localPath) await dropStaged(s.localPath).catch(() => undefined);
  enqueueUploadBatch(args.sessionId, uploads, skipped, args.refreshDir ?? args.dir);
  return true;
}

export async function localPathsFromFiles(files: File[]): Promise<string[] | null> {
  if (files.length === 0) return null;
  const pushToast = useUi.getState().pushToast;
  if (WEB) {
    const staged: string[] = [];
    try {
      for (const f of files) staged.push((await stageFile(f)).path);
      return staged;
    } catch (e) {
      for (const p of staged) await dropStaged(p).catch(() => undefined);
      pushToast("error", t("Failed to read dropped file: {value}", { value: describeError(e) }));
      return null;
    }
  }
  // Desktop webviews expose no OS path for dropped files; callers fall back to content upload.
  return null;
}

export async function localPathsFromDataTransfer(dt: DataTransfer): Promise<string[] | null> {
  return localPathsFromFiles(Array.from(dt.files ?? []));
}

export async function dropLocalFiles(args: {
  sessionId: string;
  dir: string;
  files: File[];
  knownSiblings?: FileEntryDto[];
}): Promise<void> {
  const localPaths = await localPathsFromFiles(args.files);
  if (!localPaths) {
    // Desktop drops carry no OS paths, so the upload goes by file content through the same
    // conflict-policy flow instead of the path-based fs_upload pipeline.
    if (!WEB && args.files.length > 0) {
      const pushToast = useUi.getState().pushToast;
      try {
        await enqueueUploadWithConflicts({
          sessionId: args.sessionId,
          dir: args.dir,
          items: args.files.map((file) => ({ name: file.name, localPath: "", file })),
          knownSiblings: args.knownSiblings,
          refreshDir: args.dir,
        });
      } catch (e) {
        pushToast("error", t("Upload failed: {value}", { value: describeError(e) }));
      }
    }
    return;
  }
  const pushToast = useUi.getState().pushToast;
  let enqueued = false;
  try {
    enqueued = await enqueueUploadWithConflicts({
      sessionId: args.sessionId,
      dir: args.dir,
      items: localPaths.map((localPath) => ({ name: baseName(localPath), localPath })),
      knownSiblings: args.knownSiblings,
      refreshDir: args.dir,
    });
  } catch (e) {
    pushToast("error", t("Upload failed: {value}", { value: describeError(e) }));
  } finally {
    if (!enqueued) {
      for (const p of localPaths) await dropStaged(p).catch(() => undefined);
    }
  }
}

// pickMultiFileUpload lets the user pick several local files and uploads them into dir.
export async function pickMultiFileUpload(args: { sessionId: string; dir: string; knownSiblings?: FileEntryDto[] }): Promise<void> {
  const pushToast = useUi.getState().pushToast;
  let paths: string[] = [];
  let enqueued = false;
  try {
    paths = await pickLocalFiles();
    if (paths.length === 0) return;
    enqueued = await enqueueUploadWithConflicts({
      ...args,
      items: paths.map((localPath) => ({ name: baseName(localPath), localPath })),
      refreshDir: args.dir,
    });
  } catch (e) {
    pushToast("error", t("Upload failed: {value}", { value: describeError(e) }));
  } finally {
    if (!enqueued) {
      for (const path of paths) await dropStaged(path).catch(() => undefined);
    }
  }
}

export async function dropUploadFiles(args: {
  sessionId: string;
  dir: string;
  dataTransfer: DataTransfer;
  knownSiblings?: FileEntryDto[];
}): Promise<void> {
  await dropLocalFiles({
    sessionId: args.sessionId,
    dir: args.dir,
    files: Array.from(args.dataTransfer.files ?? []),
    knownSiblings: args.knownSiblings,
  });
}

async function askFolderMergePolicy(folderName: string): Promise<ConflictPolicy | null> {
  const key = await askChoice(
    t("A folder named \"{folderName}\" already exists in the target directory, and the upload will be merged into it. How should files with the same name be handled?", { folderName }),
    {
      title: t("Upload folder"),
      level: "warning",
      choices: [
        { key: "skip", label: t("Skip files with the same name"), hint: t("Leave the remote file with the same name as is"), primary: true },
        { key: "overwrite", label: t("Overwrite files with the same name"), hint: t("The remote file with the same name will be replaced"), danger: true },
        { key: "keepBoth", label: t("Automatically rename files with the same name"), hint: t("Upload after the remote side auto-renames it (such as a (1).txt)") },
      ],
    },
  );
  return key === "skip" || key === "overwrite" || key === "keepBoth" ? key : null;
}

// Folders listed at a time before a transfer; each listing is a few round trips.
export const LIST_PARALLEL = 6;

async function listRemoteSubdirs(
  sessionId: string,
  uploads: UploadItem[],
  caseInsensitive: boolean,
): Promise<Map<string, TakenNames>> {
  const dirs = [
    ...new Set(
      uploads.map((u) => parentOf(u.remotePath)).filter((d): d is string => d !== null),
    ),
  ];
  const listed = await mapLimit(dirs, LIST_PARALLEL, async (dir): Promise<[string, TakenNames] | null> => {
    try {
      const list = await fsApi.list(sessionId, dir);
      return [dir, takenNames(list.map((e) => e.name), caseInsensitive)];
    } catch (e) {
      if ((e as { code?: string } | null)?.code === "not_found") return null;
      throw e;
    }
  });
  return new Map(listed.filter((entry) => entry !== null));
}

export async function enqueueFolderUpload(args: {
  sessionId: string;
  dir: string;
  folderName: string;
  files: FolderFileEntry[];
  emptyDirs: string[];
  // Entries that cannot be uploaded; they show as skipped with the reason.
  skipped?: { path: string; reason: string }[];
  knownSiblings?: FileEntryDto[];
}): Promise<boolean> {
  const siblings = args.knownSiblings ?? (await fsApi.list(args.sessionId, args.dir));
  const ci = sessionConflictCaseInsensitive(args.sessionId);
  const pushToast = useUi.getState().pushToast;
  let folderName = args.folderName;
  const top = findConflict(folderName, siblings, ci);
  if (top && top.kind !== "dir") {
    const key = await askChoice(
      t("A file named \"{folderName}\" already exists in the target directory, so a folder cannot be created there.", { folderName }),
      {
        title: t("Upload folder"),
        level: "warning",
        choices: [
          {
            key: "keepBoth",
            label: t("Keep both"),
            hint: t("Rename the folder automatically (for example pics (1)) and upload"),
            primary: true,
          },
          { key: "skip", label: t("Do not upload"), hint: t("Leave remote as is") },
        ],
      },
    );
    if (key !== "keepBoth") {
      pushToast(
        "info",
        key === "skip" ? t("Folder upload skipped; the remote side is left unchanged") : t("Upload canceled; all files left unchanged"),
      );
      return false;
    }
    folderName = uniqueRemoteName(
      folderName,
      takenNames(
        siblings.map((e) => e.name),
        ci,
      ),
    );
  }
  const prefix = joinPath(args.dir, folderName);
  let uploads: UploadItem[] = args.files.map((f) => ({
    localPath: f.localPath,
    remotePath: joinPath(prefix, f.relativePath),
    size: f.size,
    // Entries without a local path upload their File content, or the document Android copies for them.
    ...(f.localPath === "" && f.file ? { file: f.file } : {}),
    ...(f.document ? { document: f.document } : {}),
  }));
  const skipped: SkippedItem[] = (args.skipped ?? []).map((item) => ({ localPath: "", remotePath: joinPath(prefix, item.path), reason: item.reason }));
  if (top && top.kind === "dir" && uploads.length > 0) {
    const policy = await askFolderMergePolicy(folderName);
    if (!policy) {
      pushToast("info", t("Upload canceled; all files left unchanged"));
      return false;
    }
    if (policy !== "overwrite") {
      const taken = await listRemoteSubdirs(args.sessionId, uploads, ci);
      uploads = uploads.filter((u) => {
        const dir = parentOf(u.remotePath) ?? args.dir;
        const names = taken.get(dir);
        const name = baseName(u.remotePath);
        if (!names || !names.has(name)) return true;
        if (policy === "skip") {
          skipped.push(u);
          return false;
        }
        const finalName = uniqueRemoteName(name, names);
        names.add(finalName);
        u.remotePath = joinPath(dir, finalName);
        return true;
      });
    }
  }
  for (const s of skipped) if (s.localPath) await dropStaged(s.localPath).catch(() => undefined);
  if (uploads.length > 0 || skipped.length > 0) {
    enqueueUploadBatch(args.sessionId, uploads, skipped, args.dir);
  }
  const emptyTargets = args.emptyDirs.map((rel) => joinPath(prefix, rel));
  if (args.files.length === 0 && !emptyTargets.includes(prefix)) emptyTargets.push(prefix);
  const mkdirFailed: string[] = [];
  for (const target of emptyTargets) {
    try {
      await fsApi.mkdir(args.sessionId, target);
    } catch {
      mkdirFailed.push(target);
    }
  }
  if (args.files.length === 0) {
    if (mkdirFailed.length > 0) {
      pushToast("error", t("Failed to create the empty folder: {value}", { value: mkdirFailed[0] }));
      return false;
    }
    pushToast("success", t("Created empty folder \"{folderName}\"", { folderName }));
  } else if (mkdirFailed.length > 0) {
    pushToast(
      "error",
      mkdirFailed.length > 1
        ? t("Some empty directories could not be created: {path} and others ({length} total)", { path: mkdirFailed[0], length: mkdirFailed.length })
        : t("Some empty directories could not be created: {path}", { path: mkdirFailed[0] }),
    );
  }
  return true;
}
