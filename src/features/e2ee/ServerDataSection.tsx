import { useEffect, useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import type { E2EEWorkspaceStatus } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { usePolling } from "../../app/usePolling";
import { t } from "../../i18n";
import { dataProgressText } from "./ServerDataDialog";

/**
 * The entry to the readable data on the server. It reads only the cheap status, once, and again while something runs. A
 * failure shows no error here: the window asks the same and explains it.
 */
export function ServerDataSection({ paused, ending, onOpen }: {
  /** A window is open, which reads the status itself. */
  paused: boolean;
  /** Encryption is being turned off, and the server refuses decisions until that is settled. */
  ending: boolean;
  onOpen: () => void;
}) {
  const [status, setStatus] = useState<E2EEWorkspaceStatus | null>(null);
  const live = useRef(true);
  const read = async () => {
    try {
      const next = await e2eeApi.workspaceStatus();
      // An answer that knows neither the state nor a run of this device keeps the last one that did.
      if (live.current && !next.problem && (next.progress || next.state !== "unknown")) setStatus(next);
    } catch {
      // Older servers and lost connections: the window says so.
    }
  };
  useEffect(() => {
    live.current = true;
    if (!paused) void read();
    return () => {
      live.current = false;
    };
  }, [paused]);
  const runs = status?.state === "deleting" || !!status?.progress;
  usePolling(read, { intervalMs: 5000, immediate: false, enabled: runs && !paused });

  const left = status?.state === "done" ? status.left : 0;
  const missing = status?.state === "done" ? status.missing ?? 0 : 0;
  const text = status?.progress
    ? dataProgressText(status.progress)
    : status?.state === "deleting"
      ? t("The server deletes the data: {done} of {total}", { done: status.deleted, total: status.total })
      : left > 0
        ? t("The data you confirmed was deleted. Some of it changed or arrived after that and is still there: {n}", { n: left })
        : status?.state === "done"
          ? t("The data you confirmed was deleted from the server. The list shows what stays.")
          : t("What you created in the browser before encryption was turned on, such as hosts, conversations and recordings, may still be on the server in readable form. You can copy or save it and then delete it there.");
  return (
    <div className="mt-4 flex flex-col items-start gap-1" data-testid="server-data">
      <h3 className="text-[12.5px] font-medium text-neutral-200">{t("Data from the browser")}</h3>
      <p className="nx-hint" role={runs ? "status" : undefined}>{text}</p>
      {missing > 0 && <p className="text-[12.5px] text-amber-300">{t("Kept files that the server did not find and did not delete: {n}", { n: missing })}</p>}
      <button type="button" className="nx-btn nx-btn-outline mt-1" onClick={onOpen} {...disabledReasonProps(!ending, t("Encryption is being turned off. Finish or cancel that first."))}>
        {runs ? t("Show the progress…") : t("Look at the data on the server…")}
      </button>
    </div>
  );
}
