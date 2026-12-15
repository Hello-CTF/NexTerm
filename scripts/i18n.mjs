#!/usr/bin/env node
// Interface translation tooling. English in the code is the source text and the key of every catalog; Simplified
// Chinese and the other languages are catalogs under src/i18n/locales/<locale>/.
//
//   node scripts/i18n.mjs check [--strict]            stale keys, placeholder and plural mismatches; --strict also
//                                                     fails on missing translations
//   node scripts/i18n.mjs status                      translated / total per language and kind
//   node scripts/i18n.mjs sync                        drop stale keys and sort every catalog
//   node scripts/i18n.mjs missing <locale> <kind> [--offset N] [--limit N] [--out file]
//                                                     untranslated source keys as a JSON array
//   node scripts/i18n.mjs merge <locale> <kind> <file> merge a JSON object of translations after validating it
//   node scripts/i18n.mjs validate <locale> <kind> <file>  report the problems of a translation file
//   node scripts/i18n.mjs chunks <kind> <size> <dir> [--locale <locale>]
//                                                     untranslated keys with a file that uses each, in numbered files
//
// Kinds: ui is the frontend's t() keys; server is the backend's messages, the first argument of msg.Errorf, msg.New,
// msg.Sprintf and msg.T (package internal/msg) in Go files outside tests. That argument must be one string literal.
//
// The English catalogs hold no translations, since the source text is already English. en/ui is partial: it holds
// only plural forms of source keys, such as "{count} hosts": { "one": "{count} host", "other": "{count} hosts" }.
// en/server lists every server key as itself (or its plural forms), so the interface recognizes the backend's own
// messages in English; sync fills it.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const SRC = path.join(ROOT, "src");
const I18N_DIR = path.join(SRC, "i18n");
const LOCALES_DIR = path.join(I18N_DIR, "locales");
const SOURCE_LOCALE = "en";
const KINDS = ["ui", "server"];
const PLURAL_FORMS = new Set(["zero", "one", "two", "few", "many", "other"]);
const SKIP_DIRS = new Set(["test", "bindings", "generated", "i18n", "node_modules"]);
const GO_DIRS = ["internal", "cmd"];
const MSG_IMPORT = '"github.com/Hello-CTF/NexTerm/internal/msg"';

function die(message) {
  console.error(`i18n: ${message}`);
  process.exit(1);
}

function readLocales() {
  const source = fs.readFileSync(path.join(I18N_DIR, "locales.ts"), "utf8");
  const match = /export const LOCALES = \[([^\]]+)\]/.exec(source);
  if (!match) die("LOCALES not found in src/i18n/locales.ts");
  return [...match[1].matchAll(/"([^"]+)"/g)].map((m) => m[1]).filter((locale) => locale !== SOURCE_LOCALE);
}

function walk(dir, accept, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (entry.isDirectory()) {
      if (!SKIP_DIRS.has(entry.name) && !entry.name.startsWith(".")) walk(path.join(dir, entry.name), accept, out);
    } else if (accept(entry.name)) {
      out.push(path.join(dir, entry.name));
    }
  }
  return out;
}

const isTsSource = (name) => /\.(ts|tsx)$/.test(name) && !/\.d\.ts$/.test(name) && !/\.test\.tsx?$/.test(name);

function parse(file, text = fs.readFileSync(file, "utf8")) {
  const kind = file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  return ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true, kind);
}

// ---------- source keys ----------

// translatorNames returns the local names bound to the i18n t function in a file.
function translatorNames(sf) {
  const names = new Set();
  for (const statement of sf.statements) {
    if (!ts.isImportDeclaration(statement) || !ts.isStringLiteral(statement.moduleSpecifier)) continue;
    if (!/(^|\/)i18n$/.test(statement.moduleSpecifier.text)) continue;
    const bindings = statement.importClause?.namedBindings;
    if (!bindings || !ts.isNamedImports(bindings)) continue;
    for (const element of bindings.elements) {
      if ((element.propertyName ?? element.name).text === "t") names.add(element.name.text);
    }
  }
  return names;
}

function uiKeys() {
  const keys = new Map();
  for (const file of walk(SRC, isTsSource)) {
    const sf = parse(file);
    const names = translatorNames(sf);
    if (names.size === 0) continue;
    const visit = (node) => {
      if (ts.isCallExpression(node) && ts.isIdentifier(node.expression) && names.has(node.expression.text)) {
        const [first] = node.arguments;
        if (first && (ts.isStringLiteral(first) || ts.isNoSubstitutionTemplateLiteral(first))) {
          if (!keys.has(first.text)) keys.set(first.text, path.relative(ROOT, file));
        } else if (first) {
          const { line } = sf.getLineAndCharacterOfPosition(node.getStart());
          console.warn(`i18n: ${path.relative(ROOT, file)}:${line + 1}: t() needs a literal key`);
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }
  return keys;
}

// unquoteGo decodes the body of an interpreted Go string literal.
function unquoteGo(body) {
  return body.replace(/\\(u[0-9a-fA-F]{4}|U[0-9a-fA-F]{8}|x[0-9a-fA-F]{2}|[0-7]{3}|.)/g, (_, esc) => {
    switch (esc[0]) {
      case "n": return "\n";
      case "t": return "\t";
      case "r": return "\r";
      case "a": return "\x07";
      case "b": return "\b";
      case "f": return "\f";
      case "v": return "\v";
      case "u":
      case "U": return String.fromCodePoint(parseInt(esc.slice(1), 16));
      case "x": return String.fromCharCode(parseInt(esc.slice(1), 16));
      default:
        return /^[0-7]{3}$/.test(esc) ? String.fromCharCode(parseInt(esc, 8)) : esc;
    }
  });
}

// stripGoComments blanks out comments and keeps string and rune literals.
function stripGoComments(text) {
  let out = "";
  let i = 0;
  while (i < text.length) {
    const c = text[i];
    if (c === "/" && text[i + 1] === "/") {
      while (i < text.length && text[i] !== "\n") i++;
    } else if (c === "/" && text[i + 1] === "*") {
      const end = text.indexOf("*/", i + 2);
      const stop = end < 0 ? text.length : end + 2;
      out += text.slice(i, stop).replace(/[^\n]/g, " ");
      i = stop;
    } else if (c === '"' || c === "`" || c === "'") {
      const start = i++;
      while (i < text.length && text[i] !== c) {
        if (c !== "`" && text[i] === "\\") i++;
        i++;
      }
      out += text.slice(start, ++i);
    } else {
      out += c;
      i++;
    }
  }
  return out;
}

const MSG_CALL = /\bmsg\.(Errorf|New|Sprintf|T)\(\s*/g;

// goMessageKeys returns the messages of a Go file: the string literal each msg.Errorf, msg.New, msg.Sprintf and msg.T
// call starts with. A call whose first argument is not one literal is a problem, since its text cannot be collected.
function goMessageKeys(source) {
  const text = stripGoComments(source);
  const keys = [];
  const problems = [];
  for (const match of text.matchAll(MSG_CALL)) {
    let i = match.index + match[0].length;
    const line = text.slice(0, match.index).split("\n").length;
    const quote = text[i];
    let value = null;
    if (quote === '"') {
      const start = ++i;
      while (i < text.length && text[i] !== '"' && text[i] !== "\n") i += text[i] === "\\" ? 2 : 1;
      if (text[i] === '"') value = unquoteGo(text.slice(start, i++));
    } else if (quote === "`") {
      const end = text.indexOf("`", i + 1);
      if (end > 0) {
        value = text.slice(i + 1, end).replaceAll("\r", "");
        i = end + 1;
      }
    }
    while (/\s/.test(text[i] ?? "")) i++;
    if (value === null || (text[i] !== "," && text[i] !== ")")) {
      problems.push({ line, call: match[1] });
      continue;
    }
    keys.push({ value, line });
  }
  return { keys, problems };
}

function serverKeys() {
  const keys = new Map();
  for (const dir of GO_DIRS) {
    const files = walk(path.join(ROOT, dir), (name) => name.endsWith(".go") && !name.endsWith("_test.go"));
    for (const file of files) {
      const text = fs.readFileSync(file, "utf8");
      if (!text.includes(MSG_IMPORT)) continue;
      const rel = path.relative(ROOT, file);
      const found = goMessageKeys(text);
      for (const problem of found.problems) die(`${rel}:${problem.line}: msg.${problem.call} needs one string literal as its first argument`);
      for (const { value } of found.keys) if (!keys.has(value)) keys.set(value, rel);
    }
  }
  return keys;
}

function sourceKeys(kind) {
  return kind === "ui" ? uiKeys() : serverKeys();
}

// ---------- catalogs ----------

function catalogPath(locale, kind) {
  return path.join(LOCALES_DIR, locale, `${kind}.json`);
}

function readCatalog(locale, kind) {
  const file = catalogPath(locale, kind);
  if (!fs.existsSync(file)) return {};
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"));
  } catch (error) {
    die(`${path.relative(ROOT, file)}: ${error.message}`);
  }
}

function writeCatalog(locale, kind, catalog) {
  const sorted = Object.fromEntries(Object.keys(catalog).sort().map((key) => [key, catalog[key]]));
  fs.mkdirSync(path.dirname(catalogPath(locale, kind)), { recursive: true });
  fs.writeFileSync(catalogPath(locale, kind), `${JSON.stringify(sorted, null, 2)}\n`);
}

const UI_PLACEHOLDER = /\{(\w+)\}/g;
const GO_VERB = /%(?:\[\d+\])?[-+# 0]*\d*(?:\.\d+)?[sdvqwxXfgtT]/g;

function placeholders(kind, text) {
  if (kind === "ui") return [...new Set([...text.matchAll(UI_PLACEHOLDER)].map((m) => m[1]))].sort().join(",");
  return (text.match(GO_VERB) ?? []).map((verb) => verb.replace(/^%\[\d+\]/, "%")).sort().join(",");
}

// entryProblems lists what is wrong with one translation of a source key.
function entryProblems(kind, key, value) {
  const want = placeholders(kind, key);
  const forms = typeof value === "string" ? { other: value } : value;
  if (!forms || typeof forms !== "object" || Array.isArray(forms)) return ["must be a string or plural forms"];
  if (typeof forms.other !== "string") return ["plural forms need other"];
  const problems = [];
  for (const [form, text] of Object.entries(forms)) {
    if (!PLURAL_FORMS.has(form)) problems.push(`unknown plural form ${form}`);
    else if (typeof text !== "string" || text.trim() === "") problems.push(`empty ${form}`);
    else if (placeholders(kind, text) !== want) problems.push(`placeholders ${placeholders(kind, text) || "none"} != ${want || "none"}`);
  }
  if (kind === "ui" && typeof value !== "string" && !/\{\w+\}/.test(key)) problems.push("plural forms need a key with a placeholder");
  return problems;
}

// sourceEntryProblems lists what is wrong with an entry of the partial English catalog: it gives the plural forms of
// a source key, whose other form is the key itself.
function sourceEntryProblems(kind, key, value) {
  if (typeof value === "string") {
    if (kind === "ui") return ["the English catalog holds only plural forms"];
    return value === key ? [] : ["must be the source text"];
  }
  const problems = entryProblems(kind, key, value);
  if (value && typeof value === "object" && value.other !== key) problems.push("other must be the source text");
  return problems;
}

// A ui key counts something when a placeholder is followed by a plural noun: "{count} files", "{length} running
// terminals", "{done} of {total} files". English needs its one form ("1 file"), so the key needs plural forms in the
// English catalog; the interface counts with the placeholder in front of the noun (src/i18n/index.ts pluralCount).
// One set of plural forms follows one number, so a key may count only one placeholder: "{hosts} hosts · {keys} keys"
// is two keys joined. Placeholders that name text and constants that are never 1 are left out, and so are verbs and
// words that end in s without being plurals.
const COUNTED_NOUN =
  /\{(\w+)\} (?:(?:more|other|new|selected|active|connected|remaining|failed|unread|similar|open|running|hidden|pending|unsaved|terminal|background|queued|deleted|additional|known|matching|online|offline|enabled|disabled|local|remote|empty|idle|live|saved) )?([A-Za-z-]+s)\b/g;
const NOT_PLURAL = new Set(
  "is was has does as this its always process access address class status alias pass less unless yes bus his series news minus plus bonus thus gas ms exceeds contains remains uses takes ends needs gets shows seems presets services".split(" "),
);
const TEXT_PLACEHOLDERS = new Set(
  "what ariaLabel name title label target host path scheme output kind type state status action reason error message url mode id hostName tool model version operation tags".split(" "),
);

// countedNouns returns every placeholder of a ui key that counts something, with its noun.
export function countedNouns(key) {
  const counted = [];
  for (const match of key.matchAll(COUNTED_NOUN)) {
    const [, name, noun] = match;
    if (NOT_PLURAL.has(noun.toLowerCase()) || /(ss|us|'s)$/i.test(noun)) continue;
    if (TEXT_PLACEHOLDERS.has(name) || /^[A-Z0-9_]+$/.test(name) || /^(MAX|MIN)/.test(name)) continue;
    if (!counted.some((entry) => entry.name === name)) counted.push({ name, noun });
  }
  return counted;
}

// countedNoun returns the placeholder and noun of a ui key that counts something, or null.
export function countedNoun(key) {
  return countedNouns(key)[0] ?? null;
}

// checkSourceCatalog reports the problems of the partial English catalog of a kind.
function checkSourceCatalog(kind, keys) {
  let failed = false;
  const catalog = readCatalog(SOURCE_LOCALE, kind);
  if (kind === "server") {
    const missing = [...keys.keys()].filter((key) => !(key in catalog)).length;
    if (missing > 0) {
      console.error(`${SOURCE_LOCALE}/${kind}: ${missing} of ${keys.size} source keys missing (node scripts/i18n.mjs sync adds them)`);
      failed = true;
    }
  }
  if (kind === "ui") {
    for (const key of keys.keys()) {
      const counted = countedNouns(key);
      if (counted.length > 1) {
        console.error(`${SOURCE_LOCALE}/${kind}: ${JSON.stringify(key)}: counts ${counted.map((entry) => `{${entry.name}}`).join(" and ")}; one key can follow only one count, so split it`);
        failed = true;
      } else if (counted.length === 1 && typeof catalog[key] !== "object") {
        console.error(`${SOURCE_LOCALE}/${kind}: ${JSON.stringify(key)}: counts ${counted[0].noun} with {${counted[0].name}}; add its one and other forms`);
        failed = true;
      }
    }
  }
  for (const [key, value] of Object.entries(catalog)) {
    const problems = keys.has(key) ? sourceEntryProblems(kind, key, value) : ["stale key"];
    for (const problem of problems) {
      console.error(`${SOURCE_LOCALE}/${kind}: ${JSON.stringify(key)}: ${problem}`);
      failed = true;
    }
  }
  return failed;
}

function check(strict) {
  const locales = readLocales();
  let failed = false;
  for (const kind of KINDS) {
    const keys = sourceKeys(kind);
    if (checkSourceCatalog(kind, keys)) failed = true;
    for (const locale of locales) {
      const catalog = readCatalog(locale, kind);
      let missing = 0;
      for (const key of keys.keys()) if (!(key in catalog)) missing++;
      for (const [key, value] of Object.entries(catalog)) {
        if (!keys.has(key)) {
          console.error(`${locale}/${kind}: stale key ${JSON.stringify(key)}`);
          failed = true;
          continue;
        }
        for (const problem of entryProblems(kind, key, value)) {
          console.error(`${locale}/${kind}: ${JSON.stringify(key)}: ${problem}`);
          failed = true;
        }
      }
      if (missing > 0) {
        console[strict ? "error" : "log"](`${locale}/${kind}: ${missing} of ${keys.size} untranslated`);
        if (strict) failed = true;
      }
    }
  }
  if (failed) die("catalog check failed (node scripts/i18n.mjs sync drops stale keys and fills en/server)");
  console.log("i18n: catalogs ok");
}

function status() {
  const locales = readLocales();
  for (const kind of KINDS) {
    const keys = sourceKeys(kind);
    for (const locale of locales) {
      const catalog = readCatalog(locale, kind);
      const done = [...keys.keys()].filter((key) => key in catalog).length;
      console.log(`${locale.padEnd(6)} ${kind.padEnd(6)} ${done}/${keys.size}`);
    }
  }
}

// sync refuses to drop most of a catalog: that means the extraction found too few keys, not that the text went away.
function sync() {
  const locales = [SOURCE_LOCALE, ...readLocales()];
  for (const kind of KINDS) {
    const keys = sourceKeys(kind);
    for (const locale of locales) {
      const catalog = readCatalog(locale, kind);
      const kept = Object.fromEntries(Object.entries(catalog).filter(([key]) => keys.has(key)));
      if (locale === SOURCE_LOCALE && kind === "server") for (const key of keys.keys()) kept[key] ??= key;
      const total = Object.keys(catalog).length;
      if (total >= 20 && Object.keys(kept).filter((key) => key in catalog).length < total / 2) {
        die(`sync would drop ${total - Object.keys(kept).length} of ${total} entries of ${locale}/${kind}; check the key extraction`);
      }
      writeCatalog(locale, kind, kept);
    }
  }
  console.log("i18n: catalogs synced");
}

function option(args, name, fallback) {
  const index = args.indexOf(name);
  return index >= 0 ? args[index + 1] : fallback;
}

function requireTarget(locale, kind) {
  if (!readLocales().includes(locale)) die(`unknown locale ${locale}`);
  if (!KINDS.includes(kind)) die(`unknown kind ${kind}`);
}

function missing(args) {
  const [locale, kind] = args;
  requireTarget(locale, kind);
  const catalog = readCatalog(locale, kind);
  const offset = Number(option(args, "--offset", "0"));
  const limit = Number(option(args, "--limit", "1000000"));
  const keys = [...sourceKeys(kind).keys()].filter((key) => !(key in catalog)).sort().slice(offset, offset + limit);
  const out = option(args, "--out", null);
  const json = `${JSON.stringify(keys, null, 2)}\n`;
  if (out) fs.writeFileSync(out, json);
  else process.stdout.write(json);
  if (out) console.log(`i18n: ${keys.length} keys written to ${out}`);
}

// chunks writes the untranslated keys of a kind, each with a file that uses it, into numbered files of size keys.
function chunks(args) {
  const [kind, sizeText, dir] = args;
  if (!KINDS.includes(kind) || !dir) die("usage: chunks <kind> <size> <dir> [--locale <locale>]");
  const locale = option(args, "--locale", null);
  const catalog = locale ? readCatalog(locale, kind) : {};
  const size = Number(sizeText) || 300;
  const entries = [...sourceKeys(kind).entries()].filter(([key]) => !(key in catalog)).sort(([a], [b]) => (a < b ? -1 : 1));
  fs.mkdirSync(dir, { recursive: true });
  let count = 0;
  for (let i = 0; i < entries.length; i += size) {
    const part = entries.slice(i, i + size).map(([key, file]) => ({ key, file }));
    fs.writeFileSync(path.join(dir, `${kind}-${String(++count).padStart(3, "0")}.json`), `${JSON.stringify(part, null, 1)}\n`);
  }
  console.log(`i18n: ${entries.length} ${kind} keys in ${count} chunks under ${dir}`);
}

// validate reports the problems of a translation file without merging it.
function validate(args) {
  const [locale, kind, file] = args;
  requireTarget(locale, kind);
  if (!file) die("validate needs a file");
  const additions = JSON.parse(fs.readFileSync(file, "utf8"));
  const keys = sourceKeys(kind);
  let problems = 0;
  for (const [key, value] of Object.entries(additions)) {
    const found = keys.has(key) ? entryProblems(kind, key, value) : ["not a source key"];
    for (const problem of found) {
      console.error(`${JSON.stringify(key)}: ${problem}`);
      problems++;
    }
  }
  console.log(`i18n: ${Object.keys(additions).length} entries, ${problems} problems`);
  if (problems > 0) process.exitCode = 2;
}

function merge(args) {
  const [locale, kind, file] = args;
  requireTarget(locale, kind);
  if (!file) die("merge needs a file");
  const additions = JSON.parse(fs.readFileSync(file, "utf8"));
  const keys = sourceKeys(kind);
  const catalog = readCatalog(locale, kind);
  let merged = 0;
  const rejected = [];
  for (const [key, value] of Object.entries(additions)) {
    if (!keys.has(key)) {
      rejected.push(`${JSON.stringify(key)}: not a source key`);
      continue;
    }
    const problems = entryProblems(kind, key, value);
    if (problems.length > 0) {
      rejected.push(`${JSON.stringify(key)}: ${problems.join("; ")}`);
      continue;
    }
    catalog[key] = value;
    merged++;
  }
  writeCatalog(locale, kind, catalog);
  for (const line of rejected) console.error(`rejected ${line}`);
  console.log(`i18n: merged ${merged}, rejected ${rejected.length} into ${locale}/${kind}`);
  if (rejected.length > 0) process.exitCode = 2;
}

export { entryProblems, goMessageKeys, sourceKeys };

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
const [commandName, ...rest] = isMain ? process.argv.slice(2) : [null];
if (isMain) switch (commandName) {
  case "check": check(rest.includes("--strict")); break;
  case "status": status(); break;
  case "sync": sync(); break;
  case "missing": missing(rest); break;
  case "merge": merge(rest); break;
  case "chunks": chunks(rest); break;
  case "validate": validate(rest); break;
  default: die("usage: node scripts/i18n.mjs check|status|sync|missing|merge|validate|chunks (see the header)");
}
