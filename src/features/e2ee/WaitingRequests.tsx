import { useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import type { E2EEProblem, E2EEWaiting } from "../../ipc/generated/types";
import { usePolling } from "../../app/usePolling";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";
import { ProblemNotice } from "./parts";

const POLL_MS = 5000;

/** Settings pages stay mounted while another page or tab is shown; nothing is asked for them then. */
export function isShown(element: Element | null): boolean {
  if (!element || element.closest("[hidden]")) return false;
  return typeof element.checkVisibility === "function" ? element.checkVisibility() : true;
}

/**
 * The devices that wait for a short code. The name and address are what the sign-in said and prove nothing, so picking
 * one only starts the comparison of the codes.
 */
export function WaitingRequests({ onPick }: { onPick: (request: E2EEWaiting) => void }) {
  const root = useRef<HTMLDivElement>(null);
  const [requests, setRequests] = useState<E2EEWaiting[]>([]);
  const [problem, setProblem] = useState<E2EEProblem | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [refusing, setRefusing] = useState<string | null>(null);

  const load = async () => {
    if (!isShown(root.current)) return;
    try {
      const result = await e2eeApi.requests();
      if (!root.current) return;
      setRequests(result.requests);
      setProblem(result.problem ?? null);
      setError(null);
    } catch (cause) {
      if (root.current) setError(describeError(cause));
    }
  };
  usePolling(load, { intervalMs: POLL_MS });

  const refuse = async (request: E2EEWaiting) => {
    setRefusing(request.id);
    try {
      const result = await e2eeApi.refuseRequest(request.id);
      if (!root.current) return;
      // An expired request is gone as well.
      if (!result.problem || result.problem.reason === "expired") setRequests((list) => list.filter((item) => item.id !== request.id));
      else setProblem(result.problem);
    } catch (cause) {
      if (root.current) setError(describeError(cause));
    } finally {
      if (root.current) setRefusing(null);
    }
  };

  return (
    <div ref={root} className="flex flex-col gap-2">
      <h3 className="text-[12.5px] font-medium text-neutral-200">{t("Waiting for approval")}</h3>
      <ProblemNotice problem={problem} error={error} />
      {requests.length === 0 ? (
        <p className="nx-hint" role="status">{t("No device is waiting. A new device appears here when it uses a short code.")}</p>
      ) : (
        <>
          <ul className="nx-e2ee-devices">
            {requests.map((request) => (
              <li key={request.id} className="nx-e2ee-device">
                <div className="nx-e2ee-device-main">
                  <div className="font-medium text-neutral-100">{request.name || t("Unnamed device")}</div>
                  <div className="nx-hint">{t("Address {origin}", { origin: request.origin })}</div>
                </div>
                <div className="flex gap-2">
                  <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={refusing !== null} aria-label={t("Refuse {name}", { name: request.name || t("Unnamed device") })} onClick={() => void refuse(request)}>
                    {t("Refuse")}
                  </button>
                  <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={refusing !== null} aria-label={t("Continue with {name}", { name: request.name || t("Unnamed device") })} onClick={() => onPick(request)}>
                    {t("Continue…")}
                  </button>
                </div>
              </li>
            ))}
          </ul>
          <p className="nx-hint">{t("Refuse every device you do not know, and then change your sign-in password: whoever asked here knows it.")}</p>
        </>
      )}
    </div>
  );
}
