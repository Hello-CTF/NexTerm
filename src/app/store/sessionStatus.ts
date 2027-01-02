import { sessionApi, type SessionInfo } from "../../ipc/commands";
import type { ConnectProgressEvent } from "../../ipc/events";
import { describeError } from "../../ui/errorText";
import { formatTime } from "../../ui/format";
import { reconnectWorkspaceConnection, workspaceConnectionState } from "./workspaceReconnect";
import { dropGoneSession, isSessionReconnectPending, reconnectSessionAndWait, reconnectWorkspaceSession } from "./reconnect";
import type { SessionRuntimeInfo, SessionStatusEvent, SessionStatusEvidence, UiState } from "./types";
import { useUi } from "./useUi";
import { t } from "../../i18n";

export const abnormalDisconnectNotices = new Set<string>();

// Latest status-event evidence per session: backend status events carry a monotonically increasing
// version, so a manual reconnect can tell a stale pre-reconnect list frame from a fresh one. Engagement
// (connecting/reconnecting) is tracked as its own high-water mark so a later terminal event cannot erase
// the proof that the current attempt engaged. Cleared with the sessions.

export const sessionStatusEvidenceMap = new Map<string, SessionStatusEvidence>();

export function sessionStatusEvidence(sessionId: string): SessionStatusEvidence | undefined {
  return sessionStatusEvidenceMap.get(sessionId);
}

export function trackSessionStatusEvidence(p: SessionStatusEvent): void {
  if (typeof p.version !== "number" || !Number.isFinite(p.version) || p.version <= 0) return;
  const previous = sessionStatusEvidenceMap.get(p.sessionId);
  if (previous && previous.version >= p.version) return;
  const status = p.status as SessionInfo["status"];
  const engagedVersion = Math.max(
    previous?.engagedVersion ?? 0,
    status === "connecting" || status === "reconnecting" ? p.version : 0,
  );
  sessionStatusEvidenceMap.set(p.sessionId, {
    version: p.version,
    status,
    error: p.error ?? null,
    errorCode: p.errorCode ?? null,
    attempt: p.attempt,
    nextRetryAt: p.nextRetryAt,
    engagedVersion,
  });
}

export function sessionReconnectStatusText(
  session: Pick<SessionRuntimeInfo, "status" | "attempt" | "nextRetryAt"> | undefined,
): string {
  if (session?.status !== "reconnecting") return "";
  const attempt = Math.max(0, Math.floor(session.attempt ?? 0));
  const retryAt = typeof session.nextRetryAt === "number"
    ? session.nextRetryAt
    : session.nextRetryAt
      ? Date.parse(session.nextRetryAt)
      : null;
  const next = retryAt !== null && Number.isFinite(retryAt) && retryAt > 0
    ? t("Next reconnect {value}", { value: formatTime(retryAt) })
    : null;
  return [attempt > 0 ? t("{attempt} reconnect attempts", { attempt }) : t("Preparing reconnect attempt 1"), next]
    .filter(Boolean)
    .join(" · ");
}

const retryableSessionErrorCodes = new Set(["ssh", "timeout", "disconnected"]);

export function applySessionStatusEvent(p: SessionStatusEvent): void {
  trackSessionStatusEvidence(p);
  const state = useUi.getState();
  const current = state.sessions.find((session) => session.id === p.sessionId);
  const attempt = p.attempt ?? current?.attempt ?? 0;
  const retryableFailed = p.status === "failed" &&
    (current?.status === "reconnecting" || attempt > 0) &&
    retryableSessionErrorCodes.has(p.errorCode ?? "");
  state.setSessions(state.sessions.map((session) => session.id === p.sessionId
    ? {
        ...session,
        status: p.status as SessionInfo["status"],
        error: p.error ?? null,
        errorCode: p.errorCode ?? null,
        attempt: p.attempt ?? 0,
        nextRetryAt: p.nextRetryAt ?? null,
        liveness: p.liveness ?? null,
      }
    : session));
  // A session no open workspace shows is held only by background durable terminals: its drops and reconnects
  // are not on screen, and its state stays visible in the background sessions panel. A reconnect this client
  // started reports its own outcome.
  const quiet = !sessionShownInWorkspace(state.workspaces, p.sessionId) || isSessionReconnectPending(p.sessionId);
  if (p.status === "connected" && current?.status === "reconnecting" && !quiet) {
    state.pushToast("success", t("Session \"{name}\" reconnected", { name: current.name }));
  }
  if (p.status !== "connecting" && p.status !== "reconnecting" && current?.assetId) {
    state.setConnectProgress(current.assetId, null);
  }
  // The notice stands for the whole outage: retry rounds do not repeat it, only a reconnect ends it.
  if (p.status === "connected") {
    abnormalDisconnectNotices.delete(p.sessionId);
    autoReconnects.delete(p.sessionId);
  }
  if (p.status === "failed" && !retryableFailed) {
    if (quiet && (current?.status === "reconnecting" || attempt > 0)) return;
    // A first connect that stops at an unconfirmed host key is answered by the confirmation dialog and an
    // automatic second attempt (connectWithHostKeyConfirm), so a toast here would only be noise.
    const awaitingHostKeyDialog = (p.errorCode === "host_key_pending" || p.errorCode === "host_key_changed") &&
      current?.status !== "reconnecting" && current?.status !== "connected" && attempt === 0;
    if (p.error && !awaitingHostKeyDialog) state.pushToast("error", t("Session failed: {error}", { error: p.error }));
    return;
  }
  if (p.status !== "disconnected" && !retryableFailed) return;
  if (!p.error && !p.errorCode) {
    abnormalDisconnectNotices.delete(p.sessionId);
    return;
  }
  if (quiet) return;
  if (abnormalDisconnectNotices.has(p.sessionId)) return;
  abnormalDisconnectNotices.add(p.sessionId);
  const name = current?.name ?? p.sessionId;
  const message = retryableFailed
    ? t("Automatic reconnect of session \"{name}\" failed: {value}", { name, value: p.error ?? p.errorCode })
    : t("Session \"{name}\" disconnected unexpectedly: {value}", { name, value: p.error ?? p.errorCode });
  state.pushToast("error", message, {
    label: t("Reconnect"),
    onSelect: () => void reconnectSessionAfterDisconnect(p.sessionId),
  });
}

function sessionShownInWorkspace(workspaces: UiState["workspaces"], sessionId: string): boolean {
  return workspaces.some((workspace) =>
    workspace.sessionId === sessionId ||
    workspace.panes.some((pane) => pane.tabs.some((tab) => tab.sessionId === sessionId)));
}

async function reconnectSessionAfterDisconnect(sessionId: string): Promise<void> {
  const state = useUi.getState();
  const session = state.sessions.find((item) => item.id === sessionId);
  if (!session) {
    state.pushToast("error", t("Reconnect failed: the session no longer exists. Refresh the session list."));
    return;
  }
  // Route through the target-aware workspace reconnect so the connection problem settles against
  // the workspace target: success clears it, failure records it, a canceled attempt adds nothing.
  const workspace = state.workspaces.find((item) => item.sessionId === sessionId);
  try {
    const fresh = workspace
      ? await reconnectWorkspaceSession(workspace, session)
      : await reconnectSessionAndWait(session).catch(async (error: unknown) => {
          await dropGoneSession(session.id, error, () => true);
          throw error;
        });
    if (!fresh) return;
    const latest = useUi.getState();
    latest.setSessions([...latest.sessions.filter((item) => item.id !== fresh.id), fresh]);
  } catch (error) {
    useUi.getState().pushToast("error", t("Reconnect failed: {value}", { value: describeError(error) }));
  }
}

// isSessionSuspect reports a connected session whose heartbeats are going unanswered.
export function isSessionSuspect(status: SessionInfo["status"] | undefined, liveness: string | null | undefined): boolean {
  return status === "connected" && liveness === "suspect";
}

export function sessionStatusText(status: SessionInfo["status"] | undefined, liveness?: string | null): string {
  if (isSessionSuspect(status, liveness)) return t("Connection unstable");
  if (status === "connected") return t("Connected");
  if (status === "reconnecting") return t("Reconnecting");
  if (status === "connecting") return t("Connecting");
  if (status === "failed") return t("Connection failed");
  return t("Disconnected");
}

export function connectStageText(stage: string): string {
  if (stage === "auth") return t("Preparing authentication");
  if (stage === "dial") return t("TCP dial");
  if (stage === "channel") return t("Open channel through jump host");
  if (stage === "handshake") return t("SSH handshake authentication");
  return stage;
}

export function connectProgressText(progress: ConnectProgressEvent): string {
  const hop =
    progress.hop > 0 ? t("Jump host {hop}/{hops}", { hop: progress.hop, hops: progress.hops }) : t("Target host");
  return `${hop} · ${connectStageText(progress.stage)}`;
}

// foregroundProbeTargets lists the sessions shown in the active workspace (its own session and the
// session of each pane's visible tab) that a foreground probe can act on: connected sessions are
// checked, reconnecting ones retry now. Failed and disconnected sessions are reconnected by
// reconnectDroppedWorkspaces instead.
export function foregroundProbeTargets(
  state: Pick<UiState, "workspaces" | "activeWorkspaceId" | "sessions">,
): string[] {
  const workspace = state.workspaces.find((item) => item.id === state.activeWorkspaceId);
  if (!workspace) return [];
  const candidates = new Set<string>();
  if (workspace.sessionId) candidates.add(workspace.sessionId);
  for (const pane of workspace.panes) {
    const tab = pane.tabs.find((item) => item.id === pane.activeTabId);
    if (tab?.sessionId) candidates.add(tab.sessionId);
  }
  return [...candidates].filter((id) => {
    const status = state.sessions.find((session) => session.id === id)?.status;
    return status === "connected" || status === "reconnecting";
  });
}

// Automatic reconnect of a dropped host session on foreground resume. Each session is tried at most once per
// interval, the interval doubles after every failure, and after MAX failures the automatic attempts stop (a
// credential problem should not be retried forever) until a reconnect succeeds or the session reads connected.
export const AUTO_RECONNECT_MIN_INTERVAL_MS = 15_000;
export const AUTO_RECONNECT_MAX_INTERVAL_MS = 5 * 60_000;
export const AUTO_RECONNECT_MAX_FAILURES = 4;
const autoReconnects = new Map<string, { lastAt: number; failures: number }>();

export function resetAutoReconnectState(): void {
  autoReconnects.clear();
}

export function clearAutoReconnectBackoff(sessionId: string): void {
  autoReconnects.delete(sessionId);
}

// reconnectDroppedWorkspaces reconnects the active workspace's host session when it failed or dropped. Only ssh
// and device sessions are reconnected, and a disconnect the user asked for is left alone. The connection is
// already gone, so nothing is confirmed first. Returns whether an attempt was started.
export async function reconnectDroppedWorkspaces(): Promise<boolean> {
  const state = useUi.getState();
  const workspace = state.workspaces.find((item) => item.id === state.activeWorkspaceId);
  const sessionId = workspace?.sessionId;
  if (!workspace || !sessionId || workspace.deletedTarget) return false;
  const status = workspaceConnectionState(workspace, state.sessions);
  if (status === "connected") {
    autoReconnects.delete(sessionId);
    return false;
  }
  if (status !== "disconnected" && status !== "failed") return false;
  const session = state.sessions.find((item) => item.id === sessionId);
  if (session?.status === "disconnected" && !session.error && !session.errorCode) return false;
  const kind = session?.kind ?? workspace.assetKind;
  if (kind !== "ssh" && kind !== "device") return false;
  const now = Date.now();
  const entry = autoReconnects.get(sessionId) ?? { lastAt: Number.NEGATIVE_INFINITY, failures: 0 };
  if (entry.failures >= AUTO_RECONNECT_MAX_FAILURES) return false;
  const interval = Math.min(AUTO_RECONNECT_MIN_INTERVAL_MS * 2 ** entry.failures, AUTO_RECONNECT_MAX_INTERVAL_MS);
  if (now - entry.lastAt < interval) return false;
  autoReconnects.set(sessionId, { lastAt: now, failures: entry.failures });
  let ok = false;
  try {
    ok = await reconnectWorkspaceConnection(workspace.id, { automatic: true });
  } catch {
    ok = false;
  }
  const latest = autoReconnects.get(sessionId) ?? entry;
  autoReconnects.set(sessionId, { lastAt: latest.lastAt, failures: ok ? 0 : latest.failures + 1 });
  return true;
}

// probeForegroundSessions asks the backend to check the visible sessions now. Results arrive as
// session status events (suspect, reconnecting, connected); a probe that fails is left to the
// heartbeat, which reports the same states. Single-flight: a trigger while a round is still running
// joins that round, and any number of such triggers cause one trailing round after it ends, so state that
// changed mid-round (a new visible session) is still probed. The returned promise covers the trailing round.
let foregroundProbe: Promise<void> | null = null;
let foregroundProbeAgain = false;

const validSessionStatuses = new Set<SessionInfo["status"]>(["connecting", "connected", "reconnecting", "disconnected", "failed"]);

function applyProbedSessionInfo(
  info: (Partial<Omit<SessionRuntimeInfo, "status">> & { id?: string; status?: string }) | null | undefined,
): boolean {
  if (!info || typeof info.id !== "string" || typeof info.status !== "string") return false;
  if (!validSessionStatuses.has(info.status as SessionInfo["status"])) return false;
  const state = useUi.getState();
  const existing = state.sessions.find((session) => session.id === info.id);
  if (!existing) return false;
  const nextStatus = info.status as SessionInfo["status"];
  const nextError = info.error ?? null;
  const nextErrorCode = info.errorCode ?? null;
  const nextAttempt = info.attempt ?? 0;
  const nextRetryAt = info.nextRetryAt ?? null;
  const nextLiveness = info.liveness ?? null;
  if (
    existing.status !== nextStatus ||
    (existing.error ?? null) !== nextError ||
    (existing.errorCode ?? null) !== nextErrorCode ||
    (existing.attempt ?? 0) !== nextAttempt ||
    (existing.nextRetryAt ?? null) !== nextRetryAt ||
    (existing.liveness ?? null) !== nextLiveness
  ) {
    state.setSessions(state.sessions.map((session) => session.id === info.id
      ? {
          ...session,
          status: nextStatus,
          error: nextError,
          errorCode: nextErrorCode,
          attempt: nextAttempt,
          nextRetryAt,
          liveness: nextLiveness,
        }
      : session));
  }
  return nextStatus === "failed" || nextStatus === "disconnected";
}

export function probeForegroundSessions(): Promise<void> {
  if (foregroundProbe) {
    foregroundProbeAgain = true;
    return foregroundProbe;
  }
  foregroundProbe = (async () => {
    do {
      foregroundProbeAgain = false;
      const targets = foregroundProbeTargets(useUi.getState());
      void reconnectDroppedWorkspaces();
      const results = await Promise.all(targets.map((sessionId) => sessionApi.probeLiveness(sessionId).catch(() => undefined)));
      // Reconcile the probed session snapshots in case status events were dropped while a mobile WebView was suspended.
      let foundDropped = false;
      for (const info of results) {
        if (applyProbedSessionInfo(info)) foundDropped = true;
      }
      if (foundDropped) void reconnectDroppedWorkspaces();
    } while (foregroundProbeAgain);
  })().finally(() => {
    foregroundProbe = null;
  });
  return foregroundProbe;
}
