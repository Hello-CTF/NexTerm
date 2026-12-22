import { useCallback, useEffect, useId, useState } from "react";
import { IconChevronDown, IconChevronRight } from "../../ui/icons";
import { describeError } from "../../ui/errorText";
import { setNotificationPrefs, useNotificationPrefs, type NotificationCategory } from "./notificationPrefs";
import { refreshNotificationStatus } from "./inboxNotifications";
import { systemNotifier, type SystemNotificationStatus } from "./systemNotifications";
import { SyncScopeBadge } from "../settings/SyncScopeBadge";
import { t } from "../../i18n";

const CATEGORIES: readonly { key: NotificationCategory; label: string; hint: string }[] = [
  { key: "needsMe", label: t("Needs attention"), hint: t("Terminal bell, a program notification, or a progress error") },
  { key: "finished", label: t("Long command finished"), hint: t("A command that ran for over 10 seconds finishes (requires shell integration)") },
  { key: "ai", label: t("AI notifications"), hint: t("Notifications from the AI assistant, shown only when the window is not in the foreground") },
  { key: "deviceAlerts", label: t("Device alerts"), hint: t("Disk, memory, CPU or offline alerts and recoveries of managed devices") },
];

function statusText(status: SystemNotificationStatus | null): string {
  if (!status) return t("Checking system notifications…");
  if (!status.available) return status.reason ?? t("This client does not support system notifications");
  if (status.permission === "denied") return status.reason ?? t("The system does not allow NexTerm to send notifications");
  if (status.permission === "prompt") return status.reason ?? t("System notifications are not allowed yet");
  return status.reason ?? t("System notifications available");
}

// NotificationSettings decides which attention states pop an operating system notification. The switch for this
// device stays on it; the notification types follow the account. The inbox in the header lists them either way.
export function NotificationSettings() {
  const prefs = useNotificationPrefs();
  // A browser knows its permission at once; the desktop asks the backend.
  const [status, setStatus] = useState<SystemNotificationStatus | null>(() => systemNotifier().knownStatus?.() ?? null);
  const [error, setError] = useState<string | null>(null);
  const [requesting, setRequesting] = useState(false);
  const categoriesId = useId();
  const [categoriesOpen, setCategoriesOpen] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);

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
          <div className="flex flex-wrap items-center gap-2 text-[12.5px] text-neutral-200">
            {t("Show system notifications on this device")}
            <SyncScopeBadge scope="local" />
          </div>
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
          onChange={(e) => void setNotificationPrefs({ system: e.target.checked })}
        />
      </label>
      {usable && status?.permission !== "granted" && (
        <button type="button" className="nx-btn nx-btn-outline nx-btn-xs mt-1.5" disabled={requesting} aria-busy={requesting} onClick={request}>
          {requesting ? t("Requesting permission…") : t("Allow system notifications")}
        </button>
      )}
      <div className="mt-3 flex flex-wrap items-center gap-2">
        <button
          type="button"
          className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
          aria-expanded={categoriesOpen}
          aria-controls={categoriesId}
          onClick={() => setCategoriesOpen((open) => !open)}
        >
          {categoriesOpen ? <IconChevronDown size={12} className="shrink-0" /> : <IconChevronRight size={12} className="shrink-0" />}
          {t("Notification types")}
        </button>
        <SyncScopeBadge scope="sync" />
      </div>
      {saveError && (
        <p role="alert" className="mt-1 text-[11.5px] text-red-400">
          {saveError}
        </p>
      )}
      {categoriesOpen && (
        <div id={categoriesId} className="mt-2 flex flex-col gap-1.5 pl-1" aria-disabled={!prefs.system}>
          {CATEGORIES.map((category) => (
            <label key={category.key} className="flex cursor-pointer items-start gap-2.5">
              <input
                type="checkbox"
                className="mt-0.5 h-3.5 w-3.5 shrink-0"
                disabled={!prefs.system}
                checked={prefs[category.key]}
                onChange={(e) => {
                  setSaveError(null);
                  setNotificationPrefs({ [category.key]: e.target.checked }).catch((error: unknown) =>
                    setSaveError(t("Could not save the notification types: {value}", { value: describeError(error) })),
                  );
                }}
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
