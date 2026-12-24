import { useCallback, useEffect, useRef, useState } from "react";
import { kubeApi, type KubeResourceRef, type KubeRow, type KubeStream, type KubeTable } from "../../ipc/kubeApi";
import { describeError, isConnectionUnconfirmed } from "../../ui/errorText";
import { applyWatchEvent, isPluginTimeout } from "./kubeModel";

// A list or watch that failed is retried with exponential backoff from RETRY_BASE_MS up to RETRY_MAX_MS, so an
// unreachable or misbehaving cluster is not hammered. A watch that ran for STABLE_WATCH_MS resets the backoff.
const RETRY_BASE_MS = 1000;
const RETRY_MAX_MS = 30_000;
const STABLE_WATCH_MS = 60_000;

export function retryDelay(failures: number): number {
  return Math.min(RETRY_BASE_MS * 2 ** Math.max(0, failures - 1), RETRY_MAX_MS);
}

export interface KubeTableState {
  columns: KubeTable["columns"];
  rows: KubeRow[];
  truncated: boolean;
  // The kind and namespace the rows were listed for, as "group/version/resource|namespace", or null before a list.
  listedKey: string | null;
  loading: boolean;
  error: string | null;
  // The backend refused the cluster until the user connects to it by hand.
  unconfirmed: boolean;
  // The last watch failure; the table keeps its rows and lists again.
  watchError: string | null;
  // When the next attempt runs after a failure (epoch milliseconds), or null.
  retryAt: number | null;
  reload: () => void;
}

// useKubeTable lists a resource kind as a server-side table and follows it with a watch while the view is visible.
// Only the visible list is watched: changing the kind or namespace, hiding the view or unmounting closes the watch.
export function useKubeTable(assetId: string, resource: KubeResourceRef | null, namespace: string, visible: boolean): KubeTableState {
  const [table, setTable] = useState<{ columns: KubeTable["columns"]; rows: KubeRow[]; truncated: boolean; listedKey: string | null }>({
    columns: [],
    rows: [],
    truncated: false,
    listedKey: null,
  });
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [unconfirmed, setUnconfirmed] = useState(false);
  const [watchError, setWatchError] = useState<string | null>(null);
  const [retryAt, setRetryAt] = useState<number | null>(null);
  const [generation, setGeneration] = useState(0);
  const reload = useCallback(() => setGeneration((value) => value + 1), []);
  const resourceRef = useRef(resource);
  resourceRef.current = resource;
  const resourceId = resource ? `${resource.group}/${resource.version}/${resource.resource}` : "";

  useEffect(() => {
    const target = resourceRef.current;
    if (!target || !visible) return;
    let disposed = false;
    let stream: KubeStream | null = null;
    let timer: ReturnType<typeof setTimeout> | null = null;
    let failures = 0;
    const schedule = (delay: number) => {
      stream = null;
      setRetryAt(Date.now() + delay);
      timer = setTimeout(() => {
        timer = null;
        void start();
      }, delay);
    };
    const start = async () => {
      setLoading(true);
      setRetryAt(null);
      try {
        const listed = await kubeApi.list(assetId, target, namespace);
        if (disposed) return;
        setTable({ columns: listed.columns, rows: listed.rows, truncated: listed.truncated, listedKey: `${resourceId}|${namespace}` });
        setError(null);
        setUnconfirmed(false);
        setLoading(false);
        const watchStarted = Date.now();
        const opened = await kubeApi.watch({ assetId, resource: target, namespace, resourceVersion: listed.resourceVersion }, (event) => {
          if (disposed) return;
          if (event.type === "RESYNC") {
            setWatchError(event.message || null);
            // A watch that failed or ended right away backs off; one that ran for a while starts over.
            failures = event.message || Date.now() - watchStarted < STABLE_WATCH_MS ? failures + 1 : 0;
            schedule(failures === 0 ? RETRY_BASE_MS : retryDelay(failures));
            return;
          }
          setWatchError(null);
          setTable((current) => ({ ...current, rows: applyWatchEvent(current.rows, event) }));
        });
        if (disposed) opened.close();
        else stream = opened;
      } catch (cause) {
        if (disposed) return;
        setLoading(false);
        setError(describeError(cause));
        const refused = isConnectionUnconfirmed(cause);
        setUnconfirmed(refused);
        if (refused) return;
        // Nobody finished the sign-in: starting it again by itself would keep opening login pages. Refresh does.
        if (isPluginTimeout(cause)) return;
        failures += 1;
        schedule(retryDelay(failures));
      }
    };
    setTable({ columns: [], rows: [], truncated: false, listedKey: null });
    setError(null);
    setUnconfirmed(false);
    setWatchError(null);
    void start();
    return () => {
      disposed = true;
      if (timer) clearTimeout(timer);
      stream?.close();
      // Rows no longer followed by a watch may be stale, so they no longer count as listed.
      setTable((current) => ({ ...current, listedKey: null }));
    };
  }, [assetId, resourceId, namespace, visible, generation]);

  return { ...table, loading, error, unconfirmed, watchError, retryAt, reload };
}
