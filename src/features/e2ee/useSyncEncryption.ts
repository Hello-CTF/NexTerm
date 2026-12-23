import { useCallback, useEffect, useState } from "react";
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

/**
 * The sync status of an account this device knows as end-to-end encrypted, or null for every other account and in the
 * browser. `latest` is the last answer for any account. `version` rises with every reading, also when only the devices of
 * the account changed.
 */
export function useSyncEncryption(): { status: SyncStatus | null; latest: SyncStatus | null; version: number; reload: () => void } {
  const [read, setRead] = useState<{ status: SyncStatus | null; latest: SyncStatus | null; version: number }>({ status: null, latest: null, version: 0 });
  const [request, setRequest] = useState(0);
  const reload = useCallback(() => setRequest((n) => n + 1), []);

  useEffect(() => {
    if (WEB) return;
    let off: (() => void) | undefined;
    let disposed = false;
    void listenEvent("sync://status", reload).then((stop) => {
      if (disposed) stop();
      else off = stop;
    });
    return () => {
      disposed = true;
      off?.();
    };
  }, [reload]);

  useEffect(() => {
    if (WEB) return;
    let current = true;
    syncApi.status().then(
      (status) => {
        if (current) setRead((last) => ({ status: encryptedStatus(status, last.status), latest: status ?? null, version: last.version + 1 }));
      },
      () => undefined, // The account card reports that the status cannot be read; the last known one stays here.
    );
    return () => {
      current = false;
    };
  }, [request]);

  return { ...read, reload };
}
