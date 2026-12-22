const CLOSE_JOIN = /[　-〿぀-ヿ㐀-鿿가-힯＀-￯]/;

/** Inserts text at the caret of value, with a space between two Latin words. Returns the new value and caret. */
export function insertAtCaret(value: string, caret: number, text: string): { value: string; caret: number } {
  const at = Math.max(0, Math.min(caret, value.length));
  const before = value.slice(0, at);
  const after = value.slice(at);
  const last = before.slice(-1);
  const needsSpace = before !== "" && !/\s/.test(last) && !CLOSE_JOIN.test(last) && !CLOSE_JOIN.test(text.charAt(0));
  const insert = `${needsSpace ? " " : ""}${text}`;
  return { value: `${before}${insert}${after}`, caret: at + insert.length };
}

/** Replaces the last occurrence of previous with next; null when the user already edited it away. */
export function replaceInserted(value: string, previous: string, next: string): string | null {
  const index = value.lastIndexOf(previous);
  if (index < 0) return null;
  return `${value.slice(0, index)}${next}${value.slice(index + previous.length)}`;
}
