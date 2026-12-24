import { useCallback, useEffect, useRef, useState } from "react";
import { syncApi } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import { listenEvent } from "../../ipc/events";
import type { SyncStatus } from "../../ipc/types";

/** A locked vault hides the state of the account. The last known one stays, so that no open window is lost over it. */
function encryptedStatus(status: SyncStatus | undefined, last: SyncStatus | null): SyncStatus | null {
  if (status?.encryption) return status;
  const paused = status?.paused === true;
  return paused && last && (!status?.userId || !last.userId || status.userId === last.userId) ? last : null;
}

/** What a round of sync can change about the account, without its counters and times. */
const accountOf = (status: SyncStatus | null) =>
  JSON.stringify(status && [status.loggedIn, !!status.paused, status.userId, status.username, status.encryption, !!status.encryptionEnding, status.encryptionServer, status.encryptionElsewhere, status.encryptionMembers]);

interface Read {
  status: SyncStatus | null;
  latest: SyncStatus | null;
  version: number;
}

/**
 * The sync status of an account this device knows as end-to-end encrypted, or null for every other account and in the
 * browser. `latest` is the last answer for any account. `version` rises with every reading after "sync://status", also
 * when only the devices of the account changed. A background round reports only its end, although it is what learns of a
 * removal, a device added elsewhere, a switch on another device or a restored server, so the status is read then as well; without a change of the
 * account nothing follows from it.
 */
export function useSyncEncryption(): Read & { reload: () => void } {
  const [read, setRead] = useState<Read>({ status: null, latest: null, version: 0 });
  const sequence = useRef(0);
  // Kept until an answer arrives, so that the end of a round cannot swallow a change of the devices.
  const changed = useRef(false);

  const load = useCallback((force: boolean) => {
    if (WEB) return;
    changed.current ||= force;
    const mine = ++sequence.current;
    syncApi.status().then(
      (status) => {
        if (mine !== sequence.current) return;
        const forced = changed.current;
        changed.current = false;
        setRead((last) => (forced || accountOf(status ?? null) !== accountOf(last.latest)
          ? { status: encryptedStatus(status, last.status), latest: status ?? null, version: last.version + 1 }
          : last));
      },
      () => undefined, // The account card reports that the status cannot be read; the last known one stays here.
    );
  }, []);
  const reload = useCallback(() => load(true), [load]);

  useEffect(() => {
    if (WEB) return;
    const offs: (() => void)[] = [];
    let disposed = false;
    const listen = (topic: string, handler: () => void) =>
      void listenEvent(topic, handler).then((off) => {
        if (disposed) off();
        else offs.push(off);
      });
    listen("sync://status", reload);
    listen("sync://round-complete", () => load(false));
    reload();
    return () => {
      disposed = true;
      offs.forEach((off) => off());
    };
  }, [load, reload]);

  return { ...read, reload };
}
