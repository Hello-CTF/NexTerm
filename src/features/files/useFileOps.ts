import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { fsApi } from "../../ipc/commands";
import { cachedFsRoots } from "../../ipc/fsRootsCache";
import { ask, askChoice, promptText } from "../../ui/dialogs";
import { useUi, type AppTab } from "../../app/store";
import { describeError, errorSearchText } from "../../ui/errorText";
import type { FileEntryDto } from "../../ipc/types";
import { fsPathStyle, joinPath, parentOf } from "./pathUtils";
import {
  CHECKSUM_ALGOS,
  DEFAULT_CHECKSUM_ALGO,
  formatMode,
  losesOwnerAccess,
  octalDefaultFromEntry,
  parseOctalMode,
  validateEntryName,
  WINDOWS_READONLY_MODE,
  WINDOWS_WRITABLE_MODE,
} from "./fileOps";
import {
  beginFileEditorRename,
  fileEditorCaseInsensitive,
  fileEditorPathMatches,
  finishFileEditorRename,
  unknownFileEditorRenameByToken,
  unknownFileEditorRenameConflict,
  unknownFileEditorRenameForRename,
} from "./editorGuards";
import { conflictCaseInsensitive, findConflict } from "./transferQueue";
import { t as tr } from "../../i18n";

export type FileOpKind = "rename" | "chmod" | "checksum";

const OP_LABEL: Record<FileOpKind, string> = {
  rename: tr("Rename"),
  chmod: tr("Change permissions"),
  checksum: tr("Compute checksum"),
};

function editorTabsOf(
  sessionId: string,
  path: string,
  kind: string,
  caseInsensitive: boolean,
): AppTab[] {
  const out: AppTab[] = [];
  for (const w of useUi.getState().workspaces) {
    for (const p of w.panes) {
      for (const t of p.tabs) {
        if (
          t.kind === "files" &&
          t.sessionId === sessionId &&
          t.path &&
          fileEditorPathMatches(t.path, path, kind, caseInsensitive)
        ) {
          out.push(t);
        }
      }
    }
  }
  return out;
}

const DEFINITE_RENAME_CODES = new Set(["forbidden", "not_found", "conflict", "already_exists"]);
const UNKNOWN_RENAME_CODES = new Set(["disconnected", "timeout"]);
// Message patterns in English, the backend's language, and in the Chinese older backends wrote.
const UNKNOWN_RENAME_MESSAGE =
  /\beof\b|unexpected\s+eof|fetch|http\s*\d{3}|network|connection (?:was )?(?:interrupted|reset|closed|lost)|disconnected|response|broken pipe|socket|transport|stream|网络|连接(?:中断|重置|关闭|丢失)|断开|断流|响应/i;
const DEFINITE_RENAME_MESSAGE =
  /permission denied|access denied|not permitted|insufficient permissions?|(?:do not|don't) have permission|no such file|not found|does not exist|already exists|file exists|target exists|\bconflicts?\b|权限不足|没有权限|拒绝访问|不存在|已存在|冲突/i;

function renameResultUnknown(error: unknown): boolean {
  const code =
    error && typeof error === "object" && typeof (error as { code?: unknown }).code === "string"
      ? (error as { code: string }).code
      : "";
  if (UNKNOWN_RENAME_CODES.has(code)) return true;
  if (DEFINITE_RENAME_CODES.has(code)) return false;
  const message = errorSearchText(error);
  if (UNKNOWN_RENAME_MESSAGE.test(message)) return true;
  if (DEFINITE_RENAME_MESSAGE.test(message)) return false;
  return true;
}

export function useFileOps(sessionId: string) {
  const qc = useQueryClient();
  const pushToast = useUi((s) => s.pushToast);
  const [busy, setBusy] = useState<{ op: FileOpKind; path: string } | null>(null);
  const busyRef = useRef<{ op: FileOpKind; path: string } | null>(null);
  const mountedRef = useRef(true);
  const seqRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      // Pure write: every in-flight sequence is stale from now on.
      seqRef.current = -1;
    };
  }, []);

  const alive = (seq: number) => mountedRef.current && seqRef.current === seq;

  const begin = (op: FileOpKind, path: string): number | null => {
    if (busyRef.current) {
      pushToast("info", tr("The previous file operation ({value}) is still in progress; wait for it to finish", { value: OP_LABEL[busyRef.current.op] }));
      return null;
    }
    busyRef.current = { op, path };
    setBusy(busyRef.current);
    return ++seqRef.current;
  };

  const end = (seq: number) => {
    if (seqRef.current !== seq) return;
    busyRef.current = null;
    if (mountedRef.current) setBusy(null);
  };

  const invalidateAfterRename = (listKey: string, from: string) => {
    void qc.invalidateQueries({ queryKey: ["fs", sessionId, listKey] });
    void qc.invalidateQueries({ queryKey: ["fs", sessionId, from] });
  };

  const confirmUnknownRename = async (token: number, path: string) => {
    const operation = unknownFileEditorRenameByToken(token);
    if (!operation) return null;
    const choice = await askChoice(
      tr("The rename result is unknown and will not be retried automatically. Check the old and new paths in the file list first, then choose the actual result. Current file path: {path}", { path }),
      {
        title: tr("Confirm file location"),
        level: "warning",
        choices: [
          {
            key: "not-renamed",
            label: tr("The rename did not happen"),
            hint: tr("Confirm the old path is still where to save, clear the unknown record, and resume saving to the old path"),
          },
          {
            key: "renamed",
            label: tr("The rename happened"),
            hint: tr("Confirm the server has finished the rename, migrate matching tabs and drafts, and do not repeat the rename"),
          },
        ],
      },
    );
    if (choice !== "not-renamed" && choice !== "renamed") return null;
    const current = unknownFileEditorRenameByToken(token);
    if (!current) return null;
    if (choice === "renamed") {
      const target = unknownFileEditorRenameConflict(useUi.getState(), current);
      if (target) {
        useUi.getState().setActiveTab(target.id);
        pushToast(
          "error",
          tr("Cannot confirm the rename took place: the target {to} already has an open editor. Deal with that tab first; drafts were not migrated or merged.", { to: current.to }),
        );
        return null;
      }
    }
    useUi.getState().resolveUnknownFileEditorRename(
      current.sessionId,
      current.from,
      choice === "renamed",
    );
    void qc.invalidateQueries({ queryKey: ["fs", current.sessionId] });
    return { operation: current, renamed: choice === "renamed" };
  };

  const renameEntry = async (
    entry: FileEntryDto,
    siblings: FileEntryDto[],
    listKey: string,
    onRenamed?: (from: string, to: string) => void,
  ) => {
    const seq = begin("rename", entry.path);
    if (seq === null) return;
    let renameToken: number | null = null;
    try {
      const notes: string[] = [];
      if (entry.kind === "symlink") {
        notes.push(
          tr("\"{name}\" is a symbolic link (-> {value}). Renaming changes only the link's own name and does not affect its target.", { name: entry.name, value: entry.symlinkTarget ?? tr("Unknown target") }),
        );
      }
      if (notes.length) {
        const go = await ask(tr("{join}\n\nContinue renaming?", { join: notes.join("\n\n") }), {
          title: tr("Rename"),
          kind: "warning",
        });
        if (!go || !alive(seq)) return;
      }
      const name = await promptText(tr("Rename {path}", { path: entry.path }), entry.name);
      if (name === null || !alive(seq)) return;
      const problem = validateEntryName(name, fsPathStyle(cachedFsRoots(sessionId)?.pathStyle));
      if (problem) {
        pushToast("error", tr("Cannot rename: {problem}", { problem }));
        return;
      }
      if (name === entry.name) return;
      const to = joinPath(parentOf(entry.path) ?? "", name);
      const sessionKind = useUi.getState().sessions.find((s) => s.id === sessionId)?.kind ?? "";
      const caseInsensitive = fileEditorCaseInsensitive(sessionKind);
      const rejectOpenTarget = (): boolean => {
        const target = editorTabsOf(sessionId, to, entry.kind, caseInsensitive).find(
          (tab) =>
            tab.path !== undefined &&
            !fileEditorPathMatches(tab.path, entry.path, entry.kind, caseInsensitive),
        );
        if (!target) return false;
        useUi.getState().setActiveTab(target.id);
        pushToast("error", tr("Cannot rename: the target {to} already has an open editor. Deal with that tab first; nothing was overwritten or merged.", { to }));
        return true;
      };
      if (rejectOpenTarget()) return;
      const conflict = findConflict(
        name,
        siblings.filter((sibling) => sibling !== entry),
        conflictCaseInsensitive(sessionKind, cachedFsRoots(sessionId)),
      );
      if (conflict) {
        const go = await ask(
          tr("\"{name}\" already exists. Continuing will replace the existing content and it cannot be recovered.\n\nReplace \"{name2}\"?", { name, name2: name }),
          { title: tr("Overwrite confirmation"), kind: "warning" },
        );
        if (!go || !alive(seq)) return;
        if (rejectOpenTarget()) return;
      }
      const guard = beginFileEditorRename(sessionId, entry.path, to, entry.kind, caseInsensitive);
      if (guard === "unknown") {
        pushToast("error", tr("Cannot rename: the result of the previous rename is unknown. Check the old and new paths on the remote side first. It will not be retried automatically."));
        const operation = unknownFileEditorRenameForRename(
          sessionId,
          entry.path,
          to,
          entry.kind,
          caseInsensitive,
        );
        if (operation) {
          const resolved = await confirmUnknownRename(operation.token, entry.path);
          if (resolved?.renamed && alive(seq)) {
            onRenamed?.(resolved.operation.from, resolved.operation.to);
          }
        }
        return;
      }
      if (guard === "busy") {
        pushToast("error", tr("Cannot rename: a related editor is saving, reading or renaming. Wait for it to finish and try again."));
        return;
      }
      renameToken = guard;
      await fsApi.rename(sessionId, entry.path, to);
      useUi.getState().migrateFileEditorLocators(sessionId, entry.path, to, entry.kind);
      finishFileEditorRename(guard, false);
      renameToken = null;
      invalidateAfterRename(listKey, entry.path);
      if (alive(seq)) onRenamed?.(entry.path, to);
      pushToast("success", tr("Renamed: {name} → {name2}", { name: entry.name, name2: name }));
    } catch (e) {
      const unknownToken = renameToken !== null && renameResultUnknown(e) ? renameToken : null;
      if (renameToken !== null) finishFileEditorRename(renameToken, unknownToken !== null);
      renameToken = null;
      if (unknownToken !== null) {
        pushToast(
          "error",
          tr("The rename result is unknown. Reconnect and check the remote old and new paths. Saving to the old path is blocked until then, and it will not be retried automatically."),
        );
        const resolved = await confirmUnknownRename(unknownToken, entry.path);
        if (resolved?.renamed && alive(seq)) {
          onRenamed?.(resolved.operation.from, resolved.operation.to);
        }
      } else {
        pushToast("error", tr("Rename failed: {value}", { value: describeError(e) }));
      }
    } finally {
      end(seq);
    }
  };

  const chmodEntry = async (entry: FileEntryDto, listKey: string) => {
    const seq = begin("chmod", entry.path);
    if (seq === null) return;
    try {
      if (entry.kind === "symlink") {
        const go = await ask(
          tr("\"{name}\" is a symbolic link (-> {value}). chmod follows the link and changes the permissions of the link target.\n\nContinue?", { name: entry.name, value: entry.symlinkTarget ?? tr("Unknown target") }),
          { title: tr("Permissions"), kind: "warning" },
        );
        if (!go || !alive(seq)) return;
      }
      const current = octalDefaultFromEntry(entry.mode);
      const input = await promptText(
        tr("Permissions (octal 000-777, currently {value}) · {path}", { value: entry.mode || tr("Unknown"), path: entry.path }),
        current,
      );
      if (input === null || !alive(seq)) return;
      const parsed = parseOctalMode(input);
      if (!parsed.ok) {
        pushToast("error", tr("Cannot change permissions: {reason}", { reason: parsed.reason }));
        return;
      }
      const next = parsed.mode;
      const cur = current ? parseOctalMode(current) : null;
      const curMode = cur && cur.ok ? cur.mode : null;
      const danger = curMode !== null && losesOwnerAccess(curMode, next);
      const from = curMode !== null ? formatMode(curMode) : (entry.mode || tr("Unknown"));
      const confirmText = danger
        ? tr("Change permissions of {path} from {from} to {to}?\n\nThe new permissions remove the owner's read or write access, so you may no longer be able to open or save it afterward", { path: entry.path, from, to: formatMode(next) })
        : tr("Change permissions of {path} from {from} to {to}?", { path: entry.path, from, to: formatMode(next) });
      const go = await ask(confirmText, { title: tr("Permissions"), kind: danger ? "warning" : "info" });
      if (!go || !alive(seq)) return;
      await fsApi.chmod(sessionId, entry.path, next);
      void qc.invalidateQueries({ queryKey: ["fs", sessionId, listKey] });
      pushToast("success", tr("Permissions updated: {path} → {value}", { path: entry.path, value: formatMode(next) }));
    } catch (e) {
      pushToast("error", tr("Failed to change permissions: {value}", { value: describeError(e) }));
    } finally {
      end(seq);
    }
  };

  // Windows targets honour only the read-only attribute, which the backend maps from the owner write bit.
  const setReadOnlyEntry = async (entry: FileEntryDto, listKey: string, readOnly: boolean) => {
    const seq = begin("chmod", entry.path);
    if (seq === null) return;
    try {
      const go = await ask(
        readOnly
          ? tr("Make {path} read-only? It cannot be saved or modified until read-only is cleared.", { path: entry.path })
          : tr("Clear the read-only attribute of {path}?", { path: entry.path }),
        { title: tr("Read-only"), kind: "info" },
      );
      if (!go || !alive(seq)) return;
      await fsApi.chmod(sessionId, entry.path, readOnly ? WINDOWS_READONLY_MODE : WINDOWS_WRITABLE_MODE);
      void qc.invalidateQueries({ queryKey: ["fs", sessionId, listKey] });
      pushToast("success", readOnly ? tr("Set to read-only: {path}", { path: entry.path }) : tr("Read-only cleared: {path}", { path: entry.path }));
    } catch (e) {
      pushToast("error", tr("Failed to change the read-only attribute: {value}", { value: describeError(e) }));
    } finally {
      end(seq);
    }
  };

  const checksumEntry = async (entry: FileEntryDto) => {
    const seq = begin("checksum", entry.path);
    if (seq === null) return;
    try {
      const algo = await askChoice(tr("Checksum of {path}:", { path: entry.path }), {
        title: tr("Verify"),
        level: "info",
        choices: CHECKSUM_ALGOS.map((a) => ({
          key: a.key,
          label: a.label,
          hint: a.hint,
          primary: a.key === DEFAULT_CHECKSUM_ALGO,
        })),
      });
      if (algo === null || !alive(seq)) return;
      const label = CHECKSUM_ALGOS.find((a) => a.key === algo)?.label ?? algo;
      pushToast("info", tr("Calculating {label}…", { label }));
      const hash = await fsApi.checksum(sessionId, entry.path, algo);
      await promptText(tr("{label} · {path} (all selected, ready to copy)", { label, path: entry.path }), hash, {
        multiLine: false,
      });
      pushToast("success", tr("Verification complete: {name}", { name: entry.name }));
    } catch (e) {
      pushToast("error", tr("Failed to compute checksum: {value}", { value: describeError(e) }));
    } finally {
      end(seq);
    }
  };

  return { busy, renameEntry, chmodEntry, setReadOnlyEntry, checksumEntry };
}
