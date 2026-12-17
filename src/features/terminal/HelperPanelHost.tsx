import { t } from "../../i18n";
import { HelperOperationDialog } from "./HelperOperationDialog";
import { helperUpdateInterruptible } from "./HelperOperationView";
import { helperSessionCount } from "./helperSessionCount";
import {
  closeHelperPanel,
  confirmOfflineHelper,
  deferHelperUpdate,
  endUnreachableHelper,
  updateHelper,
  useHelperPanel,
} from "./helperPanel";

// HelperPanelHost renders the one persistent terminal component window of the app, for the session it was opened
// for from a terminal pane or a workspace tab.
export function HelperPanelHost() {
  const sessionId = useHelperPanel((state) => state.openSessionId);
  const entry = useHelperPanel((state) => (state.openSessionId ? state.entries[state.openSessionId] : undefined));
  if (!sessionId || !entry) return null;
  const { details, error, busy, loading } = entry;
  const update = details?.update ?? null;
  const updatable = update && (update.status === "available" || update.status === "deferred");
  return (
    <HelperOperationDialog
      onClose={closeHelperPanel}
      stage={error ? "failed" : "ready"}
      reason={error}
      deviceAgent={entry.deviceAgent}
      localVersion={details?.local}
      runningVersion={details?.running}
      compatibility={details?.compatibility}
      offlineTrust={details?.offline ?? null}
      update={update}
      busyLabel={busy ? entry.busyLabel : loading ? t("Checking persistent terminal component…") : undefined}
      controlsDisabled={busy}
      onConfirmOfflineTrust={entry.offlinePath && details?.offline && !details.offline.trusted ? () => void confirmOfflineHelper(sessionId) : undefined}
      onUpdate={update?.status === "available" ? () => void updateHelper(sessionId, false) : undefined}
      onDeferUpdate={updatable ? () => deferHelperUpdate(sessionId) : undefined}
      onInterruptAndUpdate={update && helperUpdateInterruptible(update) ? () => void updateHelper(sessionId, true) : undefined}
      unreachable={details?.unreachable
        ? { reason: details.unreachable.reason, sessions: helperSessionCount(details.unreachable.sessions, details.unreachable.sessionsKnown) }
        : null}
      onEndUnreachable={details?.unreachable?.consentToken ? () => void endUnreachableHelper(sessionId) : undefined}
    />
  );
}
