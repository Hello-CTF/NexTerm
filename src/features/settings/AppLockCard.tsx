import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { vaultApi } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import { useUi } from "../../app/store";
import { useAuth } from "../auth/store";
import { formatBinding, useKeybindings } from "../../app/keybindings";
import {
  MAX_APP_LOCK_IDLE_MINUTES,
  requestAppLock,
  setAppLockIdleMinutes,
  useAppLockIdleMinutes,
} from "../../app/appLock";
import { IconLock } from "../../ui/icons";
import { t } from "../../i18n";

// AppLockCard configures the whole-app lock screen: lock now, and an optional idle auto-lock kept on this device.
export function AppLockCard() {
  const pushToast = useUi((s) => s.pushToast);
  const idleMinutes = useAppLockIdleMinutes();
  const [draft, setDraft] = useState(String(idleMinutes));
  useEffect(() => setDraft(String(idleMinutes)), [idleMinutes]);
  const binding = useKeybindings().lockApp;
  const user = useAuth((s) => s.user);
  const vault = useQuery({
    queryKey: ["vault-status"],
    queryFn: () => vaultApi.status(),
    enabled: !WEB,
    refetchOnWindowFocus: false,
  }).data;
  const available = WEB
    ? !!user
    : !!vault && vault.initialized && vault.mode === "master" && !vault.passwordless && !vault.managed;

  const unchanged = draft.trim() === String(idleMinutes);
  const save = () => {
    const trimmed = draft.trim();
    const minutes = Number(trimmed);
    if (trimmed === "" || !Number.isInteger(minutes) || minutes < 0 || minutes > MAX_APP_LOCK_IDLE_MINUTES) {
      pushToast("error", t("Enter a whole number of minutes from 0 to 1440 (0 turns auto-lock off)"));
      return;
    }
    setAppLockIdleMinutes(minutes);
    pushToast(
      "success",
      minutes === 0 ? t("Idle auto-lock for NexTerm turned off") : t("NexTerm locks after {minutes} idle minutes", { minutes }),
    );
  };

  return (
    <section id="settings-app-lock" className="nx-card scroll-mt-12">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconLock size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Lock NexTerm")}</span>
      </div>
      <p className="nx-hint mt-1">
        {WEB
          ? t("When locked, the UI is hidden and ignores input while terminals and transfers keep running. Unlock with your account password. System notifications while locked show only \"NexTerm is locked\" and a count.")
          : t("When locked, the UI is hidden and ignores input while terminals and transfers keep running. Unlock with the credential vault protection password (biometrics on mobile). System notifications while locked show only \"NexTerm is locked\" and a count.")}
      </p>
      {!available && (
        <p className="nx-hint mt-1.5 text-amber-300" data-setting="app-lock-unavailable">
          {WEB
            ? t("Sign in to a server account before locking.")
            : t("Set a protection password under \"Credential protection\" above first.")}
        </p>
      )}
      <div className="mt-3 flex flex-wrap items-center gap-2">
        <button
          type="button"
          className="nx-btn nx-btn-outline nx-btn-sm"
          disabled={!available}
          onClick={() => void requestAppLock()}
        >
          {t("Lock now")}
        </button>
        <span className="nx-hint">
          {binding ? t("Shortcut {binding}", { binding: formatBinding(binding) }) : t("No shortcut assigned; set one under Shortcuts")}
        </span>
      </div>
      <div className="mt-3 border-t border-neutral-800/60 pt-3">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-[12.5px] text-neutral-200" data-setting="app-lock-idle">
            {t("Idle auto-lock for NexTerm")}
          </span>
          <input
            type="number"
            className="nx-input nx-input-sm w-[96px]"
            aria-label={t("Minutes of inactivity before NexTerm locks")}
            min={0}
            max={MAX_APP_LOCK_IDLE_MINUTES}
            step={1}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                if (!unchanged) save();
              }
            }}
          />
          <span className="nx-hint">{t("minutes; 0 disables auto-lock")}</span>
          <button
            type="button"
            className="nx-btn nx-btn-outline nx-btn-sm"
            disabled={unchanged}
            title={unchanged ? t("No changes yet") : undefined}
            onClick={save}
          >
            {t("Save")}
          </button>
        </div>
        <p className="nx-hint mt-1.5">
          {t("Setting for this device only, not synced with the account. Locks after this long without keyboard, mouse, or touch input; terminal output does not count as input.")}
        </p>
      </div>
    </section>
  );
}
