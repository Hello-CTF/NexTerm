import { reloadPage } from "../ipc/pageEpoch";
import { isLocale, LOCALE_NAMES, LOCALES, resolveLocale, SOURCE_LOCALE, storeLocale, storedLocale, type Locale } from "./locales";
import englishUi from "./locales/en/ui.json";
import { compileServerCatalog, labelArgument, matchServer, relabel, translateServer, type ServerCatalog } from "./server";

export { LOCALE_NAMES, LOCALES, SOURCE_LOCALE, isLocale, storedLocale, type Locale };

// A catalog entry is the translation, or plural forms chosen by the count parameter under the language's plural rules.
export type PluralForms = Partial<Record<Intl.LDMLPluralRule, string>> & { other: string };
export type CatalogEntry = string | PluralForms;
export type Catalog = Record<string, CatalogEntry>;

type CatalogModule = { default: Catalog };
type TranslatedLocale = Exclude<Locale, "en">;

// One file per language and kind: ui holds the frontend's text, server the backend's messages (Go format templates).
// Each loads as its own chunk, only for the language in use.
//
// English is the source language, so its text needs no translation. en/ui gives the plural forms of source keys that
// take a count ("{count} hosts": { one: "{count} host", other: "{count} hosts" }), whose other form is the key
// itself; it is small and loads with this module, so English plurals hold from the first render. en/server lists
// every backend message as itself, so the interface recognizes the app's own messages in English too (knownMessage).
function importCatalog(locale: TranslatedLocale, kind: "ui" | "server"): Promise<CatalogModule> {
  switch (`${locale}/${kind}`) {
    case "zh-CN/ui": return import("./locales/zh-CN/ui.json");
    case "zh-CN/server": return import("./locales/zh-CN/server.json");
    case "zh-TW/ui": return import("./locales/zh-TW/ui.json");
    case "zh-TW/server": return import("./locales/zh-TW/server.json");
    case "ja/ui": return import("./locales/ja/ui.json");
    case "ja/server": return import("./locales/ja/server.json");
    case "ko/ui": return import("./locales/ko/ui.json");
    case "ko/server": return import("./locales/ko/server.json");
    case "de/ui": return import("./locales/de/ui.json");
    case "de/server": return import("./locales/de/server.json");
    case "fr/ui": return import("./locales/fr/ui.json");
    case "fr/server": return import("./locales/fr/server.json");
    case "es/ui": return import("./locales/es/ui.json");
    case "es/server": return import("./locales/es/server.json");
    case "ru/ui": return import("./locales/ru/ui.json");
    default: return import("./locales/ru/server.json");
  }
}

export const ENGLISH_UI = englishUi as Catalog;

let current: Locale = SOURCE_LOCALE;
let ui: Catalog = ENGLISH_UI;
let server: ServerCatalog = compileServerCatalog({});
let plurals = new Intl.PluralRules(SOURCE_LOCALE);

async function loadCatalog(locale: TranslatedLocale, kind: "ui" | "server"): Promise<Catalog> {
  return (await importCatalog(locale, kind)).default;
}

// initI18n loads the language's catalogs. It runs before the interface modules load, so text built when a module
// loads is already translated. A catalog that fails to load leaves the interface in the source language.
export async function initI18n(locale: Locale = resolveLocale()): Promise<void> {
  applyLocale(locale, locale === "en" ? ENGLISH_UI : {}, {});
  try {
    if (locale === "en") {
      applyLocale(locale, ENGLISH_UI, (await import("./locales/en/server.json")).default as Catalog);
      return;
    }
    const [uiCatalog, serverCatalog] = await Promise.all([loadCatalog(locale, "ui"), loadCatalog(locale, "server")]);
    applyLocale(locale, uiCatalog, serverCatalog);
  } catch (error) {
    console.warn("i18n: catalog failed to load", error);
  }
}

// applyLocale installs catalogs directly; initI18n and tests use it.
export function applyLocale(locale: Locale, uiCatalog: Catalog, serverCatalog: Catalog): void {
  current = locale;
  ui = uiCatalog;
  server = compileServerCatalog(serverCatalog);
  plurals = new Intl.PluralRules(locale);
  if (typeof document !== "undefined") document.documentElement.lang = locale;
}

export function getLocale(): Locale {
  return current;
}

// setLocale saves the choice (null follows the system) and reloads, because text is built as modules load.
export function setLocale(locale: Locale | null): void {
  storeLocale(locale);
  reloadPage("language");
}

// Values are converted the way a template literal converts them, so wrapping a template in t() keeps its output.
export type TranslateParams = Record<string, unknown>;

function interpolate(text: string, params: TranslateParams | undefined): string {
  if (!params) return text;
  return text.replace(/\{(\w+)\}/g, (whole, name: string) => (name in params ? `${params[name] as string}` : whole));
}

const countedNames = new Map<string, string | null>();

// countedName is the placeholder a key counts, read from its English plural forms: the last placeholder before the
// first place its one and other forms differ ("{done} of {total} files" counts total). It does not depend on the
// interface language, so every language counts the same number.
function countedName(source: string): string | null {
  const known = countedNames.get(source);
  if (known !== undefined) return known;
  let name: string | null = null;
  const entry = ENGLISH_UI[source];
  if (entry && typeof entry === "object" && typeof entry.one === "string") {
    const { one, other } = entry;
    let index = 0;
    while (index < one.length && one[index] === other[index]) index++;
    name = [...other.slice(0, index).matchAll(/\{(\w+)\}/g)].at(-1)?.[1] ?? null;
  }
  countedNames.set(source, name);
  return name;
}

// pluralCount is the number that chooses a plural form: params.count, else the parameter the key counts, else the
// first numeric parameter.
function pluralCount(source: string, params: TranslateParams | undefined): number | null {
  if (!params) return null;
  if (typeof params.count === "number") return params.count;
  const name = countedName(source);
  if (name !== null && typeof params[name] === "number") return params[name];
  for (const value of Object.values(params)) if (typeof value === "number" && Number.isFinite(value)) return value;
  return null;
}

function pick(source: string, entry: CatalogEntry, params: TranslateParams | undefined): string {
  if (typeof entry === "string") return entry;
  const count = pluralCount(source, params);
  return (count === null ? undefined : entry[plurals.select(count)]) ?? entry.other;
}

// t translates interface text. The key is the English text itself, with {name} placeholders filled from params; a
// catalog entry may give plural forms, chosen by params.count or else the first numeric parameter. A key missing from
// the catalog shows as is.
export function t(source: string, params?: TranslateParams): string {
  const entry = ui[source];
  return interpolate(entry === undefined ? source : pick(source, entry, params), params);
}

// translateMessage translates text that arrives already written, such as a backend error: an exact catalog match
// first, then the backend's format templates. Text in no catalog stays as it is.
export function translateMessage(text: string): string {
  if (current === SOURCE_LOCALE || !text) return text;
  const exact = ui[text];
  if (typeof exact === "string") return exact;
  return translateServer(server, text);
}

// knownMessage reports whether text is one of the backend's own messages, recognized by its English source text in
// the server catalog of any language. A failure label in front of a wrapped error ("Failed to read the file: %w")
// counts only when the wrapped error is known in turn: the label alone does not tell the user what went wrong.
export function knownMessage(text: string, depth = 0): boolean {
  const found = matchServer(server, text);
  if (!found) return false;
  const wrapped = labelArgument(found);
  return wrapped === null || (depth < 3 && knownMessage(wrapped, depth + 1));
}

// operationLabel shows a backend failure label whose wrapped error is not a known message ("Failed to listen on the
// forwarding port: bind: address already in use") as the label with the explanation in place of that error, in the
// interface language. It returns null for other text, and for a label that only names a kind of error
// ("Database error: %s"), which says nothing the explanation does not.
export function operationLabel(text: string, explanation: string): string | null {
  const found = matchServer(server, text);
  return found ? relabel(server, found, explanation) : null;
}

// formatNumber and formatDateTime format for the interface language. A time that is no date gives a dash.
export function formatNumber(value: number, options?: Intl.NumberFormatOptions): string {
  return new Intl.NumberFormat(current, options).format(value);
}

export function formatDateTime(value: number | Date, options?: Intl.DateTimeFormatOptions): string {
  if (Number.isNaN(new Date(value).getTime())) return "—";
  return dateFormatter(options).format(value);
}

// Building a formatter costs far more than using it. A formatter keeps the time zone it was built in, so they are
// built anew after a while, for a device that travels.
const DATE_FORMATTERS_MS = 60_000;
const dateFormatters = new Map<string, Intl.DateTimeFormat>();
let dateFormattersSince = 0;

function dateFormatter(options?: Intl.DateTimeFormatOptions): Intl.DateTimeFormat {
  const now = Date.now();
  if (Math.abs(now - dateFormattersSince) > DATE_FORMATTERS_MS) {
    dateFormatters.clear();
    dateFormattersSince = now;
  }
  const key = `${current} ${JSON.stringify(options)}`;
  let formatter = dateFormatters.get(key);
  if (!formatter) {
    formatter = new Intl.DateTimeFormat(current, options);
    dateFormatters.set(key, formatter);
  }
  return formatter;
}
