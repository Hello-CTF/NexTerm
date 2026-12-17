import { useUi, type BroadcastTargetStatus, useSessionList, useWorkspaceList } from "../../app/store";
import { IconClose, IconZap } from "../../ui/icons";
import { collectBroadcastCandidates } from "./broadcast";
import { t, translateMessage } from "../../i18n";

const STATUS_LABEL: Record<BroadcastTargetStatus, string> = {
  pending: t("Sending"),
  sent: t("Sent"),
  skipped: t("Skipped"),
  failed: t("Failed"),
};

export function BroadcastStrip(props: {
  workspaceId: string;
  myStoreTabId: string;
  onManage: () => void;
}) {
  const broadcast = useUi((state) => state.broadcast);
  const workspaces = useWorkspaceList();
  const sessions = useSessionList();
  const setBroadcast = useUi((state) => state.setBroadcast);
  const pushToast = useUi((state) => state.pushToast);
  if (
    !broadcast ||
    broadcast.origin.workspaceId !== props.workspaceId ||
    broadcast.origin.storeTabId !== props.myStoreTabId
  ) {
    return null;
  }
  const candidates = collectBroadcastCandidates(workspaces, sessions);
  const candidateById = new Map(candidates.map((candidate) => [candidate.storeTabId, candidate]));
  const writable = broadcast.targetIds.filter((targetId) => candidateById.get(targetId)?.eligible).length;
  return (
    <div
      role="alert"
      className="shrink-0 border-b border-red-500/40 bg-red-500/10 px-2.5 py-1.5 text-[12px] text-red-300"
    >
      <div className="flex flex-wrap items-center gap-2">
        <IconZap size={13} className="shrink-0" />
        <span>
          {t("Broadcast is on: input from this source terminal is sent to {length} targets{value}", { length: broadcast.targetIds.length, value: writable < broadcast.targetIds.length
            ? t("({value} not writable right now)", { value: broadcast.targetIds.length - writable })
            : "" })}
        </span>
        <div className="nx-spacer" />
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={props.onManage}>
          {t("Manage targets")}
        </button>
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-sm"
          onClick={() => {
            setBroadcast(null);
            pushToast("info", t("Broadcast is off; input goes only to the current terminal"));
          }}
        >
          <IconClose size={12} />
          {t("Turn off broadcast")}
        </button>
      </div>
      <div className="mt-1.5 flex max-h-24 flex-wrap gap-1 overflow-y-auto" aria-label={t("Broadcast target status")}>
        {broadcast.targetIds.map((targetId) => {
          const candidate = candidateById.get(targetId);
          const report = broadcast.results[targetId];
          const label = candidate
            ? `${candidate.hostName} / ${candidate.workspaceTitle} / ${candidate.title}`
            : targetId;
          return (
            <span
              key={targetId}
              className="inline-flex max-w-full items-center gap-1 rounded border border-red-500/20 bg-neutral-950/25 px-1.5 py-0.5 text-[11px]"
              data-status={report?.status ?? "idle"}
              title={report?.reason ? translateMessage(report.reason) : (candidate?.ineligibleReason ?? label)}
            >
              <span className="min-w-0 truncate">{label}</span>
              <span className="shrink-0 font-medium">
                {report ? STATUS_LABEL[report.status] : t("Waiting for input")}
              </span>
            </span>
          );
        })}
      </div>
    </div>
  );
}
