import { useCallback, useEffect, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useUi } from "../store";
import { vaultApi } from "../../ipc/commands";
import { useDesktopSyncHealth } from "../../features/auth/syncStatusAccess";
import { WEB } from "../../ipc/env";
import { describeError, errorSearchText } from "../../ui/errorText";
import { formatTime } from "../../ui/format";
import { trackWebSyncRequests, WEB_SYNC_ERROR_EVENT, WEB_SYNC_RESULT_EVENT } from "../syncEvents";
import { t, translateMessage } from "../../i18n";

export interface VaultStatusSummary {
  // attention is the only reason the status bar shows the vault: nothing is rendered for a healthy or loading vault.
  attention: "uninitialized" | "locked" | "unknown" | null;
  uninitialized: boolean;
  passwordless: boolean;
  text: string;
}

// useVaultStatus subscribes directly to the shared ["vault-status"] query, same source as the settings page;
// no forked copy is maintained via local state + sequence guards.
export function useVaultStatus() {
  const queryClient = useQueryClient();
  const pushToast = useUi((s) => s.pushToast);
  const vaultQuery = useQuery({ queryKey: ["vault-status"], queryFn: () => vaultApi.status() });
  const vaultStatus: VaultStatusSummary = vaultQuery.data
    ? {
        attention: !vaultQuery.data.initialized
          ? "uninitialized"
          : !vaultQuery.data.passwordless && !vaultQuery.data.unlocked
            ? "locked"
            : null,
        uninitialized: !vaultQuery.data.initialized,
        passwordless: vaultQuery.data.passwordless,
        text: !vaultQuery.data.initialized
          ? t("Credential vault not initialized")
          : vaultQuery.data.passwordless
            ? t("Enabled · no password set")
            : vaultQuery.data.unlocked
              ? t("Credential vault unlocked")
              : t("Credential vault locked"),
      }
    : vaultQuery.isError
      ? { text: t("Credential vault status unknown"), attention: "unknown", uninitialized: false, passwordless: false }
      : { text: "…", attention: null, uninitialized: false, passwordless: false };
  const refetchVault = vaultQuery.refetch;
  const retryVault = useCallback(() => void refetchVault(), [refetchVault]);

  const managed = vaultQuery.data?.managed === true;
  const lockVault = useCallback(async () => {
    if (managed) {
      pushToast("info", t("The server credential vault is managed by the server and does not need to be locked"));
      return;
    }
    if (vaultStatus.uninitialized) {
      pushToast("info", t("The credential vault is not initialized yet"));
      return;
    }
    if (vaultStatus.passwordless) {
      pushToast("info", t("A credential vault with no password does not need locking"));
      return;
    }
    try {
      await vaultApi.lock();
      void queryClient.invalidateQueries({ queryKey: ["vault-status"] });
      pushToast("info", t("Credential vault locked"));
    } catch (e) {
      pushToast("error", describeError(e));
    }
  }, [queryClient, pushToast, managed, vaultStatus.uninitialized, vaultStatus.passwordless]);

  const vaultLocked = !!vaultQuery.data?.initialized && !vaultQuery.data.unlocked;
  return { vaultStatus, vaultLocked, lockVault, retryVault };
}

type SyncStatusWithHealth = import("../../ipc/types").SyncStatus & {
  warnings?: string[];
  paused?: boolean;
  vaultLocked?: boolean;
};

type SyncPauseReason = "locked" | "uninitialized";

function syncPauseReason(error: unknown): SyncPauseReason | null {
  if (typeof error === "object" && error !== null) {
    const code = (error as { code?: unknown }).code;
    if (code === "vault_locked") return "locked";
    if (code === "vault_not_init") return "uninitialized";
  }
  const message = errorSearchText(error);
  // Older backends wrote these messages in Chinese.
  if (/The credential vault is locked|凭据库已锁定/.test(message)) return "locked";
  if (/The credential vault (?:has not been|is not) initialized|凭据库尚未初始化|凭据库未初始化/.test(message)) return "uninitialized";
  return null;
}

function syncErrorSignature(error: unknown): string {
  const code = typeof error === "object" && error !== null ? (error as { code?: unknown }).code : undefined;
  return `${typeof code === "string" ? code : ""}:${describeError(error)}`;
}

function syncTime(value: string | number | null | undefined): number | null {
  if (value === null || value === undefined || value === "") return null;
  const parsed = typeof value === "number" ? value : Date.parse(value);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : null;
}

interface WebSyncHealth {
  error: string | null;
  pauseReason: SyncPauseReason | null;
  warnings: string[];
  lastAttemptAt: number | null;
  lastSuccessAt: number | null;
}

export interface SyncStatusSummary {
  text: string;
  title: string | undefined;
  className: string;
  warnings: string[];
  showWarnings: boolean;
  // failed and signInAgain are the only sync states the status bar shows as their own item; every other one is quiet.
  failed: boolean;
  // The server refused the saved password, so this device stays without sync until the user signs in.
  signInAgain: boolean;
}

// useSyncStatusSummary is the status bar's sync label: desktop reads the shared sync status/link store,
// the browser follows the web sync request events.
export function useSyncStatusSummary(vaultLocked: boolean): SyncStatusSummary {
  const pushToast = useUi((s) => s.pushToast);
  const health = useDesktopSyncHealth();
  const syncLink = { data: health.link, isError: health.linkError != null };
  const syncStatus = { data: health.status as SyncStatusWithHealth | undefined, error: health.statusError };
  const [webSyncHealth, setWebSyncHealth] = useState<WebSyncHealth>({
    error: null, pauseReason: null, warnings: [], lastAttemptAt: null, lastSuccessAt: null,
  });
  const webErrorSignatureRef = useRef<Set<string>>(new Set());

  useEffect(() => {
    if (!WEB) return;
    const onError = (event: Event) => {
      const cause = (event as CustomEvent<unknown>).detail;
      const pauseReason = syncPauseReason(cause);
      const message = describeError(cause);
      const signature = syncErrorSignature(cause);
      setWebSyncHealth((previous) => ({
        error: pauseReason ? null : message,
        pauseReason,
        warnings: [],
        lastAttemptAt: Date.now(),
        lastSuccessAt: previous.lastSuccessAt,
      }));
      if (pauseReason) {
        webErrorSignatureRef.current.clear();
      } else if (!webErrorSignatureRef.current.has(signature)) {
        webErrorSignatureRef.current.add(signature);
        pushToast("error", t("Sync failed: {message}", { message }));
      }
    };
    const onResult = (event: Event) => {
      const result = (event as CustomEvent<import("../../features/settings/SyncCard").WebSyncResult>).detail;
      if (!result || typeof result !== "object") return;
      const completedAt = syncTime(result.lastSuccessAt) ?? Date.now();
      webErrorSignatureRef.current.clear();
      setWebSyncHealth({
        error: null,
        pauseReason: null,
        warnings: Array.isArray(result.warnings) ? result.warnings : [],
        lastAttemptAt: completedAt,
        lastSuccessAt: completedAt,
      });
    };
    window.addEventListener(WEB_SYNC_ERROR_EVENT, onError);
    window.addEventListener(WEB_SYNC_RESULT_EVENT, onResult);
    const stopTracking = trackWebSyncRequests();
    return () => {
      window.removeEventListener(WEB_SYNC_ERROR_EVENT, onError);
      window.removeEventListener(WEB_SYNC_RESULT_EVENT, onResult);
      stopTracking();
    };
  }, [pushToast]);

  const linkConfigured = !!(syncLink.data?.url && syncLink.data.username && syncLink.data.hasPassword);
  const syncConfigured = linkConfigured || !!syncStatus.data?.configured;
  const desktopPauseReason: SyncPauseReason | null = syncStatus.data?.paused || syncStatus.data?.vaultLocked
    ? syncStatus.data.vaultLocked || vaultLocked ? "locked" : "uninitialized"
    : syncConfigured && vaultLocked
      ? "locked"
      : syncPauseReason(syncStatus.error);
  const pauseReason = WEB ? webSyncHealth.pauseReason : desktopPauseReason;
  const lastError = WEB
    ? webSyncHealth.error
    : syncStatus.data?.lastError ?? syncLink.data?.lastError ?? "";
  const lastAttemptAt = WEB ? webSyncHealth.lastAttemptAt : syncTime(syncStatus.data?.lastAttemptAt);
  const lastSuccessAt = WEB ? webSyncHealth.lastSuccessAt : syncTime(syncStatus.data?.lastSuccessAt);
  const signInAgain = !WEB && !pauseReason && !!syncStatus.data?.signInAgain;
  const syncFailed = !signInAgain && !pauseReason && !!lastError &&
    (lastSuccessAt === null || lastAttemptAt === null || lastAttemptAt >= lastSuccessAt);
  const text = WEB
    ? pauseReason
      ? t("Sync paused: {value}", { value: pauseReason === "locked" ? t("Credential vault locked") : t("Credential vault not initialized") })
      : syncFailed
        ? t("Sync failed")
        : t("Server: browser mode")
    : pauseReason && syncConfigured
      ? t("Sync paused: {value}", { value: pauseReason === "locked" ? t("Credential vault locked") : t("Credential vault not initialized") })
      : signInAgain
        ? t("Sync stopped · Sign in again")
      : syncFailed
        ? t("Sync failed")
        : syncLink.isError && !syncStatus.data
          ? t("Sync: unavailable")
          : syncLink.data === undefined && !syncStatus.data
            ? t("Sync: …")
            : syncConfigured
              ? t("Sync: configured")
              : t("Sync: local mode");
  const title = signInAgain
    ? translateMessage(lastError ?? "")
    : syncFailed
    ? `${translateMessage(lastError)}${lastAttemptAt ? t(" · Last attempt: {value}", { value: formatTime(lastAttemptAt) }) : ""}`
    : [
        lastSuccessAt ? t("Last success: {value}", { value: formatTime(lastSuccessAt) }) : null,
        lastAttemptAt ? t("Last attempt: {value}", { value: formatTime(lastAttemptAt) }) : null,
      ].filter(Boolean).join(" · ") || undefined;
  const warnings = (WEB ? webSyncHealth.warnings : syncStatus.data?.warnings ?? []).map(translateMessage);
  const showWarnings = warnings.length > 0 && !pauseReason;
  const className = syncFailed ? "text-red-300" : signInAgain || pauseReason && (WEB || syncConfigured) ? "text-amber-300" : "";
  return { text, title, className, warnings, showWarnings, failed: syncFailed, signInAgain };
}
