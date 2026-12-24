// Personal account card: current user, change password (re-wrap DEK), two-factor auth (TOTP), recovery key, device management, logout.
// Logged out, it is the settings page's only login entry (WEB); the desktop identity comes from the "account sync" link server session
// (see ../auth/desktopAccount.ts); after login it renders account info/password change/device management (all via the remoteAccountApi proxy);
// TOTP is not covered by the proxy, so it is honestly hidden with a browser-management note; renders nothing when logged out - the login entry is in SyncCard.

import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { authApi, authAvailable, type AccountDevice, type AccountLoginSession, type TotpSetup, type TotpStatus } from "../../ipc/authApi";
import { remoteAccountApi } from "../../ipc/remoteApi";
import { DESKTOP } from "../../ipc/env";
import { useAuth } from "../auth/store";
import { useSyncEncryption } from "../e2ee/useSyncEncryption";
import { useDesktopAccount, useDesktopAccountScope } from "../auth/desktopAccount";
import { useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { copyText as copyToClipboard } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { formatTime } from "../../ui/format";
import { reportAccountChanged } from "./accountChanged";
import { ListPager, usePagedList } from "./ListPager";
import { PasswordChangeForm } from "../../ui/PasswordChangeForm";
import { SecretInput } from "../../ui/SecretInput";
import {
  IconCheckCircle,
  IconCopy,
  IconInfo,
  IconKey,
  IconLock,
  IconRefresh,
  IconShield,
  IconTrash,
  IconXCircle,
} from "../../ui/icons";
import { t } from "../../i18n";

const desktopPendingRecoveryKeys = new Map<string, { formatted: string; canonical: string }>();

function deviceKindLabel(kind: string): string | null {
  if (kind === "desktop") return t("Desktop");
  if (kind === "mobile") return t("Mobile");
  if (kind === "agent") return t("Host agent");
  return null;
}

// The device kind as a word; a kind this build does not know is shown as the raw identifier.
function DeviceKind({ kind }: { kind: string }) {
  const label = deviceKindLabel(kind);
  return label ? <span className="nx-hint shrink-0 text-[11px]">{label}</span> : <code className="nx-code shrink-0 text-[11px]">{kind}</code>;
}

// `sync` is rendered right after the account itself: syncing depends on the login and comes before account security.
// On desktop the account (connection, login and logout) lives in SyncCard's connection card, so only the security
// cards are rendered here.
export function AuthCard({ sync }: { sync?: ReactNode } = {}) {
  const pushToast = useUi((s) => s.pushToast);
  const qc = useQueryClient();
  const sessionUser = useAuth((s) => s.user);
  // The desktop identity comes from the "account sync" link server session (useAuth holds no user on desktop).
  const desktopAccount = useDesktopAccount();
  const user = DESKTOP ? desktopAccount : sessionUser;
  const desktopScope = useDesktopAccountScope(user);
  const accountKey = DESKTOP ? desktopScope : user ? `${user.id}:${user.username}` : null;
  const accountKeyRef = useRef(accountKey);
  accountKeyRef.current = accountKey;
  const devicesRequest = useRef(0);
  const sessionsRequest = useRef(0);
  const passwordRequest = useRef(0);
  const status = useAuth((s) => s.status);
  // The store knows it in the browser only; an app reads it from the sync status.
  const webEncrypted = useAuth((s) => s.encrypted);
  const syncEncryption = useSyncEncryption().status;
  const encrypted = webEncrypted || (syncEncryption !== null && syncEncryption.encryption !== "unconfirmed_ordinary");
  const gate = useAuth((s) => s.gate);
  const changePassword = useAuth((s) => s.changePassword);
  const logout = useAuth((s) => s.logout);
  const pendingRecoveryKey = useAuth((s) => s.pendingRecoveryKey);
  const clearPendingRecoveryKey = useAuth((s) => s.clearPendingRecoveryKey);
  const authError = useAuth((s) => s.error);
  const cleanupError = useAuth((s) => s.cleanupError);
  const clearError = useAuth((s) => s.clearError);
  const clearCleanupError = useAuth((s) => s.clearCleanupError);
  const visibleAccountError = authError ?? cleanupError;

  // Platform-hosted mode (behind an authenticating gateway): the account is auto-established with the platform login; the user holds no password and should not have a "logout".
  // The next refresh after logout would be taken over by the platform session again; keeping the button only makes people think "logout" worked.
  const platformManaged = status?.auth === "platform";

  const [deviceResult, setDeviceResult] = useState<{ accountKey: string; devices: AccountDevice[] } | null>(null);
  const [deviceFailure, setDeviceFailure] = useState<{ accountKey: string; error: string } | null>(null);
  const [sessionResult, setSessionResult] = useState<{ accountKey: string; sessions: AccountLoginSession[] } | null>(null);
  const [sessionFailure, setSessionFailure] = useState<{ accountKey: string; error: string } | null>(null);
  const [desktopRecoveryState, setDesktopRecoveryState] = useState<{
    accountKey: string;
    recovery: { formatted: string; canonical: string };
  } | null>(null);
  const devices = deviceResult?.accountKey === accountKey ? deviceResult.devices : null;
  const [showRevoked, setShowRevoked] = useState(false);
  const revokedCount = devices?.filter((d) => d.revoked_at !== 0).length ?? 0;
  const visibleDevices = (devices ?? []).filter((d) => showRevoked || d.revoked_at === 0);
  const devicePager = usePagedList(visibleDevices);
  const devicesError = deviceFailure?.accountKey === accountKey ? deviceFailure.error : null;
  const sessions = sessionResult?.accountKey === accountKey ? sessionResult.sessions : null;
  const sessionPager = usePagedList(sessions ?? []);
  const sessionsError = sessionFailure?.accountKey === accountKey ? sessionFailure.error : null;
  const visibleRecoveryKey = DESKTOP
    ? accountKey
      ? desktopRecoveryState?.accountKey === accountKey
        ? desktopRecoveryState.recovery
        : desktopPendingRecoveryKeys.get(accountKey) ?? null
      : null
    : pendingRecoveryKey;

  const [pwdOpen, setPwdOpen] = useState(false);
  // pending names the account action in flight so a second click cannot submit it again.
  const [pending, setPending] = useState<string | null>(null);
  const pendingRef = useRef<string | null>(null);
  const guarded = async (key: string, action: () => Promise<void>) => {
    if (pendingRef.current) return;
    pendingRef.current = key;
    setPending(key);
    try {
      await action();
    } finally {
      pendingRef.current = null;
      setPending(null);
    }
  };

  useEffect(() => {
    passwordRequest.current += 1;
    setPwdOpen(false);
  }, [accountKey]);

  const loadDevices = useCallback(() => {
    if (!accountKey) return Promise.resolve();
    const request = ++devicesRequest.current;
    setDeviceFailure(null);
    const fetchDevices = DESKTOP ? remoteAccountApi.devices : authApi.devices;
    return fetchDevices()
      .then((r) => {
        if (accountKeyRef.current === accountKey && devicesRequest.current === request) {
          setDeviceResult({ accountKey, devices: r.devices });
        }
      })
      .catch((e: unknown) => {
        if (accountKeyRef.current === accountKey && devicesRequest.current === request) {
          setDeviceFailure({ accountKey, error: describeError(e) });
        }
      });
  }, [accountKey]);

  useEffect(() => {
    devicesRequest.current += 1;
    setDeviceResult(null);
    setDeviceFailure(null);
    void loadDevices();
  }, [loadDevices]);

  const loadSessions = useCallback(async () => {
    if (!accountKey || DESKTOP) return;
    const request = ++sessionsRequest.current;
    setSessionFailure(null);
    try {
      const result = await authApi.sessions();
      if (accountKeyRef.current === accountKey && sessionsRequest.current === request) {
        setSessionResult({ accountKey, sessions: result.sessions });
      }
    } catch (e) {
      if (accountKeyRef.current === accountKey && sessionsRequest.current === request) {
        setSessionFailure({ accountKey, error: describeError(e) });
      }
    }
  }, [accountKey]);

  useEffect(() => {
    sessionsRequest.current += 1;
    setSessionResult(null);
    setSessionFailure(null);
    void loadSessions();
  }, [loadSessions]);

  // submitPassword runs from PasswordChangeForm, which validates the pair and
  // shows a thrown error inline. A completion after an account switch is ignored.
  const submitPassword = async (oldPassword: string, newPassword: string) => {
    if (!accountKey) return;
    const actionAccount = accountKey;
    const request = ++passwordRequest.current;
    const stillCurrent = () => accountKeyRef.current === actionAccount && passwordRequest.current === request;
    if (DESKTOP) {
      // Desktop: the DEK re-wrap happens inside the Go engine session; the recovery key is issued only in this response, so show it immediately.
      const r = await remoteAccountApi.changePassword(oldPassword, newPassword);
      if (r.recoveryKey) {
        const recovery = { formatted: r.recoveryKey, canonical: r.recoveryKey };
        desktopPendingRecoveryKeys.set(actionAccount, recovery);
        if (stillCurrent()) setDesktopRecoveryState({ accountKey: actionAccount, recovery });
      }
    } else {
      await changePassword(oldPassword, newPassword);
    }
    if (!stillCurrent()) return;
    setPwdOpen(false);
    pushToast("success", t("Password changed; sessions on other devices have been signed out"));
  };

  const revokeDevice = async (device: AccountDevice) => {
    const actionAccount = accountKey;
    const question = encrypted
      ? t("Revoke the device \"{name}\"?\n\nIt is signed out immediately. This cannot be undone.\n\nThe encryption key stays the same. To replace it, also remove the device in the NexTerm app.", { name: device.name })
      : t("Revoke the device \"{name}\"?\n\nIt is signed out immediately. This cannot be undone.", { name: device.name });
    const ok = await ask(question, {
      title: t("Revoke device"),
      kind: "warning",
    });
    if (!ok) return;
    if (!actionAccount || accountKeyRef.current !== actionAccount) return reportAccountChanged();
    await guarded(`device:${device.id}`, async () => {
      try {
        if (DESKTOP) {
          await remoteAccountApi.deviceRevoke(device.id);
        } else {
          await authApi.deviceRevoke(device.id);
        }
        if (accountKeyRef.current !== actionAccount) return;
        pushToast("success", t("Revoked \"{name}\"; the device has been signed out", { name: device.name }));
        void loadDevices();
      } catch (e) {
        if (accountKeyRef.current === actionAccount) pushToast("error", t("Revoke failed: {value}", { value: describeError(e) }));
      }
    });
  };

  const revokeSession = async (session: AccountLoginSession) => {
    const actionAccount = accountKey;
    const ok = await ask(
      t("Sign out session \"{name}\"?{value}", { name: session.name, value: session.current ? t("\n\nThis browser will be signed out immediately.") : t("\n\nThis session will be invalidated immediately.") }),
      { title: t("Sign out of session"), kind: "warning" },
    );
    if (!ok) return;
    if (!actionAccount || accountKeyRef.current !== actionAccount) return reportAccountChanged();
    await guarded(`session:${session.id}`, async () => {
      try {
        if (session.current) await logout();
        else await authApi.sessionRevoke(session.id);
        if (accountKeyRef.current !== actionAccount) return;
        if (session.current) {
          void qc.invalidateQueries();
        } else {
          setSessionResult((current) => current?.accountKey === actionAccount
            ? { accountKey: actionAccount, sessions: current.sessions.filter((item) => item.id !== session.id) }
            : current);
          pushToast("success", t("Signed out \"{name}\"; they need to sign in again", { name: session.name }));
        }
      } catch (e) {
        if (accountKeyRef.current === actionAccount) pushToast("error", t("Sign-out failed: {value}", { value: describeError(e) }));
      }
    });
  };

  if (!user || (DESKTOP && !desktopScope)) {
    // The desktop has no account gate; a login button would only open a gate that does not exist: the whole card does not render, and the login entry is in SyncCard.
    if (!authAvailable()) return null;
    if (gate === "loading") {
      return <section className="nx-card"><p role="status" className="nx-hint">{t("Checking sign-in status…")}</p></section>;
    }
    if (status?.auth === "platform") {
      // Nothing to fill in under platform-hosted mode: the account is auto-established with the platform login. Reaching here means the platform session was not established
      // (typically direct access to the server port, bypassing the platform entry); give the reason instead of a dead button.
      return (
        <section className="nx-card">
          <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <IconKey size={15} className="text-neutral-400" />
            <span className="nx-card-title">{t("Account")}</span>
          </div>
          <p className="nx-hint mb-3">
            {t("This instance is hosted by the platform and authenticated through its gateway. The account is created automatically at platform sign-in, so no setup code or password is needed. If you see this message, reopen NexTerm from the platform entry.")}
          </p>
        </section>
      );
    }
    if (status?.auth === "off") {
      // With auth=off, all /auth/* calls 403 (store.refresh synthesizes the auth=off state); any login/init entry would be a dead end.
      return (
        <section className="nx-card">
          <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <IconKey size={15} className="text-neutral-400" />
            <span className="nx-card-title">{t("Account")}</span>
          </div>
          <p className="nx-hint mb-3">
            {t("Accounts are turned off on this server (--auth=off): no sign-in, sign-up or account sync. Local features still work.")}
          </p>
        </section>
      );
    }
    if (status && !status.initialized) {
      // Uninitialized (anonymous users of a loopback passwordless instance can reach here directly): explicit init entry for users who want an account.
      return (
        <section className="nx-card">
          <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <IconKey size={15} className="text-neutral-400" />
            <span className="nx-card-title">{t("Account")}</span>
          </div>
          <p className="nx-hint mb-3">
            {status.auth === "loopback"
              ? t("This server has no accounts yet, and anonymous use is currently allowed. Initializing creates a super administrator, and assets, groups and snippets sync to that account encrypted. You can also keep using local features anonymously.")
              : t("This server has no accounts yet. Initializing creates a super administrator, and assets, groups and snippets sync to that account encrypted. You can also keep using local features anonymously.")}
          </p>
          <button
            className="nx-btn nx-btn-primary nx-btn-sm"
            onClick={() => useAuth.setState({ gate: "setup" })}
          >
            <IconShield size={12} />
            {t("Initialize account")}
          </button>
        </section>
      );
    }
    return (
      <section className="nx-card">
        <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
          <IconKey size={15} className="text-neutral-400" />
          <span className="nx-card-title">{t("Account")}</span>
        </div>
        <p className="nx-hint mb-3">
          {status?.auth === "loopback"
            ? t("Not signed in (this server allows anonymous use). After sign-in, data syncs automatically between this machine and the server. Local use works without signing in.")
            : t("Not signed in. After sign-in, data syncs automatically between this machine and the server. Local use works without signing in.")}
        </p>
        <button
          className="nx-btn nx-btn-primary nx-btn-sm"
          onClick={() => useAuth.setState({ gate: "login" })}
        >
          <IconLock size={12} />
          {t("Sign in")}
        </button>
      </section>
    );
  }

  return (
    <>
      {!DESKTOP && (
      <section className="nx-card">
        <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
          <IconKey size={15} className="text-neutral-400" />
          <span className="nx-card-title">{t("Account")}</span>
          <span className={`nx-badge ${user.role === "superadmin" ? "nx-badge-blue" : ""}`}>
            {user.role === "superadmin" ? t("Super administrator") : t("Regular user")}
          </span>
          {user.state === "reset_required" && <span className="nx-badge nx-badge-amber">{t("Password reset pending")}</span>}
        </div>

        <div className="flex flex-wrap items-center gap-x-6 gap-y-1 text-[12.5px] text-neutral-200">
          <span>
            {t("Username")} <b>{user.username}</b>
          </span>
          {user.display_name && <span>{t("Display name {display_name}", { display_name: user.display_name })}</span>}
          {user.last_login_at > 0 && <span className="nx-hint">{t("Last sign-in {value}", { value: formatTime(user.last_login_at) })}</span>}
        </div>

        {visibleAccountError && (
          <div className="nx-alert nx-alert-danger mt-3 flex items-start gap-2" role="alert">
            <IconXCircle size={13} className="mt-0.5 shrink-0" />
            <span className="min-w-0 flex-1 break-words">{describeError(visibleAccountError)}</span>
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
              onClick={() => {
                if (cleanupError && authError === cleanupError) clearCleanupError();
                else if (authError) clearError();
                else clearCleanupError();
              }}
            >
              {t("Got it")}
            </button>
          </div>
        )}

        {platformManaged && (
          <p className="nx-hint mt-2">
            {t("This instance is hosted by the platform and its gateway handles sign-in, so there is nothing to sign in to or out of here. The account is created automatically at platform sign-in and owns features such as devices and sharing.")}
          </p>
        )}

        {!platformManaged && (
          <div className="mt-3 flex flex-wrap items-center gap-2">
            <button
              className="nx-btn nx-btn-outline nx-btn-sm"
              disabled={pending !== null}
              aria-busy={pending === "logout"}
              onClick={() =>
                void (async () => {
                  const ok = await ask(t("Sign out of the current account?\n\nThis browser's session ends immediately."), { title: t("Sign out") });
                  if (!ok) return;
                  await guarded("logout", async () => {
                    try {
                      await logout();
                      void qc.invalidateQueries();
                    } catch (e) {
                      pushToast("error", t("Sign-out failed: {value}", { value: describeError(e) }));
                    }
                  });
                })()
              }
            >
              {pending === "logout" ? t("Signing out…") : t("Sign out")}
            </button>
          </div>
        )}
      </section>
      )}

      {sync}

      {!platformManaged && (
        <section className="nx-card" data-setting="account-password">
          <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <IconLock size={15} className="text-neutral-400" />
            <span className="nx-card-title">{t("Change password")}</span>
          </div>
          <p className="nx-hint mb-3">
            {encrypted
              ? t("Other devices are signed out. The encryption key of your data does not change. If you forget the password, set a new one in the NexTerm app with the account key.")
              : t("Data will be protected by the new password; content already on the server is unaffected. A new recovery key is generated (the old one is voided) and other devices are signed out.")}
          </p>
          {pwdOpen ? (
            <PasswordChangeForm
              requireCurrent
              submitLabel={t("Confirm change")}
              onSubmit={submitPassword}
              onCancel={() => setPwdOpen(false)}
            />
          ) : (
            <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => setPwdOpen(true)}>
              {t("Change password")}
            </button>
          )}
        </section>
      )}

      {visibleRecoveryKey && (
        <section className="nx-card">
          <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <IconShield size={15} className="text-amber-300" />
            <span className="nx-card-title">{t("New recovery key (shown only once)")}</span>
          </div>
          <div className="nx-alert nx-alert-danger flex flex-col gap-2">
            <code className="nx-code break-all font-mono text-[12.5px]">{visibleRecoveryKey.formatted}</code>
            <div className="flex flex-wrap items-center gap-2">
              <button
                className="nx-btn nx-btn-outline nx-btn-sm"
                onClick={() =>
                  void (async () => {
                    try {
                      await copyToClipboard(visibleRecoveryKey.formatted);
                      pushToast("success", t("Recovery key copied"));
                    } catch {
                      pushToast("error", t("Copy failed. Copy it manually."));
                    }
                  })()
                }
              >
                <IconCopy size={12} />
                {t("Copy")}
              </button>
              <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => {
                if (DESKTOP && accountKey) {
                  desktopPendingRecoveryKeys.delete(accountKey);
                  setDesktopRecoveryState(null);
                } else {
                  clearPendingRecoveryKey();
                }
              }}>
                {t("I have saved it")}
              </button>
            </div>
          </div>
        </section>
      )}

      {!DESKTOP && <TotpCard />}


      {!DESKTOP && (
        <section className="nx-card">
          <div className="mb-1 flex flex-wrap items-center gap-2">
            <IconShield size={15} className="text-neutral-400" />
            <span className="nx-card-title">{t("Sign-in sessions")}</span>
            <div className="nx-spacer" />
            <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => void loadSessions()}>
              <IconRefresh size={12} />
              {t("Refresh")}
            </button>
            {!platformManaged && (
              <button
                className="nx-btn nx-btn-ghost nx-btn-sm"
                disabled={pending !== null}
                aria-busy={pending === "logout-all"}
                onClick={() =>
                  void (async () => {
                    const ok = await ask(t("Sign out all sessions on every device?\n\nThis includes this browser. You will need to sign in again."), {
                      title: t("Sign out of all sessions"),
                      kind: "warning",
                    });
                    if (!ok) return;
                    await guarded("logout-all", async () => {
                      try {
                        await logout({ all: true });
                        void qc.invalidateQueries();
                      } catch (e) {
                        pushToast("error", t("Sign-out failed: {value}", { value: describeError(e) }));
                      }
                    });
                  })()
                }
              >
                {pending === "logout-all" ? t("Signing out…") : t("Sign out of all sessions")}
              </button>
            )}
          </div>
          <p className="nx-hint mb-3">{t("Signing out a session requires that device to sign in again.")}</p>
          {sessionsError && (
            <div className="nx-alert nx-alert-danger flex items-start gap-2">
              <IconXCircle size={13} className="mt-0.5 shrink-0" />
              <span className="min-w-0 flex-1 break-words">{t("Could not read sign-in sessions: {sessionsError}", { sessionsError })}</span>
              <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => void loadSessions()}>
                <IconRefresh size={12} />{t("Retry")}
              </button>
            </div>
          )}
          {sessions && sessions.length === 0 && <div className="nx-hint py-1 text-[12px]">{t("No active sign-in sessions.")}</div>}
          {sessions && sessions.length > 0 && (
            <div className="max-h-[240px] overflow-y-auto rounded border border-neutral-800/60">
              {sessionPager.pageItems.map((session) => (
                <div key={session.id} className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-neutral-800/40 px-2.5 py-1.5 last:border-b-0">
                  <span className="min-w-0 flex-1 truncate text-[12.5px] text-neutral-200" title={session.name}>{session.name}</span>
                  <span className="nx-hint text-[11px]">{session.origin}</span>
                  {session.current && <span className="nx-badge nx-badge-green">{t("Current session")}</span>}
                  <span className="nx-hint text-[11px]">{t("Last active {value}", { value: formatTime(session.last_seen_at) })}</span>
                  <span className="nx-hint text-[11px]">{t("Expires {value}", { value: formatTime(session.expires_at) })}</span>
                  <button
                    className="nx-btn nx-btn-ghost nx-btn-sm"
                    disabled={pending !== null}
                    aria-busy={pending === `session:${session.id}`}
                    title={pending !== null && pending !== `session:${session.id}` ? t("Another action is in progress") : undefined}
                    onClick={() => void revokeSession(session)}
                  >
                    <IconTrash size={11} />{pending === `session:${session.id}` ? t("Signing out…") : t("Sign out of session")}
                  </button>
                </div>
              ))}
              {sessionPager.paged && <ListPager currentPage={sessionPager.currentPage} pageCount={sessionPager.pageCount} setPage={sessionPager.setPage} />}
            </div>
          )}
          <p className="nx-hint mt-2 border-t border-neutral-800/60 pt-2 text-[11px]">
            <IconCheckCircle size={11} className="mr-1 inline align-[-1px]" />
            {t("A sign-in is extended automatically when there is activity within 12 hours, for up to 7 days. After the password is changed or reset by a super administrator, all sign-ins become invalid immediately.")}
          </p>
        </section>
      )}

      <section className="nx-card">
        <div className="mb-1 flex flex-wrap items-center gap-2">
          <IconShield size={15} className="text-neutral-400" />
          <span className="nx-card-title">{t("Registered devices")}</span>
          <div className="nx-spacer" />
          <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => void loadDevices()}>
            <IconRefresh size={12} />
            {t("Refresh")}
          </button>
        </div>
        <p className="nx-hint mb-3">
          {encrypted
            ? t("Revoking a device ends its sign-in sessions immediately, but does not change the encryption key: the device may still know it. To replace the key, also remove the device in the NexTerm app.")
            : t("Revoking a device ends its sign-in sessions immediately.")}
        </p>

        {devicesError && (
          <div className="nx-alert nx-alert-danger flex items-start gap-2">
            <IconXCircle size={13} className="mt-0.5 shrink-0" />
            <span className="min-w-0 flex-1 break-words">{t("Could not read the device list: {devicesError}", { devicesError })}</span>
            <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => void loadDevices()}>
              <IconRefresh size={12} />
              {t("Retry")}
            </button>
          </div>
        )}

        {devices && visibleDevices.length === 0 && (
          <div className="nx-hint py-1 text-[12px]">{devices.length === 0 ? t("No devices registered yet.") : t("No active devices.")}</div>
        )}

        {devices && revokedCount > 0 && (
          <label className="nx-hint mb-2 flex items-center gap-1.5 text-[11px]">
            <input type="checkbox" checked={showRevoked} onChange={(e) => setShowRevoked(e.target.checked)} />
            {t("Show revoked ({revokedCount})", { revokedCount })}</label>
        )}

        {devices && visibleDevices.length > 0 && (
          <div className="max-h-[240px] overflow-y-auto rounded border border-neutral-800/60">
            {devicePager.pageItems.map((d) => {
              const revoked = d.revoked_at !== 0;
              return (
                <div
                  key={d.id}
                  className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-neutral-800/40 px-2.5 py-1.5 last:border-b-0"
                >
                  <span className="min-w-0 flex-1 truncate text-[12.5px] text-neutral-200" title={d.name}>
                    {d.name}
                  </span>
                  <DeviceKind kind={d.kind} />
                  <span className={`nx-badge shrink-0 ${revoked ? "nx-badge-red" : "nx-badge-green"}`}>
                    {revoked ? t("Revoked") : t("Active")}
                  </span>
                  <span className="nx-hint shrink-0 text-[11px]">{t("Last active {value}", { value: formatTime(d.last_seen_at) })}</span>
                  <button
                    className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
                    disabled={revoked || pending !== null}
                    aria-busy={pending === `device:${d.id}`}
                    title={revoked ? t("Revoked") : pending !== null && pending !== `device:${d.id}` ? t("Another action is in progress") : t("The device is signed out immediately after revocation")}
                    onClick={() => void revokeDevice(d)}
                  >
                    <IconTrash size={11} />
                    {pending === `device:${d.id}` ? t("Revoking…") : t("Revoke")}
                  </button>
                </div>
              );
            })}
            {devicePager.paged && <ListPager currentPage={devicePager.currentPage} pageCount={devicePager.pageCount} setPage={devicePager.setPage} />}
          </div>
        )}

      </section>
    </>
  );
}

// TotpCard manages TOTP two-factor auth for the current account: enable (secret/otpauth URI → confirm code → one-time recovery codes),
// disable (requires the current dynamic code or a recovery code). The server stores only the encrypted secret and recovery-code hashes; recovery-code plaintext is shown once.
function TotpCard() {
  const pushToast = useUi((s) => s.pushToast);
  const [status, setStatus] = useState<TotpStatus | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [setup, setSetup] = useState<TotpSetup | null>(null);
  const [confirmCode, setConfirmCode] = useState("");
  const [recoveryCodes, setRecoveryCodes] = useState<string[] | null>(null);
  const [copied, setCopied] = useState(false);
  const [confirmed, setConfirmed] = useState(false);
  const [disableOpen, setDisableOpen] = useState(false);
  const [disableCode, setDisableCode] = useState("");
  const [rebindOpen, setRebindOpen] = useState(false);
  const [reverify, setReverify] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(() => {
    setLoadError(null);
    return authApi
      .totpStatus()
      .then(setStatus)
      .catch((e: unknown) => setLoadError(describeError(e)));
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const copyText = async (text: string, label: string): Promise<boolean> => {
    try {
      await copyToClipboard(text);
      pushToast("success", t("{label} copied", { label }));
      return true;
    } catch {
      pushToast("error", t("Copy failed. Copy it manually."));
      return false;
    }
  };

  const startSetup = async (reverifyCredential?: string) => {
    setBusy(true);
    setError(null);
    try {
      setSetup(await authApi.totpSetup(reverifyCredential));
      setConfirmCode("");
      setRebindOpen(false);
      setReverify("");
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(false);
    }
  };

  const submitConfirm = async (e: FormEvent) => {
    e.preventDefault();
    if (confirmCode.trim().length !== 6) {
      setError(t("Enter the 6-digit code from your authenticator"));
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const r = await authApi.totpConfirm(confirmCode.trim());
      setRecoveryCodes(r.recovery_codes);
      setCopied(false);
      setSetup(null);
      setConfirmCode("");
      await load();
      pushToast("success", t("Two-factor authentication is on"));
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  };

  const submitDisable = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await authApi.totpDisable(disableCode.trim());
      setDisableOpen(false);
      setDisableCode("");
      await load();
      pushToast("success", t("Two-factor authentication is off"));
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  };

  const submitRebind = async (e: FormEvent) => {
    e.preventDefault();
    if (!reverify.trim()) {
      setError(t("Enter the current code, a recovery code or your password"));
      return;
    }
    await startSetup(reverify.trim());
  };

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconShield size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Two-factor authentication")}</span>
        {status?.enabled && <span className="nx-badge nx-badge-green">{t("On")}</span>}
      </div>

      {loadError && (
        <div className="nx-alert nx-alert-danger flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{t("Could not read two-factor status: {loadError}", { loadError })}</span>
          <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => void load()}>
            <IconRefresh size={12} />
            {t("Retry")}
          </button>
        </div>
      )}

      {status?.mfa_required && !status.enabled && (
        <div className="nx-alert nx-alert-info mb-3 flex items-start gap-2">
          <IconInfo size={14} className="mt-0.5 shrink-0" />
          <div>
            {t("The super administrator requires two-factor authentication on all accounts. Until it is set up, only the setup page is available.")}
          </div>
        </div>
      )}

      {recoveryCodes && (
        <div className="nx-alert nx-alert-danger flex flex-col gap-2">
          <div className="flex items-start gap-2">
            <IconInfo size={14} className="mt-0.5 shrink-0" />
            <div>
              {t("Recovery codes are shown only once and cannot be viewed again. If you cannot use the authenticator, sign in with a recovery code instead of the code; each works once.")}
            </div>
          </div>
          <div className="grid grid-cols-2 gap-x-4 gap-y-0.5 font-mono text-[12.5px]">
            {recoveryCodes.map((code) => (
              <code key={code}>{code}</code>
            ))}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button
              className="nx-btn nx-btn-outline nx-btn-sm"
              onClick={() =>
                void (async () => {
                  setCopied(false);
                  setCopied(await copyText(recoveryCodes.join("\n"), t("Recovery codes")));
                  setConfirmed(true);
                })()
              }
            >
              <IconCopy size={12} />
              {copied ? t("Copied") : t("Copy all")}
            </button>
            <button
              className="nx-btn nx-btn-ghost nx-btn-sm"
              disabled={!confirmed}
              onClick={() => setRecoveryCodes(null)}
            >
              <IconCheckCircle size={12} />
              {copied ? t("I have saved it") : t("Saved manually")}
            </button>
          </div>
          {!confirmed && <p className="nx-hint text-[11px]">{t("Copy or save the recovery codes before closing")}</p>}
        </div>
      )}

      {!recoveryCodes && setup && (
        <div>
          <p className="nx-hint mb-3">
            {t("Import the binding link with an authenticator app (such as Google Authenticator or 1Password), or enter the key manually.")}
          </p>
          <div className="nx-alert nx-alert-info mb-3 flex flex-col gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <code className="nx-code break-all font-mono text-[12.5px]">{setup.otpauth_uri}</code>
              <button className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => void copyText(setup.otpauth_uri, t("Binding link"))}>
                <IconCopy size={12} />
                {t("Copy")}
              </button>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <code className="nx-code font-mono text-[12.5px]">{setup.secret.replace(/(.{4})/g, "$1 ").trim()}</code>
              <button className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => void copyText(setup.secret, t("Secret key"))}>
                <IconCopy size={12} />
                {t("Copy")}
              </button>
            </div>
          </div>
          <form onSubmit={(e) => void submitConfirm(e)} className="flex flex-col gap-2">
            <input
              className="nx-input max-w-[280px] font-mono"
              placeholder={t("Enter the 6-digit code to finish binding")}
              aria-label={t("Verification code")}
              autoFocus
              value={confirmCode}
              autoComplete="one-time-code"
              onChange={(e) => setConfirmCode(e.target.value)}
            />
            {error && (
              <div className="nx-alert nx-alert-danger flex items-start gap-2">
                <IconXCircle size={13} className="mt-0.5 shrink-0" />
                <span>{error}</span>
              </div>
            )}
            <div className="flex flex-wrap items-center gap-2">
              <button className="nx-btn nx-btn-primary nx-btn-sm" disabled={busy || confirmCode.trim().length === 0}>
                {busy ? t("Confirming…") : t("Confirm binding")}
              </button>
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => setSetup(null)}>
                {t("Cancel")}
              </button>
            </div>
          </form>
        </div>
      )}

      {!recoveryCodes && !setup && status && (
        <div>
          {status.enabled ? (
            <div className="flex flex-col gap-2">
              <p className="nx-hint">
                {t("Sign-in needs your password plus the 6-digit code from your authenticator. A new device uses the same authenticator, no rebinding.")}
              </p>
              <p className={`nx-hint ${status.recovery_codes_left <= 2 ? "text-amber-300" : ""}`}>
                {status.recovery_codes_left <= 2
                  ? t("Recovery codes left: {count}. Once used up, you cannot sign in without the authenticator. Rebinding creates new codes.", { count: status.recovery_codes_left })
                  : t("Recovery codes left: {count}.", { count: status.recovery_codes_left })}
              </p>
              {disableOpen ? (
                <form onSubmit={(e) => void submitDisable(e)} className="flex flex-col gap-2">
                  <input
                    className="nx-input max-w-[280px] font-mono"
                    placeholder={t("Current authenticator code or recovery code")}
                    aria-label={t("Current authenticator code or recovery code")}
                    autoFocus
                    value={disableCode}
                    autoComplete="one-time-code"
                    onChange={(e) => setDisableCode(e.target.value)}
                  />
                  {error && (
                    <div className="nx-alert nx-alert-danger flex items-center gap-2">
                      <IconXCircle size={13} className="shrink-0" />
                      <span>{error}</span>
                    </div>
                  )}
                  <div className="flex flex-wrap items-center gap-2">
                    <button className="nx-btn nx-btn-danger nx-btn-sm" disabled={busy || !disableCode.trim()}>
                      {busy ? t("Closing…") : t("Turn off two-factor authentication")}
                    </button>
                    <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => setDisableOpen(false)}>
                      {t("Cancel")}
                    </button>
                  </div>
                </form>
              ) : rebindOpen ? (
                <form onSubmit={(e) => void submitRebind(e)} className="flex flex-col gap-2">
                  <div className="w-full max-w-[280px]">
                    <SecretInput
                      kind="password"
                      placeholder={t("Current authenticator code, recovery code or sign-in password")}
                      aria-label={t("Current authenticator code, recovery code or sign-in password")}
                      autoFocus
                      value={reverify}
                      autoComplete="off"
                      onChange={setReverify}
                    />
                  </div>
                  {error && (
                    <div className="nx-alert nx-alert-danger flex items-center gap-2">
                      <IconXCircle size={13} className="shrink-0" />
                      <span>{error}</span>
                    </div>
                  )}
                  <div className="flex flex-wrap items-center gap-2">
                    <button className="nx-btn nx-btn-primary nx-btn-sm" disabled={busy || !reverify.trim()}>
                      {busy ? t("Verifying…") : t("Verify and rebind")}
                    </button>
                    <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => setRebindOpen(false)}>
                      {t("Cancel")}
                    </button>
                  </div>
                </form>
              ) : (
                <div>
                  <div className="flex flex-wrap items-center gap-2">
                    <button
                      className="nx-btn nx-btn-outline nx-btn-sm"
                      title={t("Rebinding requires the current code, a recovery code or your password")}
                      onClick={() => { setError(null); setRebindOpen(true); }}
                    >
                      {t("Rebind authenticator")}
                    </button>
                    <div className="nx-spacer" />
                    <button
                      className="nx-btn nx-btn-ghost nx-btn-sm"
                      onClick={() => { setError(null); setDisableOpen(true); }}
                    >
                      {t("Turn off two-factor authentication")}
                    </button>
                  </div>
                  {error && (
                    <div className="nx-alert nx-alert-danger mt-2 flex items-center gap-2">
                      <IconXCircle size={13} className="shrink-0" />
                      <span>{error}</span>
                    </div>
                  )}
                </div>
              )}
            </div>
          ) : (
            <div>
              <p className="nx-hint mb-2">
                {t("Once on, sign-in needs the 6-digit code from your authenticator app as well as the password, so the account stays protected if the password leaks. The server stores the authentication key encrypted and keeps only check values of recovery codes.")}
              </p>
              <button className="nx-btn nx-btn-primary nx-btn-sm" disabled={busy} onClick={() => void startSetup()}>
                {busy ? t("Generating…") : status.pending ? t("Continue binding") : t("Turn on two-factor authentication")}
              </button>
              {error && (
                <div className="nx-alert nx-alert-danger mt-2 flex items-start gap-2">
                  <IconXCircle size={13} className="mt-0.5 shrink-0" />
                  <span>{error}</span>
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </section>
  );
}
