import { noteIpcCall } from "./probeHooks";
import { getLocale } from "../i18n";
import { WEB } from "./env";
import { clientId, httpUrl } from "./env";
import { appError, describeError } from "../ui/errorText";
import { authedFetch } from "./serverAuth";
import { callDesktop } from "./wails";
import { currentAuthSessionEpoch } from "./authSessionEpoch";
import { notifyAssetDataChanged } from "./assetEvents";
import { forgetTabClosing, whileClosingTab } from "./closingTabs";
import { cachedFsRoots, noteFsRoots } from "./fsRootsCache";
import type {
  ipcContractManifest,
  IPCCommandName,
  IPCInput,
  IPCLegacyCommandName,
  IPCOutput,
  IPCTypedCommandName,
} from "./generated/manifest";

export interface AppError {
  code: string;
  message: string;
  detail?: Record<string, unknown>;
}

export function toAppError(e: unknown): AppError {
  if (e && typeof e === "object" && "code" in e) {
    return e as AppError;
  }
  return { code: "internal", message: describeError(e) };
}

type IPCCommandParameter<Command> = 0 extends 1 & Command ? never : Command;
type IPCEnvelopeArgs<Command extends IPCCommandName> =
  (typeof ipcContractManifest.commands)[Command]["channel"] extends true
    ? { channel: unknown; clientId?: string }
    : { channel?: unknown; clientId?: string };
type IPCCallArgs<Command extends IPCTypedCommandName> =
  (typeof ipcContractManifest.commands)[Command]["nested"] extends true
    ? { args: IPCInput<Command> } & IPCEnvelopeArgs<Command>
    : IPCInput<Command> extends Record<string, never>
      ? IPCEnvelopeArgs<Command>
      : IPCInput<Command> & IPCEnvelopeArgs<Command>;
type IPCCallParameters<Command extends IPCTypedCommandName> =
  IPCInput<Command> extends Record<string, never>
    ? (typeof ipcContractManifest.commands)[Command]["channel"] extends true
      ? [args: IPCCallArgs<Command>]
      : [args?: IPCCallArgs<Command>]
    : [args: IPCCallArgs<Command>];
type IPCLegacyEnvelopeArgs = { channel?: unknown; clientId?: string };
type IPCLegacyCallArgs<Command extends IPCLegacyCommandName> =
  (typeof ipcContractManifest.commands)[Command]["nested"] extends true
    ? { args: unknown } & IPCLegacyEnvelopeArgs
    : Record<string, unknown> & IPCLegacyEnvelopeArgs;
type IPCLegacyCallParameters<Command extends IPCLegacyCommandName> =
  (typeof ipcContractManifest.commands)[Command]["nested"] extends true
    ? [args: IPCLegacyCallArgs<Command>]
    : [args?: IPCLegacyCallArgs<Command>];
type IPCLegacyInvocation<Command extends IPCLegacyCommandName> = Command extends unknown
  ? [cmd: Command, ...args: IPCLegacyCallParameters<Command>]
  : never;

export function call<Command extends IPCTypedCommandName>(
  cmd: IPCCommandParameter<Command>,
  ...args: IPCCallParameters<Command>
): Promise<IPCOutput<Command>>;
export function call<T>(...args: IPCLegacyInvocation<IPCLegacyCommandName>): Promise<T>;
export function call<T>(cmd: IPCCommandName, args?: Record<string, unknown>): Promise<T> {
  return invoke<T>(cmd, args);
}

// Pure reads whose answer depends only on cmd + args (no per-call identity, no side effects). While one is in flight,
// an identical call joins it instead of sending another /rpc.
const SHAREABLE_READS = new Set([
  "asset_list", "asset_get", "asset_inheritance_preview", "asset_credential_required", "group_list", "snippet_list", "layout_get",
  "terminal_list", "session_list", "ai_get_permission", "ai_model_profiles",
  "sync_status", "sync_link_get", "docker_ps", "docker_images", "docker_compose_stacks",
  "fs_list", "fs_roots", "production_settings_get", "vault_status", "app_platform",
  "known_host_list", "forward_env", "mount_capability", "ai_privacy_status",
  // Polled lists and probes: pure reads (host_ports_list runs a read-only listing on the host).
  "forward_list", "cron_list", "ai_watch_list", "host_ports_list", "remote_fleet_devices", "remote_account_me",
]);

interface SharedRead {
  promise: Promise<unknown>;
  waiters: number;
  // Waiters that have not given up; the request itself is cancelled when the last one does.
  active: number;
  request: AbortController;
}

const sharedReads = new Map<string, SharedRead>();

// callShared sends each distinct in-flight read once, on web and desktop alike. The key carries the auth session
// epoch, so a result is never delivered across an account switch; rejections reach every waiter. Only settled-by-then
// waiters beyond the first receive a structuredClone, so no waiter can mutate another's result. Any other command
// clears the table (on start and on settle) so a read issued after a write is never served by a request that may
// predate it. A waiter that aborts through its signal leaves alone: the others still get the answer, but later identical
// reads start a new request instead of joining one that somebody gave up on.
// Responses are plain JSON, so a JSON round trip is a safe copy where structuredClone does not exist (older iOS and
// Android WebViews).
function cloneShared<V>(value: V): V {
  if (typeof structuredClone === "function") return structuredClone(value);
  return JSON.parse(JSON.stringify(value)) as V;
}

function callShared<T>(
  cmd: string,
  args: Record<string, unknown> | undefined,
  execute: (signal?: AbortSignal) => Promise<T>,
  signal?: AbortSignal,
): Promise<T> {
  if (!SHAREABLE_READS.has(cmd)) {
    sharedReads.clear();
    return execute(signal).finally(() => sharedReads.clear());
  }
  let key: string;
  try {
    key = `${currentAuthSessionEpoch()}\u0000${cmd}\u0000${args ? JSON.stringify(args) : ""}`;
  } catch {
    return execute(signal);
  }
  let entry = sharedReads.get(key);
  if (!entry) {
    const created: SharedRead = { promise: Promise.resolve(), waiters: 0, active: 0, request: new AbortController() };
    created.promise = execute(created.request.signal).finally(() => {
      if (sharedReads.get(key) === created) sharedReads.delete(key);
    });
    // Waiters observe rejections themselves; this keeps the shared promise from reporting as unhandled.
    created.promise.catch(() => undefined);
    sharedReads.set(key, created);
    entry = created;
  }
  entry.waiters += 1;
  entry.active += 1;
  const shared = entry;
  const answer = shared.promise.then((value) => (shared.waiters > 1 ? cloneShared(value) : value) as T);
  if (!signal) return answer;
  return new Promise<T>((resolve, reject) => {
    const giveUp = () => {
      if (sharedReads.get(key) === shared) sharedReads.delete(key);
      shared.active -= 1;
      if (shared.active === 0) shared.request.abort();
      reject(appError("cancelled", t("Operation canceled")));
    };
    if (signal.aborted) {
      giveUp();
      return;
    }
    signal.addEventListener("abort", giveUp, { once: true });
    void answer.then(resolve, reject).finally(() => signal.removeEventListener("abort", giveUp));
  });
}

async function invoke<T>(cmd: string, args?: Record<string, unknown>, signal?: AbortSignal): Promise<T> {
  noteIpcCall(cmd);
  try {
    if (WEB) {
      return await callShared<T>(cmd, args, (request) => callWeb<T>(cmd, args, request), signal);
    }
    return await callShared<T>(cmd, args, (request) => callDesktop<T>(cmd, args, request), signal);
  } catch (e) {
    throw toAppError(e);
  }
}

const CSRF_HEADER = "X-NexTerm-CSRF";

// With auth=on, the server enforces the CSRF header on every POST of a cookie session (including /rpc read commands);
// the rejection shape is always 403 + { code:"forbidden", message contains "CSRF" }.
function isCsrfRejection(status: number, text: string): boolean {
  if (status !== 403) return false;
  try {
    const body = JSON.parse(text) as { error?: { code?: string; message?: string } } | null;
    return (
      body?.error?.code === "forbidden" &&
      typeof body.error.message === "string" &&
      body.error.message.includes("CSRF")
    );
  } catch {
    return false;
  }
}

async function webTransport<T>(operation: Promise<T>): Promise<T> {
  try {
    return await operation;
  } catch (e) {
    if (e instanceof TypeError) {
      throw { code: "disconnected", message: describeError(e) } satisfies AppError;
    }
    throw e;
  }
}

function postRpc(payload: string, csrf: string | null, signal?: AbortSignal): Promise<Response> {
  return webTransport(
    authedFetch(httpUrl("/rpc"), {
      method: "POST",
      headers: {
        "content-type": "application/json",
        ...(csrf ? { [CSRF_HEADER]: csrf } : {}),
      },
      body: payload,
      ...(signal ? { signal } : {}),
    }),
  );
}

// On cold start, before the csrf_token is fetched via /auth/me, concurrent first /rpc calls would all 403 if sent bare and then each recover.
// When the token is missing, share one me() first: all waiters share the same promise, so me runs at most once concurrently;
// success or failure is tried only this once; failure (401 not logged in / auth=off always fails) is covered by the 403 retry path below,
// avoiding repeated prefetch for every /rpc in sessionless deployments. Skip this branch when the token already exists.
let csrfBootstrap: Promise<unknown> | null = null;

function bootstrapCsrfToken(): Promise<unknown> {
  if (!csrfBootstrap) {
    // Dynamically load authApi like callWeb does, to avoid a static cycle.
    csrfBootstrap = import("./authApi").then(({ authApi }) => authApi.me().catch(() => null));
  }
  return csrfBootstrap;
}

async function callWeb<T>(cmd: string, args?: Record<string, unknown>, signal?: AbortSignal): Promise<T> {
  const startedEpoch = currentAuthSessionEpoch();
  const ensureCurrent = () => {
    if (currentAuthSessionEpoch() !== startedEpoch) {
      throw appError("account_changed", t("The account was switched and the old request was canceled")) satisfies AppError;
    }
  };
  const { channel, clientId: stableClientId, ...requestBody } = args ?? {};
  const requestPayload = JSON.stringify({
    cmd,
    args: args ? requestBody : null,
    ...(channel === undefined ? {} : { channel }),
    ...(stableClientId === undefined ? {} : { clientId: stableClientId }),
  });
  // Lazily load authApi: commands and authApi reference each other; dynamic import avoids a static cycle.
  const { authApi, getCsrfToken } = await import("./authApi");
  if (getCsrfToken() === null) {
    await bootstrapCsrfToken();
  }
  ensureCurrent();
  let res = await postRpc(requestPayload, getCsrfToken(), signal);
  ensureCurrent();
  let text = await webTransport(res.text());
  ensureCurrent();
  if (isCsrfRejection(res.status, text)) {
    // The session may have rotated and invalidated the old token: refresh via /auth/me and retry the same request, only once.
    // CSRF rejection happens in middleware before the command handler, so retrying has no duplicate side effects.
    await authApi.me();
    ensureCurrent();
    res = await postRpc(requestPayload, getCsrfToken(), signal);
    ensureCurrent();
    text = await webTransport(res.text());
    ensureCurrent();
  }
  let body: { ok?: boolean; data?: unknown; error?: unknown } | null = null;
  try {
    body = JSON.parse(text) as { ok?: boolean; data?: unknown; error?: unknown };
  } catch {
    throw appError(
      "internal",
      t("The service did not return a valid result. Try again later. If this keeps happening, check the service version or network proxy."),
      { httpStatus: res.status, body: text.slice(0, 200) },
    ) satisfies AppError;
  }
  if (!body || body.ok !== true) {
    throw (body?.error ?? appError("internal", t("The service did not return a valid result. Try again later."), { httpStatus: res.status })) as AppError;
  }
  return body.data as T;
}

export const systemApi = {
  platform: () => call("app_platform"),
  windowsBuild: () => call("app_windows_build"),
  insets: () => call("system_insets"),
  // Operating system notifications through the desktop or phone bridge; the server reports them unsupported.
  notificationStatus: () => call("system_notification_status"),
  requestNotifications: () => call("system_notification_request"),
  notify: (notification: { id: string; title: string; body?: string; tabId?: string }) =>
    ignoreResult(call("system_notify", notification)),
  removeNotification: (id: string) => ignoreResult(call("system_notification_remove", { id })),
};

export interface DesktopTrayDto {
  enabled: boolean;
}

// Desktop tray preference (desktop builds only; the server assembly answers
// CodeUnsupported): enabled=false means closing the window quits the app.
export const desktopTrayApi = {
  get: (): Promise<DesktopTrayDto> => call("desktop_tray_get"),
  set: (enabled: boolean): Promise<DesktopTrayDto> => call("desktop_tray_set", { enabled }),
};

export interface BiometricStatus {
  available: boolean;
  canEvaluate: boolean;
  hasMaterial: boolean;
}

export interface BiometricUnlockResult {
  ok: boolean;
  password?: string;
  message?: string;
}

// Biometric quick unlock (iOS/Android): the unlock material is the credential vault master password; iOS stores it in the Keychain
// (access control bound to the current Face ID set), Android encrypts it with a Keystore key that only a successful prompt releases;
// verification happens in the system biometric prompt; on other platforms status.available is always false.
export const biometricApi = {
  status: (): Promise<BiometricStatus> => call("biometric_status"),
  unlock: (): Promise<BiometricUnlockResult> => call("biometric_unlock"),
  enable: (password: string): Promise<void> => call("biometric_enable", { password }) as Promise<void>,
  disable: (): Promise<void> => call("biometric_disable") as Promise<void>,
};

import type { SnippetStep } from "./types";

export interface SnippetContent {
  description?: string;
  steps?: SnippetStep[];
}

import type { UpdateChannelDto, UpdateInstallStateDto, UpdateReleaseChannel, UpdateResultDto, UpdateStatusDto } from "./types";

export const appUpdateApi = {
  check: (): Promise<UpdateStatusDto> => call("app_update_check"),
  install: (version?: string): Promise<UpdateResultDto> =>
    call("app_update_install", { version: version ?? null }),
  // state reports the running or last install, so a reloaded interface can resume it.
  state: (): Promise<UpdateInstallStateDto> => call("app_update_state"),
  restart: (): Promise<UpdateResultDto> => call("app_restart"),
  // The release channel is stored on this machine only (never synced); desktop builds only.
  getChannel: (): Promise<UpdateChannelDto> => call("app_update_channel_get"),
  setChannel: (channel: UpdateReleaseChannel): Promise<UpdateChannelDto> =>
    call("app_update_channel_set", { releaseChannel: channel }),
};

export interface SessionInfo {
  id: string;
  assetId: string | null;
  name: string;
  kind: string;
  status: "connecting" | "connected" | "reconnecting" | "disconnected" | "failed";
  tabs: string[];
  createdAt: number;
}

function ignoreResult(operation: Promise<unknown>): Promise<void> {
  return operation.then(() => undefined);
}

export type DurableReadinessState = "ready" | "preparing" | "unavailable" | "disabled";

export interface DurableReadiness {
  state: DurableReadinessState;
  reason?: string;
}

function normalizeDurableReadiness(value: { state: string; reason?: string }): DurableReadiness {
  const state: DurableReadinessState =
    value.state === "ready" || value.state === "preparing" || value.state === "disabled" ? value.state : "unavailable";
  return value.reason ? { state, reason: value.reason } : { state };
}

export const sessionApi = {
  // Whether someone connected to the asset here with its present settings.
  connectionKnown: (assetId: string) => call("asset_connection_known", { assetId }),
  // automatic marks a connect the user did not ask for: the backend then refuses a host nobody connected to here with
  // its present settings.
  connect: (assetId: string, automatic = false) =>
    call<SessionInfo>("session_connect", { args: automatic ? { assetId, automatic } : { assetId } }),
  connectQuick: (args: {
    host: string;
    port: number;
    username?: string;
    authKind: "password" | "agent" | "key";
    password?: string;
    // Desktop only: the private key file of authKind "key", and options read from a pasted ssh command.
    keyPath?: string;
    certPath?: string;
    agentSocket?: string;
    forwardAgent?: boolean;
    proxyCommand?: string;
    jumpAssetId?: string;
    acceptHostKey?: boolean;
  }) => call<SessionInfo>("session_connect_quick", { args }),
  quickConnectDefaultUser: () => call("session_quick_connect_user"),
  // The machine name of a local session's host, for matching terminal file:// links.
  localHostname: (sessionId: string) => call("session_local_hostname", { sessionId }),
  connectLocal: (automatic = false) => call("session_connect_local", automatic ? { automatic } : {}) as Promise<SessionInfo>,
  connectDevice: (deviceId: string, name: string) =>
    call("session_connect_device", { args: { deviceId, name } }) as Promise<SessionInfo>,
  disconnect: (sessionId: string) =>
    ignoreResult(call("session_disconnect", { sessionId })),
  // Disconnects and removes a connected session nothing uses any more. keepDurable keeps it while it has background
  // terminals or its host holds persistent ones. Resolves whether the session was released.
  releaseIdle: (sessionId: string, keepDurable: boolean) =>
    call("session_release_idle", { sessionId, keepDurable }) as Promise<boolean>,
  // An automatic reconnect keeps the settings the session connected with; one the user asks for reads the stored ones.
  reconnect: (sessionId: string, automatic = false) =>
    call("session_reconnect", automatic ? { sessionId, automatic } : { sessionId }),
  // Checks the session's connection now: a dead connection reconnects at once and a pending
  // reconnect backoff is cut short. Results also arrive as session status events.
  probeLiveness: (sessionId: string) => call("session_liveness_probe", { sessionId }),
  // The user's "retry now" on a reconnecting session: ends the backoff even when probes no longer may.
  reconnectNow: (sessionId: string) => call("session_reconnect_now", { sessionId }),
  // Reports whether a new terminal can be durable now and starts the helper deployment in the background when needed.
  prepareDurable: (sessionId: string) =>
    call("session_prepare_durable", { sessionId }).then(normalizeDurableReadiness),
  list: () => call("session_list") as Promise<SessionInfo[]>,
  probe: (host: string, port: number, timeoutMs?: number) =>
    call<{ open: boolean; error?: string }>("session_probe", {
      args: { host, port, timeoutMs },
    }),
  probeHostKey: (assetId: string, timeoutMs?: number) =>
    call<import("./types").SshHostKeyProbeDto>("session_probe_host_key", {
      args: { assetId, timeoutMs },
    }),
  openLineTab: (sessionId: string, cols: number, rows: number, channel: unknown) =>
    call("session_open_line_tab", {
      sessionId,
      cols,
      rows,
      channel,
      clientId: clientId(),
    }) as Promise<AttachedTabInfo>,
  lineExec: (tabId: string, line: string) =>
    call<void>("session_line_exec", { tabId, line, clientId: clientId() }),
};

export type TerminalShell = "powershell" | "cmd" | "posix" | "unknown";

export interface AttachedTabInfo {
  tabId: string;
  sessionId: string;
  cols: number;
  rows: number;
  sizeOwner: string | null;
  subscribers: number;
  viewers: number;
  exited: boolean;
  retainable?: boolean;
  durable?: boolean;
  ephemeral?: boolean;
  encoding?: string;
  title?: string;
  titleCustom?: boolean;
  titleChangedAt?: number;
  shell?: TerminalShell;
  fallbackNotice?: string;
  attachmentId?: number;
}

export interface LiveTabInfo {
  tabId: string;
  sessionId: string;
  sessionName: string;
  sessionKind: string;
  cols: number;
  rows: number;
  sizeOwner: string | null;
  subscribers: number;
  viewers: number;
  exited: boolean;
  lastOutputAt?: number;
  lastOutputMsAgo: number;
  title?: string;
  titleCustom?: boolean;
  // The program's OSC window title, reported even while a custom title hides it.
  windowTitle?: string;
  titleChangedAt?: number;
  // Unix ms; detachedAt is absent while a client is subscribed.
  createdAt?: number;
  detachedAt?: number;
  // Age of detachedAt on the backend's clock when it answered; omitted when zero.
  detachedMsAgo?: number;
  // detachedAt is only when this app reopened an existing helper session that no client has left since.
  detachedSinceOpen?: boolean;
  durable?: boolean;
  // The helper's attention state of a durable tab; absent when none is reported.
  state?: SessionAttentionState;
  // The tab's command language as the backend knows it now; an SSH tab can learn it after it opened.
  shell?: TerminalShell;
}

export type SessionAttentionState = "running" | "needs_me" | "just_finished" | "idle" | "exited";

// Activity of a durable session as its host's helper tracks it in memory (Unix ms, host clock).
// A null time is one the helper has not seen: no output yet, or a client is attached.
export interface DurableActivity {
  lastOutputAt: number | null;
  detachedAt: number | null;
  attached: boolean;
  // Measured on the host's clock at asOf, so they need no comparison with this device's clock.
  // A helper that reports times without ages leaves them out.
  asOf?: number;
  lastOutputMsAgo?: number;
  detachedMsAgo?: number;
}

export type RecordingState = "never-started" | "running" | "stopped" | "failed";

export interface RecordingStatus {
  tabId: string;
  state: RecordingState;
  bytes: number;
  path?: string;
  safeError?: string;
  generation: number;
}

export interface DurableDescriptor {
  id: string;
  incarnation: string;
  createdAt: number;
  title?: string;
  // The program's OSC window title; absent from helpers that do not report it.
  windowTitle?: string;
  metadataRevision: number;
  cols: number;
  rows: number;
  dead: boolean;
  exitCode: number | null;
  signal?: string;
  finishedAt: number | null;
  state?: SessionAttentionState;
  // Absent when the host reports no activity.
  activity?: DurableActivity;
}

export interface StreamResumeAnchor {
  seq: number;
  epoch: string;
}

function listTerminal<T>(sessionId?: string, durable?: boolean): Promise<T> {
  const args =
    sessionId === undefined && durable === undefined
      ? undefined
      : {
          ...(sessionId === undefined ? {} : { sessionId }),
          ...(durable === undefined ? {} : { durable }),
        };
  return call<T>("terminal_list", args);
}

export interface BroadcastProductionConfirmation {
  confirmed: boolean;
  targetSetHash: string;
  inputHash: string;
}

export interface TerminalBroadcastWriteOptions {
  targetTabIds: string[];
  productionConfirmation?: BroadcastProductionConfirmation;
}

export interface BroadcastConfirmationTarget {
  tabId: string;
  sessionId: string;
  sessionName: string;
  assetId?: string;
  hostname?: string;
  environment: string;
}

export interface BroadcastConfirmationChallenge {
  kind: "broadcast_production_confirmation";
  targetSetHash: string;
  inputHash: string;
  productionTargets: BroadcastConfirmationTarget[];
}

export type HelperCompatibility = "compatible" | "incompatible" | "unknown";
export type HelperOperationAction = "status" | "cancel" | "retry" | "update" | "update_interrupt" | "end_unreachable";

export interface HelperVersionInfo {
  known: boolean;
  release?: string;
  commit?: string;
  protocol?: number | null;
  sha256?: string;
}

export interface HelperUpdateInfo {
  status: "current" | "available" | "deferred" | "interrupted" | "updated" | "rolled_back" | "unknown";
  detail?: string;
  updated?: boolean;
  interrupted?: boolean;
  rolledBack?: boolean;
  // activeSessions counts the sessions (PTY terminals) the component ran when it was checked; it means something only when
  // activityKnown is true.
  activeSessions?: number;
  // activeExec counts the background commands (exec processes) it ran; like activeSessions it means something only
  // when activityKnown is true.
  activeExec?: number;
  activityKnown?: boolean;
  // deferReason says why a deferred update did not go ahead; absent when the cause is not classified.
  deferReason?: HelperDeferReason;
}

export type HelperDeferReason = "busy" | "busy_over_agreed" | "locked" | "unverifiable";

export interface HelperOfflineInfo {
  fileName: string;
  sha256: string;
  protocol?: number | null;
  compatibility: HelperCompatibility;
  trusted: boolean;
}

export interface HelperOperationResult {
  sessionId: string;
  operationId?: string;
  action: string;
  accepted: boolean;
  local: HelperVersionInfo;
  running: HelperVersionInfo;
  compatibility: HelperCompatibility;
  update?: HelperUpdateInfo | null;
  offline?: HelperOfflineInfo | null;
  // unreachable describes a component that runs on the host but answers on no endpoint; consentToken is absent when
  // it cannot be ended from the app, and sessions means something only when sessionsKnown is true.
  unreachable?: HelperUnreachableInfo | null;
}

export interface HelperUnreachableInfo {
  pid: number;
  stateDir: string;
  sessions: number;
  sessionsKnown: boolean;
  consentToken?: string;
  reason: string;
}

function normalizeHelperCompatibility(value: string): HelperCompatibility {
  return value === "compatible" || value === "incompatible" ? value : "unknown";
}

function normalizeHelperUpdateStatus(value: string): HelperUpdateInfo["status"] {
  return value === "current" || value === "available" || value === "deferred" || value === "interrupted" || value === "updated" || value === "rolled_back"
    ? value
    : "unknown";
}

function normalizeHelperDeferReason(value: string | undefined): HelperDeferReason | undefined {
  return value === "busy" || value === "busy_over_agreed" || value === "locked" || value === "unverifiable" ? value : undefined;
}

type HelperUpdateInfoWire = Omit<HelperUpdateInfo, "status" | "deferReason"> & { status: string; deferReason?: string };
type HelperOfflineInfoWire = Omit<HelperOfflineInfo, "compatibility"> & { compatibility: string };
type HelperOperationResultWire = Omit<HelperOperationResult, "compatibility" | "update" | "offline"> & {
  compatibility: string;
  update?: HelperUpdateInfoWire | null;
  offline?: HelperOfflineInfoWire | null;
};

function normalizeHelperOperationResult(result: HelperOperationResultWire): HelperOperationResult {
  return {
    ...result,
    compatibility: normalizeHelperCompatibility(result.compatibility),
    update: result.update
      ? { ...result.update, status: normalizeHelperUpdateStatus(result.update.status), deferReason: normalizeHelperDeferReason(result.update.deferReason) }
      : result.update,
    offline: result.offline
      ? { ...result.offline, compatibility: normalizeHelperCompatibility(result.offline.compatibility) }
      : result.offline,
  };
}

export const terminalApi = {
  attach: (sessionId: string, cols: number, rows: number, channel: unknown, durable?: boolean) =>
    call("terminal_attach", {
      sessionId,
      cols,
      rows,
      channel,
      clientId: clientId(),
      ...(durable === undefined ? {} : { durable }),
    }) as Promise<AttachedTabInfo>,
  // attachTab attaches a tab; durable says whether the tab is known as a persistent terminal (undefined when not
  // known), which decides whether a tab missing in this run is looked for on its host.
  attachTab: (
    tabId: string,
    channel: unknown,
    replayBytes?: number,
    resume?: StreamResumeAnchor,
    sessionId?: string,
    durable?: boolean,
  ) => {
    // The tab is opened again: from here on a lost stream is a real one.
    forgetTabClosing(tabId);
    return call<AttachedTabInfo>("terminal_attach_tab", {
      tabId,
      replayBytes,
      channel,
      clientId: clientId(),
      ...(resume ? { fromSeq: resume.seq, fromEpoch: resume.epoch } : {}),
      ...(sessionId === undefined ? {} : { sessionId }),
      ...(durable === undefined ? {} : { durable }),
    });
  },
  prepareBroadcast: (
    tabIds: readonly string[],
    data: Uint8Array,
    productionConfirmation?: BroadcastProductionConfirmation,
  ) =>
    ignoreResult(call("terminal_broadcast_prepare", {
      args: {
        tabIds: [...tabIds],
        data: Array.from(data),
        ...(productionConfirmation ? { productionConfirmation } : {}),
      },
    })),
  write: (tabId: string, data: Uint8Array, broadcast?: TerminalBroadcastWriteOptions) =>
    ignoreResult(call("terminal_write", {
      args: {
        tabId,
        data: Array.from(data),
        clientId: clientId(),
        ...(broadcast ? { broadcast } : {}),
      },
    })),
  resize: (tabId: string, cols: number, rows: number) =>
    call<void>("terminal_resize", { tabId, cols, rows, clientId: clientId() }),
  resizeFlush: (tabId: string) =>
    call<void>("terminal_resize_flush", { tabId, clientId: clientId() }),
  takeSize: (tabId: string) =>
    ignoreResult(call("terminal_take_size", { tabId, clientId: clientId() })),
  // The owner's preview-guest controls: take input control back from the guests, and disconnect one viewer.
  takeBackGuest: (tabId: string) => ignoreResult(call("terminal_guest_take_back", { tabId })),
  kickViewer: (tabId: string, viewerId: string) => ignoreResult(call("terminal_viewer_kick", { tabId, viewerId })),
  detach: (tabId: string, channelId?: string) =>
    call<void>("terminal_detach", { tabId, channelId }),
  listLive: () => listTerminal<LiveTabInfo[]>(),
  listDurable: (sessionId: string) => listTerminal<DurableDescriptor[]>(sessionId, true),
  screenText: (tabId: string) => call<string>("terminal_screen_text", { tabId }),
  snapshot: (tabId: string) =>
    call<import("./types").ScreenSnapshotDto>("terminal_snapshot", { tabId }),
  tail: (tabId: string, n: number) =>
    call<string[]>("terminal_tail", { tabId, n }),
  setVisible: (tabId: string, visible: boolean) =>
    call<void>("terminal_set_visible", { tabId, visible }),
  dump: (tabId: string, maxBytes?: number) =>
    call<string>("terminal_dump", { tabId, maxBytes }),
  // before "latest" reads up to the newest output the backend received.
  historyRead: (tabId: string, before: number | "latest", maxBytes?: number) =>
    call("terminal_history_read", {
      tabId,
      before: before === "latest" ? 0 : before,
      maxBytes: maxBytes ?? 0,
      latest: before === "latest",
    }) as Promise<import("./types").TerminalHistoryChunk>,
  switchEncoding: (tabId: string, encoding: string) =>
    call<void>("terminal_switch_encoding", { tabId, encoding }),
  recordStart: (tabId: string, path: string) =>
    call<void>("terminal_record_start", { tabId, path }),
  recordStop: (tabId: string) => call<number>("terminal_record_stop", { tabId }),
  recordingStatus: (tabId: string) =>
    call<RecordingStatus>("terminal_record_status", { tabId }),
  exportLog: (tabId: string, path: string, maxBytes?: number) =>
    call<number>("terminal_export_log", { tabId, path, maxBytes }),
  helperOperation: (sessionId: string, operationId: string, action: HelperOperationAction, interruptActive = false) =>
    call("terminal_helper_operation", { sessionId, operationId, action, interruptActive }).then(normalizeHelperOperationResult),
  // interruptSessions is the number of running sessions the user agreed to end with interruptActive, -1 when the
  // confirmation named an unknown number; an update that finds more running is postponed.
  helperUpdate: (sessionId: string, interruptActive = false, interruptSessions = -1) =>
    call("terminal_helper_operation", {
      sessionId, action: "update", interruptActive, ...(interruptActive ? { interruptSessions } : {}),
    }).then(normalizeHelperOperationResult),
  // helperEndUnreachable ends the unreachable component consentToken names, after the user agreed to end its
  // sessions, and starts a new one.
  helperEndUnreachable: (sessionId: string, consentToken: string) =>
    call("terminal_helper_operation", { sessionId, action: "end_unreachable", consentToken }).then(normalizeHelperOperationResult),
  helperOffline: (sessionId: string, path: string, sha256?: string, confirmed = false) =>
    call("terminal_helper_offline", { sessionId, path, sha256, confirmed }).then(normalizeHelperOperationResult),
  closeTab: (tabId: string, mode?: "kill" | "detach", sessionId?: string) =>
    whileClosingTab(tabId, () =>
      call<void>("terminal_close_tab", { tabId, mode, clientId: clientId(), ...(sessionId === undefined ? {} : { sessionId }) }),
    ),
  renameTab: (tabId: string, title: string, at?: number) =>
    call("terminal_rename_tab", { tabId, title, at }) as Promise<AttachedTabInfo>,
  // The attention state of every terminal tab; tabs whose state cannot be known are "unknown".
  attentionList: () => call("terminal_attention_list"),
  // Marks the needs_me or just_finished state that began at since as seen by the user, for every device.
  attentionSeen: (tabId: string, since: string) => ignoreResult(call("terminal_attention_seen", { tabId, since })),
  // The durable sessions of every host this client can reach without connecting anything, with their attention
  // state. Hosts still answering after waitMs are pending; their result follows as a terminal://sessions event.
  sessionsAggregate: (waitMs?: number) =>
    call("terminal_sessions_aggregate", waitMs === undefined ? {} : { waitMs }),
  createTab: (sessionId: string, options?: { title?: string; command?: string }) =>
    call<AttachedTabInfo>("terminal_create_tab", {
      sessionId,
      title: options?.title,
      command: options?.command,
    }),
};

export interface TranscriptSummary {
  // tabTitle names the terminal tab the recording follows; empty for recordings from older versions or other devices.
  tabTitle?: string;
  id: string;
  sessionId: string;
  assetId: string;
  assetName: string;
  assetKind: string;
  assetDeleted: boolean;
  startedAt: number;
  endedAt: number | null;
  bytes: number;
  storedBytes?: number;
  chunks: number;
  truncated: boolean;
  active: boolean;
  syncOptIn?: boolean;
  contentOmitted?: boolean;
  // Starred transcripts are kept by automatic and manual cleanup.
  starred?: boolean;
}

export interface TranscriptChunk {
  seq: number;
  tabId: string;
  ts: number;
  kind?: number;
  dataBase64: string;
}

export interface TranscriptReadResult {
  chunks: TranscriptChunk[];
  nextSeq: number;
  done: boolean;
  totalBytes: number;
}

export interface TranscriptMatch {
  seq: number;
  ts: number;
  preview: string;
}

export interface TranscriptSearchResult {
  matches: TranscriptMatch[];
  // True when the search stopped before the end of the transcript, so an empty
  // or short list does not prove the text is absent.
  truncated: boolean;
  truncatedReason?: "matches" | "scan_limit";
}

export interface TranscriptHost {
  assetId: string;
  assetName: string;
  assetKind: string;
  assetDeleted: boolean;
  transcripts: number;
  lastStartedAt: number;
}

export const transcriptApi = {
  hosts: () => call("transcript_hosts") as Promise<TranscriptHost[]>,
  // starredOnly lists every starred transcript of the host instead of the most recent ones.
  list: async (assetId: string, starredOnly = false): Promise<TranscriptSummary[]> => {
    const summaries = await call("transcript_list", starredOnly ? { assetId, starredOnly } : { assetId });
    return summaries.map((summary) => ({
      id: summary.id,
      sessionId: summary.sessionId,
      assetId: summary.assetId,
      assetName: summary.assetName,
      assetKind: summary.assetKind,
      assetDeleted: summary.assetDeleted,
      startedAt: summary.startedAt,
      endedAt: summary.endedAt,
      bytes: summary.bytes,
      storedBytes: summary.storedBytes,
      chunks: summary.chunks,
      truncated: summary.truncated,
      active: summary.active,
      syncOptIn: summary.syncOptIn,
      contentOmitted: summary.contentOmitted,
      starred: summary.starred,
    }));
  },
  // Seek keyframes the server built while the transcript was recorded; empty for older transcripts.
  keyframes: (id: string) => call("transcript_keyframes", { id }),
  read: async (id: string, afterSeq = 0, maxBytes?: number): Promise<TranscriptReadResult> => {
    const result = await call("transcript_read", { id, afterSeq, maxBytes });
    return {
      chunks: result.chunks.map((chunk) => ({
        seq: chunk.seq,
        tabId: chunk.tabId,
        ts: chunk.ts,
        kind: chunk.kind,
        dataBase64: chunk.dataBase64,
      })),
      nextSeq: result.nextSeq,
      done: result.done,
      totalBytes: result.totalBytes,
    };
  },
  search: (id: string, query: string) =>
    call("transcript_search", { id, query }) as Promise<TranscriptSearchResult>,
  remove: (id: string) => call("transcript_delete", { id }) as Promise<void>,
  syncOptIn: (id: string, optIn: boolean) =>
    call("transcript_sync_opt_in", { id, optIn }) as unknown as Promise<void>,
  exportCast: (id: string, path: string) =>
    call("transcript_export_cast", { id, path }) as Promise<import("./generated/types").TranscriptExportCastResult>,
  // Plain-text export rendered by the backend. Browser mode passes the viewer's zone for the optional per-line timestamps
  // (IANA name, offset as fallback); without it the backend formats them in its own local zone.
  exportText: (id: string, path: string, options: { timestamps: boolean; timeZone?: string; utcOffsetMinutes?: number }) =>
    call("transcript_export_text", { id, path, ...options }) as Promise<import("./generated/types").TranscriptExportTextResult>,
  // Packs the transcripts the filter selects into one zip or tar.gz archive; dryRun only counts them.
  exportArchive: (request: import("./generated/types").TranscriptExportArchiveRequest) =>
    call("transcript_export_archive", request),
  // Progress of the export started with this taskId; running is false before it starts and once it has ended.
  exportArchiveProgress: (taskId: string) => call("transcript_export_archive_progress", { taskId }),
  // Stops the export started with this taskId (also when it has not started yet); it leaves no archive behind.
  cancelArchive: (taskId: string) => call("transcript_export_archive_cancel", { taskId }),
  star: (id: string, starred: boolean) => call("transcript_star", { id, starred }) as unknown as Promise<void>,
  // What a purge of the transcripts that ended before endedBefore (ms) would delete, plus overall usage.
  usage: (endedBefore: number) => call("transcript_usage", { endedBefore }),
  purge: (endedBefore: number) => call("transcript_purge", { endedBefore }),
  retention: () => call("transcript_retention_get"),
  setRetention: (settings: { enabled: boolean; maxAgeMs: number; maxCount: number; unlimitedCount: boolean }) =>
    call("transcript_retention_set", settings) as unknown as Promise<void>,
};

export interface LayoutDto {
  revision: number;
  updatedAt: number;
  data: unknown | null;
}

export interface LayoutSaveResult {
  saved: boolean;
  revision: number;
  conflict: boolean;
}

export const layoutApi = {
  get: (): Promise<LayoutDto> => call("layout_get"),
  put: (data: string, revision: number): Promise<LayoutSaveResult> =>
    call("layout_put", { args: { data, revision } }),
};

export interface Asset {
  id: string;
  groupId: string | null;
  kind: "ssh" | "winrm" | "local" | "docker" | "docker-context" | "kubernetes" | "k8s" | "mysql" | "postgres" | "redis" | "rdp" | "vnc" | "telnet" | "device";
  name: string;
  host: string | null;
  port: number | null;
  username: string | null;
  authKind: string | null;
  keyPath: string | null;
  credId: string | null;
  options: Record<string, unknown>;
  tags: string;
  note: string;
  sort: number;
  createdAt: number;
  updatedAt: number;
  // Names the connection settings this copy shows; an edit sends it back as openedRevision.
  revision?: string;
  deletedAt: number | null;
  builtin: boolean;
}

export interface AssetGroup {
  id: string;
  parentId: string | null;
  name: string;
  sort: number;
  createdAt: number;
  updatedAt: number;
  // Names the connection settings this copy shows; an edit sends it back as openedRevision.
  revision?: string;
  // Connection defaults the group's assets inherit (references only, never a secret).
  defaultUsername?: string | null;
  defaultAuthKind?: string | null;
  defaultKeyPath?: string | null;
  defaultCredId?: string | null;
  defaultJumpAssetId?: string | null;
  // References whose target is not here yet; only sync reads them.
  pendingParentId?: string;
  pendingDefaultCredId?: string;
  pendingDefaultJumpAssetId?: string;
}

export type GroupDefaults = import("./generated/types").GroupDefaultsRequest;
export type AssetInheritance = import("./generated/types").AssetInheritanceDTO;
export type AssetInheritanceRequest = import("./generated/types").AssetInheritanceRequest;

export interface AssetSearchResponse {
  assets: Asset[];
  total: number;
  truncated: boolean;
}

// The built-in local asset is stored under its default name (store.BuiltinLocalAssetName, "This device"; installs
// from before English became the source language stored "当前设备"). Until the user renames it, it shows in the
// interface language, and saving it unchanged keeps the default name.
const BUILTIN_LOCAL_ASSET_NAME = "This device";
const BUILTIN_LOCAL_ASSET_NAMES = new Set([BUILTIN_LOCAL_ASSET_NAME, "当前设备"]);
const BUILTIN_LOCAL_ASSET_ID = "01J0NEXTERMLOCALDEVICE0001";

function shownAsset(asset: Asset): Asset {
  return asset?.builtin && BUILTIN_LOCAL_ASSET_NAMES.has(asset.name) ? { ...asset, name: t("This device") } : asset;
}

function storedAssetPatch<T extends Record<string, unknown>>(args: T): T {
  const unchanged = args.id === BUILTIN_LOCAL_ASSET_ID && args.name === t("This device") && args.name !== BUILTIN_LOCAL_ASSET_NAME;
  return unchanged ? { ...args, name: BUILTIN_LOCAL_ASSET_NAME } : args;
}

async function assetWrite<T>(operation: () => Promise<T>): Promise<T> {
  const result = await operation();
  notifyAssetDataChanged();
  return result;
}

export const assetApi = {
  // Device rows only record which group a fleet device sits in; they are not hosts, so the plain list leaves them out.
  list: async () => (((await call("asset_list")) as Asset[] | null) ?? []).filter((asset) => asset.kind !== "device").map(shownAsset),
  deviceRefs: async () => (((await call("asset_list")) as Asset[] | null) ?? []).filter((asset) => asset.kind === "device"),
  get: async (id: string) => shownAsset((await call("asset_get", { id })) as Asset),
  create: (args: Partial<Asset> & { kind: string; name: string }) =>
    assetWrite(() => call("asset_create", { args }) as Promise<Asset>),
  update: (args: { id: string } & Record<string, unknown>) =>
    assetWrite(async () => shownAsset((await call("asset_update", {
      args: storedAssetPatch(args) as unknown as import("./generated/types").AssetPatchRequest,
    })) as Asset)),
  readKeyFile: (path: string) => call("asset_read_key_file", { path }),
  // Places an asset in a group (null for the root) in front of beforeId, or last without one.
  move: (id: string, groupId: string | null, beforeId?: string) =>
    assetWrite(() => call("asset_move", beforeId ? { id, groupId, beforeId } : { id, groupId }) as Promise<Asset>),
  // Places a group in front of a sibling group, or last without one.
  groupMove: (id: string, beforeId?: string) =>
    assetWrite(() => call("group_move", beforeId ? { id, beforeId } : { id }) as Promise<AssetGroup>),
  delete: (id: string) => assetWrite(() => call("asset_delete", { id }) as Promise<void>),
  search: async (q: string) => (((await call("asset_search", { q })) as Asset[] | null) ?? []).map(shownAsset),
  searchMeta: async (q: string) => {
    const response = (await call("asset_search_meta", { q })) as AssetSearchResponse;
    return response?.assets ? { ...response, assets: response.assets.map(shownAsset) } : response;
  },
  groupList: () => call("group_list") as Promise<AssetGroup[]>,
  groupCreate: (name: string, parentId?: string, defaults?: GroupDefaults) =>
    assetWrite(() => call("group_create", defaults ? { name, parentId, defaults } : { name, parentId }) as Promise<AssetGroup>),
  groupUpdate: (id: string, name?: string, parentId?: string | null, defaults?: GroupDefaults, openedRevision?: string) =>
    assetWrite(() => call("group_update", defaults ? { id, name, parentId, defaults, openedRevision } : { id, name, parentId }) as Promise<AssetGroup>),
  // Whether connecting uses a vault credential once group defaults are applied (the backend resolves it).
  credentialRequired: async (id: string) => ((await call("asset_credential_required", { id })) as { required: boolean }).required,
  // What the empty connection fields of an asset (saved or being edited) would inherit from its group, resolved by the backend.
  inheritancePreview: (args: AssetInheritanceRequest) => call("asset_inheritance_preview", args) as Promise<AssetInheritance>,
  groupDelete: (id: string) => assetWrite(() => call("group_delete", { id }) as Promise<void>),
  snippetList: () => call("snippet_list") as Promise<import("./types").SnippetDto[]>,
  snippetCreate: (
    name: string,
    body: string,
    groupId?: string,
    sort?: number,
    content: SnippetContent = {},
  ) => call("snippet_create", { name, body, groupId, sort, ...content }) as Promise<{ id: string }>,
  // Steps replace the stored ones on every update; leaving them out turns a multi-step snippet into a single command.
  snippetUpdate: (
    id: string,
    name: string,
    body: string,
    patch: { groupId?: string | null; sort?: number } & SnippetContent = {},
  ) => call("snippet_update", { id, name, body, ...patch }) as Promise<void>,
  snippetDelete: (id: string) => call("snippet_delete", { id }) as Promise<void>,
  auditQuery: (args: Record<string, unknown> = {}) =>
    call("audit_query", { args: args as unknown as IPCInput<"audit_query"> }) as Promise<import("./types").AuditEntryDto[]>,
  auditCount: (args: Record<string, unknown> = {}) =>
    call("audit_count", { args: args as unknown as IPCInput<"audit_count"> }) as Promise<import("./types").AuditCountDto>,
  commandQuery: (args: Record<string, unknown> = {}) =>
    call("command_query", { args: args as unknown as IPCInput<"command_query"> }) as Promise<import("./types").CommandEntryDto[]>,
  commandCount: (args: Record<string, unknown> = {}) =>
    call("command_count", { args: args as unknown as IPCInput<"command_count"> }) as Promise<import("./types").AuditCountDto>,
  probeBatch: (assetIds: string[], timeoutMs?: number, maxConcurrent?: number) =>
    call("asset_probe_batch", {
      args: { assetIds, timeoutMs, maxConcurrent },
    }) as Promise<import("./types").AssetProbeBatchDto>,
  knownHostList: () => call("known_host_list") as Promise<import("./types").KnownHostDto[]>,
  knownHostAccept: (host: string, port: number, keyType: string, fingerprint: string, key: string) =>
    call("known_host_accept", { host, port, keyType, fingerprint, key }) as Promise<void>,
  knownHostRemove: (id: string) => call("known_host_remove", { id }) as Promise<void>,
};

// Backslashes are separators only on a Windows target; a POSIX filename may contain one. Before fs_roots has
// answered, a path rooted at "/" or "~/" is taken as POSIX and any other (drive, UNC) as Windows, like norm() in
// the file manager.
function normFsPath(path: string, pathStyle: string | undefined): string {
  if (pathStyle === "posix") return path;
  if (pathStyle !== "windows" && (path.startsWith("/") || path === "~" || path.startsWith("~/"))) return path;
  return path.replace(/\\/g, "/");
}

function normEntryPath<T extends { path: string }>(e: T, pathStyle: string | undefined): T {
  return { ...e, path: normFsPath(e.path, pathStyle) };
}

export type FileRootDto = import("./generated/types").FSRootDTO;

export interface FileRootsDto extends Omit<import("./generated/types").FSRootsDTO, "pathStyle"> {
  pathStyle: "windows" | "posix" | "unknown";
}

export const fsApi = {
  roots: async (sessionId: string, signal?: AbortSignal) => {
    const result = await invoke<IPCOutput<"fs_roots">>("fs_roots", { sessionId }, signal);
    noteFsRoots(sessionId, result);
    return {
      ...result,
      pathStyle: result.pathStyle as FileRootsDto["pathStyle"],
      roots: result.roots.map((root) => normEntryPath(root, result.pathStyle)),
      homePath: result.homePath == null ? null : normFsPath(result.homePath, result.pathStyle),
    };
  },
  // Aborting signal gives the listing up, on the backend too.
  list: async (sessionId: string, path: string, signal?: AbortSignal) => {
    const list = await invoke<IPCOutput<"fs_list">>("fs_list", { sessionId, path }, signal);
    const pathStyle = cachedFsRoots(sessionId)?.pathStyle;
    return list.map((entry) => normEntryPath(entry, pathStyle));
  },
  read: (sessionId: string, path: string, maxBytes?: number) =>
    call("fs_read", {
      sessionId,
      path,
      maxBytes,
    }),
  readRange: (sessionId: string, path: string, offset: number, maxBytes?: number) =>
    call("fs_read_range", {
      sessionId,
      path,
      offset,
      maxBytes,
    }),
  // write replaces the file; with expected it only replaces the version the caller read and fails with a conflict otherwise.
  write: (
    sessionId: string,
    path: string,
    contentBase64: string,
    backup = false,
    taskId?: string,
    attemptId?: string,
    expected?: { size: number; sha256: string },
  ) =>
    call("fs_write", {
      args: {
        sessionId,
        path,
        contentBase64,
        backup,
        taskId,
        attemptId,
        ...(expected ? { expectedSize: expected.size, expectedSha256: expected.sha256 } : {}),
      },
    }) as Promise<void>,
  // watch replaces the directories one watcher follows and renews its lease; unwatch drops the watcher.
  watch: (sessionId: string, watcherId: string, dirs: string[]) => call("fs_watch", { sessionId, watcherId, dirs }),
  unwatch: (sessionId: string, watcherId: string) => call("fs_unwatch", { sessionId, watcherId }) as Promise<unknown>,
  // create makes one empty file and fails with a conflict when anything already exists at the path.
  create: (sessionId: string, path: string) =>
    call("fs_create", { sessionId, path }) as Promise<void>,
  mkdir: (sessionId: string, path: string) =>
    call("fs_mkdir", { sessionId, path }) as Promise<void>,
  // mkdirPrivate creates one directory exclusively with mode 0700 and fails when anything already exists at the path.
  mkdirPrivate: (sessionId: string, path: string) =>
    call("fs_mkdir_private", { sessionId, path }) as Promise<void>,
  rename: (sessionId: string, from: string, to: string) =>
    call("fs_rename", { sessionId, from, to }) as Promise<void>,
  delete: (sessionId: string, path: string, isDir: boolean) =>
    call("fs_delete", { sessionId, path, isDir }) as Promise<void>,
  chmod: (sessionId: string, path: string, mode: number) =>
    call("fs_chmod", { sessionId, path, mode }) as Promise<void>,
  checksum: (sessionId: string, path: string, algo?: string) =>
    call("fs_checksum", { sessionId, path, algo }),
  upload: (
    sessionId: string,
    localPath: string,
    remotePath: string,
    resume?: boolean,
    taskId?: string,
    attemptId?: string,
  ) => call("fs_upload", { sessionId, localPath, remotePath, resume, taskId, attemptId }),
  uploadBegin: (args: {
    sessionId: string;
    remotePath: string;
    totalSize: number;
    chunkSize?: number;
    taskId: string;
    attemptId: string;
  }) => call("fs_upload_begin", args),
  uploadChunk: (args: {
    sessionId: string;
    uploadId: string;
    taskId: string;
    attemptId: string;
    index: number;
    size: number;
    sha256: string;
    contentBase64: string;
  }) => call("fs_upload_chunk", args),
  uploadCommit: (args: { sessionId: string; uploadId: string; taskId: string; attemptId: string }) =>
    call("fs_upload_commit", args),
  uploadAbort: (args: { sessionId: string; uploadId: string; taskId: string; attemptId: string }) =>
    call("fs_upload_abort", args) as Promise<void>,
  download: (
    sessionId: string,
    remotePath: string,
    localPath: string,
    resume?: boolean,
    taskId?: string,
    attemptId?: string,
  ) => call("fs_download", { sessionId, remotePath, localPath, resume, taskId, attemptId }),
  packDownload: (sessionId: string, remotePath: string, localPath: string, taskId?: string, attemptId?: string) =>
    call("fs_pack_download", { sessionId, remotePath, localPath, taskId, attemptId }),
  cancel: (taskId: string, attemptId?: string) => call("fs_cancel", { taskId, attemptId }),
  // Deletes what a failed or cancelled transfer left for a resume.
  discardTransfer: (taskId: string) => call("fs_transfer_discard", { taskId }),
  extract: (sessionId: string, path: string) =>
    call("fs_extract", { sessionId, path }),
};

export type LocalHelperStatus = import("./generated/types").LocalHelperStatusDTO;
export type LocalTerminalMode = "durable" | "regular";

// The local helper runs local terminals detached from the app so they survive it. restart replaces a
// helper of another build and ends its sessions, so it takes the consent token the user confirmed.
export const localHelperApi = {
  status: () => call("local_helper_status") as Promise<LocalHelperStatus>,
  restart: (consentToken: string) => call("local_helper_restart", { consentToken }) as Promise<LocalHelperStatus>,
  retry: () => call("local_helper_retry") as Promise<LocalHelperStatus>,
  // Ends a component that runs but cannot be reached, with every terminal in it; the token names that process and
  // the terminals the user agreed to end.
  endUnreachable: (consentToken: string) => call("local_helper_end_unreachable", { consentToken }) as Promise<LocalHelperStatus>,
  // The device's choice for new local terminals; the backend applies it to every local terminal it creates.
  getMode: () => call("local_helper_mode_get").then((value) => (value as { mode: LocalTerminalMode }).mode),
  setMode: (mode: LocalTerminalMode) => call("local_helper_mode_set", { mode }).then((value) => (value as { mode: LocalTerminalMode }).mode),
  // Exposure lets the linked server account's browsers and phones reach this desktop's local terminals; it is off
  // until the user turns it on.
  getExposure: () => call("local_helper_expose_get") as Promise<LocalHelperExposure>,
  setExposure: (enabled: boolean) => call("local_helper_expose_set", { enabled }) as Promise<LocalHelperExposure>,
};

export type LocalHelperExposure = import("./generated/types").LocalHelperExposureDTO;

export type LocalFolderFileDto = import("./generated/types").LocalFolderFileDTO;
export type LocalFolderListDto = import("./generated/types").LocalFolderListDTO;

// Desktop-only commands (not registered in the server assembly): enumerate and read a local
// folder picked via the native folder dialog, giving folder upload real OS paths, and save
// files a remote desktop copied into a picked local folder.
export const localFileApi = {
  listFolder: (path: string) => call("local_folder_list", { path }),
  // Grants access to a picked download folder; listDirs/createDirs only accept paths below the returned root.
  authorizeFolder: (path: string) => call("local_folder_authorize", { path }),
  // Lists the entries of download target folders; a missing folder comes back with kind "missing", a link as "symlink".
  listDirs: (token: string, paths: string[]) => call("local_folder_entries", { token, paths }),
  // Creates download target folders with their parents and reports each folder that failed.
  createDirs: (token: string, paths: string[]) => call("local_folder_create", { token, paths }),
  read: (path: string, maxBytes?: number) =>
    call("local_file_read", {
      path,
      maxBytes,
    }),
  readRange: (path: string, offset: number, maxBytes?: number) =>
    call("local_file_read_range", { path, offset, maxBytes }),
  // Saves bytes under a picked local path; an existing entry is reported (exists) and left alone.
  write: (path: string, contentBase64: string) => call("local_file_write", { path, contentBase64 }),
  // Sends one part of a file; the last part makes it appear. Use writeLocalBytes (localFileWrite.ts).
  writePart: (args: { path: string; part: string; offset: number; contentBase64: string; last: boolean; abort?: boolean }) =>
    call("local_file_write_part", args),
  // Records a complete mobile save, so that it is published even if this page goes away, and returns its path.
  saveReady: (path: string, name: string) => call("local_file_save_ready", { path, name }),
  // Lists the Android saves that still have to be published.
  pendingSaves: () => call("local_file_save_pending"),
  // Forgets an Android save; remove also deletes the file.
  settleSave: (path: string, remove: boolean) => call("local_file_save_settle", { path, remove }),
  // Forgets an Android download this device cannot publish and returns the free name it got in the app folder.
  releaseSave: (path: string) => call("local_file_save_release", { path }),
  // Deletes the copy the Android document picker made of a chosen file; any other path is left alone.
  discardPicked: (path: string) => call("local_file_discard_picked", { path }),
  // Opens the native iOS share sheet for a file inside the app download directory.
  share: (path: string) => call("local_file_share", { path }),
  // Puts a PNG on the system clipboard (macOS and Linux desktop), where the webview cannot write images itself.
  writeClipboardImage: (pngBase64: string) => call("clipboard_write_image", { pngBase64 }),
};

export type LocalShellProfile = import("./generated/types").ShellProfile;

// Shells a local asset can run on the host that runs local terminals (the desktop, or a single-user server);
// a multi-user server refuses it like local assets themselves.
export const localShellApi = {
  profiles: () => call("local_shell_profiles"),
};

export const mountApi = {
  capability: () => call("mount_capability"),
  list: (options: { sessionId: string; forceRefresh?: boolean }) =>
    call("mount_list", options),
  create: (args: {
    sessionId: string;
    remotePath: string;
    localPoint: string;
    username?: string;
    password?: string;
  }) => call("mount_create", { args }),
  remove: (localPoint: string, sessionId?: string) =>
    call("mount_remove", { localPoint, sessionId }) as Promise<void>,
};

export interface ContainerSummary {
  id: string;
  name: string;
  image: string;
  state: string;
  status: string;
  ports: string;
  composeProject: string | null;
  composeService?: string | null;
}

export interface ImageSummary {
  id: string;
  repository: string;
  tag: string;
  size: string;
  createdSince: string;
}

export type ComposeStack = import("./generated/types").ComposeStack;

export interface ComposeOverview {
  cli?: "docker compose" | "docker-compose";
  available: boolean;
  message?: string;
  stacks: ComposeStack[];
}

export type DockerProductionConfirmation = Omit<
  import("./generated/types").DockerProductionConfirmation,
  "confirmed"
> & { confirmed: true };

export interface DiskCategory {
  kind: "images" | "containers" | "volumes" | "buildCache";
  total: number;
  active: number;
  sizeBytes: number;
  reclaimableBytes: number;
}

export interface DockerContainerUse {
  id: string;
  name: string;
}

export interface DockerDiskUsage {
  categories: DiskCategory[];
  images: {
    id: string;
    repository: string;
    tag: string;
    containers: number;
    sizeBytes: number;
    uniqueSizeBytes: number;
  }[];
  containers: { id: string; name: string; image: string; status: string; sizeBytes: number }[];
  volumes: {
    name: string;
    driver: string;
    links: number;
    sizeBytes: number;
    containers: DockerContainerUse[];
  }[];
  networks: {
    id: string;
    name: string;
    driver: string;
    scope: string;
    builtin: boolean;
    containers: DockerContainerUse[];
  }[];
  buildCache: { id: string; type: string; sizeBytes: number; shared: boolean }[];
}

export type DockerPruneKind = "containers" | "images" | "volumes" | "networks" | "buildCache";
export interface DockerPruneItem {
  kind: DockerPruneKind;
  id: string;
  name: string;
  bytes: number;
}
export interface DockerPrunePreview {
  token: string;
  digest: string;
  expiresAt: number;
  items: DockerPruneItem[];
  totalBytes: number;
}
export interface DockerPruneResult {
  items: { item: DockerPruneItem; output?: string; error?: string }[];
  freedBytes: number;
}

export type ComposeRedeployPrepareRequest = {
  sessionId: string;
  project: string;
  path: string;
  baseContentBase64: string;
  contentBase64: string;
  // The command the user saw in the confirmation; the server rejects the request when its own command differs.
  confirmedCommand?: string;
  productionConfirmation?: DockerProductionConfirmation;
};

export type ComposeRedeployAttachRequest = {
  sessionId: string;
  project: string;
  path: string;
  ticket: string;
  channel: unknown;
};

export const dockerApi = {
  overview: (sessionId: string) =>
    call("docker_overview", { sessionId }) as Promise<{
      containers: ContainerSummary[];
      hostStats: Record<string, number>;
    }>,
  ps: (sessionId: string) => call("docker_ps", { sessionId }) as Promise<ContainerSummary[]>,
  logsAttach: (
    sessionId: string,
    containerId: string,
    tail: number,
    channel: unknown,
    options?: { timestamps?: boolean },
  ) =>
    call("docker_logs_attach", {
      sessionId,
      containerId,
      tail,
      channel,
      ...(options?.timestamps ? { timestamps: true } : {}),
      clientId: clientId(),
    }),
  execAttach: (
    sessionId: string,
    containerId: string,
    cols: number,
    rows: number,
    channel: unknown,
    cmd?: string,
  ) =>
    call("docker_exec_attach", {
      args: { sessionId, containerId, cmd, cols, rows, clientId: clientId() },
      channel,
    }),
  action: (sessionId: string, containerId: string, action: string, newName?: string) =>
    call("docker_action", { args: { sessionId, containerId, action, newName } }) as Promise<void>,
  images: (sessionId: string) => call("docker_images", { sessionId }) as Promise<ImageSummary[]>,
  imagePull: (sessionId: string, image: string) =>
    call("docker_image_pull", { sessionId, image }),
  imageRemove: (sessionId: string, image: string, force?: boolean) =>
    call("docker_image_remove", { sessionId, image, force }) as Promise<void>,
  inspect: (sessionId: string, containerId: string) =>
    call("docker_inspect", { sessionId, containerId }),
  stats: (sessionId: string) => call("docker_stats", { sessionId }),
  containerListDir: (sessionId: string, containerId: string, path: string) =>
    call("docker_container_list_dir", { sessionId, containerId, path }),
  composeStacks: (sessionId: string) =>
    call("docker_compose_stacks", { sessionId }) as Promise<ComposeOverview>,
  composeAction: (
    sessionId: string,
    project: string,
    action: "up" | "down" | "restart" | "pull",
    productionConfirmation?: DockerProductionConfirmation,
  ) =>
    call("docker_compose_action", {
      sessionId,
      project,
      action,
      ...(productionConfirmation ? { productionConfirmation } : {}),
    }),
  composeLogsAttach: (sessionId: string, project: string, tail: number, channel: unknown) =>
    call("docker_compose_logs_attach", { sessionId, project, tail, channel, clientId: clientId() }),
  composeRedeployPrepare: (request: ComposeRedeployPrepareRequest) =>
    call("docker_compose_redeploy_prepare", request) as Promise<{ ticket: string; contentHash: string; command: string }>,
  composeRedeployAttach: (request: ComposeRedeployAttachRequest) => {
    const { channel, ...body } = request;
    return call("docker_compose_redeploy_attach", { ...body, channel, clientId: clientId() });
  },
  diskUsage: (sessionId: string) =>
    call("docker_disk_usage", { sessionId }) as Promise<DockerDiskUsage>,
  prunePreview: (sessionId: string, kinds: DockerPruneKind[]) =>
    call("docker_prune_preview", { sessionId, kinds }) as Promise<DockerPrunePreview>,
  prune: (
    sessionId: string,
    token: string,
    digest: string,
    productionConfirmation?: DockerProductionConfirmation,
  ) =>
    call("docker_prune", {
      sessionId,
      token,
      digest,
      ...(productionConfirmation ? { productionConfirmation } : {}),
    }) as Promise<DockerPruneResult>,
  reclaimable: (sessionId: string) =>
    call("docker_reclaimable", { sessionId }) as Promise<{
      totalBytes: number;
      categories: DiskCategory[];
    }>,
};

export interface QueryResult {
  columns: string[];
  rows: unknown[][];
  rowsAffected: number;
  durationMs: number;
  truncated: boolean;
  error: string | null;
}

export interface TableColumn {
  name: string;
  type: string;
  nullable: boolean;
  key: string;
  default: string | null;
  extra: string;
}

export interface TableIndex {
  name: string;
  unique: boolean;
  column: string;
  seq: number;
}

export interface TableDescribe {
  columns: TableColumn[];
  indexes: TableIndex[];
}

export const remoteDesktopApi = {
  prepare: (assetId: string, automatic = false) =>
    call("remotedesktop_prepare", automatic ? { assetId, automatic } : { assetId }),
  releaseSecret: (ticket: string) => call("remotedesktop_release_secret", { ticket }),
  setPassword: (ticket: string, password: string) => call("remotedesktop_set_password", { ticket, password }),
  certificate: (assetId: string) => call("remotedesktop_certificate", { assetId }),
  trustCertificate: (assetId: string, fingerprint: string) => call("remotedesktop_trust_certificate", { assetId, fingerprint }),
  list: () => call("remotedesktop_list"),
  close: (connId: string) => call("remotedesktop_close", { connId }),
};

export const wakeApi = {
  wake: (assetId: string) => call("wake_asset", { assetId }),
};

export const dbApi = {
  connect: (assetId: string) => call("db_connect", { args: { assetId } }),
  disconnect: (connId: string) => call("db_disconnect", { connId }) as Promise<void>,
  schemas: (connId: string) => call("db_schemas", { connId }),
  tables: (connId: string, schema?: string) => call("db_tables", { connId, schema }),
  columns: (connId: string, table: string, schema?: string) =>
    call("db_columns", { connId, table, schema }) as Promise<TableDescribe>,
  query: (connId: string, sql: string, timeoutMs?: number) =>
    call("db_query", { connId, sql, timeoutMs }) as Promise<QueryResult>,
  redisScan: (connId: string, cursor?: number, pattern?: string, count?: number) =>
    call("redis_scan", { connId, cursor, pattern, count }),
  redisInspect: (connId: string, key: string) =>
    call("redis_inspect", { connId, key }) as Promise<import("./types").RedisKeyViewDto>,
  redisCommand: (connId: string, args: string[]) => call("redis_command", { connId, args }),
  redisSetTtl: (connId: string, key: string, seconds: number) =>
    call("redis_set_ttl", { connId, key, seconds }) as Promise<void>,
};

export type AiPermissionMode = "read_only" | "read_write" | "silent" | "full_access";

export interface AiPermissionConfig {
  mode: AiPermissionMode;
  dangerRules: string[];
}

// The permission that applies to a scope: the global mode, or an explicit override stored for the scope's host.
export interface AiPermissionState {
  config: AiPermissionConfig;
  globalMode: AiPermissionMode;
  hostMode?: AiPermissionMode;
  // The scope names a host, so an override can be set for it.
  hostResolved: boolean;
  source: "global" | "host";
}

export type AiDecision = "allow" | "allow_session" | "allow_persistent" | "deny";

export interface AiConfirmationInput {
  jobId: string;
  callId: string;
  nonce: string;
  decision: AiDecision;
  // EnvironmentNames are the actual environment names the user typed back
  // for a production-classified target; they are validated against the
  // challenge's required names at resume and are never auto-echoed.
  environmentNames?: string[];
}

export interface AiAnswerInput {
  jobId: string;
  callId: string;
  nonce: string;
  text: string;
}

export interface TakeoverRunResult {
  jobId: string;
  token: string;
}

/** Where a takeover stands: "pausing" until the AI reaches a safe point, "confirm" while it waits for the user. */
export type TakeoverPhase = "idle" | "running" | "pausing" | "paused" | "confirm" | "inactive";

export interface TakeoverStatus {
  active: boolean;
  jobId?: string;
  phase: TakeoverPhase;
}

export const aiApi = {
  // compactConversation folds the conversation's history into one saved summary.
  compactConversation: (conversationId: string) =>
    call<{ messages: number }>("ai_conversation_compact", { conversationId }),
  chat: (
    args: {
      conversationId?: string;
      scope: Record<string, unknown>;
      message: string;
      selection?: string;
      images?: string[];
      refs?: { kind: string; id: string; label: string; path?: string; sessionId?: string; text?: string }[];
      planMode?: boolean;
      // modelProfileId runs this message with a profile other than the default one.
      modelProfileId?: string;
      // privacy is the chat tab's temporary redaction choice; absent follows the profile and the global setting.
      privacy?: "on" | "off";
      channel: unknown;
    },
  ) => {
    const { channel, ...body } = args;
    // The interface language is the reply fallback when a message has no clear language.
    return call<{ jobId: string; conversationId: string }>("ai_chat", { args: { ...body, locale: getLocale() }, channel });
  },
  getPermission: (scope?: Record<string, unknown>) =>
    call<AiPermissionConfig>("ai_get_permission", scope ? { scope } : {}),
  permissionState: (scope?: Record<string, unknown>) =>
    call<AiPermissionState>("ai_permission_state", scope ? { scope } : {}),
  // Without options the configuration is the global one, whatever the scope; hostOnly stores the mode for the
  // scope's host only and followGlobal removes that host's override.
  setPermission: (
    config: AiPermissionConfig,
    scope?: Record<string, unknown>,
    options?: { hostOnly?: boolean; followGlobal?: boolean },
  ) =>
    call<AiPermissionState>("ai_set_permission", {
      config,
      ...(scope ? { scope } : {}),
      ...(options?.hostOnly ? { hostOnly: true } : {}),
      ...(options?.followGlobal ? { followGlobal: true } : {}),
    }),
  cancel: (jobId: string) => call<void>("ai_cancel", { jobId }),
  steer: (jobId: string, message: string) => call<void>("ai_steer", { jobId, message }),
  editResend: (conversationId: string, messageId: string) =>
    call<void>("ai_edit_resend", { conversationId, messageId }),
  confirm: (input: AiConfirmationInput, channel?: unknown) =>
    call<void>("ai_confirm", { ...input, ...(channel === undefined ? {} : { channel }) }),
  answer: (input: AiAnswerInput, channel?: unknown) =>
    call<void>("ai_answer", { ...input, ...(channel === undefined ? {} : { channel }) }),
  hitlSnapshot: (jobId: string) =>
    call<import("./types").AiHitlSnapshotDto>("ai_hitl_snapshot", { jobId }),
  hitlEvents: (jobId: string, afterSeq: number) =>
    call<import("./types").AiHitlEventDto[]>("ai_hitl_events", { jobId, afterSeq }),
  runs: (conversationId: string, limit?: number) =>
    call<import("./types").AiRunDto[]>("ai_run_list", { conversationId, limit }),
  run: (jobId: string) =>
    call<import("./types").AiRunDto>("ai_run_get", { jobId }),
  runEvents: (jobId: string, afterSeq: number, limit?: number) =>
    call<import("./types").AiRunEventDto[]>("ai_run_events", { jobId, afterSeq, limit }),
  models: () => call<string[]>("ai_models"),
  presets: () => call<string[]>("ai_presets"),
  takeoverEnter: (tabId: string) => call<{ token: string }>("ai_takeover_enter", { tabId }),
  takeoverExit: (tabId: string, token: string, reason?: string) =>
    call<void>("ai_takeover_exit", { tabId, token, reason }),
  takeoverRun: (args: {
    tabId: string;
    token: string;
    instruction: string;
    allowWrite: boolean;
    channel: unknown;
  }): Promise<TakeoverRunResult> => {
    const { channel, ...body } = args;
    return call<TakeoverRunResult>("ai_takeover_run", { ...body, locale: getLocale(), channel });
  },
  takeoverConfirm: (input: AiConfirmationInput) => call<void>("ai_takeover_confirm", { ...input }),
  takeoverCancel: (jobId: string) => call<void>("ai_takeover_cancel", { jobId }),
  takeoverPause: (tabId: string, token: string) =>
    call<{ phase: TakeoverPhase }>("ai_takeover_pause", { tabId, token }),
  takeoverStatus: (tabId: string, token: string) =>
    call<TakeoverStatus>("ai_takeover_status", { tabId, token }),
  takeoverResume: (args: {
    tabId: string;
    token: string;
    jobId: string;
    channel: unknown;
  }): Promise<TakeoverRunResult> => {
    const { channel, ...body } = args;
    return call<TakeoverRunResult>("ai_takeover_resume", { ...body, locale: getLocale(), channel });
  },
  conversationList: () =>
    call<import("./types").ConversationDto[]>("ai_conversation_list"),
  conversationDelete: (id: string) => call<void>("ai_conversation_delete", { id }),
  conversationRetitle: (conversationId: string) =>
    call<string>("ai_conversation_retitle", { conversationId }),
  conversationCreate: (title?: string) =>
    call<import("./types").ConversationDto>("ai_conversation_create", { title }),
  messages: (conversationId: string) =>
    call<import("./types").MessageDto[]>("ai_messages", { conversationId }),
  conversationOverview: (request: import("./types").AiConversationFilter & { offset?: number; limit?: number }) =>
    call<import("./types").AiConversationOverviewDto>("ai_conversation_overview", request),
  conversationApprovals: (conversationId: string) =>
    call<import("./types").AiConversationApprovalDto[] | null>("ai_conversation_approvals", { conversationId }).then((v) => v ?? []),
  conversationExport: (request: import("./types").AiConversationExportRequest) =>
    call<import("./types").AiConversationExportResult>("ai_conversation_export", request),
};

import type { AiUsageSummaryRow, ModelProfile, ModelProfilesView, ProviderTestResult } from "./types";
import { t } from "../i18n";
export type { AiUsageSummaryRow, ModelProfile, ModelProfilesView, ProviderTestResult };

export const modelApi = {
  overview: () =>
    call<ModelProfilesView | null>("ai_model_profiles").then(
      (v) => v ?? { profiles: [], activeId: null },
    ),
  save: (profile: ModelProfile) => call<ModelProfile>("ai_model_save", { profile }),
  remove: (id: string) => call<void>("ai_model_delete", { id }),
  activate: (id: string) => call<void>("ai_model_activate", { id }),
  // duplicate saves a copy of a profile, its API key included, and returns the copy.
  duplicate: (id: string, name: string) => call<ModelProfile>("ai_model_duplicate", { id, name }),
  test: (id: string) => call<import("./types").ProviderTestResult>("ai_test_provider", { id }),
  refresh: (profile: ModelProfile) =>
    call<import("./types").ModelListDto>("ai_model_refresh", { profile }),
  presets: () => call<string[] | null>("ai_presets").then((v) => v ?? []),
  preset: (name: string) => call<ModelProfile>("ai_model_preset", { preset: name }),
  usageSummary: () =>
    call<AiUsageSummaryRow[] | null>("ai_usage_summary").then((v) => v ?? []),
  circuitStatus: (id: string) =>
    call<import("./types").AiCircuitStatusDto>("ai_circuit_status", { id }),
};

export interface VaultStatus {
  initialized: boolean;
  mode: "not_init" | "dpapi" | "master";
  unlocked: boolean;
  autoLockMinutes: number;
  passwordless: boolean;
  systemProtection: boolean;
  // True when the server manages the vault.
  managed: boolean;
}

export interface CredentialUsedBy {
  id: string;
  name: string;
  kind: string;
}

export type CredentialSource = "inline" | "file";

export interface Credential {
  id: string;
  name: string;
  kind: string;
  createdAt: number;
  updatedAt: number;
  usedBy: CredentialUsedBy[];
  source: CredentialSource | null;
  refPath: string | null;
  hasPassphrase: boolean;
}

export interface RevealedCredential {
  kind: string;
  value: string;
  source: CredentialSource | null;
  refPath: string | null;
  passphrase: string | null;
}

export const vaultApi = {
  status: () => call("vault_status") as Promise<VaultStatus>,
  initMaster: (password: string) => call("vault_init_master", { password }) as Promise<void>,
  initDpapi: (password = "") => call("vault_init_dpapi", { password }) as Promise<void>,
  unlock: (password: string) => call("vault_unlock", { password }) as Promise<void>,
  lock: () => call("vault_lock") as Promise<void>,
  setAutoLock: (minutes: number) => call("vault_set_autolock", { minutes }) as Promise<void>,
  changePassword: (oldPassword: string, newPassword: string) =>
    call("vault_change_password", { oldPassword, newPassword }) as Promise<void>,
  setCredential: (
    name: string,
    kind: string,
    secret: string,
    extra: { id?: string; source?: CredentialSource; passphrase?: string } = {},
  ) =>
    call("vault_set_credential", {
      args: {
        id: extra.id,
        name,
        kind,
        secret,
        source: extra.source,
        passphrase: extra.passphrase,
      },
    }) as Promise<{ id: string }>,
  listCredentials: () => call("vault_list_credentials") as Promise<Credential[]>,
  deleteCredential: (id: string) => call("vault_delete_credential", { id }) as Promise<void>,
  revealCredential: (id: string) => call("vault_reveal_credential", { id }) as Promise<RevealedCredential>,
  updateCredential: (
    id: string,
    patch: {
      name?: string;
      secret?: string;
      source?: CredentialSource;
      passphrase?: string;
    },
  ) => call("credential_update", { args: { id, ...patch } }) as Promise<void>,
  generateKey: (
    name: string,
    algorithm?: "ed25519" | "ecdsa" | "rsa",
    passphrase?: string,
    options?: { bits?: number; comment?: string },
  ) =>
    call("vault_generate_key", {
      args: { name, algorithm, passphrase, ...options },
    }) as Promise<import("./types").GeneratedKeyDto>,
};

export type SshImportClientSource = "putty" | "mobaxterm" | "xshell" | "securecrt";
export type SshImportSource = "ssh-config" | "termius" | "ssh-home" | SshImportClientSource;
export type SshImportItemAction = "import" | "overwrite" | "skip";

export const sshImportApi = {
  // text is pasted or uploaded OpenSSH config (source "ssh-config"); it replaces path and reads no file.
  preview: (args: { source: SshImportSource; path?: string; text?: string; confirmed?: boolean }) =>
    call("ssh_import_preview", { args }) as Promise<import("./types").SshImportPreviewDto>,
  apply: (args: {
    source: SshImportSource;
    path?: string;
    confirmed?: boolean;
    groupId?: string;
    tags?: string;
    hosts: { id: string; action: SshImportItemAction }[];
    keys: { id: string; action: SshImportItemAction }[];
    text?: string;
    // copyKeys stores key file content in the vault; keyPassphrases maps key ids to passphrases of encrypted keys.
    copyKeys?: boolean;
    keyPassphrases?: Record<string, string>;
  }) => call("ssh_import_apply", { args }) as Promise<import("./types").SshImportApplyDto>,
};

export type ForwardSpec = import("./types").ForwardSpecDto & { listenHost?: string; temporary?: boolean };

export const forwardApi = {
  env: (): Promise<import("./types").ForwardEnvDto> => call("forward_env"),
  create: (sessionId: string, listenPort: number, targetHost: string, targetPort: number) =>
    call("forward_create", {
      sessionId,
      listenPort,
      targetHost,
      targetPort,
    }) as Promise<ForwardSpec>,
  // Listens on 127.0.0.1 with a system-assigned port and is removed when the session ends.
  createTemporary: (sessionId: string, targetHost: string, targetPort: number) =>
    call("forward_create", {
      sessionId,
      listenPort: 0,
      targetHost,
      targetPort,
      temporary: true,
    }) as Promise<ForwardSpec>,
  createSocks: (sessionId: string, listenPort: number, acknowledgeRisk = false) =>
    call("forward_create_socks", {
      sessionId,
      listenPort,
      ...(acknowledgeRisk ? { acknowledgeRisk: true } : {}),
    }) as Promise<ForwardSpec>,
  createRemote: (
    sessionId: string,
    bindHost: string,
    bindPort: number,
    targetHost: string,
    targetPort: number,
    acknowledgeRisk = false,
  ) =>
    call("forward_create_remote", {
      sessionId,
      bindHost,
      bindPort,
      targetHost,
      targetPort,
      ...(acknowledgeRisk ? { acknowledgeRisk: true } : {}),
    }) as Promise<ForwardSpec>,
  // Forwards a local port to a Kubernetes pod or service port; listenPort 0 lets the system choose.
  // A production cluster answers with a kube_production_confirmation challenge; confirmation answers it.
  createKube: (args: { target: import("./generated/types").KubeTarget; listenHost: string; listenPort: number; acknowledgeRisk?: boolean; confirmation?: unknown }) =>
    call("forward_create_kube", args) as Promise<ForwardSpec>,
  list: () => call("forward_list") as Promise<ForwardSpec[]>,
  retry: (id: string, sessionId?: string, confirmation?: unknown) => call("forward_retry", {
    id,
    ...(sessionId ? { sessionId } : {}),
    ...(confirmation === undefined ? {} : { confirmation }),
  }) as Promise<ForwardSpec>,
  remove: (id: string) => call("forward_remove", { id }) as Promise<void>,
};

export const syncApi = {
  digest: () => call("sync_digest") as Promise<import("./types").SyncDigest>,

  exportAssets: (assetIds: string[], withCreds: boolean) =>
    call("sync_export", { args: { assetIds, withCreds } }) as Promise<import("./types").SyncBundle>,

  importBundle: (bundle: import("./types").SyncBundle, force: boolean) =>
    call("sync_import", { args: { bundle, force } }) as Promise<import("./types").ImportReport>,

  readBundleFile: (path: string, password?: string) =>
    call("sync_bundle_read", {
      args: { path, password } as import("./generated/types").BundleFileRequest,
    }),

  writeBundleFile: (path: string, content: string, password?: string) =>
    call("sync_bundle_write", {
      args: { path, content, password },
    }) as Promise<import("./types").SyncBundleWriteResult>,

  linkGet: () => call("sync_link_get") as Promise<import("./types").AccountLink>,
  linkSet: (patch: import("./types").AccountLinkPatch) =>
    call("sync_link_set", {
      args: patch as unknown as import("./generated/types").LinkPatch,
    }) as Promise<import("./types").AccountLink>,

  status: () => call("sync_status") as Promise<import("./types").SyncStatus>,
  /** user: the user asked for the round, so it also signs in while the app waits after a refused password. */
  wake: (user = false) => ignoreResult(call("sync_wake", { user })),

  applyObjects: (objects: import("./types").SyncApplyObject[]) =>
    call("sync_apply_objects", { args: { objects } }) as Promise<import("./types").SyncApplyResult>,

  recordBases: (objects: import("./types").SyncApplyObject[]) =>
    call("sync_record_bases", { args: { objects } }) as Promise<import("./types").SyncRecordBasesResult>,

  collectAssets: (includeDeleted: boolean, afterId?: string, limit?: number) =>
    call("sync_collect_assets", {
      args: { includeDeleted, afterId, limit },
    }) as Promise<import("./types").SyncCollectAssetsResult>,

  collectTombstones: (afterId?: string, limit?: number) =>
    call("sync_collect_tombstones", {
      args: { afterId, limit },
    }) as Promise<import("./types").SyncCollectTombstonesResult>,

  collectCredentials: (revealSecrets: boolean, afterId?: string, limit?: number) =>
    call("sync_collect_credentials", {
      args: { revealSecrets, afterId, limit },
    }) as Promise<import("./types").SyncCollectCredentialsResult>,

  collectKnownHosts: (afterId?: string, limit?: number) =>
    call("sync_collect_known_hosts", {
      args: { afterId, limit },
    }) as Promise<import("./types").SyncCollectKnownHostsResult>,

  collectAIProfiles: (revealSecrets: boolean, afterId?: string, limit?: number) =>
    call("sync_collect_ai_profiles", {
      args: { revealSecrets, afterId, limit },
    }) as Promise<import("./types").SyncCollectAIProfilesResult>,

  collectAIPermission: () =>
    call("sync_collect_ai_permission") as Promise<import("./types").SyncCollectAIPermission>,

  collectAIGrants: () => call("sync_collect_ai_grants") as Promise<import("./types").SyncCollectAIGrants>,

  collectPreferences: () => call("sync_collect_preferences") as Promise<import("./types").SyncCollectPreference[]>,
  collectKindObjects: (kind: string, revealSecrets = false) =>
    call("sync_collect_kind_objects", { args: revealSecrets ? { kind, revealSecrets } : { kind } }) as Promise<import("./types").SyncCollectKindObjectsResult>,
  cronBoundJobs: () => call("sync_cron_bound_jobs") as Promise<import("./types").SyncCronBoundJobs>,
  cronForeignList: () => call("sync_cron_foreign_list") as Promise<import("./types").SyncForeignCronJob[]>,
  cronForeignRemove: (id: string) => call("sync_cron_foreign_remove", { args: { id } }),
  cronForeignAdopt: (id: string, target: { assetId?: string; console?: boolean } = {}) => call("sync_cron_foreign_adopt", { args: { id, ...target } }),

  preferencesGet: () => call("sync_preferences_get") as Promise<import("./types").PreferenceScopeView>,

  preferencesUpdate: (update: { set?: Record<string, unknown>; clear?: string[] }) =>
    call("sync_preferences_set", {
      args: update as import("./generated/types").PreferenceUpdate,
    }) as Promise<import("./types").PreferenceScopeView>,

  kindOptInGet: () => call("sync_kind_opt_in_get") as Promise<import("./types").SyncKindOptIn>,

  kindOptInSet: (patch: Partial<import("./types").SyncKindOptIn>) =>
    call("sync_kind_opt_in_set", { args: patch }) as Promise<import("./types").SyncKindOptIn>,
};
