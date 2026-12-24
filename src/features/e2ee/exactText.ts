/** A piece of a text: as it is, or `mark` for something that would be invisible or change what is seen. */
export type TextPart = { text: string } | { mark: string; count: number; breaks: boolean };

// Controls, line and paragraph separators, unusual spaces, format characters with the marks for the writing direction,
// lone halves of a character, characters without a meaning of their own, and letters that look empty.
const HIDDEN = /[\p{Cc}\p{Zl}\p{Zp}\p{Cf}\p{Cs}\p{Co}\p{Cn}\p{Default_Ignorable_Code_Point}\u2800]|(?! )\p{Zs}/u;
const NAMES: Record<string, string> = { "\n": "\\n", "\r": "\\r", "\t": "\\t", " ": "space" };
/** More spaces than this in a row could move the rest of a text out of sight. */
const SPACES = 4;

/** Splits a text of the server so that nothing in it can hide. */
export function visibleParts(text: string): TextPart[] {
  const parts: TextPart[] = [];
  let plain = "";
  const flush = () => {
    if (plain) parts.push({ text: plain });
    plain = "";
  };
  const chars = [...text];
  for (let at = 0; at < chars.length;) {
    const char = chars[at];
    let end = at + 1;
    while (end < chars.length && chars[end] === char) end++;
    const count = end - at;
    if (HIDDEN.test(char) || (char === " " && count > SPACES)) {
      flush();
      parts.push({ mark: NAMES[char] ?? `U+${char.codePointAt(0)!.toString(16).toUpperCase().padStart(4, "0")}`, count, breaks: char === "\n" });
    } else {
      plain += char.repeat(count);
    }
    at = end;
  }
  flush();
  return parts;
}

/** The same as one string, for a name inside a sentence. */
export const exactName = (text: string): string =>
  visibleParts(text).map((part) => ("text" in part ? part.text : `[${part.count > 1 ? `${part.mark} ×${part.count}` : part.mark}]`)).join("");

/** The form in which an address with letters of other scripts is looked up, or "": letters that look alike differ in it. */
export function punycode(address: string): string {
  // Of an URL only the host; that of a jump host stands in brackets behind its name.
  const whole = /\(([^()]+)\)$/.exec(address)?.[1] ?? address;
  const host = whole.trim().replace(/^[a-z][a-z0-9+.-]*:\/\//i, "").replace(/[/?#].*$/su, "").replace(/^.*@/su, "").replace(/:\d+$/, "");
  if (!/[^\p{ASCII}]/u.test(host)) return "";
  try {
    const { hostname } = new URL(`http://${host}/`);
    return hostname.includes("xn--") ? hostname : "";
  } catch {
    return ""; // no name that can be looked up
  }
}
