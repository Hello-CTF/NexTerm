import { useCallback, useEffect, useState } from "react";
import { useUi } from "../../app/store";
import { describeError } from "../../ui/errorText";
import { showSettingsSection } from "../settings/settingsNavigation";
import { dismissInboxGuidance } from "./firstRunGuidance";
import { refreshNotificationStatus } from "./inboxNotifications";
import { systemNotifier, type SystemNotificationStatus } from "./systemNotifications";
import { t } from "../../i18n";

// InboxGuidance is the one-time note shown the first time a session needs the user or finishes: what the
// badges and the bell mean, a way to allow system notifications, and a link to the notification settings.
export function InboxGuidance({ onNavigate }: { onNavigate: () => void }) {
  const [status, setStatus] = useState<SystemNotificationStatus | null>(() => systemNotifier().knownStatus?.() ?? null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (systemNotifier().knownStatus) return;
    let alive = true;
    systemNotifier()
      .status()
      .then((next) => alive && setStatus(next))
      .catch(() => alive && setStatus(null));
    return () => {
      alive = false;
    };
  }, []);

  const enable = useCallback(() => {
    setError(null);
    systemNotifier()
      .request()
      .then((next) => {
        refreshNotificationStatus();
        setStatus(next);
        if (next.permission === "granted") dismissInboxGuidance();
      })
      .catch((e: unknown) => setError(describeError(e)));
  }, []);

  const openSettings = useCallback(() => {
    useUi.getState().addTab({ id: "settings", kind: "settings", title: t("Settings"), closable: true });
    showSettingsSection("settings-notifications");
    dismissInboxGuidance();
    onNavigate();
  }, [onNavigate]);

  const canEnable = status?.available === true && status.permission !== "granted";
  return (
    <section
      className="mb-1.5 rounded-md border border-neutral-800 bg-neutral-950/60 px-2.5 py-2 text-[12px] text-neutral-300"
      data-inbox-guidance
      aria-label={t("About the inbox")}
    >
      <p className="text-neutral-200">{t("About the inbox")}</p>
      <p className="nx-hint mt-1">{t("A dot on a tab means a session needs attention or a long command has finished. The bell summarizes them all.")}</p>
      {canEnable && <p className="nx-hint mt-1">{t("Turn on system notifications so you are alerted even when the window is in the background.")}</p>}
      {error && <p className="mt-1 text-[11.5px] text-red-400">{error}</p>}
      <div className="mt-2 flex flex-wrap gap-1.5">
        {canEnable && (
          <button type="button" className="nx-btn nx-btn-outline nx-btn-xs" data-guidance="enable" onClick={enable}>
            {t("Allow system notifications")}
          </button>
        )}
        <button type="button" className="nx-btn nx-btn-outline nx-btn-xs" data-guidance="settings" onClick={openSettings}>
          {t("Notification settings")}
        </button>
        <button type="button" className="nx-btn nx-btn-outline nx-btn-xs" data-guidance="dismiss" onClick={dismissInboxGuidance}>
          {t("OK")}
        </button>
      </div>
    </section>
  );
}
