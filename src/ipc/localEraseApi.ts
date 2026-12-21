// Desktop "sign out and erase local data": prepare signs this device out (ending the server session when it
// can), schedules the erase that the next launch performs and removes the key kept in the system keychain;
// restart relaunches the app, which erases the data directory before opening it. Registered in
// internal/app/production/local_erase.go.

import { call } from "./commands";

export interface LocalErasePrepareResult {
  // none: this device held no server session; failed: it stays valid on the server until it expires.
  remoteSignOut: "none" | "revoked" | "failed";
  remoteError?: string;
  // Steps that did not complete; the erase on the next launch still runs.
  skipped?: string[];
  // false when this build cannot relaunch itself; the user restarts the app by hand.
  canRestart: boolean;
}

export const localEraseApi = {
  prepare: () => call("local_data_erase_prepare") as Promise<LocalErasePrepareResult>,
  restart: () => call("local_data_erase_restart") as Promise<unknown>,
};
