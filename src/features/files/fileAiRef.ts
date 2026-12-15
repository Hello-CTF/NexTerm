import { openFileTab, useUi } from "../../app/store";
import { t } from "../../i18n";
import { clipRefText, newRefId, REF_TEXT_RUNES, singleLine } from "../ai/refText";
import type { RefFileSource } from "../ai/panel/aiSidebarShared";
import { requestFileReveal } from "./fileReveal";
import { baseName } from "./pathUtils";

function toast(text: string) {
  useUi.getState().pushToast("info", text);
}

function hostName(sessionId: string): string {
  return useUi.getState().sessions.find((session) => session.id === sessionId)?.name ?? "";
}

function fileDetail(sessionId: string, path: string): string {
  const host = hostName(sessionId);
  return singleLine(host ? `${path} · ${host}` : path);
}

export function lineRangeLabel(line: number, endLine: number): string {
  return line === endLine ? `${line}` : `${line}-${endLine}`;
}

export interface EditorSelectionRef {
  sessionId: string;
  path: string;
  text: string;
  // 1-based, inclusive.
  line: number;
  endLine: number;
}

// askAiAboutEditorSelection queues the selected lines of a file as a text reference, labelled with the file and
// line range. The excerpt travels as a data reference (with its path, so the AI is told which file it is from),
// never as part of the user's message.
export function askAiAboutEditorSelection(selection: EditorSelectionRef): boolean {
  if (!selection.text.trim()) {
    toast(t("Select something in the editor to ask about first"));
    return false;
  }
  const { text, clipped } = clipRefText(selection.text, "head");
  if (clipped) toast(t("The selection is long; the AI only sees the first {limit} characters", { limit: REF_TEXT_RUNES }));
  const id = newRefId("editor");
  const ui = useUi.getState();
  ui.queueAiRef({
    kind: "text",
    id,
    label: `${baseName(selection.path)}:${lineRangeLabel(selection.line, selection.endLine)}`,
    detail: fileDetail(selection.sessionId, selection.path),
    refId: id,
    path: selection.path,
    sessionId: selection.sessionId,
    text,
    selection: true,
    sourceFile: { sessionId: selection.sessionId, path: selection.path, line: selection.line, endLine: selection.endLine },
  });
  ui.setRightOpen(true);
  return true;
}

// fileRefId keys a whole-file reference by host and path, so the same file referenced twice stays one chip.
export function fileRefId(sessionId: string, path: string): string {
  return `path:${encodeURIComponent(sessionId)}:${path}`;
}

// askAiAboutFile queues a whole file as a file reference. Only the path travels; the backend reads the saved file
// from the host when the message is sent, so the file does not need to be open.
export function askAiAboutFile(sessionId: string, path: string): boolean {
  if (!sessionId || !path) return false;
  const id = fileRefId(sessionId, path);
  const ui = useUi.getState();
  ui.queueAiRef({
    kind: "file",
    id,
    label: baseName(path) || path,
    detail: fileDetail(sessionId, path),
    refId: id,
    path,
    sessionId,
    sourceFile: { sessionId, path },
  });
  ui.setRightOpen(true);
  return true;
}

// revealFileSource opens the file a reference came from and moves to its line range.
export function revealFileSource(source: RefFileSource): boolean {
  if (!useUi.getState().sessions.some((session) => session.id === source.sessionId)) {
    toast(t("The session of the source file is closed"));
    return false;
  }
  if (source.line) {
    requestFileReveal(source.sessionId, source.path, { line: source.line, endLine: source.endLine ?? source.line });
  }
  openFileTab(source.sessionId, source.path);
  return true;
}
