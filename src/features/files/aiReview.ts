import { openFileTab, useUi } from "../../app/store";
import { t } from "../../i18n";

// A file change the AI made, to review in the file editor: the content before the write and the content the write
// left on the host.
export interface AiFileReview {
  before: string;
  after: string;
}

// A request no editor picked up (the open failed or was cancelled) must not start a review in a later, unrelated open.
const REVIEW_TTL_MS = 30_000;
const pending = new Map<string, { review: AiFileReview; at: number }>();
const listeners = new Set<() => void>();

function key(sessionId: string, path: string): string {
  return `${sessionId}\u0000${path}`;
}

export function requestFileReview(sessionId: string, path: string, review: AiFileReview): void {
  pending.set(key(sessionId, path), { review, at: Date.now() });
  for (const listener of [...listeners]) listener();
}

/** Takes the pending review for this file, if any; each request is delivered once. */
export function takeFileReview(sessionId: string, path: string): AiFileReview | null {
  const k = key(sessionId, path);
  const entry = pending.get(k);
  pending.delete(k);
  return entry && Date.now() - entry.at <= REVIEW_TTL_MS ? entry.review : null;
}

export function subscribeFileReview(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

// openAiChangeReview opens the changed file in the editor and shows the AI's change there as a diff.
export function openAiChangeReview(sessionId: string, path: string, review: AiFileReview): boolean {
  if (!useUi.getState().sessions.some((session) => session.id === sessionId)) {
    useUi.getState().pushToast("info", t("The session of this file is closed"));
    return false;
  }
  requestFileReview(sessionId, path, review);
  openFileTab(sessionId, path);
  return true;
}

// LineComment is a review note on lines of the file as it is now (1-based, inclusive).
export interface LineComment {
  id: string;
  line: number;
  endLine: number;
  text: string;
  // The first commented line, quoted so the AI sees what the note is about.
  quote: string;
}

const QUOTE_RUNES = 160;

export function commentAnchor(path: string, comment: Pick<LineComment, "line" | "endLine">): string {
  return comment.line === comment.endLine ? `${path}:${comment.line}` : `${path}:${comment.line}-${comment.endLine}`;
}

export function quoteLine(text: string): string {
  const runes = Array.from(text.replace(/\t/g, "  ").trimEnd());
  return runes.length > QUOTE_RUNES ? `${runes.slice(0, QUOTE_RUNES).join("")}…` : runes.join("");
}

// composeLineComments turns review comments into one composer message anchored by file:line, in line order.
export function composeLineComments(path: string, comments: readonly LineComment[]): string {
  const sorted = [...comments].sort((a, b) => a.line - b.line || a.endLine - b.endLine);
  const lines = [t("My comments on the changes to {path}:", { path })];
  for (const comment of sorted) {
    const text = comment.text.trim().replace(/\r?\n/g, "\n  ");
    lines.push(`- ${commentAnchor(path, comment)}: ${text}`);
    if (comment.quote.trim()) lines.push(`  > ${comment.quote}`);
  }
  return lines.join("\n");
}
