import { useEffect } from "react";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { syncApi } from "../../ipc/commands";
import { listenEvent } from "../../ipc/events";
import { WEB } from "../../ipc/env";
import { useAuth } from "../auth/store";
import { useUi } from "../../app/store";
import { startPolling } from "../../app/usePolling";
import { createHttpPreferenceStore, registerAccountPreferenceStore } from "../../app/preferences";
import { runWebSync } from "./SyncCard";
import { onDesktopSyncIdentityChange, refreshDesktopSyncAccess } from "../auth/syncStatusAccess";
import { notifySyncedDataChanged } from "../../app/syncedRefresh";
import { refreshProductionClassification } from "../production/productionSettings";
import { WEB_SYNC_ERROR_EVENT, WEB_SYNC_REQUEST_EVENT, WEB_SYNC_RESULT_EVENT } from "../../app/syncEvents";

const SYNC_PERIOD_MS = 60_000;
// Coming back to the page starts a round unless one just ran.
const SYNC_RETURN_GAP_MS = 5_000;
// How long after a round that pushed a plain sync://status counts as that push's own echo.
const STATUS_ECHO_GRACE_MS = 3_000;

// applied is set by the backend when a sync round or apply landed remote changes locally.
export interface SyncStatusPayload {
  applied?: boolean;
}

// After any sync round lands remote changes locally, refresh every synced view; without this the asset tree,
// credentials and snippets keep showing pre-sync data until remount (the queries have no poll of their own).
function invalidateSyncedViews(qc: QueryClient): void {
  for (const key of ["assets", "asset-search", "groups", "snippets", "credentials", "vault-status", "forwardRules"] as const) {
    void qc.invalidateQueries({ queryKey: [key] });
  }
  refreshProductionClassification();
  notifySyncedDataChanged();
}

export function useWebAutoSync() {
  const userId = useAuth((s) => s.user?.id);
  const dek = useAuth((s) => s.dek);
  const qc = useQueryClient();

  useEffect(() => {
    if (!WEB || !userId || !dek) return;
    let cancelled = false;
    let running = false;
    let queued = false;
    // A sync://status that arrives while a round runs (its own apply and push emit one), or a plain one just after a
    // round that pushed, is most likely that round's echo: it is held and dropped when the round itself changed data.
    let statusDuringRound = false;
    let echoUntil = 0;
    let unlisten: (() => void) | undefined;

    const run = async () => {
      if (running) {
        queued = true;
        return;
      }
      running = true;
      statusDuringRound = false;
      let changed = false;
      try {
        const optIn = await syncApi.kindOptInGet();
        if (cancelled) return;
        const result = await runWebSync(dek, optIn, () => !cancelled);
        if (result && !cancelled) {
          changed = result.applied + result.pushed > 0;
          if (result.pushed > 0) echoUntil = Date.now() + STATUS_ECHO_GRACE_MS;
          if (changed) {
            useUi.getState().bumpModelProfilesRevision();
            registerAccountPreferenceStore(createHttpPreferenceStore());
            invalidateSyncedViews(qc);
          }
          window.dispatchEvent(new CustomEvent(WEB_SYNC_RESULT_EVENT, { detail: result }));
        }
      } catch (error) {
        queued = false;
        statusDuringRound = false;
        if (!cancelled) {
          window.dispatchEvent(new CustomEvent(WEB_SYNC_ERROR_EVENT, { detail: error }));
        }
      } finally {
        running = false;
        // A status event seen during a round that changed nothing may be another write: it still gets its round.
        if (statusDuringRound && !changed) queued = true;
        statusDuringRound = false;
        if (queued && !cancelled) {
          queued = false;
          queueMicrotask(() => void run());
        }
      }
    };

    const request = () => void run();
    const onStatus = (payload?: SyncStatusPayload) => {
      if (running) {
        statusDuringRound = true;
        return;
      }
      if (payload?.applied !== true && Date.now() < echoUntil) return;
      request();
    };
    const stopPolling = startPolling(run, {
      intervalMs: SYNC_PERIOD_MS,
      focusMinGapMs: SYNC_RETURN_GAP_MS,
      resumeMinGapMs: SYNC_RETURN_GAP_MS,
    });
    // A phone may suspend the page once it is hidden, so edits made just before leave now.
    const onHide = () => {
      if (document.visibilityState === "hidden") request();
    };
    document.addEventListener("visibilitychange", onHide);
    window.addEventListener(WEB_SYNC_REQUEST_EVENT, request);
    void listenEvent<SyncStatusPayload | undefined>("sync://status", onStatus).then((off) => {
      if (cancelled) off();
      else unlisten = off;
    });
    return () => {
      cancelled = true;
      stopPolling();
      document.removeEventListener("visibilitychange", onHide);
      window.removeEventListener(WEB_SYNC_REQUEST_EVENT, request);
      unlisten?.();
    };
  }, [dek, qc, userId]);
}

export function useDesktopAutoSync() {
  const qc = useQueryClient();
  useEffect(() => {
    if (WEB) return;
    let disposed = false;
    const unlisten: (() => void)[] = [];
    // The ["sync-link"] prefix holds the account identity (a server me() call), the account scope link and the share
    // identity: it is refetched only when the account or login state changes, never for a routine round or write echo.
    const refreshAccount = () => {
      if (disposed) return;
      void qc.invalidateQueries({ queryKey: ["sync-link"] });
    };
    unlisten.push(onDesktopSyncIdentityChange(refreshAccount));
    // The status bar's health display reads the shared sync store, which AppShell's sync://status listener already
    // refreshes. Only a round that applied remote changes (flagged on the status event) re-registers the preference
    // store and refreshes data views. The backend wakes itself after login/link paths and after writes to synced
    // data, so no wake is issued here.
    const onStatus = (payload?: SyncStatusPayload) => {
      if (disposed || payload?.applied !== true) return;
      refreshAccount();
      useUi.getState().bumpModelProfilesRevision();
      registerAccountPreferenceStore(createHttpPreferenceStore());
      invalidateSyncedViews(qc);
    };
    const subscribe = <T,>(topic: string, handler: (payload: T) => void) => {
      void listenEvent<T>(topic, handler).then((off) => {
        if (disposed) off();
        else unlisten.push(off);
      }).catch(() => undefined);
    };
    subscribe<SyncStatusPayload | undefined>("sync://status", onStatus);
    // A round can change the health display and end a session without a sync://status event (a lost session only
    // shows up here), so it rereads the shared store; an account change found there invalidates ["sync-link"] above.
    subscribe("sync://round-complete", refreshDesktopSyncAccess);
    return () => {
      disposed = true;
      for (const off of unlisten) off();
    };
  }, [qc]);
}
