// State of the account session and the sync DEK. The session itself is only the HttpOnly cookie (browser-managed); the
// CSRF token is memory-only and refetched via /auth/me after a page refresh. The DEK never goes to the server in the
// clear, but a copy stays in this tab's sessionStorage so that a refresh does not ask for the password again.
// An end-to-end encrypted account has no DEK here: this page never requests, creates or keeps one for it.

import { create } from "zustand";
import {
  authApi,
  AuthApiError,
  isEncryptedSession,
  isMfaChallenge,
  setCsrfToken,
  MFA_ENROLLMENT_REQUIRED_EVENT,
  SESSION_EXPIRED_EVENT,
  SESSION_IDENTITY_CHANGED_EVENT,
  type AccountSession,
  type AccountStatus,
  type AccountUser,
} from "../../ipc/authApi";
import {
  base64ToBytes,
  bytesToBase64,
  generateDEK,
  generateRecoveryKey,
  recoveryKeyHash,
  unwrapDEKWithPassword,
  wrapDEKWithPassword,
  wrapDEKWithRecovery,
  type DekEnvelopes,
} from "./crypto";
import { DESKTOP, WEB } from "../../ipc/env";
import { ACCOUNT_ENCRYPTED_EVENT, isEncryptedAccountRefusal, setWorkspaceClosed } from "../../ipc/encryptedAccount";
import { currentAuthSessionEpoch } from "../../ipc/authSessionEpoch";
import { createHttpPreferenceStore, registerAccountPreferenceStore } from "../../app/preferences";
import type { AppError } from "../../ipc/commands";
import {
  cleanupDeviceSessions,
  deviceSessionCleanupMessage,
  reportDeviceSessionCleanup,
  type DeviceSessionCleanupFailure,
} from "../fleet/deviceSessionCleanup";
import { t } from "../../i18n";
import { ownError, ownText } from "../../ui/errorText";

const ACCOUNTS_OFF_MESSAGE = /--auth=off|Shared workspace mode is active|当前为共享工作区模式/;

// syncPreferenceStore registers the account preference store (M140 /auth/preferences) after login/refresh, and unregisters on logout.
function syncPreferenceStore(loggedIn: boolean): void {
  if (loggedIn || DESKTOP) {
    registerAccountPreferenceStore(createHttpPreferenceStore());
  } else {
    registerAccountPreferenceStore(null);
  }
}

// "account" is a signed-in end-to-end encrypted account: the page offers account management only, never the workspace.
export type AuthGateKind = "loading" | "ready" | "account" | "setup" | "login" | "reset_required" | "mfa_enroll";

export interface RecoveryKeyIssue {
  formatted: string;
  canonical: string;
  /** Says what is saved and how to go on, when the page could not finish after the server saved the password. */
  note?: string;
}

export interface PendingMfa {
  ticket: string;
  username: string;
  password: string;
  deviceId?: string;
  /** The key a recovery reset issued: shown once the second factor has signed its account in. */
  recovery?: RecoveryKeyIssue;
}

interface AuthState {
  status: AccountStatus | null;
  user: AccountUser | null;
  /** The signed-in account is end-to-end encrypted, whatever the gate shows. */
  encrypted: boolean;
  dek: Uint8Array | null;
  gate: AuthGateKind;
  /** Recovery key issued by the latest init/register/password change; cleared by the UI after one display. */
  pendingRecoveryKey: RecoveryKeyIssue | null;
  /** Says that a recovery key was dropped because its account is no longer the signed-in one; shown until dismissed. */
  droppedKeyNotice: string | null;
  /** Intermediate state after the password passes, awaiting the TOTP second factor; the password stays in memory only and is cleared on completion or cancel. */
  pendingMfa: PendingMfa | null;
  /**
   * Under the mfa_required policy, an unenrolled session is locked by the server to enrollment only;
   * the login password is stashed here, used to decrypt the DEK after enrollment completes, and cleared on completion or logout.
   */
  mfaEnrollmentPassword: string | null;
  error: AppError | null;
  /** Device cleanup evidence retained across account transitions; login error resets do not clear it. */
  cleanupError: AppError | null;

  refresh: () => Promise<void>;
  login: (username: string, password: string, deviceId?: string) => Promise<void>;
  verifyMfa: (code: string) => Promise<void>;
  cancelMfa: () => void;
  finishMfaEnrollment: () => Promise<void>;
  logout: (options?: { all?: boolean }) => Promise<void>;
  initSuperadmin: (code: string, username: string, password: string) => Promise<void>;
  register: (username: string, password: string, displayName: string) => Promise<void>;
  completeResetRequired: (tempPassword: string, newPassword: string) => Promise<void>;
  /**
   * Returns the new recovery key, or null when there is none to show: an end-to-end encrypted account has none on the
   * server, and after a sign-out or a switch droppedKeyNotice says what is saved instead.
   */
  changePassword: (oldPassword: string, newPassword: string) => Promise<RecoveryKeyIssue | null>;
  recoveryReset: (username: string, recoveryKey: string, newPassword: string) => Promise<void>;
  unlockDEK: (password: string) => Promise<void>;
  /**
   * Proves the signed-in user knows the account password by opening the account's data key envelope locally; the
   * password never leaves the browser. A data key opened this way is adopted when none was unlocked yet.
   * An end-to-end encrypted account has no envelope: there only a new sign-in proves the password.
   */
  verifyPassword: (password: string) => Promise<void>;
  lockDEK: () => void;
  clearPendingRecoveryKey: () => void;
  clearDroppedKeyNotice: () => void;
  clearError: () => void;
  clearCleanupError: () => void;
}

function zeroize(data: Uint8Array | null): void {
  if (data) data.fill(0);
}

// The DEK persists with the browser tab session (sessionStorage): unlock auto-restores after a page refresh,
// and it is gone when the tab/browser closes, avoiding a password prompt on every refresh.
const DEK_SESSION_PREFIX = "nexterm.sessionDek.v1.";

function persistDek(userId: string, dek: Uint8Array): void {
  try {
    sessionStorage.setItem(DEK_SESSION_PREFIX + userId, bytesToBase64(dek));
  } catch {
    // Memory-only when sessionStorage is unavailable
  }
}

function restoreDek(userId: string): Uint8Array | null {
  try {
    const raw = sessionStorage.getItem(DEK_SESSION_PREFIX + userId);
    return raw ? base64ToBytes(raw) : null;
  } catch {
    return null;
  }
}

function clearPersistedDek(userId: string): void {
  try {
    sessionStorage.removeItem(DEK_SESSION_PREFIX + userId);
  } catch {
    // Ignore
  }
}

function clearAllPersistedDeks(): void {
  try {
    for (const key of Object.keys(sessionStorage)) if (key.startsWith(DEK_SESSION_PREFIX)) sessionStorage.removeItem(key);
  } catch {
    // Ignore
  }
}

function isNotFoundError(e: unknown): boolean {
  if (e && typeof e === "object" && "code" in e) {
    const code = (e as { code: string }).code;
    const status = (e as { status?: number }).status;
    return code === "not_found" || status === 404;
  }
  return false;
}

function isAccountChangedError(e: unknown): boolean {
  return e instanceof AuthApiError && e.code === "account_changed";
}

function toAppError(e: unknown): AppError {
  if (e && typeof e === "object" && "code" in e) return e as AppError;
  return { code: "internal", message: e instanceof Error ? e.message : String(e) };
}

function logoutFailure(cleanupFailures: DeviceSessionCleanupFailure[], revocationError: unknown): AppError | null {
  const cleanupMessage = cleanupFailures.length > 0 ? deviceSessionCleanupMessage(cleanupFailures) : "";
  if (revocationError) {
    return {
      code: "logout_failed",
      message: ownText(
        cleanupMessage
          ? t("Signed out locally, but the sign-out request to the server failed: {message}; {cleanupMessage}", { message: toAppError(revocationError).message, cleanupMessage })
          : t("Signed out locally, but the sign-out request to the server failed: {message}", { message: toAppError(revocationError).message }),
      ),
    };
  }
  if (cleanupMessage) {
    return {
      code: "cleanup_failed",
      message: ownText(t("Signed out. {cleanupMessage}. The server received the sign-out request and will finish cleanup for the original session.", { cleanupMessage })),
    };
  }
  return null;
}

/** Build the full five-part envelope set from a password and (optional) given DEK; generates a fresh DEK when omitted. */
async function buildEnvelopes(
  password: string,
  dek: Uint8Array,
): Promise<{ fields: DekEnvelopes; recovery: RecoveryKeyIssue }> {
  const canonical = generateRecoveryKey();
  const { envelope, salt, params } = await wrapDEKWithPassword(password, dek);
  const recoveryEnvelope = await wrapDEKWithRecovery(canonical, dek);
  const hash = await recoveryKeyHash(canonical);
  return {
    fields: {
      dekEnvelope: envelope,
      kdfSalt: salt,
      kdfParams: params,
      recoveryEnvelope,
      recoveryHash: hash,
    },
    recovery: { canonical, formatted: formatGroups(canonical) },
  };
}

function formatGroups(canonical: string): string {
  return canonical.replace(/(.{4})/g, "$1-").replace(/-$/, "");
}

async function fetchAndUnwrapDEK(get: AuthGet, password: string): Promise<Uint8Array> {
  const epoch = currentAuthSessionEpoch();
  const view = await authApi.dekGet();
  ensureSameSession(get, epoch, null);
  const dek = await unwrapDEKWithPassword(
    password,
    base64ToBytes(view.dek_envelope),
    base64ToBytes(view.kdf_salt),
    view.kdf_params,
  );
  ensureSameSession(get, epoch, dek);
  return dek;
}

// ensureSameSession drops the key and refuses to go on when the session changed during a wait. Deriving a key takes
// long enough for another tab to switch the account or for the session to end, and the key belongs to the old one.
function ensureSameSession(get: AuthGet, epoch: number, dek: Uint8Array | null): void {
  if (currentAuthSessionEpoch() === epoch) return;
  // A new session of the same account keeps using the key it already has.
  if (dek !== get().dek) zeroize(dek);
  throw sessionChangedError(get);
}

function sessionChangedError(get: AuthGet): AuthApiError {
  const message = get().user ? t("Your sign-in changed in another tab before this was finished. Try again.") : t("The session ended before this was finished. Sign in again.");
  return new AuthApiError("account_changed", ownText(message), 0);
}

// confirmSaved waits for a request that saves key envelopes and returns only when the server said that it saved them,
// also when the sign-in changed meanwhile. Everything else is an error that says what is known.
async function confirmSaved(get: AuthGet, epoch: number, post: Promise<{ ok: boolean }>, unknownText: string): Promise<void> {
  let answer: { ok?: boolean } | null;
  try {
    answer = await post;
  } catch (e) {
    if (outcomeUnknown(e)) throw new AuthApiError("disconnected", ownText(unknownText), 0);
    if (currentAuthSessionEpoch() !== epoch) throw sessionChangedError(get);
    throw e;
  }
  if (answer?.ok !== true) throw new AuthApiError("disconnected", ownText(unknownText), 0);
}

// outcomeUnknown is true without an answer, with one from a proxy in between, and for an internal error of the server,
// which also covers a commit whose result was lost. The server names every refusal with a code of its own.
function outcomeUnknown(e: unknown): boolean {
  if (e instanceof TypeError) return true;
  return e instanceof AuthApiError && (e.status < 400 || e.status >= 502 || (e.status === 500 && e.code === "internal"));
}

function savePassword(get: AuthGet, epoch: number, input: Parameters<typeof authApi.changePassword>[0]): Promise<void> {
  return confirmSaved(get, epoch, authApi.changePassword(input), input.dekEnvelope
    ? t("The server gave no clear answer, so it is not known whether the password was changed. Sign in with the new password, or with the old one if that fails. If the new password works, change the password again to get a valid recovery key.")
    : t("The server gave no clear answer, so it is not known whether the password was changed. Sign in with the new password, or with the old one if that fails."));
}

// passwordSavedError is for an end-to-end encrypted account, which has no recovery key.
function passwordSavedError(username: string): AuthApiError {
  return new AuthApiError("account_changed", ownText(t("The new password of {username} is saved, but the sign-in changed in the meantime. Sign in to that account with the new password.", { username })), 0);
}

function passwordSavedNote(): string {
  return t("The new password is saved, but the page could not load the account afterwards. If you are asked for the temporary password again, enter the new password there.");
}

// A recovery key and the username are all it takes to reset an account, so a key is shown only while its own account
// is signed in. Whoever is at the page otherwise gets this text.
function keyDropped(username: string): Partial<AuthState> {
  return {
    pendingRecoveryKey: null,
    droppedKeyNotice: t("The password last set for {username} is valid, but the sign-in changed, so the new recovery key is no longer shown. If you did not store it, sign in to that account and change the password to get a new one.", { username }),
  };
}

// dropPendingKey is for a session that ends or passes to another account while a key is on screen or waits for the
// second factor.
function dropPendingKey(state: AuthState): Partial<AuthState> {
  if (state.pendingMfa?.recovery) return keyDropped(state.pendingMfa.username);
  return state.pendingRecoveryKey && state.user ? keyDropped(state.user.username) : { pendingRecoveryKey: null };
}

type AuthSet = (partial: Partial<AuthState>) => void;
type AuthGet = () => AuthState;

// sessionGate is the gate a live session leads to.
function sessionGate(session: AccountSession): AuthGateKind {
  if (session.user.state === "reset_required") return "reset_required";
  if (!session.user.mfa_enabled && session.mfa_required) return "mfa_enroll";
  return isEncryptedSession(session) ? "account" : "ready";
}

// enterEncryptedAccount takes over the session of an end-to-end encrypted account and drops every key an earlier
// ordinary session left in this tab. It returns false for an ordinary account and leaves the state alone.
function enterEncryptedAccount(set: AuthSet, get: AuthGet, session: AccountSession): boolean {
  if (!isEncryptedSession(session)) return false;
  setWorkspaceClosed(true);
  clearAllPersistedDeks();
  zeroize(get().dek);
  set({
    user: session.user,
    encrypted: true,
    dek: null,
    gate: sessionGate(session),
    pendingRecoveryKey: null,
    mfaEnrollmentPassword: null,
  });
  syncPreferenceStore(false);
  return true;
}

// adoptDek keeps an unlocked data key, unless the session changed since epoch or the account became encrypted while
// it was being unlocked.
function adoptDek(set: AuthSet, get: AuthGet, epoch: number, userId: string | undefined, dek: Uint8Array, more: Partial<AuthState> = {}): void {
  ensureSameSession(get, epoch, dek);
  if (get().encrypted) {
    zeroize(dek);
    throw encryptedAccountError();
  }
  set({ dek, ...more });
  if (userId) persistDek(userId, dek);
}

function encryptedAccountError(): Error {
  return ownError(t("This account is end-to-end encrypted, so the browser has no key for it. Sign in again."));
}

// finishPasswordLogin is the shared wrap-up after password authentication: record the CSRF token, fetch/init the DEK envelope, and enter the app.
// An unenrolled session under the mfa_required policy enters the forced enrollment gate (the server has already locked the session to enrollment only).
async function finishPasswordLogin(set: AuthSet, get: AuthGet, session: AccountSession, password: string): Promise<void> {
  setCsrfToken(session.csrf_token, session.session_tag);
  if (enterEncryptedAccount(set, get, session)) return;
  setWorkspaceClosed(false);
  set({ user: session.user, encrypted: false });
  if (session.user.state === "reset_required") {
    set({ gate: "reset_required" });
    return;
  }
  if (!session.user.mfa_enabled && session.mfa_required) {
    set({ gate: "mfa_enroll", mfaEnrollmentPassword: password });
    return;
  }
  // Users created by an admin may not have a DEK envelope yet: generate one locally with the login password and upload it (insert-only).
  const epoch = currentAuthSessionEpoch();
  let dek: Uint8Array;
  let recovery: RecoveryKeyIssue | null = null;
  try {
    dek = await fetchAndUnwrapDEK(get, password);
  } catch (e) {
    if (!isNotFoundError(e)) throw e;
    dek = generateDEK();
    try {
      const built = await buildEnvelopes(password, dek);
      ensureSameSession(get, epoch, dek);
      await confirmSaved(get, epoch, authApi.dekUpload(built.fields),
        t("The server gave no clear answer, so it is not known whether the first key of this account was saved. Sign in again. If no recovery key appears then, change the password once to get one."));
      recovery = built.recovery;
      if (currentAuthSessionEpoch() !== epoch) {
        set(get().user?.id === session.user.id ? { pendingRecoveryKey: recovery } : keyDropped(session.user.username));
        throw sessionChangedError(get);
      }
    } catch (failure) {
      zeroize(dek);
      throw failure;
    }
  }
  adoptDek(set, get, epoch, session.user.id, dek, { gate: "ready", ...(recovery ? { pendingRecoveryKey: recovery } : {}) });
  syncPreferenceStore(true);
}

export const useAuth = create<AuthState>((set, get) => ({
  status: null,
  user: null,
  encrypted: false,
  dek: null,
  gate: "loading",
  pendingRecoveryKey: null,
  droppedKeyNotice: null,
  pendingMfa: null,
  mfaEnrollmentPassword: null,
  error: null,
  cleanupError: null,

  refresh: async () => {
    if (!WEB) {
      set({ gate: "ready", status: null, user: null });
      return;
    }
    try {
      const status = await authApi.status();
      set({ status });
      if (status.auth === "off") {
        set({ gate: "ready", user: null });
        syncPreferenceStore(false);
        return;
      }
      if (!status.initialized) {
        // With auth=on, superadmin init must complete first; loopback passwordless deployments allow continuing anonymously,
        // and users who want an account have an explicit init entry in the settings account card.
        set({ user: null, gate: status.auth === "on" ? "setup" : "ready" });
        syncPreferenceStore(false);
        return;
      }
      try {
        const sessionEpoch = currentAuthSessionEpoch();
        const session = await authApi.me();
        if (currentAuthSessionEpoch() !== sessionEpoch) return;
        if (enterEncryptedAccount(set, get, session)) return;
        set({ user: session.user });
        if (session.user.state === "reset_required") {
          set({ gate: "reset_required" });
        } else if (!session.user.mfa_enabled && session.mfa_required) {
          set({ gate: "mfa_enroll" });
        } else {
          const savedDek = restoreDek(session.user.id);
          set({ gate: "ready", ...(savedDek ? { dek: savedDek } : {}) });
        }
        syncPreferenceStore(true);
      } catch (e) {
        if (isAccountChangedError(e)) return;
        // Platform-hosted mode: the fronting gateway has already authenticated via the platform; exchange the "platform owner" session here.
        // Users see neither login nor the init code - opening the app means being the owner.
        if (status.auth === "platform") {
          try {
            const sessionEpoch = currentAuthSessionEpoch();
            const session = await authApi.platformSession();
            if (currentAuthSessionEpoch() !== sessionEpoch) return;
            if (enterEncryptedAccount(set, get, session)) return;
            set({
              user: session.user,
              gate: session.user.state === "reset_required" ? "reset_required" : "ready",
            });
            syncPreferenceStore(true);
            return;
          } catch (e) {
            if (isAccountChangedError(e)) return;
            // Gateway header missing etc. (e.g. direct port access instead of the platform entry): fall back to anonymous availability; the account card explains why.
          }
        }
        // Loopback deployments allow continuing anonymously; auth=on requires login
        set({ user: null, gate: status.auth === "on" ? "login" : "ready" });
        syncPreferenceStore(false);
      }
    } catch (e) {
      if (isAccountChangedError(e)) return;
      // With auth=off, /auth/status is also 403'd by accountGuard with the accounts_off code; normalize to the
      // auth=off state so the UI shows "account features disabled" instead of a dead login entry. Older servers
      // sent forbidden with this message, in English or Chinese.
      if (e instanceof AuthApiError && e.status === 403 && (e.code === "accounts_off" || ACCOUNTS_OFF_MESSAGE.test(e.message))) {
        set({ status: { initialized: false, registration_open: false, auth: "off" }, user: null, gate: "ready", error: null });
        syncPreferenceStore(false);
        return;
      }
      set({ gate: "ready", error: toAppError(e) });
    }
  },

  login: async (username, password, deviceId) => {
    if (get().user) await get().logout();
    // A second factor still waiting belongs to an earlier sign-in, and so does its key.
    set({ ...dropPendingKey(get()), pendingMfa: null, error: null });
    try {
      const result = await authApi.login(username, password, deviceId);
      if (isMfaChallenge(result)) {
        set({
          pendingMfa: { ticket: result.ticket, username, password, ...(deviceId ? { deviceId } : {}) },
          error: get().cleanupError,
        });
        return;
      }
      await finishPasswordLogin(set, get, result, password);
      set({ error: get().cleanupError });
    } catch (e) {
      set({ error: toAppError(e) });
      throw e;
    }
  },

  // verifyMfa completes the second step with a dynamic code or recovery code; the success path mirrors password login (decrypt DEK, enter the gate).
  verifyMfa: async (code) => {
    const pending = get().pendingMfa;
    if (!pending) return;
    set({ error: null });
    try {
      const session = await authApi.totpLogin(pending.ticket, code);
      await finishPasswordLogin(set, get, session, pending.password);
      set({ pendingMfa: null, error: get().cleanupError, ...(pending.recovery && !get().encrypted ? { pendingRecoveryKey: pending.recovery } : {}) });
    } catch (e) {
      set({ error: toAppError(e) });
      throw e;
    }
  },

  cancelMfa: () => set({ ...dropPendingKey(get()), pendingMfa: null, error: null }),

  // finishMfaEnrollment enters the app after forced enrollment completes: refresh the session (now bound), and decrypt the DEK when a stashed password exists.
  finishMfaEnrollment: async () => {
    set({ error: null });
    try {
      const session = await authApi.me();
      const password = get().mfaEnrollmentPassword;
      if (password) {
        await finishPasswordLogin(set, get, session, password);
      } else if (!enterEncryptedAccount(set, get, session)) {
        setCsrfToken(session.csrf_token, session.session_tag);
        set({ user: session.user, gate: "ready" });
        syncPreferenceStore(true);
      }
      set({ mfaEnrollmentPassword: null, error: get().cleanupError });
    } catch (e) {
      set({ error: toAppError(e) });
      throw e;
    }
  },

  logout: async (options) => {
    const logoutEpoch = currentAuthSessionEpoch();
    const logoutUserId = get().user?.id;
    const logoutDek = get().dek;
    const cleanupFailures = WEB && !get().encrypted ? await cleanupDeviceSessions() : [];
    if (currentAuthSessionEpoch() !== logoutEpoch) return;
    let revocationError: unknown = null;
    try {
      if (options?.all) await authApi.logoutAll();
      else await authApi.logout();
    } catch (e) {
      revocationError = e;
    }
    if (currentAuthSessionEpoch() !== logoutEpoch) return;
    if (logoutUserId) clearPersistedDek(logoutUserId);
    zeroize(logoutDek);
    setCsrfToken(null);
    setWorkspaceClosed(false);
    const error = logoutFailure(cleanupFailures, revocationError);
    set({
      user: null,
      encrypted: false,
      dek: null,
      gate: get().status?.auth === "on" ? "login" : "ready",
      ...dropPendingKey(get()),
      pendingMfa: null,
      mfaEnrollmentPassword: null,
      error,
      cleanupError: cleanupFailures.length > 0 ? error : null,
    });
    reportDeviceSessionCleanup(cleanupFailures);
    syncPreferenceStore(false);
  },

  initSuperadmin: async (code, username, password) => {
    set({ error: null });
    const dek = generateDEK();
    try {
      const { fields, recovery } = await buildEnvelopes(password, dek);
      const session = await authApi.init({ code, username, password, ...fields });
      const status = get().status;
      set({
        user: session.user,
        dek,
        pendingRecoveryKey: recovery,
        ...(status ? { status: { ...status, initialized: true } } : {}),
      });
      if (!session.user.mfa_enabled && session.mfa_required) {
        set({ gate: "mfa_enroll", mfaEnrollmentPassword: password });
      } else {
        set({ gate: "ready" });
      }
      syncPreferenceStore(true);
    } catch (e) {
      zeroize(dek);
      set({ error: toAppError(e) });
      throw e;
    }
  },

  register: async (username, password, displayName) => {
    set({ error: null });
    const dek = generateDEK();
    try {
      const { fields, recovery } = await buildEnvelopes(password, dek);
      const session = await authApi.register({ username, password, displayName, ...fields });
      set({ user: session.user, dek, pendingRecoveryKey: recovery });
      if (!session.user.mfa_enabled && session.mfa_required) {
        set({ gate: "mfa_enroll", mfaEnrollmentPassword: password });
      } else {
        set({ gate: "ready" });
      }
      syncPreferenceStore(true);
    } catch (e) {
      zeroize(dek);
      set({ error: toAppError(e) });
      throw e;
    }
  },

  // reset_required (admin reset): the envelope was deleted by the server; issue a brand-new DEK with the new password.
  // changePassword validates the temporary password and upserts the envelope in one transaction; do not dekUpload first (insert-only), or a retry deadlocks on 409 because the envelope already exists.
  // An end-to-end encrypted account keeps its data and has no envelope here: only the password changes.
  completeResetRequired: async (tempPassword, newPassword) => {
    set({ error: null });
    const username = get().user?.username ?? "";
    const userId = get().user?.id;
    const epoch = currentAuthSessionEpoch();
    if (get().encrypted) {
      try {
        await savePassword(get, epoch, { oldPassword: tempPassword, newPassword });
        if (get().user?.id !== userId) throw passwordSavedError(username);
        try {
          const session = await authApi.me();
          if (!enterEncryptedAccount(set, get, session)) applySession(session);
        } catch {
          throw get().user?.id === userId ? ownError(passwordSavedNote()) : passwordSavedError(username);
        }
      } catch (e) {
        set({ error: toAppError(e) });
        throw e;
      }
      return;
    }
    const dek = generateDEK();
    let saved: RecoveryKeyIssue | null = null;
    try {
      const { fields, recovery } = await buildEnvelopes(newPassword, dek);
      ensureSameSession(get, epoch, dek);
      await savePassword(get, epoch, { oldPassword: tempPassword, newPassword, ...fields });
      saved = recovery;
      if (get().user?.id !== userId) throw sessionChangedError(get);
      const session = await authApi.me();
      // The answer may name another account; its page has already taken over, and this key is not its key.
      if (session.user.id !== userId) throw sessionChangedError(get);
      if (enterEncryptedAccount(set, get, session)) {
        zeroize(dek);
        return;
      }
      saved = null;
      set({ user: session.user, dek, pendingRecoveryKey: recovery });
      if (!session.user.mfa_enabled && session.mfa_required) {
        set({ gate: "mfa_enroll", mfaEnrollmentPassword: newPassword });
      } else {
        set({ gate: "ready" });
      }
      syncPreferenceStore(true);
    } catch (e) {
      zeroize(dek);
      if (saved && get().user?.id === userId) {
        // The temporary password is used up, and the form that asks for it stays behind the key.
        const failure = ownError(passwordSavedNote());
        set({ error: toAppError(failure), pendingRecoveryKey: { ...saved, note: failure.message } });
        throw failure;
      }
      set(saved ? keyDropped(username) : { error: toAppError(e) });
      throw e;
    }
  },

  // Proactive password change: decrypt the DEK with the old password, re-wrap it with the new password and a new recovery key; ciphertext untouched.
  changePassword: async (oldPassword, newPassword) => {
    set({ error: null });
    const epoch = currentAuthSessionEpoch();
    const userId = get().user?.id;
    const username = get().user?.username ?? "";
    let dek: Uint8Array | null = null;
    try {
      if (get().encrypted) {
        await savePassword(get, epoch, { oldPassword, newPassword });
        if (get().user?.id !== userId) throw passwordSavedError(username);
        return null;
      }
      // A copy, because the key in use is wiped when it is locked or the session ends.
      dek = get().dek?.slice() ?? (await fetchAndUnwrapDEK(get, oldPassword));
      const { fields, recovery } = await buildEnvelopes(newPassword, dek);
      ensureSameSession(get, epoch, dek);
      await savePassword(get, epoch, { oldPassword, newPassword, ...fields });
      if (get().user?.id !== userId) {
        set(keyDropped(username));
        return null;
      }
      set({ pendingRecoveryKey: recovery });
      if (!get().dek && currentAuthSessionEpoch() === epoch) {
        adoptDek(set, get, epoch, get().user?.id, dek);
        dek = null;
      }
      return recovery;
    } catch (e) {
      set({ error: toAppError(e) });
      throw e;
    } finally {
      zeroize(dek);
    }
  },

  // Recovery key reset (public route): for logged-out users who forgot the password. The client issues a brand-new DEK,
  // the server verifies the recovery key hash, writes the new envelope and revokes all sessions; old ciphertext is unrecoverable with the old DEK,
  // so the UI must clearly state that cloud content needs to re-sync from a device that still holds the data.
  recoveryReset: async (username, recoveryKey, newPassword) => {
    set({ error: null });
    const dek = generateDEK();
    let saved = false;
    try {
      const { fields, recovery } = await buildEnvelopes(newPassword, dek);
      const answer = await authApi.recoveryReset({ username, recoveryKey, newPassword, ...fields });
      saved = answer?.ok === true;
      await get().login(username, newPassword);
      const { pendingMfa } = get();
      if (pendingMfa) set({ pendingMfa: { ...pendingMfa, recovery } });
      else if (!get().encrypted) set({ pendingRecoveryKey: recovery });
    } catch (cause) {
      // The server's text asks for a newer app, which is not what helps here.
      const e = isEncryptedAccountRefusal(cause as AppError)
        ? ownError(t("This account is end-to-end encrypted. Set a new password in the NexTerm app with the account key."))
        : cause;
      set({ error: toAppError(e), ...(saved ? keyDropped(username) : {}) });
      throw e;
    } finally {
      zeroize(dek);
    }
  },

  unlockDEK: async (password) => {
    set({ error: null });
    try {
      if (get().encrypted) throw encryptedAccountError();
      const epoch = currentAuthSessionEpoch();
      const dek = await fetchAndUnwrapDEK(get, password);
      adoptDek(set, get, epoch, get().user?.id, dek);
    } catch (e) {
      set({ error: toAppError(e) });
      throw e;
    }
  },

  verifyPassword: async (password) => {
    if (get().encrypted) throw encryptedAccountError();
    const epoch = currentAuthSessionEpoch();
    const dek = await fetchAndUnwrapDEK(get, password);
    if (get().dek !== null) {
      zeroize(dek);
      return;
    }
    adoptDek(set, get, epoch, get().user?.id, dek);
  },

  lockDEK: () => {
    zeroize(get().dek);
    set({ dek: null });
  },

  clearPendingRecoveryKey: () => set({ pendingRecoveryKey: null }),
  clearDroppedKeyNotice: () => set({ droppedKeyNotice: null }),
  clearError: () => set({ error: null }),
  clearCleanupError: () => {
    const cleanupError = get().cleanupError;
    set({ cleanupError: null, ...(get().error === cleanupError ? { error: null } : {}) });
  },
}));

// applySession switches this tab to the account a session answer names: another user, or the same one whose encryption
// was turned on or off meanwhile. An encrypted account is taken over even when no user was known.
function applySession(session: AccountSession): void {
  const state = useAuth.getState();
  const encrypted = isEncryptedSession(session);
  const sameUser = state.user?.id === session.user.id;
  if (sameUser && state.encrypted === encrypted) return;
  if (state.user && !sameUser) clearPersistedDek(state.user.id);
  if (state.user ? !sameUser : encrypted) useAuth.setState(dropPendingKey(state));
  if (encrypted) {
    enterEncryptedAccount(useAuth.setState, useAuth.getState, session);
    useAuth.setState({ pendingMfa: null, error: state.cleanupError });
    return;
  }
  if (!state.user) return;
  zeroize(state.dek);
  setWorkspaceClosed(false);
  useAuth.setState({
    user: session.user,
    encrypted: false,
    dek: restoreDek(session.user.id),
    gate: sessionGate(session),
    pendingRecoveryKey: null,
    pendingMfa: null,
    mfaEnrollmentPassword: null,
    error: state.cleanupError,
  });
  syncPreferenceStore(true);
}

let modeCheck: Promise<void> | null = null;

/** Asks the server who is signed in and how, and follows a change. A failed request changes nothing by itself. */
export function recheckAccount(): Promise<void> {
  modeCheck ??= authApi.me().then(applySession, () => undefined).finally(() => {
    modeCheck = null;
  });
  return modeCheck;
}

// On session expiry (401), notify the gate to re-login; mounted and listened to by AuthGate in appMain.tsx.
if (typeof window !== "undefined") {
  window.addEventListener(SESSION_IDENTITY_CHANGED_EVENT, (event) => {
    const session = (event as CustomEvent<AccountSession>).detail;
    if (session?.user) applySession(session);
  });
  // The server refused something because the account is encrypted, and this tab did not know.
  window.addEventListener(ACCOUNT_ENCRYPTED_EVENT, () => {
    const state = useAuth.getState();
    if (!state.encrypted && (state.user || state.gate === "ready")) void recheckAccount();
  });
  window.addEventListener(SESSION_EXPIRED_EVENT, () => {
    const state = useAuth.getState();
    if (state.user) {
      clearPersistedDek(state.user.id);
      zeroize(state.dek);
      setCsrfToken(null);
      setWorkspaceClosed(false);
      const platform = state.status?.auth === "platform";
      // "loading" keeps the workspace closed until the account behind the gateway is known again.
      const gate = state.status?.auth === "on" ? "login" : platform && state.encrypted ? "loading" : "ready";
      useAuth.setState({ ...dropPendingKey(state), user: null, encrypted: false, dek: null, gate, pendingMfa: null, mfaEnrollmentPassword: null });
      syncPreferenceStore(false);
      // There is no sign-in form behind the platform's gateway, so a revoked session is replaced by a new one. It also
      // tells whether the account was revoked because its encryption was turned on or off.
      if (platform) void state.refresh();
    }
  });
  // The server rejects with mfa_enrollment_required (e.g. policy enabled mid-session): a logged-in unenrolled session switches to the forced enrollment gate.
  window.addEventListener(MFA_ENROLLMENT_REQUIRED_EVENT, () => {
    const state = useAuth.getState();
    if (state.user && !state.user.mfa_enabled) {
      useAuth.setState({ gate: "mfa_enroll" });
    }
  });
}
