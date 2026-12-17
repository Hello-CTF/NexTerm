import { useEffect, useMemo, useState } from "react";
import {
  finishLayoutRestore,
  layoutRestoreStatus,
  subscribeLayoutRestore,
  undoLayoutRestore,
} from "../../app/layout";
import { useUi, useUiStable, type SessionRuntimeInfo, type Workspace, type WorkspaceRestoreStatus } from "../../app/store";
import { IconClose } from "../../ui/icons";
import {
  classifyRestoredWorkspace,
  collectWorkspaceRestoreCandidates,
  reconnectRestoredWorkspaces,
  type WorkspaceRestoreCandidate,
} from "./workspaceRestore";
import { t, translateMessage } from "../../i18n";

interface RestoreItem extends WorkspaceRestoreCandidate {
  status: WorkspaceRestoreStatus;
  detail?: string;
}

type UiSnapshot = ReturnType<typeof useUi.getState>;

let candidateCache: { workspaces: Workspace[]; sessions: SessionRuntimeInfo[]; value: WorkspaceRestoreCandidate[] } | null = null;

// The banner follows the restore candidates rather than the workspace and session lists, so status changes
// that leave the candidates equal do not re-render it. The last result is cached per input lists.
function selectRestoreCandidates(state: UiSnapshot): WorkspaceRestoreCandidate[] {
  if (candidateCache?.workspaces !== state.workspaces || candidateCache.sessions !== state.sessions) {
    candidateCache = {
      workspaces: state.workspaces,
      sessions: state.sessions,
      value: collectWorkspaceRestoreCandidates(state.workspaces, state.sessions),
    };
  }
  return candidateCache.value;
}

// Workspaces that already have a restore result stay listed even once they no longer need a restore.
function selectResultCandidates(state: UiSnapshot): WorkspaceRestoreCandidate[] {
  return state.workspaces
    .filter((workspace) => state.workspaceRestoreResults[workspace.id])
    .map(classifyRestoredWorkspace);
}

// A fully restored banner stays just long enough to be read, then goes away on its own.
const RESTORED_LINGER_MS = 3000;

function statusText(item: RestoreItem): string {
  if (item.status === "waiting") return t("Waiting to reconnect");
  if (item.status === "connecting") return t("Connecting…");
  if (item.status === "success") return t("Connected");
  if (item.status === "failed") return t("Connection failed");
  if (item.status === "canceled") return t("Canceled");
  return t("Skipped");
}

export function WorkspaceRestoreBanner() {
  const ready = useUi((state) => state.layoutSyncCompleted && state.sessionResyncCompleted);
  const dismissed = useUi((state) => state.workspaceRestoreDismissed);
  const candidates = useUiStable(selectRestoreCandidates);
  const resultCandidates = useUiStable(selectResultCandidates);
  const results = useUi((state) => state.workspaceRestoreResults);
  const dismiss = useUi((state) => state.dismissWorkspaceRestoreBanner);
  const [expanded, setExpanded] = useState(false);
  const [running, setRunning] = useState(false);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [layoutRestore, setLayoutRestore] = useState(layoutRestoreStatus);
  useEffect(() => subscribeLayoutRestore(() => setLayoutRestore(layoutRestoreStatus())), []);
  // A previewed account layout is still undecided: this one bar asks for the decision and offers to
  // reconnect in the same step, instead of a separate confirmation bar above the reconnect bar.
  const preview = layoutRestore.preview;

  const items = useMemo(() => {
    const byId = new Map<string, WorkspaceRestoreCandidate>(
      candidates.map((candidate) => [candidate.workspaceId, candidate]),
    );
    for (const candidate of resultCandidates) {
      if (!byId.has(candidate.workspaceId)) byId.set(candidate.workspaceId, candidate);
    }
    return [...byId.values()].map((candidate): RestoreItem => {
      const result = results[candidate.workspaceId];
      if (result) return { ...candidate, status: result.status, detail: result.detail };
      return candidate.eligible
        ? { ...candidate, status: "waiting" }
        : { ...candidate, status: "skipped", detail: candidate.skipReason };
    });
  }, [candidates, results, resultCandidates]);

  const hosts = items.filter((item) => item.kind === "session");
  const isOpen = (item: RestoreItem) => item.eligible && item.status !== "success" && item.status !== "skipped";
  const pendingCount = hosts.filter(isOpen).length;
  const failedCount = hosts.filter((item) => item.status === "failed").length;
  const successCount = hosts.filter((item) => item.status === "success").length;
  const skippedCount = items.filter((item) => item.status === "skipped").length;
  const eligibleIds = candidates.filter((candidate) => candidate.eligible).map((candidate) => candidate.workspaceId);
  const selectedIds = [...selected].filter((id) => eligibleIds.includes(id));
  const restored = pendingCount === 0 && successCount > 0;
  // Nothing to reconnect and nothing reconnected: skipped-only workspaces are not worth a banner.
  const hidden = !preview && (!ready || dismissed || (pendingCount === 0 && successCount === 0));

  useEffect(() => {
    if (hidden || preview || !restored || running) return;
    const timer = window.setTimeout(dismiss, RESTORED_LINGER_MS);
    return () => window.clearTimeout(timer);
  }, [hidden, preview, restored, running, dismiss]);

  if (hidden) return null;

  const openSelection = () => {
    if (!expanded) setSelected(new Set(eligibleIds));
    setExpanded(!expanded);
  };
  const run = async (ids?: string[], acceptLayout = false) => {
    if (running) return;
    setRunning(true);
    try {
      // Reconnecting a previewed layout accepts it first; a rejected or stale preview connects nothing.
      if (acceptLayout && !(await finishLayoutRestore())) return;
      await reconnectRestoredWorkspaces(ids);
    } finally {
      setRunning(false);
    }
    // Failures need their reason on screen; a clean run does not.
    if (Object.values(useUi.getState().workspaceRestoreResults).some((result) => result.status === "failed")) {
      setExpanded(true);
    }
  };
  const keepLayout = async () => {
    if (running) return;
    setRunning(true);
    try {
      // Keeping the layout without connecting leaves each workspace's own connect button as the next step.
      if (await finishLayoutRestore()) dismiss();
    } finally {
      setRunning(false);
    }
  };

  if (preview) {
    const connectable = eligibleIds.length > 0;
    return (
      <section
        aria-label={t("Workspace restore")}
        className="relative shrink-0 border-b border-neutral-800/60 bg-neutral-900 text-xs text-neutral-300"
      >
        <div className="flex flex-wrap items-center gap-2 px-4 py-1.5">
          <span>
            {running
              ? t("Restoring workspaces…")
              : connectable
                ? t("Loaded {count} workspaces from your account, not connected yet", { count: layoutRestore.count })
                : t("Loaded {count} workspaces from your account", { count: layoutRestore.count })}
          </span>
          {connectable && (
            <button
              type="button"
              className="nx-btn nx-btn-success nx-btn-sm"
              disabled={running}
              onClick={() => void run(undefined, true)}
            >
              {t("Restore and connect all")}
            </button>
          )}
          <button
            type="button"
            className={connectable ? "nx-btn nx-btn-ghost nx-btn-sm" : "nx-btn nx-btn-success nx-btn-sm"}
            disabled={running}
            onClick={() => void keepLayout()}
          >
            {connectable ? t("Restore layout only") : t("Keep this layout")}
          </button>
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm"
            title={t("Restore this device's original layout")}
            disabled={running}
            onClick={undoLayoutRestore}
          >
            {t("Undo")}
          </button>
        </div>
      </section>
    );
  }
  const skippedNote = skippedCount > 0 ? t(", {skippedCount} skipped", { skippedCount }) : "";
  const summary = running
    ? t("Reconnecting workspaces…")
    : restored
      ? t("Restored {successCount} workspace(s){skippedNote}", { successCount, skippedNote })
      : failedCount > 0
        ? t("{failedCount} host workspaces failed to connect", { failedCount })
        : t("{pendingCount} host workspaces need to reconnect", { pendingCount });
  const listable = expanded && !restored;

  return (
    <section
      aria-label={t("Workspace restore")}
      className="relative shrink-0 border-b border-neutral-800/60 bg-neutral-900 text-xs text-neutral-300"
      onKeyDown={(event) => {
        if (event.key === "Escape" && expanded) setExpanded(false);
      }}
    >
      <div className="flex flex-wrap items-center gap-2 px-4 py-1.5">
        <span className={failedCount > 0 && !running ? "text-red-300" : undefined}>{summary}</span>
        {!restored && (
          <>
            <button
              type="button"
              className="nx-btn nx-btn-success nx-btn-sm"
              disabled={running || eligibleIds.length === 0}
              onClick={() => void run()}
            >
              {running ? t("Reconnecting…") : t("Reconnect all")}
            </button>
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-sm"
              aria-expanded={expanded}
              onClick={openSelection}
            >
              {t("Select…")}
            </button>
          </>
        )}
        <button
          type="button"
          className="nx-icon-btn nx-icon-btn-sm ml-auto"
          aria-label={t("Dismiss workspace restore notice")}
          title={t("Close")}
          onClick={dismiss}
        >
          <IconClose size={12} />
        </button>
      </div>
      {listable && (
        <div className="absolute left-4 top-full z-30 mt-1 w-[min(440px,calc(100%-2rem))] rounded-lg border border-neutral-700 bg-neutral-900 p-2 shadow-lg">
          <ul aria-label={t("Restorable workspaces")} className="flex flex-col gap-1.5">
            {items.map((item) => {
              const selectable = isOpen(item);
              return (
                <li key={item.workspaceId} className="flex flex-wrap items-center gap-x-3 gap-y-1">
                  {selectable ? (
                    <label className="flex min-w-0 items-center gap-2">
                      <input
                        type="checkbox"
                        aria-label={t("Select {title}", { title: item.title })}
                        checked={selectedIds.includes(item.workspaceId)}
                        disabled={running}
                        onChange={(event) => {
                          setSelected((current) => {
                            const next = new Set(current);
                            if (event.target.checked) next.add(item.workspaceId);
                            else next.delete(item.workspaceId);
                            return next;
                          });
                        }}
                      />
                      <span className="truncate">{item.title}</span>
                    </label>
                  ) : (
                    <span className="min-w-0 truncate pl-5 text-neutral-400">{item.title}</span>
                  )}
                  <span className={item.status === "failed" ? "text-red-300" : "text-neutral-400"}>
                    {statusText(item)}
                  </span>
                  {item.detail && <span className="text-neutral-500">{translateMessage(item.detail)}</span>}
                </li>
              );
            })}
          </ul>
          <button
            type="button"
            className="nx-btn nx-btn-outline nx-btn-sm mt-2"
            disabled={running || selectedIds.length === 0}
            onClick={() => void run(selectedIds)}
          >
            {t("Reconnect selected")}
          </button>
        </div>
      )}
    </section>
  );
}
