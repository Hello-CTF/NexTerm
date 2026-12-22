import { insertAtCaret, replaceInserted } from "./voiceText";
import { isKeyboardCaptured } from "../../app/inputCapture";

// Text fields voice input may write to. A field is judged by its attributes alone, so the value of a password, a
// revealed key or a one-time code is never read. Fields that hold a secret as plain text carry data-no-dictation.

const TEXT_TYPES = new Set(["text", "search", "url", "tel", "email"]);
const SECRET_AUTOCOMPLETE = /(^|\s)(one-time-code|current-password|new-password|cc-\S+)(\s|$)/i;
const EDITABLE = "[contenteditable]:not([contenteditable='false'])";

type TextControl = HTMLInputElement | HTMLTextAreaElement;

function isTextControl(element: Element): element is TextControl {
  return element instanceof HTMLTextAreaElement || (element instanceof HTMLInputElement && TEXT_TYPES.has(element.type));
}

/** The writable, non-secret text field that focus on this element addresses, or null. */
export function dictationField(element: Element): HTMLElement | null {
  // A terminal's hidden textarea is a keyboard, not a field: only the terminal's own path may write there.
  if (element.closest(".xterm, [data-no-dictation], [aria-hidden='true']")) return null;
  const field = isTextControl(element) ? element : element.closest<HTMLElement>(EDITABLE);
  if (!field || field.getAttribute("aria-readonly") === "true" || field.getAttribute("aria-disabled") === "true") return null;
  if (isTextControl(field)) {
    if (field.readOnly || field.matches(":disabled")) return null;
    if (SECRET_AUTOCOMPLETE.test(field.getAttribute("autocomplete") ?? "")) return null;
  }
  return field;
}

function writable(field: HTMLElement): boolean {
  return field.isConnected && dictationField(field) === field;
}

/** Sets a value the way typing does, so React sees the change. False when the field did not keep the text. */
async function setControlValue(field: TextControl, value: string, text: string): Promise<boolean> {
  if (field.maxLength >= 0 && value.length > field.maxLength) return false;
  const prototype = field instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(prototype, "value")!.set!.call(field, value);
  field.dispatchEvent(new InputEvent("input", { bubbles: true, inputType: "insertText", data: text }));
  // A controlled field shows its previous value until React has rendered the change.
  await new Promise((resolve) => setTimeout(resolve, 0));
  return field.value.includes(text);
}

async function editorView(field: HTMLElement) {
  if (!field.classList.contains("cm-content")) return null;
  // The editor that owns the field has loaded this module already.
  const { EditorView } = await import("@codemirror/view");
  const view = EditorView.findFromDOM(field);
  return view && writable(field) && !view.state.readOnly ? view : null;
}

function singleLine(field: HTMLElement, text: string): string {
  return field instanceof HTMLInputElement ? text.replace(/\s*[\r\n]+\s*/g, " ") : text;
}

/** Inserts text at the caret of a field. False when it can no longer be written to; nothing was inserted then. */
export async function insertIntoField(field: HTMLElement, spoken: string): Promise<boolean> {
  if (!writable(field)) return false;
  const text = singleLine(field, spoken);
  if (isTextControl(field)) {
    const result = insertAtCaret(field.value, field.selectionStart ?? field.value.length, text);
    if (!(await setControlValue(field, result.value, text))) return false;
    // Selecting in a field without focus would move focus there in some browsers.
    if (document.activeElement === field && field.selectionStart !== null) field.setSelectionRange(result.caret, result.caret);
    return true;
  }
  const view = await editorView(field);
  if (view) {
    const at = view.state.selection.main.head;
    const line = view.state.doc.lineAt(at);
    const result = insertAtCaret(line.text, at - line.from, text);
    const insert = result.value.slice(at - line.from, result.caret);
    view.dispatch({ changes: { from: at, insert }, selection: { anchor: at + insert.length }, scrollIntoView: true, userEvent: "input" });
    return true;
  }
  return document.activeElement === field && typeof document.execCommand === "function" && document.execCommand("insertText", false, text);
}

/** Replaces text inserted before. False when it is no longer there or the field cannot be written to. */
export async function replaceInField(field: HTMLElement, spokenBefore: string, spokenAfter: string): Promise<boolean> {
  if (!writable(field)) return false;
  const previous = singleLine(field, spokenBefore);
  const next = singleLine(field, spokenAfter);
  if (isTextControl(field)) {
    const value = replaceInserted(field.value, previous, next);
    return value !== null && (await setControlValue(field, value, next));
  }
  const view = await editorView(field);
  const from = view ? view.state.doc.toString().lastIndexOf(previous) : -1;
  if (!view || from < 0) return false;
  view.dispatch({ changes: { from, to: from + previous.length, insert: next }, userEvent: "input" });
  return true;
}

/** Whether focusing the element takes the keyboard from no other field the user moved to while speaking. */
export function mayTakeFocus(element: Element | null): boolean {
  const active = document.activeElement;
  if (isKeyboardCaptured()) return false;
  return !active || !!element?.contains(active) || !active.matches(`input, textarea, select, ${EDITABLE}`);
}
