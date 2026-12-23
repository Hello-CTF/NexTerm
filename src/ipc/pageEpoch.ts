// Identifies this load of the app page. A reload keeps the client id, so the desktop backend tells the channels of
// the previous load by this epoch (cmd/nexterm-desktop/pages.go). Browser mode has its own page handling.
//
// The i18n module loads this file before the app settles on a transport, so it must not import ./env.

const RELOAD_REASON_KEY = "nexterm.pageReloadReason";
const GENERATION_KEY = "nexterm.pageGeneration";

// The epoch starts with the load time in microseconds, which orders the pages of a window: an announcement can reach
// the backend after that of the next page. The stored value keeps the order when two loads share a time or the clock
// steps back. The time is read here, after the previous page is gone, so everything that page opened is older.
function newEpoch(): string {
  let generation = Date.now() * 1000;
  try {
    const stored = Number(globalThis.sessionStorage?.getItem(GENERATION_KEY));
    if (Number.isSafeInteger(stored) && stored >= generation) generation = stored + 1;
    globalThis.sessionStorage?.setItem(GENERATION_KEY, String(generation));
  } catch {
    // Without storage the clock alone orders the pages.
  }
  const random = Array.from(crypto.getRandomValues(new Uint8Array(4)), (byte) => byte.toString(16).padStart(2, "0")).join("");
  return generation.toString(36).padStart(11, "0") + random;
}

let epoch = "";

// pageEpoch makes the epoch on first use, so browser mode never stores one.
export function pageEpoch(): string {
  epoch ||= newEpoch();
  return epoch;
}

let announced = false;

// The backend logs only these (pageReloadReasons in pages.go).
export type PageReloadReason = "language" | "module load failed" | "local erase";

// reloadPage reloads the page; a page that announced itself leaves the reason for the next load to report.
export function reloadPage(reason: PageReloadReason): void {
  if (announced) {
    try {
      globalThis.sessionStorage?.setItem(RELOAD_REASON_KEY, reason);
    } catch {
      // The reason only helps a log; the reload matters.
    }
  }
  globalThis.location?.reload();
}

// takeReloadReason is called for the announcement of this page.
export function takeReloadReason(): string {
  announced = true;
  try {
    const reason = globalThis.sessionStorage?.getItem(RELOAD_REASON_KEY) ?? "";
    globalThis.sessionStorage?.removeItem(RELOAD_REASON_KEY);
    return reason;
  } catch {
    return "";
  }
}
