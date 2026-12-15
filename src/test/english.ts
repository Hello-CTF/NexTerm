import { applyLocale, ENGLISH_UI, type Catalog } from "../i18n";
import englishServer from "../i18n/locales/en/server.json";

// applyEnglish installs the catalogs English ships with, as the app does in English.
export function applyEnglish(): void {
  applyLocale("en", ENGLISH_UI, englishServer as Catalog);
}
