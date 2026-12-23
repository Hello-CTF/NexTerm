// Identifies this load of the app page. A reload keeps the client id, so the desktop backend tells the channels of
// the previous load by this epoch (cmd/nexterm-desktop/pages.go). Browser mode has its own page handling.
//
// The i18n module loads this file before the app settles on a transport, so it must not import ./env.

const RELOAD_REASON_KEY = "nexterm.pageReloadReason";

function newEpoch(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(8)), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

export const PAGE_EPOCH = newEpoch();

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
