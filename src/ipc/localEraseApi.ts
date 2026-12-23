// "Sign out and erase local data" of the desktop and mobile apps: prepare signs this device out (ending the server
// session when it can), schedules the erase that the next launch performs and removes the keys kept in the system
// keychain. restart then relaunches a desktop app, which erases the data directory before opening it. A mobile app
// cannot relaunch itself: there it closes everything, erases the data at once and replaces the app with a page that
// shows the given screen. Registered in internal/app/production/local_erase.go.

import { call } from "./commands";
import { reloadPage } from "./pageEpoch";

export interface LocalErasePrepareResult {
  // none: this device held no server session; failed: it stays valid on the server until it expires.
  remoteSignOut: "none" | "revoked" | "failed";
  remoteError?: string;
  // Steps that did not complete; the erase on the next launch still runs.
  skipped?: string[];
  // false when this build cannot finish the erase itself; the user restarts the app by hand.
  canRestart: boolean;
}

export interface LocalEraseScreen {
  lang: string;
  title: string;
  body: string;
  // Added when some files could not be deleted before the next start.
  incomplete: string;
}

export const localEraseApi = {
  prepare: () => call("local_data_erase_prepare") as Promise<LocalErasePrepareResult>,
  restart: (screen?: LocalEraseScreen) => call("local_data_erase_restart", { ...screen }) as Promise<unknown>,
  // Loads the page the backend serves after a mobile erase; nothing of the interface stays in memory. An editor with
  // unsaved changes must not hold it up: capture listeners run before the editor's own.
  reload: () => {
    window.addEventListener("beforeunload", (event) => event.stopImmediatePropagation(), { capture: true });
    reloadPage("local erase");
  },
};
