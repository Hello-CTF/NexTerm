import { useCallback, useEffect, useRef, useState, type MouseEvent as ReactMouseEvent } from "react";
import { createPortal } from "react-dom";
import { useQueryClient } from "@tanstack/react-query";
import { EditorView, keymap } from "@codemirror/view";
import { basicSetup } from "codemirror";
import { Compartment, EditorState } from "@codemirror/state";
import { indentWithTab, redo, undo } from "@codemirror/commands";
import { openSearchPanel, search } from "@codemirror/search";
import { ask, askChoice, promptText } from "../../ui/dialogs";
import { fsApi } from "../../ipc/commands";
import { openLogTab, useUi } from "../../app/store";
import { modHint } from "../../app/platform";
import { nxHighlight } from "../../ui/editorTheme";
import { EditorSearchBar, editorSearchPanel, type EditorSearchHost } from "./editorSearchPanel";
import {
  IconClose,
  IconEye,
  IconLocate,
  IconMinus,
  IconPlus,
  IconRedo,
  IconRefresh,
  IconSave,
  IconSearch,
  IconUndo,
} from "../../ui/icons";
import { fileVisual, textPreviewKind } from "./fileTypes";
import { TextPreview } from "./TextPreview";
import { revealLineRange, revealOffset, subscribeFileReveal, takeFileReveal } from "./fileReveal";
import { askAiAboutEditorSelection, askAiAboutFile } from "./fileAiRef";
import { commentAnchor, composeLineComments, quoteLine, subscribeFileReview, takeFileReview, type LineComment } from "./aiReview";
import { ContextMenu, type ContextMenuState, type MenuItem } from "../../ui/ContextMenu";
import { copyText, readText } from "../../ui/clipboard";
import { formatBinding, matchKeybinding, useKeybindings } from "../../app/keybindings";
import { isImeKeyEvent } from "../../ui/imeKeyEvent";
import { bytesFromBase64, bytesToBase64, decodeContent, type EncChoice } from "./fileCodec";
import {
  beginFileEditorLoad,
  beginFileEditorSave,
  endFileEditorOperation,
  fileEditorCaseInsensitive,
  fileEditorLocatorKey,
  fileEditorRenamePending,
  isActiveFileEditor,
  setFileEditorDirty,
  shouldClearEditorDirty,
  shouldHandleEditorSave,
  unknownFileEditorRename,
  unknownFileEditorRenameByToken,
  unknownFileEditorRenameConflict,
} from "./editorGuards";

import {
  FILE_LANGUAGE_OPTIONS,
  detectFileLanguage,
  loadFileLanguageExtension,
  fileLanguageLabel,
  type FileLanguageChoice,
} from "./fileLanguages";
import { describeError, ownError } from "../../ui/errorText";
import { diffLineText, simpleDiff } from "../ai/diff";
import { subscribeFsChanged, useFsWatch } from "./fsWatch";
import { baseName, parentOf } from "./pathUtils";
import { Select } from "../../ui/Select";
import { t } from "../../i18n";

export interface FileEditorSaveChange {
  sessionId: string;
  path: string;
  previous: string;
  baseContentBase64: string;
  content: string;
}

export interface FileEditorProps {
  sessionId: string;
  path: string;
  onClose?: () => void;
  saveFile?: (change: FileEditorSaveChange) => Promise<boolean>;
}

export async function loadFileEditorSaveChange({
  sessionId,
  path,
  editorBase,
  content,
  encoding,
}: {
  sessionId: string;
  path: string;
  editorBase: string;
  content: string;
  encoding: EncChoice;
}): Promise<FileEditorSaveChange> {
  const current = await fsApi.read(sessionId, path);
  const currentText = decodeContent(bytesFromBase64(current.contentBase64), encoding).text;
  if (currentText !== editorBase) {
    throw ownError(t("The file was modified externally after it was opened. Reload it and merge the changes before saving."));
  }
  return { sessionId, path, previous: currentText, baseContentBase64: current.contentBase64, content };
}

const ENC_LABEL: Record<EncChoice, string> = {
  auto: t("Auto"),
  "utf-8": "UTF-8",
  gbk: "GBK",
};

const ZOOM_STEPS = [11, 12, 13, 14.5, 16, 18];

// Above LARGE_FILE_BYTES opening asks first; above MAX_EDIT_BYTES the whole file is never loaded (the transfer and
// CodeMirror both degrade badly), only the chunked read-only viewer is offered.
const LARGE_FILE_BYTES = 5 * 1024 * 1024;
const MAX_EDIT_BYTES = 20 * 1024 * 1024;
// The first bytes read to tell text from binary, as git does: a NUL byte means binary.
const SNIFF_BYTES = 8000;

function looksBinary(sample: Uint8Array): boolean {
  return sample.includes(0);
}

function formatLimit(bytes: number): string {
  return `${Math.round(bytes / 1024 / 1024)}MB`;
}

// A file version as the host stores it: what a conditional save expects to replace.
export interface FileVersion {
  size: number;
  sha256: string;
}

export async function fileVersionOf(bytes: Uint8Array): Promise<FileVersion> {
  const digest = await crypto.subtle.digest("SHA-256", bytes.slice().buffer);
  return {
    size: bytes.length,
    sha256: Array.from(new Uint8Array(digest), (value) => value.toString(16).padStart(2, "0")).join(""),
  };
}

// The file on the host changed while the editor had it open: "changed" while it holds unsaved edits, "conflict"
// after a save was refused because of it, "deleted" once it is gone.
type DiskChange =
  | { kind: "changed" | "conflict"; text: string; version: FileVersion; encoding: string; size: number }
  | { kind: "deleted" };

function fsErrorIsMissing(error: unknown): boolean {
  return !!error && typeof error === "object" && (error as { code?: unknown }).code === "not_found";
}

function isVersionConflict(error: unknown): boolean {
  if (!error || typeof error !== "object") return false;
  const { code, detail } = error as { code?: unknown; detail?: unknown };
  return code === "conflict" && !!detail && typeof detail === "object" && (detail as { reason?: unknown }).reason === "changed";
}

type ReviewConflict = "changed" | "dirty" | "unknown";

export function FileEditor({ sessionId, path, onClose, saveFile }: FileEditorProps) {
  const qc = useQueryClient();
  const pushToast = useUi((state) => state.pushToast);
  const caseInsensitive = useUi((state) =>
    fileEditorCaseInsensitive(state.sessions.find((session) => session.id === sessionId)?.kind ?? ""),
  );
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);
  const [meta, setMeta] = useState<{ encoding: string; size: number } | null>(null);
  const [zoom, setZoom] = useState(2);
  const [eol, setEol] = useState<"LF" | "CRLF">("LF");
  const [enc, setEnc] = useState<EncChoice>("auto");
  const [reloadEnc, setReloadEnc] = useState<EncChoice>("auto");
  const [reloadKey, setReloadKey] = useState(0);
  const [languageSelection, setLanguageSelection] = useState<{
    sessionId: string;
    path: string;
    choice: FileLanguageChoice;
  }>({ sessionId, path, choice: "auto" });
  const languageChoice =
    languageSelection.sessionId === sessionId && languageSelection.path === path
      ? languageSelection.choice
      : "auto";
  const viewRef = useRef<EditorView | null>(null);
  const hostRef = useRef<HTMLDivElement>(null);
  const saveRef = useRef<() => void>(() => undefined);
  const saveInFlightRef = useRef(false);
  const editVersionRef = useRef(0);
  const dirtyRef = useRef(false);
  const originalRef = useRef("");
  // versionRef resolves to the host version the editor content started from; null when unknown or the file is gone.
  // It is hashed in the background so loading and saving never wait for it.
  const versionRef = useRef<Promise<FileVersion | null>>(Promise.resolve(null));
  // applyingDiskRef keeps a reload from the host from marking the editor dirty.
  const applyingDiskRef = useRef(false);
  const [diskChange, setDiskChange] = useState<DiskChange | null>(null);
  const [showDiff, setShowDiff] = useState(false);
  const [searchHost, setSearchHost] = useState<EditorSearchHost | null>(null);
  // SVG, HTML and Markdown files can show their rendered form in place of the source; the editor stays mounted.
  const [preview, setPreview] = useState(false);
  const [previewText, setPreviewText] = useState("");
  const previewRef = useRef(false);
  const previewKind = textPreviewKind(path);
  const previewing = preview && previewKind !== null;
  previewRef.current = previewing;
  const mountedRef = useRef(true);
  const locatorRef = useRef({ sessionId, path });
  const loadLocksRef = useRef(new Map<string, { token: number; users: number }>());
  const onCloseRef = useRef(onClose);
  const caseInsensitiveRef = useRef(caseInsensitive);
  const languageChoiceRef = useRef(languageChoice);
  const language = useRef(new Compartment()).current;
  // Holds the merge view while an AI change is under review; empty otherwise.
  const merge = useRef(new Compartment()).current;
  // An AI change shown as a diff against what the file was before it. conflict says why its per-change revert is
  // unavailable: the file changed after the AI wrote it, or the editor held unsaved edits when the review opened.
  // A created file (empty before) is shown without reverts: reverting it would write an empty file, not remove it.
  const [review, setReview] = useState<{ before: string; conflict: ReviewConflict | null } | null>(null);
  const reviewRef = useRef(review);
  reviewRef.current = review;
  const [comments, setComments] = useState<LineComment[]>([]);
  const beginReviewRef = useRef<() => void>(() => undefined);
  const languageRequestRef = useRef(0);
  const languageAppliedRef = useRef(false);
  const revealRef = useRef<() => void>(() => undefined);
  // The editor opens as plain text; highlighting is applied when the language pack arrives. A load
  // failure leaves plain text in place, and a newer request or a replaced view discards stale results.
  const applyLanguage = useCallback(
    (view: EditorView, filePath: string, choice: FileLanguageChoice) => {
      const request = ++languageRequestRef.current;
      void loadFileLanguageExtension(filePath, choice).then(
        (extension) => {
          if (request !== languageRequestRef.current || viewRef.current !== view) return;
          const plain = Array.isArray(extension) && extension.length === 0;
          // A fresh editor already is plain text, so there is nothing to reconfigure.
          if (plain && !languageAppliedRef.current) return;
          languageAppliedRef.current = !plain;
          view.dispatch({ effects: language.reconfigure(extension) });
        },
        () => {
          if (request !== languageRequestRef.current || viewRef.current !== view) return;
          if (!languageAppliedRef.current) return;
          languageAppliedRef.current = false;
          view.dispatch({ effects: language.reconfigure([]) });
        },
      );
    },
    [language],
  );
  locatorRef.current = { sessionId, path };
  dirtyRef.current = dirty;
  onCloseRef.current = onClose;
  caseInsensitiveRef.current = caseInsensitive;
  languageChoiceRef.current = languageChoice;

  // A terminal path link asks for a line; it applies once the document is loaded, or now when it already is.
  useEffect(() => {
    const reveal = () => {
      const view = viewRef.current;
      if (!view) return;
      const position = takeFileReveal(locatorRef.current.sessionId, locatorRef.current.path);
      if (!position) return;
      if (position.endLine !== undefined) {
        const range = revealLineRange(view.state.doc, position.line, position.endLine);
        view.dispatch({
          selection: { anchor: range.from, head: range.to },
          effects: EditorView.scrollIntoView(range.from, { y: "center" }),
        });
        view.focus();
        return;
      }
      const offset = revealOffset(view.state.doc, position);
      view.dispatch({ selection: { anchor: offset }, effects: EditorView.scrollIntoView(offset, { y: "center" }) });
      view.focus();
    };
    revealRef.current = reveal;
    return subscribeFileReveal(reveal);
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    setLanguageSelection((current) => {
      if (current.sessionId === sessionId && current.path === path && current.choice === "auto") {
        return current;
      }
      return { sessionId, path, choice: "auto" };
    });
  }, [sessionId, path]);

  useEffect(() => {
    setFileEditorDirty(sessionId, path, dirty, caseInsensitive);
    if (!dirty) return;
    const onBeforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault();
      event.returnValue = "";
    };
    window.addEventListener("beforeunload", onBeforeUnload);
    return () => window.removeEventListener("beforeunload", onBeforeUnload);
  }, [sessionId, path, dirty, caseInsensitive]);

  useEffect(() => {
    return () => setFileEditorDirty(sessionId, path, false, caseInsensitive);
  }, [sessionId, path, caseInsensitive]);

  useEffect(() => {
    let cancelled = false;
    const ci = caseInsensitiveRef.current;
    const initialLocator = locatorRef.current;
    const lockKey = fileEditorLocatorKey(
      initialLocator.sessionId,
      initialLocator.path,
      ci,
    );
    let lock = loadLocksRef.current.get(lockKey);
    if (!lock) {
      const token = beginFileEditorLoad(initialLocator.sessionId, initialLocator.path, ci);
      if (token === null) {
        pushToast("info", t("A file read or rename is in progress. Reload after it finishes."));
        onCloseRef.current?.();
        return;
      }
      lock = { token, users: 0 };
      loadLocksRef.current.set(lockKey, lock);
    }
    lock.users += 1;
    const token = lock.token;
    void (async () => {
      try {
        let probedSize: number | null = null;
        let probedBinary = false;
        try {
          const probeLocator = locatorRef.current;
          const probe = await fsApi.readRange(probeLocator.sessionId, probeLocator.path, 0, SNIFF_BYTES);
          probedSize = probe.size;
          probedBinary = looksBinary(bytesFromBase64(probe.contentBase64));
        } catch {
          probedSize = null;
        }
        if (cancelled) return;
        if (probedSize !== null && probedSize > MAX_EDIT_BYTES) {
          const limit = t("The file is larger than {size}; the editor cannot open the whole file.", { size: formatLimit(MAX_EDIT_BYTES) });
          if (probedBinary) {
            pushToast("info", t("{limit} It looks like a binary file; download it and open it locally.", { limit }));
            onCloseRef.current?.();
            return;
          }
          const choice = await askChoice(limit, {
            title: t("Large file"),
            level: "info",
            choices: [
              {
                key: "view",
                label: t("Open in log viewer (read-only)"),
                hint: t("Read on demand with the log viewer; the whole file is not loaded"),
                primary: true,
              },
            ],
          });
          if (cancelled) return;
          if (choice === "view") {
            const current = locatorRef.current;
            openLogTab(current.sessionId, current.path);
          }
          onCloseRef.current?.();
          return;
        }
        if (probedBinary) {
          const choice = await askChoice(t("The file contains binary content. As text it shows garbled characters, and saving it would corrupt the file."), {
            title: t("Binary file"),
            level: "warning",
            choices: [{ key: "open", label: t("Open as text anyway"), hint: t("Download it and open it with a suitable program instead.") }],
          });
          if (cancelled) return;
          if (choice !== "open") {
            onCloseRef.current?.();
            return;
          }
        }
        let largeEditConfirmed = false;
        if (probedSize !== null && probedSize > LARGE_FILE_BYTES) {
          const choice = await askChoice(t("The file is larger than 5 MB, so editing the whole file may be slow. Choose how to open it."), {
            title: t("Large file"),
            level: "info",
            choices: [
              ...(probedBinary
                ? []
                : [
                    {
                      key: "view",
                      label: t("Open in log viewer (read-only)"),
                      hint: t("Read on demand with the log viewer; the whole file is not loaded"),
                      primary: true,
                    },
                  ]),
              { key: "edit", label: t("Edit the whole file"), hint: t("Read the whole file and enable editing and saving") },
            ],
          });
          if (cancelled) return;
          if (choice === "view") {
            const current = locatorRef.current;
            openLogTab(current.sessionId, current.path);
            onCloseRef.current?.();
            return;
          }
          if (choice !== "edit") {
            onCloseRef.current?.();
            return;
          }
          largeEditConfirmed = true;
        }
        // Without a probe the read itself is capped, so an unknown size cannot load more than the editor handles.
        const readMaxBytes = probedSize === null ? MAX_EDIT_BYTES : probedSize + 1024;
        const readLocator = locatorRef.current;
        const res = await fsApi.read(readLocator.sessionId, readLocator.path, readMaxBytes);
        if (cancelled) return;
        if (
          !largeEditConfirmed &&
          res.size > LARGE_FILE_BYTES &&
          !(await ask(t("The file is larger than 5 MB. Edit it anyway?"), { kind: "info" }))
        ) {
          onCloseRef.current?.();
          return;
        }
        if (cancelled) return;
        const bin = bytesFromBase64(res.contentBase64);
        const { text, encoding } = decodeContent(bin, reloadEnc);
        originalRef.current = text;
        versionRef.current = fileVersionOf(bin).catch(() => null);
        // A fresh read starts a fresh editor, so a review shown in the old one ends.
        reviewRef.current = null;
        setReview(null);
        setComments([]);
        setDiskChange(null);
        setShowDiff(false);
        setMeta({ encoding, size: res.size });
        setEol(text.includes("\r\n") ? "CRLF" : "LF");
        dirtyRef.current = false;
        const current = locatorRef.current;
        setFileEditorDirty(current.sessionId, current.path, false, ci);
        setDirty(false);
        if (hostRef.current) {
          viewRef.current?.destroy();
          viewRef.current = null;
          viewRef.current = new EditorView({
            state: EditorState.create({
              doc: text,
              extensions: [
                basicSetup,
                search({ top: true, createPanel: editorSearchPanel(setSearchHost) }),
                language.of([]),
                merge.of([]),
                keymap.of([indentWithTab]),
                nxHighlight,
                EditorView.updateListener.of((u) => {
                  if (u.docChanged && previewRef.current) setPreviewText(u.state.doc.toString());
                  if (u.docChanged && !applyingDiskRef.current) {
                    editVersionRef.current += 1;
                    dirtyRef.current = true;
                    const latest = locatorRef.current;
                    setFileEditorDirty(latest.sessionId, latest.path, true, ci);
                    setDirty(true);
                    const s = u.state.doc.toString();
                    setEol(s.includes("\r\n") ? "CRLF" : "LF");
                  }
                }),
              ],
            }),
            parent: hostRef.current,
          });
          languageAppliedRef.current = false;
          if (previewRef.current) setPreviewText(text);
          applyLanguage(viewRef.current, locatorRef.current.path, languageChoiceRef.current);
          revealRef.current();
          beginReviewRef.current();
        }
      } catch (e) {
        if (!cancelled) {
          pushToast("error", t("Failed to open: {value}", { value: describeError(e) }));
          onCloseRef.current?.();
        }
      } finally {
        const current = loadLocksRef.current.get(lockKey);
        if (current?.token === token) {
          current.users -= 1;
          if (current.users === 0) {
            endFileEditorOperation(token);
            loadLocksRef.current.delete(lockKey);
          }
        }
      }
    })();
    return () => {
      cancelled = true;
      viewRef.current?.destroy();
      viewRef.current = null;
    };
  }, [sessionId, reloadEnc, reloadKey, language, merge, pushToast, applyLanguage]);

  useEffect(() => {
    const view = viewRef.current;
    if (!view) return;
    applyLanguage(view, path, languageChoice);
  }, [path, languageChoice, applyLanguage]);

  const save = async () => {
    const view = viewRef.current;
    if (!view || !dirtyRef.current || saveInFlightRef.current) return;
    const initialLocator = locatorRef.current;
    const guard = beginFileEditorSave(initialLocator.sessionId, initialLocator.path, caseInsensitive);
    if (typeof guard === "string") {
      if (guard === "unknown") {
        const operation = unknownFileEditorRename(initialLocator.sessionId, initialLocator.path);
        if (!operation) return;
        pushToast("error", t("The rename result is unknown, so saving to the old path is blocked. Confirm the remote file location first."));
        saveInFlightRef.current = true;
        setSaving(true);
        try {
          const choice = await askChoice(
            t("The rename result is unknown and will not be retried automatically. Check the old and new paths in the file list first, then choose the actual result. Current tab path: {path}", { path: initialLocator.path }),
            {
              title: t("Confirm file location"),
              level: "warning",
              choices: [
                {
                  key: "not-renamed",
                  label: t("The rename did not happen"),
                  hint: t("Confirm the old path is still where to save, clear the unknown record, and resume saving to the old path"),
                },
                {
                  key: "renamed",
                  label: t("The rename happened"),
                  hint: t("Confirm the server has finished the rename, migrate matching tabs and drafts, and do not repeat the rename"),
                },
              ],
            },
          );
          if (choice === "not-renamed" || choice === "renamed") {
            const current = unknownFileEditorRenameByToken(operation.token);
            if (!current) return;
            if (choice === "renamed") {
              const state = useUi.getState();
              const target = unknownFileEditorRenameConflict(state, current);
              if (target) {
                state.setActiveTab(target.id);
                pushToast(
                  "error",
                  t("Cannot confirm the rename took place: the target {path} already has an open editor. Deal with that tab first; drafts were not migrated or merged.", { path: target.path }),
                );
                return;
              }
            }
            useUi.getState().resolveUnknownFileEditorRename(
              current.sessionId,
              current.from,
              choice === "renamed",
            );
            void qc.invalidateQueries({ queryKey: ["fs", current.sessionId] });
          }
        } finally {
          saveInFlightRef.current = false;
          if (mountedRef.current) setSaving(false);
        }
      } else {
        pushToast(
          "info",
          guard === "rename" ? t("A rename is in progress. Save again after it finishes.") : t("Another read or save operation is in progress; wait for it to finish"),
        );
      }
      return;
    }
    saveInFlightRef.current = true;
    setSaving(true);
    try {
      if (meta && meta.encoding !== "utf-8") {
        const ok = await ask(
          t("The file was decoded using its original encoding and will be converted to UTF-8 when saved. Opening it with the original encoding may show garbled text. Continue?"),
          { title: t("The encoding will change"), kind: "warning" },
        );
        if (!ok) return;
      }
      const text = view.state.doc.toString();
      const savedVersion = editVersionRef.current;
      const bytes = new TextEncoder().encode(text);
      const savedHostVersion = fileVersionOf(bytes).catch(() => null);
      const b64 = bytesToBase64(bytes);
      const writeLocator = locatorRef.current;
      if (saveFile) {
        const change = await loadFileEditorSaveChange({
          sessionId: writeLocator.sessionId,
          path: writeLocator.path,
          editorBase: originalRef.current,
          content: text,
          encoding: reloadEnc,
        });
        if (!(await saveFile(change))) return;
      } else {
        const expected = await versionRef.current;
        await fsApi.write(writeLocator.sessionId, writeLocator.path, b64, undefined, undefined, undefined, expected ?? undefined);
      }
      versionRef.current = savedHostVersion;
      originalRef.current = text;
      if (mountedRef.current) {
        setDiskChange(null);
        setShowDiff(false);
      }
      if (mountedRef.current) {
        setMeta({ encoding: "utf-8", size: bytes.length });
        if (meta && meta.encoding !== "utf-8") setEnc("utf-8");
      }
      if (shouldClearEditorDirty(savedVersion, editVersionRef.current)) {
        dirtyRef.current = false;
        if (mountedRef.current) {
          const current = locatorRef.current;
          setFileEditorDirty(current.sessionId, current.path, false, caseInsensitive);
          setDirty(false);
        }
      }
      pushToast("success", t("Saved {path}", { path: writeLocator.path }));
    } catch (e) {
      if (isVersionConflict(e)) {
        void checkDisk("conflict");
      } else {
        pushToast("error", t("Save failed: {value}", { value: describeError(e) }));
      }
    } finally {
      endFileEditorOperation(guard);
      saveInFlightRef.current = false;
      if (mountedRef.current) setSaving(false);
    }
  };
  saveRef.current = () => void save();
  const saveNowRef = useRef(save);
  saveNowRef.current = save;

  // checkDisk reads the file again after the host reported a change, or after a save was refused because of one.
  // An unchanged editor takes the new content in place; one with unsaved edits asks first.
  const checkDiskRef = useRef<(reason: "changed" | "conflict") => Promise<void>>(async () => undefined);
  checkDiskRef.current = async (reason) => {
    const view = viewRef.current;
    if (!view || (reason === "changed" && saveInFlightRef.current)) return;
    const locator = locatorRef.current;
    // The locator object is rebuilt on every render; only a different file makes the result stale.
    const stale = () =>
      locatorRef.current.sessionId !== locator.sessionId || locatorRef.current.path !== locator.path || !mountedRef.current;
    let res: Awaited<ReturnType<typeof fsApi.read>>;
    try {
      res = await fsApi.read(locator.sessionId, locator.path);
    } catch (e) {
      if (stale()) return;
      if (fsErrorIsMissing(e)) {
        versionRef.current = Promise.resolve(null);
        setDiskChange({ kind: "deleted" });
      }
      return;
    }
    if (stale() || viewRef.current !== view) return;
    const bin = bytesFromBase64(res.contentBase64);
    const version = await fileVersionOf(bin);
    const known = await versionRef.current;
    if (stale() || viewRef.current !== view) return;
    if (known && known.size === version.size && known.sha256 === version.sha256) {
      if (reason === "changed") setDiskChange((current) => (current?.kind === "deleted" ? null : current));
      return;
    }
    const { text, encoding } = decodeContent(bin, reloadEnc);
    if (reason === "changed" && !dirtyRef.current) {
      applyDiskText(view, text, version, encoding, res.size);
      pushToast("info", t("{path} was changed on the host and has been reloaded", { path: baseName(locator.path) }));
      return;
    }
    setDiskChange({ kind: reason, text, version, encoding, size: res.size });
  };
  const checkDisk = (reason: "changed" | "conflict") => checkDiskRef.current(reason);

  // applyDiskText replaces the document with the host content, keeping the cursor and scroll position where they fit.
  const applyDiskText = (view: EditorView, text: string, version: FileVersion, encoding: string, size: number) => {
    const head = Math.min(view.state.selection.main.head, text.length);
    const scrollTop = view.scrollDOM.scrollTop;
    applyingDiskRef.current = true;
    try {
      view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: text }, selection: { anchor: head } });
    } finally {
      applyingDiskRef.current = false;
    }
    view.scrollDOM.scrollTop = scrollTop;
    originalRef.current = text;
    versionRef.current = Promise.resolve(version);
    dirtyRef.current = false;
    const current = locatorRef.current;
    setFileEditorDirty(current.sessionId, current.path, false, caseInsensitive);
    setDirty(false);
    setMeta({ encoding, size });
    setEol(text.includes("\r\n") ? "CRLF" : "LF");
    setDiskChange(null);
    setShowDiff(false);
    // The host content is no longer what the AI wrote, so its changes can no longer be reverted one by one.
    markReviewConflict(view);
  };

  // applyMerge shows the review's diff in the editor. With controls, each change gets a revert button that writes
  // the reverted file through the editor's own save; without, the diff is for reading only.
  const applyMerge = async (view: EditorView, before: string, controls: boolean) => {
    const { unifiedMergeView } = await import("@codemirror/merge");
    if (viewRef.current !== view || !reviewRef.current) return;
    view.dispatch({
      effects: merge.reconfigure([
        EditorState.readOnly.of(true),
        unifiedMergeView({
          original: before,
          collapseUnchanged: { margin: 3, minSize: 6 },
          mergeControls: controls
            ? (type, action) => {
                if (type === "accept") {
                  const none = document.createElement("span");
                  none.hidden = true;
                  return none;
                }
                const button = document.createElement("button");
                button.type = "button";
                button.className = "nx-btn nx-btn-xs";
                button.textContent = t("Revert this change");
                button.dataset.reviewRevert = "";
                button.onmousedown = (event) => {
                  if (event.button !== 0 || !reviewCanWrite()) return;
                  action(event);
                  void saveNowRef.current();
                };
                return button;
              }
            : false,
        }),
      ]),
    });
  };

  // reviewCanWrite says whether a revert can be saved right now; a revert the save would refuse is not applied.
  const reviewCanWrite = () => {
    const { sessionId: currentSession, path: currentPath } = locatorRef.current;
    return !!reviewRef.current && !reviewRef.current.conflict && !saveInFlightRef.current && !fileEditorRenamePending(currentSession, currentPath);
  };

  const markReviewConflict = (view: EditorView, conflict: ReviewConflict = "changed") => {
    const current = reviewRef.current;
    if (!current || current.conflict) return;
    const next = { ...current, conflict };
    reviewRef.current = next;
    setReview(next);
    void applyMerge(view, current.before, false);
  };

  beginReviewRef.current = () => {
    const view = viewRef.current;
    if (!view) return;
    const request = takeFileReview(locatorRef.current.sessionId, locatorRef.current.path);
    if (!request) return;
    const conflict: ReviewConflict | null = dirtyRef.current ? "dirty" : originalRef.current !== request.after ? "changed" : null;
    const next = { before: request.before, conflict };
    reviewRef.current = next;
    setReview(next);
    setComments([]);
    if (conflict || request.before === "") {
      void applyMerge(view, request.before, false);
      return;
    }
    // A revert is written through save(), which replaces only the host version the editor read. Without a known
    // version that write would be unconditional, so the review stays view-only.
    void versionRef.current.then((version) => {
      if (reviewRef.current !== next || viewRef.current !== view) return;
      if (!version) {
        markReviewConflict(view, "unknown");
        return;
      }
      void applyMerge(view, request.before, true);
    });
  };
  useEffect(() => subscribeFileReview(() => beginReviewRef.current()), []);

  const closeReview = () => {
    reviewRef.current = null;
    setReview(null);
    setComments([]);
    viewRef.current?.dispatch({ effects: merge.reconfigure([]) });
  };

  const restoreAll = async () => {
    const view = viewRef.current;
    const current = reviewRef.current;
    if (!view || !current || current.before === "" || !reviewCanWrite()) return;
    if (!(await versionRef.current)) {
      markReviewConflict(view, "unknown");
      return;
    }
    if (viewRef.current !== view || reviewRef.current !== current || !reviewCanWrite()) return;
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: current.before }, userEvent: "revert" });
    void saveNowRef.current();
  };

  // A host change the editor could not take in place also ends per-change reverts.
  useEffect(() => {
    if (diskChange && viewRef.current) markReviewConflict(viewRef.current);
    // markReviewConflict reads refs only.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [diskChange]);

  const addComment = async () => {
    const view = viewRef.current;
    if (!view) return;
    const doc = view.state.doc;
    const range = view.state.selection.main;
    const line = doc.lineAt(range.from).number;
    const endAt = range.to > range.from && doc.lineAt(range.to).from === range.to ? range.to - 1 : range.to;
    const endLine = Math.max(line, doc.lineAt(endAt).number);
    const anchor = commentAnchor(locatorRef.current.path, { line, endLine });
    const text = await promptText(t("Comment on {anchor}", { anchor }), "", { multiLine: true });
    if (!text?.trim() || viewRef.current !== view) return;
    const quote = quoteLine(doc.line(line).text);
    setComments((prev) => [...prev, { id: `${Date.now()}-${prev.length}`, line, endLine, text: text.trim(), quote }]);
  };

  const sendComments = () => {
    if (comments.length === 0) return;
    const { sessionId: currentSession, path: currentPath } = locatorRef.current;
    askAiAboutFile(currentSession, currentPath);
    useUi.getState().queueAiPrompt(composeLineComments(currentPath, comments));
    setComments([]);
  };

  const parentDir = parentOf(path);
  useFsWatch(sessionId, parentDir ? [parentDir] : [], meta !== null);
  useEffect(() => {
    if (!parentDir) return;
    const name = baseName(path);
    let timer = 0;
    const off = subscribeFsChanged((event) => {
      if (event.sessionId !== sessionId || event.dir !== parentDir) return;
      if (event.names?.length && !event.names.includes(name)) return;
      window.clearTimeout(timer);
      timer = window.setTimeout(() => void checkDiskRef.current("changed"), 300);
    });
    return () => {
      off();
      window.clearTimeout(timer);
    };
  }, [sessionId, path, parentDir]);

  const takeDiskVersion = () => {
    const view = viewRef.current;
    if (!view || !diskChange || diskChange.kind === "deleted") return;
    applyDiskText(view, diskChange.text, diskChange.version, diskChange.encoding, diskChange.size);
  };

  // keepMine accepts the host version as the base the editor content replaces, so the next save overwrites it.
  const keepMine = (thenSave: boolean) => {
    if (!diskChange) return;
    versionRef.current = Promise.resolve(diskChange.kind === "deleted" ? null : diskChange.version);
    setDiskChange(null);
    setShowDiff(false);
    if (thenSave) saveRef.current();
  };

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (!(e.ctrlKey || e.metaKey) || e.key.toLowerCase() !== "s") return;
      const state = useUi.getState();
      if (!isActiveFileEditor(state, sessionId, path, caseInsensitive)) return;
      e.preventDefault();
      if (
        shouldHandleEditorSave(
          state,
          sessionId,
          path,
          dirtyRef.current,
          saveInFlightRef.current,
          caseInsensitive,
        )
      ) {
        saveRef.current();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [sessionId, path, caseInsensitive]);

  const withView = (fn: (v: EditorView) => void) => {
    const v = viewRef.current;
    if (v) fn(v);
  };

  // askAi adds the selected lines, or the whole file when nothing is selected, to the AI composer as a reference.
  const askAiRef = useRef<(scope: "selection" | "file") => void>(() => undefined);
  askAiRef.current = (scope) => {
    const view = viewRef.current;
    if (!view) return;
    const { sessionId: currentSession, path: currentPath } = locatorRef.current;
    const range = view.state.selection.main;
    if (scope === "selection" && !range.empty) {
      const doc = view.state.doc;
      const first = doc.lineAt(range.from).number;
      // A selection that ends at the start of a line does not include that line.
      const endAt = range.to > range.from && doc.lineAt(range.to).from === range.to ? range.to - 1 : range.to;
      askAiAboutEditorSelection({
        sessionId: currentSession,
        path: currentPath,
        text: doc.sliceString(range.from, range.to),
        line: first,
        endLine: Math.max(first, doc.lineAt(endAt).number),
      });
      return;
    }
    askAiAboutFile(currentSession, currentPath);
  };

  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.repeat || isImeKeyEvent(e) || !matchKeybinding(e, "askAiSelection")) return;
      e.preventDefault();
      e.stopPropagation();
      askAiRef.current("selection");
    };
    host.addEventListener("keydown", onKey, true);
    return () => host.removeEventListener("keydown", onKey, true);
  }, []);

  const bindings = useKeybindings();
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const openEditorMenu = (e: ReactMouseEvent) => {
    const view = viewRef.current;
    if (!view) return;
    e.preventDefault();
    const range = view.state.selection.main;
    const selected = range.empty ? "" : view.state.doc.sliceString(range.from, range.to);
    const askAccel = formatBinding(bindings.askAiSelection) || undefined;
    setMenu({
      x: e.clientX,
      y: e.clientY,
      items: [
        {
          kind: "item",
          label: t("Ask AI about selection"),
          accel: selected ? askAccel : undefined,
          disabled: !selected.trim(),
          onSelect: () => askAiRef.current("selection"),
        },
        {
          kind: "item",
          label: t("Ask AI about this file"),
          accel: selected ? undefined : askAccel,
          onSelect: () => askAiRef.current("file"),
        },
        ...(reviewRef.current
          ? ([{ kind: "item", label: t("Comment on selected lines…"), onSelect: () => void addComment() }] satisfies MenuItem[])
          : []),
        { kind: "separator" },
        {
          kind: "item",
          label: t("Copy"),
          disabled: !selected,
          onSelect: () => {
            void copyText(selected).catch((error) => pushToast("error", t("Copy failed: {value}", { value: describeError(error) })));
          },
        },
        {
          kind: "item",
          label: t("Cut"),
          disabled: !selected || view.state.readOnly,
          onSelect: () => {
            void copyText(selected).then(
              () => {
                if (viewRef.current === view && !view.state.readOnly) view.dispatch({ changes: { from: range.from, to: range.to, insert: "" } });
              },
              (error) => pushToast("error", t("Copy failed: {value}", { value: describeError(error) })),
            );
          },
        },
        {
          kind: "item",
          label: t("Paste"),
          disabled: view.state.readOnly,
          onSelect: () => {
            void readText().then(
              (text) => {
                if (viewRef.current !== view || !text || view.state.readOnly) return;
                view.dispatch(view.state.replaceSelection(text));
                view.focus();
              },
              () => pushToast("error", t("Could not read the local clipboard")),
            );
          },
        },
        {
          kind: "item",
          label: t("Select all"),
          onSelect: () => {
            view.dispatch({ selection: { anchor: 0, head: view.state.doc.length } });
            view.focus();
          },
        },
      ],
    });
  };

  const toggleEol = () => {
    withView((v) => {
      const src = v.state.doc.toString();
      const next = eol === "LF" ? src.replace(/\r?\n/g, "\r\n") : src.replace(/\r\n/g, "\n");
      v.dispatch({ changes: { from: 0, to: v.state.doc.length, insert: next } });
      setEol(eol === "LF" ? "CRLF" : "LF");
      pushToast("info", t("Line endings converted to {value}; not saved yet", { value: eol === "LF" ? "CRLF" : "LF" }));
    });
  };

  const reloadFromDisk = () => {
    if (saveInFlightRef.current) {
      pushToast("info", t("A save is in progress; reload the file after it finishes"));
      return;
    }
    if (fileEditorRenamePending(sessionId, path)) {
      pushToast("info", t("A rename is in progress. You can reload the file after it finishes."));
      return;
    }
    setReloadEnc(enc);
    setReloadKey((k) => k + 1);
  };

  const switchEnc = async (next: EncChoice) => {
    if (saveInFlightRef.current) {
      pushToast("info", t("A save is in progress; switch the encoding after it finishes"));
      return;
    }
    if (fileEditorRenamePending(sessionId, path)) {
      pushToast("info", t("A rename is in progress. You can change the encoding after it finishes."));
      return;
    }
    if (
      dirtyRef.current &&
      !(await ask(t("Changing the encoding reloads the file and unsaved changes will be lost. Continue?"), { kind: "warning" }))
    ) {
      return;
    }
    if (saveInFlightRef.current) {
      pushToast("info", t("A save is in progress; switch the encoding after it finishes"));
      return;
    }
    if (fileEditorRenamePending(sessionId, path)) {
      pushToast("info", t("A rename is in progress. You can change the encoding after it finishes."));
      return;
    }
    setEnc(next);
    setReloadEnc(next);
  };

  const { Icon: FileIcon, tone } = fileVisual(path, "file");
  const autoLanguage = detectFileLanguage(path);
  const steps = ZOOM_STEPS.length - 1;
  const fontPx = ZOOM_STEPS[zoom] ?? 13;

  return (
    <div className="nx-pane bg-term">
      <div className="nx-toolbar nx-wrap-toolbar nx-files-editor-bar">
        <FileIcon size={14} className={`shrink-0 ${tone}`} />
        <span className="nx-toolbar-title truncate font-mono">{path}</span>
        {dirty && (
          <span className="nx-badge nx-badge-amber shrink-0">
            <span className="nx-dot" />
            {t("Unsaved")}
          </span>
        )}
        <div className="nx-spacer" />

        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Undo ({value}+Z)", { value: modHint() })}
          aria-label={t("Undo")}
          onClick={() => withView(undo)}
        >
          <IconUndo size={13} />
        </button>
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Redo ({value}+Shift+Z)", { value: modHint() })}
          aria-label={t("Redo")}
          onClick={() => withView(redo)}
        >
          <IconRedo size={13} />
        </button>
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Find / replace ({value}+F)", { value: modHint() })}
          aria-label={t("Find / replace")}
          onClick={() => withView(openSearchPanel)}
        >
          <IconSearch size={13} />
        </button>

        {previewKind && (
          <button
            className={`nx-btn nx-btn-xs ${previewing ? "nx-btn-primary" : "nx-btn-ghost"}`}
            title={previewing ? t("Show source") : t("Preview the rendered result")}
            aria-pressed={previewing}
            onClick={() => {
              setPreviewText(viewRef.current?.state.doc.toString() ?? "");
              setPreview((value) => !value);
            }}
          >
            <IconEye size={12} />
            {t("Preview")}
          </button>
        )}

        <span className="nx-divider-v" />

        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Decrease font size")}
          aria-label={t("Decrease font size")}
          disabled={zoom <= 0}
          onClick={() => setZoom((z) => Math.max(0, z - 1))}
        >
          <IconMinus size={13} />
        </button>
        <span
          className="w-[22px] shrink-0 text-center text-[10.5px] text-neutral-500"
          title={t("Current font size")}
        >
          {fontPx}
        </span>
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Increase font size")}
          aria-label={t("Increase font size")}
          disabled={zoom >= steps}
          onClick={() => setZoom((z) => Math.min(steps, z + 1))}
        >
          <IconPlus size={13} />
        </button>

        <span className="nx-divider-v" />

        <button
          className="nx-btn nx-btn-ghost nx-btn-xs font-mono"
          title={t("Current line ending {eol}; click to convert", { eol })}
          onClick={toggleEol}
        >
          {eol}
        </button>
        <Select
          className="w-auto shrink-0"
          triggerClassName="nx-btn nx-btn-ghost nx-btn-xs font-mono"
          ariaLabel={t("Decoding")}
          title={meta && enc === "auto"
            ? t("Decoding: {encoding} (detected as {detected})", { encoding: ENC_LABEL[enc], detected: meta.encoding.toUpperCase() })
            : t("Decoding: {encoding}", { encoding: ENC_LABEL[enc] })}
          value={enc}
          disabled={saving}
          options={(Object.keys(ENC_LABEL) as EncChoice[]).map((k) =>
            k === "auto"
              ? {
                  value: k,
                  label: enc === "auto" && meta ? meta.encoding.toUpperCase() : ENC_LABEL[k],
                  description: t("Auto-detect"),
                }
              : { value: k, label: ENC_LABEL[k] },
          )}
          onChange={(value) => void switchEnc(value as EncChoice)}
        />
        <Select
          className="w-[124px] shrink-0"
          ariaLabel={t("Syntax highlighting")}
          title={t("Syntax highlighting (a manual choice applies only to the currently open file)")}
          value={languageChoice}
          options={[
            { value: "auto", label: autoLanguage ? t("Auto ({value})", { value: fileLanguageLabel(autoLanguage) }) : t("Auto") },
            { value: "plain", label: t("Plain text") },
            ...FILE_LANGUAGE_OPTIONS.map((option) => ({ value: option.id, label: option.label })),
          ]}
          onChange={(value) =>
            setLanguageSelection({
              sessionId,
              path,
              choice: value as FileLanguageChoice,
            })
          }
        />
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Reload (discard unsaved changes)")}
          aria-label={t("Reload")}
          disabled={saving}
          onClick={() => {
            if (!dirtyRef.current) {
              reloadFromDisk();
              return;
            }
            void ask(t("Reloading discards unsaved changes. Continue?")).then((ok) => {
              if (ok) reloadFromDisk();
            });
          }}
        >
          <IconRefresh size={13} />
        </button>

        <span className="nx-divider-v" />

        <button
          className={`nx-btn nx-btn-sm max-[560px]:order-first ${dirty ? "nx-btn-primary" : "nx-btn-ghost"}`}
          disabled={!dirty || saving}
          onClick={() => void save()}
          title={t("Save")}
        >
          <IconSave size={13} />
          {saving ? t("Saving…") : t("Save")}
          <span className={`nx-kbd max-[560px]:hidden ${dirty ? "border-white/25 text-white" : ""}`}>{modHint()} S</span>
        </button>
        {onClose && (
          <button className="nx-icon-btn" onClick={onClose} title={t("Close editor")}
          aria-label={t("Close editor")}>
            <IconClose size={14} />
          </button>
        )}
      </div>

      {meta && (
        <div className="flex h-[22px] shrink-0 items-center gap-2 overflow-hidden border-b border-neutral-800/60 px-3 text-[10.5px] text-neutral-500">
          <IconLocate size={10} />
          <span>{(meta.size / 1024).toFixed(1)} KB</span>
          <span className="text-neutral-700">|</span>
          <span>{meta.encoding.toUpperCase()}</span>
          <span className="text-neutral-700">|</span>
          <span>{eol}</span>
        </div>
      )}

      {diskChange && (
        <div
          className="shrink-0 border-b border-amber-500/30 bg-amber-500/10 px-3 py-1.5 text-[11.5px] text-amber-300"
          role="alert"
          data-testid="file-disk-change"
          data-kind={diskChange.kind}
        >
          <div className="flex flex-wrap items-center gap-2">
            <span className="min-w-0 flex-1">
              {diskChange.kind === "deleted"
                ? t("This file was deleted or moved on the host. Saving will create it again.")
                : diskChange.kind === "conflict"
                  ? t("Save refused: the file was changed on the host after it was opened.")
                  : t("This file was changed on the host while the editor has unsaved changes.")}
            </span>
            {diskChange.kind === "deleted" ? (
              <button className="nx-btn nx-btn-sm" onClick={() => keepMine(false)}>
                {t("Got it")}
              </button>
            ) : (
              <>
                <button className="nx-btn nx-btn-sm" onClick={() => setShowDiff((v) => !v)}>
                  {showDiff ? t("Hide differences") : t("Compare")}
                </button>
                <button className="nx-btn nx-btn-sm" onClick={takeDiskVersion}>
                  {t("Use the host version")}
                </button>
                <button className="nx-btn nx-btn-sm" onClick={() => keepMine(diskChange.kind === "conflict")}>
                  {diskChange.kind === "conflict" ? t("Overwrite with my version") : t("Keep my changes")}
                </button>
              </>
            )}
          </div>
          {showDiff && diskChange.kind !== "deleted" && (
            <pre
              className="mt-1.5 max-h-48 overflow-auto rounded bg-black/30 p-2 font-mono text-[11px] leading-4 text-neutral-300"
              data-testid="file-disk-diff"
            >
              {simpleDiff(diskChange.text, viewRef.current?.state.doc.toString() ?? "")
                .map((line) => diffLineText(line))
                .join("\n") || t("No differences")}
            </pre>
          )}
        </div>
      )}

      {review && (
        <div
          className="shrink-0 border-b border-neutral-800/60 px-3 py-1.5 text-[11.5px] text-neutral-300"
          role="region"
          aria-label={t("AI changes")}
          data-testid="ai-change-review"
          data-conflict={review.conflict ?? undefined}
        >
          <div className="flex flex-wrap items-center gap-2">
            <span className={`min-w-0 flex-1 ${review.conflict ? "text-amber-300" : ""}`} role={review.conflict ? "alert" : undefined}>
              {review.conflict === "changed"
                ? t("The file changed after the AI edited it; you can view the diff but not revert individual changes.")
                : review.conflict === "unknown"
                  ? t("The file's version on the host could not be confirmed; you can only view the diff.")
                  : review.conflict === "dirty"
                    ? t("The editor has unsaved changes; you can only view the diff. Save or discard them, then open it again.")
                    : t("AI changes")}
            </span>
            {!review.conflict && review.before !== "" && (
              <button className="nx-btn nx-btn-sm" disabled={saving} onClick={() => void restoreAll()}>
                {t("Restore all")}
              </button>
            )}
            <button className="nx-btn nx-btn-sm" onClick={closeReview}>
              {t("Close diff")}
            </button>
          </div>
          {comments.length > 0 && (
            <div className="mt-1.5 flex flex-col gap-1" aria-label={t("Comments")}>
              <div className="flex flex-wrap gap-1">
                {comments.map((comment) => (
                  <span key={comment.id} className="nx-chip" title={comment.text} data-comment-id={comment.id}>
                    <span className="truncate">
                      {commentAnchor(baseName(path), comment)} · {comment.text}
                    </span>
                    <button
                      className="nx-chip-x"
                      title={t("Remove comment")}
                      onClick={() => setComments((prev) => prev.filter((x) => x.id !== comment.id))}
                    >
                      <IconClose size={10} />
                    </button>
                  </span>
                ))}
              </div>
              <div>
                <button className="nx-btn nx-btn-sm nx-btn-primary" onClick={sendComments}>
                  {t("Send to AI")}
                </button>
              </div>
            </div>
          )}
        </div>
      )}

      <div
        ref={hostRef}
        className={`min-h-0 flex-1 overflow-auto ${previewing ? "hidden" : ""}`}
        style={{ fontSize: fontPx }}
        onContextMenu={openEditorMenu}
      />
      {previewing && previewKind && (
        <div className="min-h-0 flex-1 overflow-hidden">
          <TextPreview kind={previewKind} text={previewText} />
        </div>
      )}
      <ContextMenu state={menu} onClose={() => setMenu(null)} />
      {searchHost &&
        createPortal(<EditorSearchBar view={searchHost.view} state={searchHost.state} />, searchHost.dom)}
    </div>
  );
}
