import { useEffect, useRef, useState } from "react";
import { localHelperApi, type LocalHelperExposure } from "../../ipc/commands";
import { useDesktopSyncLoggedIn } from "../auth/syncStatusAccess";
import { useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { t, translateMessage } from "../../i18n";
import { reportSettingVisible } from "./settingsIndex";

const STATE_TEXT: Record<string, string> = {
  off: t("Not exposed"),
  unavailable: t("Temporarily unavailable"),
  enrolling: t("Enrolling"),
  connecting: t("Not connected to the server"),
  online: t("Connected"),
  revoked: t("Revoked"),
  failed: t("An error occurred"),
};

// What exposure hands over, stated plainly: the confirmation and the hint must not understate it.
const EXPOSE_CONFIRM = [
  t("Once exposed, this is equivalent to handing the current user's command-line access on this computer to the synced server account: the server's operators or administrators, and anyone who can control the server or that account, can run arbitrary commands on this computer as the current user, including through that account's AI assistant (including scheduled tasks) and batch runs."),
  t("\"Cannot be shared with other accounts\" only means the sharing feature is unavailable; it does not restrict the people listed above."),
  t("Terminals opened remotely keep running after you turn off exposure and must be ended in \"Background sessions\"; locking the credential vault does not stop exposure. The device also periodically reports CPU, memory, disk and uptime to the server."),
  t("Are you sure you want to expose it?"),
].join("\n");

const EXPOSE_HINT =
  t("Once exposed, server operators, administrators, and anyone who can control the server or the account (including that account's AI assistant, scheduled tasks and batch runs) can run arbitrary commands on this computer as the current user; this computer also reports runtime metrics to the server. Turning off exposure does not end remote terminals that are already open; end them in \"Background sessions\". Locking the credential vault does not stop exposure.");

// The status changes on its own while exposure is on (connecting, online, revoked), so it is polled while shown.
const POLL_MS = 5000;

function sameExposure(a: LocalHelperExposure | null, b: LocalHelperExposure): boolean {
  if (!a) return false;
  const keys = new Set([...Object.keys(a), ...Object.keys(b)]) as Set<keyof LocalHelperExposure>;
  return [...keys].every((key) => a[key] === b[key]);
}

// LocalHelperExposureSettings lets this desktop expose its local terminals to the server account it is linked to,
// so that account's browsers and phones can list and attach them. It renders nothing where exposure is unsupported,
// nor while no account is logged in and exposure is off: there is nothing to expose to. Exposure that is on stays
// visible so it can always be turned off.
// visible is false while the settings group it belongs to is not on screen: the status is still read once then, because
// settings search has to know whether the setting exists.
export function LocalHelperExposureSettings({ visible = true }: { visible?: boolean }) {
  const pushToast = useUi((s) => s.pushToast);
  const [status, setStatus] = useState<LocalHelperExposure | null>(null);
  const [busy, setBusy] = useState(false);
  // The login state comes from the shared desktop sync store, which follows sync://status without a listener per view.
  const loggedIn = useDesktopSyncLoggedIn();

  const loadedRef = useRef(false);
  // Set where polling has nothing more to learn; showing the setting again does not start it again.
  const settledRef = useRef(false);
  useEffect(() => {
    if (settledRef.current || (!visible && loadedRef.current)) return;
    let cancelled = false;
    const timer = visible ? window.setInterval(() => void load(), POLL_MS) : undefined;
    const settle = () => {
      settledRef.current = true;
      window.clearInterval(timer);
    };
    const load = () =>
      Promise.resolve()
        .then(() => localHelperApi.getExposure())
        .then((value) => {
          if (cancelled) return;
          loadedRef.current = true;
          setStatus((current) => (sameExposure(current, value) ? current : value));
          // Where exposure is unsupported it never changes.
          if (!value.enabled && value.state === "unavailable") settle();
        })
        .catch(() => {
          if (cancelled) return;
          setStatus(null);
          settle();
        });
    void load();
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [visible]);

  const hidden = !status || (!status.enabled && (status.state === "unavailable" || !loggedIn));
  // Settings search (and the jump palette) only offer this setting while it is shown.
  useEffect(() => reportSettingVisible("local-helper-exposure", !hidden), [hidden]);
  if (hidden || !status) return null;

  const toggle = async () => {
    if (busy) return;
    const enabling = !status.enabled;
    if (enabling) {
      const ok = await ask(EXPOSE_CONFIRM, { title: t("Expose local terminals to the server"), kind: "warning" });
      if (!ok) return;
    }
    setBusy(true);
    try {
      setStatus(await localHelperApi.setExposure(enabling));
    } catch (error) {
      pushToast("error", enabling ? t("Failed to expose the local terminal: {error}", { error: describeError(error) }) : t("Failed to stop exposing the local terminal: {error}", { error: describeError(error) }));
      try {
        setStatus(await localHelperApi.getExposure());
      } catch {
        // Keep the last status.
      }
    } finally {
      setBusy(false);
    }
  };

  const badge = status.state === "online" ? "nx-badge nx-badge-green" : status.state === "off" ? "nx-badge" : "nx-badge nx-badge-amber";
  return (
    <section className="nx-card" data-setting="local-helper-exposure">
      <label className="flex cursor-pointer items-start gap-3" data-local-helper-exposure={status.state}>
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-2 text-[12.5px] text-neutral-200">
            {t("Expose local terminals to server accounts")}
            <span className={badge}>{STATE_TEXT[status.state] ?? status.state}</span>
          </div>
          <p className="nx-hint mt-1">{EXPOSE_HINT}</p>
          {status.reason && <p className="nx-hint mt-1 text-amber-300">{translateMessage(status.reason)}</p>}
        </div>
        <input
          type="checkbox"
          className="mt-0.5 h-4 w-4 shrink-0"
          aria-label={t("Expose local terminals to server accounts")}
          checked={status.enabled}
          disabled={busy}
          onChange={() => void toggle()}
        />
      </label>
    </section>
  );
}
