import {
  reconnectRestoredWorkspace,
  recordWorkspaceRestoreFailure,
  useUi,
  workspaceSessionIsDead,
  type ConnectOutcome,
  type RestoreWorkspaceOptions,
  type SessionRuntimeInfo,
  type Workspace,
  type WorkspaceRestoreResult,
  type WorkspaceKind,
} from "../../app/store";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";

export const WORKSPACE_RESTORE_CONCURRENCY = 4;

export interface WorkspaceRestoreCandidate {
  workspaceId: string;
  title: string;
  kind: WorkspaceKind;
  eligible: boolean;
  skipReason?: string;
  containerExecSkipped: boolean;
}

export type ReconnectWorkspace = (
  workspaceId: string,
  options?: RestoreWorkspaceOptions,
) => Promise<ConnectOutcome>;

export function workspaceNeedsRestore(workspace: Workspace, sessions: SessionRuntimeInfo[]): boolean {
  if (workspace.restorePending || workspaceSessionIsDead(workspace, sessions)) return true;
  if (workspace.kind !== "session") return false;
  const session = sessions.find((item) => item.id === workspace.sessionId);
  const live = session && ["connecting", "connected", "reconnecting"].includes(session.status);
  return !live && workspace.panes.some((pane) => pane.tabs.some((tab) => tab.restorePending));
}

export function classifyRestoredWorkspace(workspace: Workspace): WorkspaceRestoreCandidate {
  const tabs = workspace.panes.flatMap((pane) => pane.tabs);
  const containerExecSkipped = tabs.some((tab) => tab.kind === "terminal" && Boolean(tab.containerId));
  const restorableTabs = tabs.filter((tab) => tab.kind !== "terminal" || !tab.containerId);
  let skipReason: string | undefined;
  if (workspace.kind === "db") skipReason = t("Reconnect database workspaces manually in the original workspace");
  else if (workspace.kind !== "session") skipReason = t("Not a host workspace");
  else if (workspace.deletedTarget) skipReason = t("The original asset was deleted");
  else if (tabs.length === 0) skipReason = t("An empty workspace does not need to reconnect");
  else if (restorableTabs.length === 0) skipReason = t("In-container commands are not reopened automatically");
  else if (!workspace.assetId && !workspace.quickTarget && workspace.assetKind !== "local") {
    skipReason = t("No host target to restore");
  }
  return {
    workspaceId: workspace.id,
    title: workspace.title,
    kind: workspace.kind,
    eligible: skipReason === undefined,
    skipReason,
    containerExecSkipped,
  };
}

export function collectWorkspaceRestoreCandidates(
  workspaces: Workspace[],
  sessions: SessionRuntimeInfo[],
): WorkspaceRestoreCandidate[] {
  return workspaces
    .filter((workspace) => workspaceNeedsRestore(workspace, sessions))
    .map(classifyRestoredWorkspace);
}

function setRestoreResult(epoch: number, workspaceId: string, result: WorkspaceRestoreResult): void {
  useUi.setState((state) => {
    if (
      state.workspaceRuntimeEpoch !== epoch ||
      !state.workspaces.some((workspace) => workspace.id === workspaceId)
    ) {
      return state;
    }
    return {
      workspaceRestoreResults: { ...state.workspaceRestoreResults, [workspaceId]: result },
    };
  });
}

export async function reconnectRestoredWorkspaces(
  workspaceIds?: Iterable<string>,
  reconnect: ReconnectWorkspace = reconnectRestoredWorkspace,
): Promise<void> {
  const state = useUi.getState();
  const epoch = state.workspaceRuntimeEpoch;
  const requested = workspaceIds ? new Set(workspaceIds) : null;
  const seen = new Set<string>();
  const candidates = collectWorkspaceRestoreCandidates(state.workspaces, state.sessions).filter(
    (candidate) => {
      if (requested && !requested.has(candidate.workspaceId)) return false;
      if (seen.has(candidate.workspaceId)) return false;
      seen.add(candidate.workspaceId);
      return true;
    },
  );
  const queue: WorkspaceRestoreCandidate[] = [];
  for (const candidate of candidates) {
    if (!candidate.eligible) {
      setRestoreResult(epoch, candidate.workspaceId, { status: "skipped", detail: candidate.skipReason });
      continue;
    }
    setRestoreResult(epoch, candidate.workspaceId, { status: "waiting" });
    queue.push(candidate);
  }

  let nextIndex = 0;
  const worker = async () => {
    for (;;) {
      const candidate = queue[nextIndex++];
      if (!candidate || useUi.getState().workspaceRuntimeEpoch !== epoch) return;
      setRestoreResult(epoch, candidate.workspaceId, { status: "connecting" });
      try {
        const outcome = await reconnect(candidate.workspaceId, { preserveUserFocus: true });
        if (outcome.ok) {
          setRestoreResult(epoch, candidate.workspaceId, {
            status: "success",
            detail: candidate.containerExecSkipped ? t("The host is connected; tabs running commands in containers were not reopened") : undefined,
          });
        } else if (outcome.canceled) {
          setRestoreResult(epoch, candidate.workspaceId, { status: "canceled", detail: t("Canceled") });
        } else {
          setRestoreResult(epoch, candidate.workspaceId, {
            status: "failed",
            detail: outcome.error ?? t("Connection failed"),
          });
        }
      } catch (error) {
        if (useUi.getState().workspaceRuntimeEpoch !== epoch) return;
        recordWorkspaceRestoreFailure(candidate.workspaceId, error);
        setRestoreResult(epoch, candidate.workspaceId, {
          status: "failed",
          detail: describeError(error),
        });
      }
    }
  };
  await Promise.all(
    Array.from({ length: Math.min(WORKSPACE_RESTORE_CONCURRENCY, queue.length) }, () => worker()),
  );
}
