import { t } from "../i18n";

// Text joined from pieces in the interface language. The separators and brackets are catalog entries, so each
// language gets its own punctuation (full-width in Chinese and Japanese) instead of punctuation fixed in the code.

// joinNames lists names or short items: "web-01, web-02".
export function joinNames(items: readonly string[]): string {
  return items.length === 0 ? "" : items.reduce((first, second) => t("{first}, {second}", { first, second }));
}

// joinClauses lists clauses that each say something on their own: "2 failed; 1 skipped".
export function joinClauses(items: readonly string[]): string {
  return items.length === 0 ? "" : items.reduce((first, second) => t("{first}; {second}", { first, second }));
}

// joinSentences runs whole sentences together; languages written without spaces join them directly.
export function joinSentences(items: readonly string[]): string {
  return items.length === 0 ? "" : items.reduce((first, second) => t("{first} {second}", { first, second }));
}

// joinPhrases lists short phrases of one statement: "3 succeeded, 1 failed".
export function joinPhrases(items: readonly string[]): string {
  return items.join(t(", "));
}

// joinStats lists the counts of a summary line: "12 characters · 3 tools".
export function joinStats(items: readonly string[]): string {
  return items.length === 0 ? "" : items.reduce((first, second) => t("{first} · {second}", { first, second }));
}

// labeled puts a label in front of what it introduces: "web-01: connection refused".
export function labeled(label: string, reason: string | null | undefined): string {
  return t("{label}: {reason}", { label, reason: reason ?? "" });
}

// withNote adds a note in brackets after a text: "web-01 (connecting)".
export function withNote(text: string, note: string): string {
  return t("{text} ({note})", { text, note });
}

// quoted marks a name the user chose: "\"deploy\"".
export function quoted(name: string): string {
  return t("\"{name}\"", { name });
}
