import { useEffect, useRef } from "react";

const listeners = new Set<() => void>();

/** Called once a sync round has changed local data, for views that do not read through react-query. */
export function notifySyncedDataChanged(): void {
  for (const listener of [...listeners]) listener();
}

/** Runs reload after every sync round that changed local data while the component is mounted. */
export function useSyncedRefresh(reload: () => void): void {
  const latest = useRef(reload);
  latest.current = reload;
  useEffect(() => {
    const listener = () => latest.current();
    listeners.add(listener);
    return () => {
      listeners.delete(listener);
    };
  }, []);
}
