import { useCallback, useEffect, useRef, useState } from "react";
import { kubeApi, type KubeResourceRef, type KubeRow, type KubeStream, type KubeTable } from "../../ipc/kubeApi";
import { describeError } from "../../ui/errorText";
import { applyWatchEvent } from "./kubeModel";

// A watch that ended is listed again after this delay, so a cluster that keeps closing watches is not hammered.
const RESYNC_DELAY_MS = 1000;

export interface KubeTableState {
  columns: KubeTable["columns"];
  rows: KubeRow[];
  truncated: boolean;
  loading: boolean;
  error: string | null;
  // The last watch failure; the table keeps its rows and lists again.
  watchError: string | null;
  reload: () => void;
}

// useKubeTable lists a resource kind as a server-side table and follows it with a watch while the view is visible.
// Only the visible list is watched: changing the kind or namespace, hiding the view or unmounting closes the watch.
export function useKubeTable(assetId: string, resource: KubeResourceRef | null, namespace: string, visible: boolean): KubeTableState {
  const [table, setTable] = useState<{ columns: KubeTable["columns"]; rows: KubeRow[]; truncated: boolean }>({ columns: [], rows: [], truncated: false });
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [watchError, setWatchError] = useState<string | null>(null);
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
    let resync: ReturnType<typeof setTimeout> | null = null;
    const start = async () => {
      setLoading(true);
      try {
        const listed = await kubeApi.list(assetId, target, namespace);
        if (disposed) return;
        setTable({ columns: listed.columns, rows: listed.rows, truncated: listed.truncated });
        setError(null);
        setLoading(false);
        const opened = await kubeApi.watch({ assetId, resource: target, namespace, resourceVersion: listed.resourceVersion }, (event) => {
          if (disposed) return;
          if (event.type === "RESYNC") {
            setWatchError(event.message || null);
            stream = null;
            resync = setTimeout(() => void start(), RESYNC_DELAY_MS);
            return;
          }
          setTable((current) => ({ ...current, rows: applyWatchEvent(current.rows, event) }));
        });
        if (disposed) opened.close();
        else stream = opened;
      } catch (cause) {
        if (disposed) return;
        setLoading(false);
        setError(describeError(cause));
      }
    };
    setTable({ columns: [], rows: [], truncated: false });
    setError(null);
    setWatchError(null);
    void start();
    return () => {
      disposed = true;
      if (resync) clearTimeout(resync);
      stream?.close();
    };
  }, [assetId, resourceId, namespace, visible, generation]);

  return { ...table, loading, error, watchError, reload };
}
