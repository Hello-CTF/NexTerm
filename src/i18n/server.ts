// Backend messages reach the interface already written in English, the source language. The server catalog maps each
// Go format string to its translation; a message is matched against the templates and its arguments are carried
// over, translated in turn when they are messages themselves (a wrapped error).
//
// Without a script to tell source text from other text, a template must say enough to be recognized: one whose
// literal text has fewer than MIN_TEMPLATE_LETTERS letters ("%s: %v", "%s (%s)") would match arbitrary text, so it
// is not used for matching. A template that opens with an argument ("%s failed: %s", "%s does not exist") names its
// subject there: a name, a path, an address or a message. A library error would fit it too ("ssh: handshake failed:
// EOF", "open /x: file does not exist", "file does not exist"), so the subject may not be an error chain, the shape
// a library error opens with, unless it is a catalog message itself. Nor may it be a bare lowercase word when the
// rest of the template is as short as a library error's ("%s does not exist", "%s failed: %s", "%s is empty"); after
// a longer sentence ("%s runs code from standard input", "%s cannot be empty") the word is a name the backend gave.
//
// A message that fits both a template opening with a wrapped error ("%w: %s is not a regular file") and one that
// opens with literal text ("Failed to read the file: %w") is read by the literal one: the backend writes its labels
// outermost, so the text at the start is the label and the rest the error it wraps.

type Entry = string | { other: string };

interface Template {
  matcher: RegExp;
  target: string;
  verbs: string[];
  // The longest literal part, which a message must contain for the template to be tried.
  anchor: string;
  // Literal text length, which orders the templates: the more a template spells out, the more specific it is.
  literal: number;
  // Whether the first argument opens the template, as its subject.
  subject: boolean;
  // Whether the literal text after the subject is as short as a library error's (" does not exist", " failed: ").
  libraryShape: boolean;
  // Whether the template opens with literal text.
  leading: boolean;
  // A failure label whose last argument, at its end, is a wrapped error: "operation" names what failed ("Failed to
  // read the file: %w", "SSH connection to %s failed: %s"), "category" only the kind of error ("Database error: %s").
  label: "operation" | "category" | null;
}

export interface ServerCatalog {
  exact: Map<string, string>;
  templates: Template[];
}

const VERB = /%(?:\[\d+\])?[-+# 0]*\d*(?:\.\d+)?[sdvqwxXfgtT]/g;
const LETTER = /\p{L}/gu;
const MIN_TEMPLATE_LETTERS = 4;
const MAX_DEPTH = 3;
// A failure label: "Failed to read the file: ", "Database error: ", "Asset reachability probe failed: ".
const LABEL = /^(?:Failed to [^:]{1,60}|[^:]{1,60} (?:error|failed|failure)): $/i;
const CATEGORY = /^[^:]{1,60} error: $/i;
// The ": " that joins the layers of an error chain, or a line break; and a bare lowercase word ("file", "read").
const ERROR_CHAIN = /: |\n/;
const BARE_WORD = /^[a-z]+$/;
// The most literal text after a bare-word subject that still reads like a library error: " does not exist" (15),
// " already exists", " failed: ", " is empty". " cannot be empty" (16) and longer sentences name the subject.
const LIBRARY_SHAPE_LENGTH = 15;
const MESSAGE_VERB = /[svwq]$/;

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function verbPattern(verb: string): string {
  const kind = verb.at(-1);
  if (kind === "d") return "(-?\\d+)";
  if (kind === "f" || kind === "g") return "(-?[\\d.eE+-]+)";
  return "([\\s\\S]+?)";
}

function textOf(entry: Entry): string {
  return typeof entry === "string" ? entry : entry.other;
}

export function compileServerCatalog(catalog: Record<string, Entry>): ServerCatalog {
  const exact = new Map<string, string>();
  const templates: Template[] = [];
  for (const [source, entry] of Object.entries(catalog)) {
    const target = textOf(entry);
    const verbs = source.match(VERB) ?? [];
    if (verbs.length === 0) {
      exact.set(source.replaceAll("%%", "%"), target.replaceAll("%%", "%"));
      continue;
    }
    const parts = source.split(VERB).map((part) => part.replaceAll("%%", "%"));
    if ((parts.join("").match(LETTER) ?? []).length < MIN_TEMPLATE_LETTERS) continue;
    let pattern = escapeRegExp(parts[0]);
    verbs.forEach((verb, index) => {
      pattern += verbPattern(verb) + escapeRegExp(parts[index + 1]);
    });
    const anchor = parts.reduce((longest, part) => (part.length > longest.length ? part : longest), "");
    const literal = parts.join("").length;
    const subject = parts[0] === "" && MESSAGE_VERB.test(verbs[0] ?? "");
    const libraryShape = parts.slice(1).join("").length <= LIBRARY_SHAPE_LENGTH;
    templates.push({
      matcher: new RegExp(`^${pattern}$`), target, verbs, anchor, literal, subject, libraryShape, leading: parts[0] !== "", label: labelKind(parts, verbs),
    });
  }
  // More literal text first, so a specific template ("Restart failed: %s") wins over a general one ("%s failed: %s");
  // with as much text, fewer arguments are more specific.
  templates.sort((a, b) => b.literal - a.literal || a.verbs.length - b.verbs.length);
  return { exact, templates };
}

// labelKind tells a failure label ending in a wrapped error ("Failed to read %s: %w", "%s tunnel dial failed: %w",
// "Internal error: %s: %v") from a template whose last argument is a value ("Unknown argument %s").
function labelKind(parts: string[], verbs: string[]): Template["label"] {
  if (parts.at(-1) !== "" || !MESSAGE_VERB.test(verbs.at(-1) ?? "")) return null;
  const lead = parts.slice(0, -1).join("x");
  if (!LABEL.test(parts[0]) && !LABEL.test(lead)) return null;
  return CATEGORY.test(parts[0]) || CATEGORY.test(lead) ? "category" : "operation";
}

function fill(target: string, args: string[]): string {
  let next = 0;
  return target
    .replace(VERB, (verb) => {
      const indexed = /^%\[(\d+)\]/.exec(verb);
      const index = indexed ? Number(indexed[1]) - 1 : next++;
      return args[index] ?? "";
    })
    .replaceAll("%%", "%");
}

// ServerMatch is a message recognized as a backend message: an exact catalog entry, or a template with the
// arguments it was filled with.
export type ServerMatch = { exact: string } | { template: Template; args: string[] };

// matchServer recognizes a backend message by the catalog's source text.
export function matchServer(catalog: ServerCatalog, text: string): ServerMatch | null {
  if (!text) return null;
  const exact = catalog.exact.get(text);
  if (exact !== undefined) return { exact };
  // The first match that opens with an argument is kept while a template opening with literal text may still match.
  let opening: ServerMatch | null = null;
  for (const template of catalog.templates) {
    if (opening && !template.leading) continue;
    if (!text.includes(template.anchor)) continue;
    const match = template.matcher.exec(text);
    if (!match || (template.subject && libraryText(catalog, template, match[1]))) continue;
    const found = { template, args: match.slice(1) };
    if (template.leading) return found;
    opening ??= found;
  }
  return opening;
}

// libraryText reports whether the subject of a template looks like the start of a library error rather than a value
// the backend named.
function libraryText(catalog: ServerCatalog, template: Template, subject: string): boolean {
  if (catalog.exact.has(subject)) return false;
  return ERROR_CHAIN.test(subject) || (template.libraryShape && BARE_WORD.test(subject));
}

// labelArgument returns the wrapped error of a template that is only a label in front of it ("Failed to read the
// file: %w", "Internal error: %s: %v"): the label alone explains nothing, so its last argument decides whether the
// message is readable. Other matches return null.
export function labelArgument(found: ServerMatch): string | null {
  if (!("template" in found)) return null;
  return found.template.label ? (found.args.at(-1) ?? null) : null;
}

// relabel fills an operation label with an explanation in place of its wrapped error, in the catalog's language:
// "Failed to listen on the forwarding port: <explanation>". Other matches return null.
export function relabel(catalog: ServerCatalog, found: ServerMatch, explanation: string): string | null {
  if (!("template" in found) || found.template.label !== "operation") return null;
  const { template } = found;
  const args = found.args.map((arg, index) => {
    if (index === found.args.length - 1) return explanation;
    const kind = template.verbs[index]?.at(-1);
    return kind === "s" || kind === "v" || kind === "w" || kind === "q" ? translateServer(catalog, arg, 1) : arg;
  });
  return fill(template.target, args);
}

export function translateServer(catalog: ServerCatalog, text: string, depth = 0): string {
  if (depth > MAX_DEPTH || !text) return text;
  const found = matchServer(catalog, text);
  if (!found) return text;
  if ("exact" in found) return found.exact;
  const { template } = found;
  const args = found.args.map((arg, index) => {
    const kind = template.verbs[index]?.at(-1);
    return kind === "s" || kind === "v" || kind === "w" || kind === "q" ? translateServer(catalog, arg, depth + 1) : arg;
  });
  return fill(template.target, args);
}
