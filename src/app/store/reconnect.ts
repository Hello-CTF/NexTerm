import { sessionApi, type SessionInfo } from "../../ipc/commands";
import { describeError, ownError, ownText } from "../../ui/errorText";
import { confirmHostKeyIfNeeded } from "../hostKeys";
import { captureConnectionAttempt, currentConnectionEpoch, settleWorkspaceConnectionOutcome } from "./connection";
import { sessionStatusEvidence, sessionStatusText } from "./sessionStatus";
import type { SessionReconnectError, SessionRuntimeInfo, Workspace } from "./types";
import { useUi } from "./useUi";
import { reconnectRestoredWorkspace } from "./workspaceRestore";
import { t } from "../../i18n";

const inflightReconnects = new Map<string, { promise: Promise<SessionInfo | null>; automatic: boolean }>();

// SESSION_RECONNECT_WAIT_MS aligns with the backend reconnect lifecycle: internal/session defaults to 10 attempts with
// backoff 1/2/4/8/16/30s (181s total), each SSH dial defaults to 15s, so 6 minutes covers the worst case;
// terminal connected/failed states end the wait early, the timeout is only a fallback.
export const SESSION_RECONNECT_WAIT_MS = 360_000;

export function isSessionReconnectPending(sessionId: string): boolean {
  return inflightReconnects.has(JSON.stringify([useUi.getState().workspaceRuntimeEpoch, sessionId]));
}

export function isAutomaticReconnectPending(sessionId: string): boolean {
  return inflightReconnects.get(JSON.stringify([useUi.getState().workspaceRuntimeEpoch, sessionId]))?.automatic ?? false;
}

// dropGoneSession handles a reconnect the backend refused with not_found. When its session list confirms the session is
// gone, the stale record leaves the store and the caller connects anew; a record kept here would send every later
// reconnect to the same missing session. The list decides, because a deleted asset is also reported as not_found.
export async function dropGoneSession(sessionId: string, error: unknown, isCurrent: () => boolean): Promise<boolean> {
  if ((error as { code?: string } | null)?.code !== "not_found") return false;
  let list: SessionInfo[];
  try {
    list = await sessionApi.list();
  } catch {
    return false;
  }
  if (!isCurrent() || list.some((item) => item.id === sessionId)) return false;
  const state = useUi.getState();
  state.setSessions(state.sessions.filter((item) => item.id !== sessionId));
  return true;
}

function workspaceSession(workspaceId: string): SessionRuntimeInfo | undefined {
  const state = useUi.getState();
  const sessionId = state.workspaces.find((item) => item.id === workspaceId)?.sessionId;
  return state.sessions.find((item) => item.id === sessionId);
}

// reconnectWorkspaceSession reconnects the host session of a workspace. A session the backend no longer has is replaced
// by a new one, and an open workspace (one with an id) moves to it with its tabs.
export async function reconnectWorkspaceSession(
  workspace: Pick<Workspace, "assetId" | "assetKind" | "title" | "quickTarget"> & { id?: string },
  session: SessionInfo,
  options?: { timeoutMs?: number; intervalMs?: number; isCurrent?: () => boolean; automatic?: boolean },
): Promise<SessionInfo | null> {
  const epoch = useUi.getState().workspaceRuntimeEpoch;
  const context = captureConnectionAttempt();
  const isCurrent = () => currentConnectionEpoch(epoch) && (options?.isCurrent?.() ?? true);
  try {
    const fresh = await reconnectSessionAndWait(session, { ...options, isCurrent });
    if (!isCurrent()) return null;
    if (fresh) settleWorkspaceConnectionOutcome(context, workspace, { ok: true }, workspace.id);
    return fresh;
  } catch (error) {
    if (!isCurrent()) return null;
    const gone = await dropGoneSession(session.id, error, isCurrent);
    if (gone && workspace.id) {
      const replaced = workspaceSession(workspace.id);
      if (replaced?.status === "connected") return replaced;
      const outcome = await reconnectRestoredWorkspace(workspace.id, { preserveUserFocus: true, automatic: options?.automatic });
      if (!isCurrent()) return null;
      if (!outcome.ok && outcome.canceled) return null;
      if (!outcome.ok) throw ownError(outcome.error ?? t("Unknown error"));
      return workspaceSession(workspace.id) ?? null;
    }
    if (!isCurrent()) return null;
    settleWorkspaceConnectionOutcome(context, workspace, { ok: false, error: describeError(error) }, workspace.id);
    throw error;
  }
}

export function reconnectSessionAndWait(
  session: SessionInfo,
  options?: { timeoutMs?: number; intervalMs?: number; isCurrent?: () => boolean; automatic?: boolean },
): Promise<SessionInfo | null> {
  const epoch = useUi.getState().workspaceRuntimeEpoch;
  const key = JSON.stringify([epoch, session.id]);
  const automatic = options?.automatic ?? false;
  const inflight = inflightReconnects.get(key);
  // A reconnect the user asks for replaces an automatic one, which ends without a result.
  if (inflight && (automatic || !inflight.automatic)) return inflight.promise;
  let superseded = () => false;
  const isCurrent = () => !superseded() && currentConnectionEpoch(epoch) && (options?.isCurrent?.() ?? true);
  const promise = runReconnectAndWait(
    session,
    options?.timeoutMs ?? SESSION_RECONNECT_WAIT_MS,
    options?.intervalMs ?? 600,
    isCurrent,
    automatic,
  ).finally(() => {
    if (inflightReconnects.get(key) === entry) inflightReconnects.delete(key);
  });
  const entry = { promise, automatic };
  inflightReconnects.set(key, entry);
  superseded = () => inflightReconnects.get(key) !== entry;
  return promise;
}

function reconnectPollingError(
  session: Pick<SessionRuntimeInfo, "status" | "error" | "errorCode" | "attempt" | "nextRetryAt">,
): SessionReconnectError {
  const error = new Error(session.error || ownText(t("Session status: {status}", { status: sessionStatusText(session.status) }))) as SessionReconnectError;
  if (session.errorCode) error.code = session.errorCode;
  if (session.attempt !== undefined) error.attempt = session.attempt;
  if (session.nextRetryAt !== undefined) error.nextRetryAt = session.nextRetryAt;
  return error;
}

async function runReconnectAndWait(
  session: SessionInfo,
  timeoutMs: number,
  intervalMs: number,
  isCurrent: () => boolean,
  automatic: boolean,
): Promise<SessionInfo | null> {
  // Events observed from here on are fresh evidence for this reconnect attempt; anything tracked
  // earlier belongs to the previous generation and must not settle the wait.
  const startEvidence = sessionStatusEvidence(session.id);
  const startVersion = startEvidence?.version ?? 0;
  const latestEvidence = () => sessionStatusEvidence(session.id);
  const hasFreshEvidence = (status: string) => {
    const evidence = latestEvidence();
    return evidence !== undefined && evidence.version > startVersion && evidence.status === status;
  };
  // Engagement is tracked separately from the latest status: a terminal event that arrives after
  // the reconnecting event must not erase the proof that this attempt engaged.
  const engagedAfterStart = () => (latestEvidence()?.engagedVersion ?? 0) > startVersion;
  // A post-start terminal event is fresh terminal evidence on its own: surface its typed error
  // immediately instead of waiting for a list frame to observe engagement (or the six-minute timeout).
  const freshTerminalEvidence = () => {
    const evidence = latestEvidence();
    if (!evidence || evidence.version <= startVersion) return undefined;
    return evidence.status === "failed" || evidence.status === "disconnected" ? evidence : undefined;
  };
  // A stale connected list frame can only exist when the previous generation was still alive at
  // reconnect start; a session that was already disconnected/failed has no live frame to mistake.
  const startStatus = startEvidence?.status ?? session.status;
  const staleConnectedPossible = startStatus === "connected" || startStatus === "connecting" || startStatus === "reconnecting";
  if (!isCurrent()) return null;
  try {
    // The check reaches the host as it is stored now, which an automatic reconnect must not; the reconnect itself still
    // refuses a host key that is unknown or changed.
    if (!automatic && !(await confirmHostKeyIfNeeded(session.assetId ?? "", session.kind, isCurrent))) return null;
  } catch (error) {
    if (!isCurrent()) return null;
    throw error;
  }
  if (!isCurrent()) return null;
  let started: boolean;
  try {
    started = await sessionApi.reconnect(session.id, automatic);
  } catch (error) {
    if (!isCurrent()) return null;
    throw error;
  }
  if (!isCurrent()) return null;
  if (!started) throw ownError(t("Reconnecting could not start"));
  const deadline = Date.now() + timeoutMs;
  // session_reconnect returns first and the backend goroutine sets reconnecting afterwards, so the first list may read the pre-start
  // stale disconnected/failed; only a terminal state seen after connecting/reconnecting counts as failure.
  // A stale connected first frame is ignored the same way: only a connecting/reconnecting transition,
  // fresh status-event evidence (a newer event version, e.g. when joining an in-flight reconnect),
  // or a later live list makes connected count as success.
  let enteredReconnect = false;
  let polls = 0;
  for (;;) {
    if (!isCurrent()) return null;
    let list: SessionRuntimeInfo[];
    try {
      list = await sessionApi.list();
    } catch (error) {
      if (!isCurrent()) return null;
      throw error;
    }
    if (!isCurrent()) return null;
    polls += 1;
    const current = list.find((s) => s.id === session.id);
    if (current?.status === "connecting" || current?.status === "reconnecting") enteredReconnect = true;
    if (engagedAfterStart()) enteredReconnect = true;
    const terminalEvidence = freshTerminalEvidence();
    if (terminalEvidence) throw reconnectPollingError(terminalEvidence);
    if (current?.status === "connected" && current.liveness !== "suspect") {
      if (enteredReconnect || polls > 1 || !staleConnectedPossible || hasFreshEvidence("connected")) return current;
    } else if (current && current.status !== "connecting" && current.status !== "reconnecting" && enteredReconnect) {
      throw reconnectPollingError(current);
    }
    if (Date.now() >= deadline) throw ownError(t("Reconnecting timed out. Check your network and try again."));
    await new Promise((resolve) => setTimeout(resolve, intervalMs));
    if (!isCurrent()) return null;
  }
}
