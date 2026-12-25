// Browser-side HTTP client for /auth/* and /admin/*: HttpOnly cookie session + per-session CSRF header.
// WEB transport only; the desktop has no account system (local-first).
// Errors are always normalized to the AppError shape ({ code, message }), aligned with toAppError in /rpc.

import { currentDeviceSignals, isMobileDevice } from "../app/device";
import { WEB } from "./env";
import { httpUrl } from "./env";
import type { AppError } from "./commands";
import { advanceAuthSessionEpoch, currentAuthSessionEpoch } from "./authSessionEpoch";
import { noteAccountRefusal } from "./encryptedAccount";
import { t } from "../i18n";
import { ownText } from "../ui/errorText";

export type AccountRole = "superadmin" | "user";
export type AccountState = "active" | "disabled" | "reset_required";

export interface AccountUser {
  id: string;
  username: string;
  display_name: string;
  role: AccountRole;
  state: AccountState;
  must_change_password: boolean;
  mfa_enabled: boolean;
  created_at: number;
  updated_at: number;
  last_login_at: number;
  /** account.E2EEMode ("ordinary", "enabling", "active", "disabling"), in the list of the administrator. Older servers leave it out. */
  e2ee_mode?: string;
  // deleting marks an account whose deletion has not finished on the server; its state stays "disabled".
  deleting?: boolean;
}

export interface AccountStatus {
  initialized: boolean;
  registration_open: boolean;
  auth: string;
}

export interface AccountSession {
  user: AccountUser;
  csrf_token: string;
  /** Stable tag of the login session. */
  session_tag: string;
  /** mfa_required policy: when enabled and user.mfa_enabled is false, the session is locked to completing TOTP enrollment only. */
  mfa_required: boolean;
  /** Present only for an end-to-end encrypted account; read it through isEncryptedSession. */
  e2ee_mode?: string;
}

/** Any mode counts, also one this version does not know: only an absent field means an ordinary account. */
export function isEncryptedSession(session: AccountSession): boolean {
  return Boolean(session.e2ee_mode);
}

// MfaChallenge is the intermediate state an account with TOTP bound gets after the password passes: exchange the ticket for a session.
export interface MfaChallenge {
  mfa_required: true;
  ticket: string;
  expires_at: number;
}

export function isMfaChallenge(payload: AccountSession | MfaChallenge): payload is MfaChallenge {
  return typeof (payload as MfaChallenge).ticket === "string";
}

export interface TotpStatus {
  enabled: boolean;
  pending: boolean;
  mfa_required: boolean;
  recovery_codes_left: number;
}

export interface TotpSetup {
  secret: string;
  otpauth_uri: string;
}

export interface DekEnvelopesView {
  dek_envelope: string;
  kdf_salt: string;
  kdf_params: string;
  recovery_envelope: string;
  recovery_hash: string;
}

export interface AccountDevice {
  id: string;
  name: string;
  kind: string;
  created_at: number;
  last_seen_at: number;
  revoked_at: number;
}

export interface AccountLoginSession {
  id: string;
  name: string;
  origin: string;
  device_id?: string;
  device_name?: string;
  created_at: number;
  last_seen_at: number;
  expires_at: number;
  current: boolean;
}

export interface AdminSettings {
  registration_open: boolean;
  mfa_required: boolean;
  // mcp_available is false where the server offers no MCP endpoint; mcp_enabled is the administrator's switch.
  mcp_available?: boolean;
  mcp_enabled?: boolean;
  // e2ee_allowed lets accounts turn on end-to-end encryption; the ones that have it are not touched. Older servers leave it out.
  e2ee_allowed?: boolean;
  // forward_private_targets lets remote forwards connect from the server to private network addresses.
  forward_private_targets?: boolean;
  // forward_denied_targets lists addresses and CIDRs no connection from the server may reach, remote forwards and the
  // connections the server opens for accounts alike, such as the server's NAT address.
  forward_denied_targets?: string[];
  // egress_server_host lets the connections the server opens for accounts reach its loopback and own addresses.
  egress_server_host?: boolean;
  // egress_private_targets lets those connections reach private network addresses; absent means allowed.
  egress_private_targets?: boolean;
  // egress_unresolved_via_proxy lets a name the server cannot resolve go to the operator's proxy; absent means refused.
  egress_unresolved_via_proxy?: boolean;
  // egress_pin_proxy_targets sends HTTPS requests through the operator's proxy to the checked address; absent means off.
  egress_pin_proxy_targets?: boolean;
}

// AdminMcpToken is an account's MCP token as a super administrator sees it: never its secret.
export interface AdminMcpToken {
  id: string;
  ownerId: string;
  ownerUsername: string;
  name: string;
  scope: string;
  createdAt: number;
  rotatedAt?: number;
  expiresAt?: number;
  lastUsedAt?: number;
}

export interface SyncIdEntry {
  id: string;
  seq: number;
  blob_hash: string;
}

export interface SyncIdsResponse {
  protocol: number;
  entries: SyncIdEntry[];
  head: string;
  max_seq: number;
  unchanged?: boolean;
}

export interface SyncWireObject {
  id: string;
  seq?: number;
  blob: string;
}

export interface SyncPullResponse {
  protocol: number;
  objects: SyncWireObject[];
  head: string;
  max_seq: number;
  next_seq: number;
  cursor_done: boolean;
}

export interface SyncPushResponse {
  protocol: number;
  head: string;
  max_seq: number;
  applied: number;
  skipped: number;
}

export interface SyncDeleteResponse {
  protocol: number;
  head: string;
  max_seq: number;
  deleted: boolean;
}

export const SYNC_PROTOCOL_VERSION = 4;
export const SESSION_EXPIRED_EVENT = "nexterm:session-expired";
export const SESSION_IDENTITY_CHANGED_EVENT = "nexterm:auth-session-changed";
// Broadcast when the server rejects an unenrolled session under the mfa_required policy; the gate switches to the forced enrollment page (covers the policy being enabled mid-session).
export const MFA_ENROLLMENT_REQUIRED_EVENT = "nexterm:mfa-enrollment-required";

let csrfToken: string | null = null;
let csrfSessionKey: string | null = null;
let hasHeldCsrfToken = false;
let sessionResponseSequence = 0;

export function setCsrfToken(token: null): void;
export function setCsrfToken(token: string, sessionTag: string): void;
export function setCsrfToken(token: string | null, sessionTag?: string): void {
  // A changed login session advances the epoch even when its user ID is the same. The
  // session tag identifies it. A new token under the same tag is a refreshed token for
  // the same session (the server's CSRF key changed), so requests started before it
  // stay valid.
  const sessionKey = token === null ? null : `tag:${sessionTag}`;
  if (csrfSessionKey !== sessionKey && (csrfSessionKey !== null || hasHeldCsrfToken)) advanceAuthSessionEpoch();
  csrfToken = token;
  csrfSessionKey = sessionKey;
  if (token !== null) hasHeldCsrfToken = true;
}

export function getCsrfToken(): string | null {
  return csrfToken;
}

export class AuthApiError extends Error {
  constructor(
    readonly code: string,
    message: string,
    readonly status: number,
  ) {
    super(message);
    this.name = "AuthApiError";
  }
}

export function toAuthError(e: unknown): AppError {
  if (e instanceof AuthApiError) return { code: e.code, message: e.message };
  if (e && typeof e === "object" && "code" in e) return e as AppError;
  return { code: "internal", message: e instanceof Error ? e.message : String(e) };
}

function browserClientKind(): "browser" | "mobile" {
  return typeof navigator !== "undefined" && isMobileDevice(currentDeviceSignals()) ? "mobile" : "browser";
}

function ensureSessionEpoch(startedEpoch: number): void {
  if (currentAuthSessionEpoch() !== startedEpoch) {
    throw new AuthApiError("account_changed", ownText(t("The account was switched and the old request was canceled")), 0);
  }
}

export async function request<T>(method: string, path: string, body?: unknown, options: { csrf?: boolean; client?: boolean; signIn?: boolean; keepAnswer?: boolean } = {}): Promise<T> {
  const startedEpoch = currentAuthSessionEpoch();
  // keepAnswer is for a request whose caller must learn what the server saved, also after the session changed.
  const ensureAuthEpoch = (epoch: number) => {
    if (!options.keepAnswer) ensureSessionEpoch(epoch);
  };
  const headers: Record<string, string> = { accept: "application/json" };
  if (body !== undefined) headers["content-type"] = "application/json";
  if (options.csrf && csrfToken) headers["X-NexTerm-CSRF"] = csrfToken;
  if (options.client || options.signIn) headers["X-NexTerm-Client"] = browserClientKind();
  // Says that this page knows end-to-end encrypted accounts; without it the server refuses to sign one in.
  if (options.signIn) headers["X-NexTerm-E2EE"] = "1";
  let response: Response;
  try {
    response = await fetch(httpUrl(path), {
      method,
      headers,
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
  } catch (e) {
    ensureAuthEpoch(startedEpoch);
    throw new AuthApiError("disconnected", ownText(t("Cannot connect to the server: {value}", { value: e instanceof Error ? e.message : String(e) })), 0);
  }
  ensureAuthEpoch(startedEpoch);
  const text = await response.text();
  ensureAuthEpoch(startedEpoch);
  let payload: unknown = null;
  if (text.length > 0) {
    try {
      payload = JSON.parse(text);
    } catch {
      throw new AuthApiError("internal", t("The service did not return a valid result. Try again later. If this keeps happening, check the service version or network proxy."), response.status);
    }
  }
  if (!response.ok) {
    const failure = payload as { error?: { code?: string; message?: string } } | null;
    const code = failure?.error?.code ?? "internal";
    const message = failure?.error?.message ?? ownText(t("The request did not succeed. Try again later."));
    // A late refusal is about the session it was sent with, not about the present one.
    if (currentAuthSessionEpoch() !== startedEpoch) throw new AuthApiError(code, message, response.status);
    if (response.status === 401) {
      window.dispatchEvent(new CustomEvent(SESSION_EXPIRED_EVENT));
    }
    if (code === "mfa_enrollment_required") {
      window.dispatchEvent(new CustomEvent(MFA_ENROLLMENT_REQUIRED_EVENT));
    }
    noteAccountRefusal({ code, message });
    throw new AuthApiError(code, message, response.status);
  }
  return payload as T;
}

function envelopesBody(fields: {
  dekEnvelope: Uint8Array;
  kdfSalt: Uint8Array;
  kdfParams: string;
  recoveryEnvelope: Uint8Array;
  recoveryHash: string;
}): Record<string, unknown> {
  return {
    dek_envelope: b64(fields.dekEnvelope),
    kdf_salt: b64(fields.kdfSalt),
    kdf_params: fields.kdfParams,
    recovery_envelope: b64(fields.recoveryEnvelope),
    recovery_hash: fields.recoveryHash,
  };
}

function b64(data: Uint8Array): string {
  let binary = "";
  for (const b of data) binary += String.fromCharCode(b);
  return btoa(binary);
}

function rememberSession(session: AccountSession, sequence: number, startedEpoch: number): AccountSession {
  ensureSessionEpoch(startedEpoch);
  if (sequence !== sessionResponseSequence) return session;
  setCsrfToken(session.csrf_token, session.session_tag);
  if (typeof window !== "undefined" && typeof window.dispatchEvent === "function") {
    window.dispatchEvent(new CustomEvent(SESSION_IDENTITY_CHANGED_EVENT, { detail: session }));
  }
  return session;
}

function rememberedSessionRequest(
  requestPromise: Promise<AccountSession>,
): Promise<AccountSession> {
  const startedEpoch = currentAuthSessionEpoch();
  const sequence = ++sessionResponseSequence;
  return requestPromise.then((session) => rememberSession(session, sequence, startedEpoch));
}

export const authApi = {
  status: () => request<AccountStatus>("GET", "/auth/status"),

  init: (input: { code: string; username: string; password: string } & Parameters<typeof envelopesBody>[0]) =>
    rememberedSessionRequest(request<AccountSession>("POST", "/auth/init", { code: input.code, username: input.username, password: input.password, ...envelopesBody(input) }, { client: true })),

  login: (username: string, password: string, deviceId?: string) =>
    request<AccountSession | MfaChallenge>("POST", "/auth/login", {
      username,
      password,
      ...(deviceId ? { device_id: deviceId } : {}),
    }, { signIn: true }),

  // totpLogin exchanges the login ticket + dynamic code (or a one-time recovery code) for a session; establishes a cookie session like login.
  totpLogin: (ticket: string, code: string) =>
    rememberedSessionRequest(request<AccountSession>("POST", "/auth/totp/login", { ticket, code }, { signIn: true })),

  totpStatus: () => request<TotpStatus>("GET", "/auth/totp"),

  // totpSetup enables or rebinds TOTP; users already bound must pass reverify (current dynamic code, recovery code, or login password).
  totpSetup: (reverify?: string) =>
    request<TotpSetup>("POST", "/auth/totp/setup", reverify ? { reverify } : {}, { csrf: true }),

  totpConfirm: (code: string) =>
    request<{ recovery_codes: string[] }>("POST", "/auth/totp/confirm", { code }, { csrf: true }),

  totpDisable: (code: string) =>
    request<{ ok: boolean }>("DELETE", "/auth/totp", { code }, { csrf: true }),

  register: (input: { username: string; password: string; displayName: string } & Parameters<typeof envelopesBody>[0]) =>
    rememberedSessionRequest(request<AccountSession>("POST", "/auth/register", {
      username: input.username,
      password: input.password,
      display_name: input.displayName,
      ...envelopesBody(input),
    })),

  me: () => rememberedSessionRequest(request<AccountSession>("GET", "/auth/me")),

  // Handshake under platform-hosted mode (--auth=platform). The front gateway has already authenticated; only the
  // "platform owner" session needs to be exchanged here. Without this, users would see the init/login screens, neither of which should appear behind the gateway.
  platformSession: () => rememberedSessionRequest(request<AccountSession>("POST", "/auth/platform-session", undefined, { signIn: true })),

  logout: () => request<{ ok: boolean }>("POST", "/auth/logout", {}, { csrf: true }),

  logoutAll: () => request<{ revoked: number }>("POST", "/auth/logout-all", {}, { csrf: true }),

  // An end-to-end encrypted account has no key envelopes on the server, which refuses them.
  changePassword: (input: { oldPassword: string; newPassword: string } & (Parameters<typeof envelopesBody>[0] | { dekEnvelope?: undefined })) =>
    request<{ ok: boolean }>("POST", "/auth/password", {
      old_password: input.oldPassword,
      new_password: input.newPassword,
      ...(input.dekEnvelope ? envelopesBody(input) : {}),
    }, { csrf: true, keepAnswer: true }),

  recoveryReset: (input: { username: string; recoveryKey: string; newPassword: string } & Parameters<typeof envelopesBody>[0]) =>
    request<{ ok: boolean }>("POST", "/auth/recovery/reset", {
      username: input.username,
      recovery_key: input.recoveryKey,
      new_password: input.newPassword,
      ...envelopesBody(input),
    }),

  dekGet: () => request<DekEnvelopesView>("GET", "/auth/dek"),

  dekUpload: (fields: Parameters<typeof envelopesBody>[0]) =>
    request<{ ok: boolean }>("POST", "/auth/dek", envelopesBody(fields), { csrf: true, keepAnswer: true }),

  devices: () => request<{ devices: AccountDevice[] }>("GET", "/auth/devices"),

  deviceRevoke: (id: string) => request<{ ok: boolean }>("DELETE", `/auth/devices/${encodeURIComponent(id)}`, undefined, { csrf: true }),

  sessions: () => request<{ sessions: AccountLoginSession[] }>("GET", "/auth/sessions"),

  sessionRevoke: (id: string) => request<{ ok: boolean }>("DELETE", `/auth/sessions/${encodeURIComponent(id)}`, undefined, { csrf: true }),
};

export const adminApi = {
  users: () => request<{ users: AccountUser[] }>("GET", "/admin/users"),

  createUser: (username: string, password: string, displayName: string) =>
    request<{ user: AccountUser }>("POST", "/admin/users", { username, password, display_name: displayName }, { csrf: true }),

  disableUser: (id: string) =>
    request<{ ok: boolean }>("POST", `/admin/users/${encodeURIComponent(id)}/disable`, {}, { csrf: true }),

  // encrypted_data_kept: the account is end-to-end encrypted, so its data was not deleted. Older servers leave it out.
  resetUser: (id: string) =>
    request<{ ok: boolean; encrypted_data_kept?: boolean }>("POST", `/admin/users/${encodeURIComponent(id)}/reset`, {}, { csrf: true }),

  // Irreversibly deletes the account and all of its server-side data; warnings lists cleanup steps that did not finish.
  deleteUser: (id: string) =>
    request<{ ok: boolean; warnings?: string[] | null }>("DELETE", `/admin/users/${encodeURIComponent(id)}`, undefined, { csrf: true }),

  settingsGet: () => request<AdminSettings>("GET", "/admin/settings"),

  settingsPut: (settings: {
    registrationOpen: boolean;
    mfaRequired?: boolean;
    mcpEnabled?: boolean;
    e2eeAllowed?: boolean;
    forwardPrivateTargets?: boolean;
    forwardDeniedTargets?: string[];
    egressServerHost?: boolean;
    egressPrivateTargets?: boolean;
    egressUnresolvedViaProxy?: boolean;
    egressPinProxyTargets?: boolean;
  }) =>
    request<AdminSettings>("PUT", "/admin/settings", {
      registration_open: settings.registrationOpen,
      ...(settings.mfaRequired === undefined ? {} : { mfa_required: settings.mfaRequired }),
      ...(settings.mcpEnabled === undefined ? {} : { mcp_enabled: settings.mcpEnabled }),
      ...(settings.e2eeAllowed === undefined ? {} : { e2ee_allowed: settings.e2eeAllowed }),
      ...(settings.forwardPrivateTargets === undefined ? {} : { forward_private_targets: settings.forwardPrivateTargets }),
      ...(settings.forwardDeniedTargets === undefined ? {} : { forward_denied_targets: settings.forwardDeniedTargets }),
      ...(settings.egressServerHost === undefined ? {} : { egress_server_host: settings.egressServerHost }),
      ...(settings.egressPrivateTargets === undefined ? {} : { egress_private_targets: settings.egressPrivateTargets }),
      ...(settings.egressUnresolvedViaProxy === undefined ? {} : { egress_unresolved_via_proxy: settings.egressUnresolvedViaProxy }),
      ...(settings.egressPinProxyTargets === undefined ? {} : { egress_pin_proxy_targets: settings.egressPinProxyTargets }),
    }, { csrf: true }),

  mcpTokens: () => request<{ tokens: AdminMcpToken[] }>("GET", "/admin/mcp/tokens"),

  mcpTokenRevoke: (id: string) =>
    request<{ ok: boolean }>("DELETE", `/admin/mcp/tokens/${encodeURIComponent(id)}`, undefined, { csrf: true }),
};

export const syncV2Api = {
  ids: (knownHead?: string) =>
    request<SyncIdsResponse>("POST", "/sync/v2/ids", {
      protocol: SYNC_PROTOCOL_VERSION,
      ...(knownHead ? { known_head: knownHead } : {}),
    }),

  pull: (sinceSeq: number, ids?: string[], maxBytes?: number) =>
    request<SyncPullResponse>("POST", "/sync/v2/pull", {
      protocol: SYNC_PROTOCOL_VERSION,
      since_seq: sinceSeq,
      ...(ids && ids.length > 0 ? { ids } : {}),
      ...(maxBytes ? { max_bytes: maxBytes } : {}),
    }),

  push: (knownHead: string, objects: { id: string; blob: string }[]) =>
    request<SyncPushResponse>("POST", "/sync/v2/push", {
      protocol: SYNC_PROTOCOL_VERSION,
      known_head: knownHead,
      objects,
    }, { csrf: true }),

  deleteObject: (knownHead: string, id: string, blobHash: string) =>
    request<SyncDeleteResponse>("POST", "/sync/v2/delete", {
      protocol: SYNC_PROTOCOL_VERSION,
      known_head: knownHead,
      id,
      blob_hash: blobHash,
    }, { csrf: true }),
};

// PreferenceScopeView is the three-layer view of /auth/preferences (defaults + overrides + effective).
export interface PreferenceScopeView {
  defaults: Record<string, unknown>;
  overrides: Record<string, unknown>;
  effective: Record<string, unknown>;
}

export interface PreferenceDefaultsView {
  defaults: Record<string, unknown>;
}

export const preferencesApi = {
  get: () => request<PreferenceScopeView>("GET", "/auth/preferences"),

  put: (update: { set?: Record<string, unknown>; clear?: string[] }) =>
    request<PreferenceScopeView>("PUT", "/auth/preferences", update, { csrf: true }),

  adminGet: () => request<PreferenceDefaultsView>("GET", "/admin/preferences"),

  adminPut: (update: { set?: Record<string, unknown>; clear?: string[] }) =>
    request<PreferenceDefaultsView>("PUT", "/admin/preferences", update, { csrf: true }),
};

export function authAvailable(): boolean {
  return WEB;
}
