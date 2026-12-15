import { useCallback, useEffect, useId, useState } from "react";
import { IconChevronDown, IconChevronRight } from "../../ui/icons";
import { describeError } from "../../ui/errorText";
import { setNotificationPrefs, useNotificationPrefs, type NotificationPrefs } from "./notificationPrefs";
import { refreshNotificationStatus } from "./inboxNotifications";
import { systemNotifier, type SystemNotificationStatus } from "./systemNotifications";
import { t } from "../../i18n";

const CATEGORIES: readonly { key: Exclude<keyof NotificationPrefs, "system">; label: string; hint: string }[] = [
  { key: "needsMe", label: t("Needs attention"), hint: t("Terminal bell, a program notification, or a progress error") },
  { key: "finished", label: t("Long command finished"), hint: t("A command that ran for over 10 seconds finishes (requires shell integration)") },
  { key: "ai", label: t("AI notifications"), hint: t("Notifications from the AI assistant, shown only when the window is not in the foreground") },
  { key: "deviceAlerts", label: t("Device alerts"), hint: t("Disk, memory, CPU or offline alerts and recoveries of managed devices") },
];

function statusText(status: SystemNotificationStatus | null): string {
  if (!status) return t("Checking system notifications…");
  if (!status.available) return status.reason ?? t("This client does not support system notifications");
  if (status.permission === "denied") return status.reason ?? t("The system does not allow NexTerm to send notifications");
  if (status.permission === "prompt") return t("System notifications are not allowed yet");
  return t("System notifications available");
}

// NotificationSettings decides, for this device only, which attention states pop an operating system notification.
// The inbox in the header lists them either way.
export function NotificationSettings() {
  const prefs = useNotificationPrefs();
  // A browser knows its permission at once; the desktop asks the backend.
  const [status, setStatus] = useState<SystemNotificationStatus | null>(() => systemNotifier().knownStatus?.() ?? null);
  const [error, setError] = useState<string | null>(null);
  const [requesting, setRequesting] = useState(false);
  const categoriesId = useId();
  const [categoriesOpen, setCategoriesOpen] = useState(false);

  useEffect(() => {
    if (systemNotifier().knownStatus) return;
    let alive = true;
    systemNotifier()
      .status()
      .then((next) => alive && setStatus(next))
      .catch((e: unknown) => alive && setStatus({ available: false, reason: describeError(e) }));
    return () => {
      alive = false;
    };
  }, []);

  const request = useCallback(() => {
    if (requesting) return;
    setError(null);
    setRequesting(true);
    systemNotifier()
      .request()
      .then((next) => {
        refreshNotificationStatus();
        setStatus(next);
      })
      .catch((e: unknown) => setError(t("Failed to enable system notifications: {value}. Allow NexTerm to send notifications in system settings.", { value: describeError(e) })))
      .finally(() => setRequesting(false));
  }, [requesting]);

  const usable = status?.available === true;
  return (
    <div data-setting="system-notifications">
      <label className="flex cursor-pointer items-start gap-3">
        <div className="min-w-0 flex-1">
          <div className="text-[12.5px] text-neutral-200">{t("Show system notifications on this computer")}</div>
          <p className="nx-hint mt-0.5">{t("Show a system notification when other sessions need attention; click to jump to it.")}</p>
          <p className="nx-hint mt-0.5" role="status">
            {statusText(status)}
          </p>
          {error && <p className="mt-0.5 text-[11.5px] text-red-400">{error}</p>}
        </div>
        <input
          type="checkbox"
          className="mt-0.5 h-4 w-4 shrink-0"
          checked={prefs.system}
          onChange={(e) => setNotificationPrefs({ system: e.target.checked })}
        />
      </label>
      {usable && status?.permission !== "granted" && (
        <button type="button" className="nx-btn nx-btn-outline nx-btn-xs mt-1.5" disabled={requesting} aria-busy={requesting} onClick={request}>
          {requesting ? t("Requesting permission…") : t("Allow system notifications")}
        </button>
      )}
      <button
        type="button"
        className="mt-3 flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
        aria-expanded={categoriesOpen}
        aria-controls={categoriesId}
        onClick={() => setCategoriesOpen((open) => !open)}
      >
        {categoriesOpen ? <IconChevronDown size={12} className="shrink-0" /> : <IconChevronRight size={12} className="shrink-0" />}
        {t("Notification types")}
      </button>
      {categoriesOpen && (
        <div id={categoriesId} className="mt-2 flex flex-col gap-1.5 pl-1" aria-disabled={!prefs.system}>
          {CATEGORIES.map((category) => (
            <label key={category.key} className="flex cursor-pointer items-start gap-2.5">
              <input
                type="checkbox"
                className="mt-0.5 h-3.5 w-3.5 shrink-0"
                disabled={!prefs.system}
                checked={prefs[category.key]}
                onChange={(e) => setNotificationPrefs({ [category.key]: e.target.checked })}
              />
              <span className="min-w-0">
                <span className="text-[12px] text-neutral-200">{category.label}</span>
                <span className="nx-hint ml-1.5">{category.hint}</span>
              </span>
            </label>
          ))}
        </div>
      )}
    </div>
  );
}
