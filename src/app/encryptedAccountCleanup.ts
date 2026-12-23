import { APP_INDEXED_DATABASES } from "../features/settings/eraseWebviewStorage";

// What an ordinary session of the account cached in this browser and that names its hosts, sessions or terminal
// content. Interface settings and values the user made on this device (theme, shortcuts, quick commands not saved to
// the account yet) stay, and so does what belongs to other accounts of a shared browser.
const CONTENT_KEYS = ["nexterm.connectHistory.v1", "nexterm.takeover.v1"];
const ACCOUNT_KEY_PREFIXES = [
  "nexterm:closed-tabs-v1:",
  "nexterm:collapsed-groups-v1:",
  "nexterm:layout-device-v1:",
  "nexterm:layout-restored-v1:",
  "nexterm:fleet-health:v1:",
];
// Copies of values the account stored on the server; see mirrorKey in syncedPreference.ts.
const ACCOUNT_COPY = /^nexterm\..*\.account$/;

/** Removes the workspace content an earlier ordinary session of a now encrypted account left in this browser. */
export function clearWorkspaceCache(userId: string): void {
  const account = encodeURIComponent(userId);
  const belongs = (key: string) =>
    CONTENT_KEYS.includes(key) ||
    ACCOUNT_COPY.test(key) ||
    ACCOUNT_KEY_PREFIXES.some((prefix) => key === prefix + account || key.startsWith(`${prefix}${account}:`));
  try {
    for (const key of Object.keys(localStorage)) if (belongs(key)) localStorage.removeItem(key);
  } catch {
    // Storage is unavailable, so nothing was cached there either.
  }
  if (typeof indexedDB === "undefined") return;
  for (const name of APP_INDEXED_DATABASES) {
    try {
      indexedDB.deleteDatabase(name);
    } catch {
      // Same as above.
    }
  }
}
