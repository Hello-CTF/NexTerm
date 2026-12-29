import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { biometricApi, vaultApi } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { DESKTOP } from "../../ipc/env";
import { isMobileShell } from "../../app/shell";
import { ask, promptText } from "../../ui/dialogs";
import { PasswordChangeForm } from "../../ui/PasswordChangeForm";
import { SecretInput } from "../../ui/SecretInput";
import { describeError } from "../../ui/errorText";
import { IconLock } from "../../ui/icons";
import { t } from "../../i18n";

// VaultCard protects the local credential vault with an optional password.
// Every action here is an explicit button press with a busy state, so a second
// click cannot submit the same change twice.
export function VaultCard() {
  const pushToast = useUi((s) => s.pushToast);
  const qc = useQueryClient();
  const [protPwd, setProtPwd] = useState("");
  const [pendingEnable, setPendingEnable] = useState(false);
  const [vaultPasswordOpen, setVaultPasswordOpen] = useState(false);
  const [autoLockDraft, setAutoLockDraft] = useState("");
  const [busy, setBusy] = useState(false);

  // refetchOnWindowFocus off: a refetch on window focus would overwrite the auto-lock draft being edited.
  const vault =
    useQuery({
      queryKey: ["vault-status"],
      queryFn: () => vaultApi.status(),
      refetchOnWindowFocus: false,
    }).data ?? null;
  const managed = vault?.managed === true;
  const vaultPasswordProtected = vault?.mode === "master" && !vault.passwordless;
  const vaultPasswordless = vault?.mode === "master" && !!vault?.passwordless;
  const systemProtection = DESKTOP && !!vault?.systemProtection;
  const refreshVault = () => void qc.invalidateQueries({ queryKey: ["vault-status"] });
  useEffect(() => {
    setAutoLockDraft(vault ? String(vault.autoLockMinutes) : "");
  }, [vault]);

  // run keeps one vault change in flight and reports its outcome in words.
  const run = async (action: () => Promise<unknown>, success: string) => {
    if (busy) return false;
    setBusy(true);
    try {
      await action();
      pushToast("success", success);
      refreshVault();
      return true;
    } catch (e) {
      pushToast("error", t("{value}. Credentials are unchanged.", { value: describeError(e) }));
      return false;
    } finally {
      setBusy(false);
    }
  };

  const autoLockUnchanged = !!vault && autoLockDraft.trim() === String(vault.autoLockMinutes);
  const saveAutoLock = () => {
    const trimmed = autoLockDraft.trim();
    const minutes = Number(trimmed);
    if (trimmed === "" || !Number.isInteger(minutes) || minutes < 0 || minutes > 1440) {
      pushToast("error", t("Enter a whole number of minutes from 0 to 1440 (0 turns auto-lock off)"));
      return;
    }
    void run(
      () => vaultApi.setAutoLock(minutes),
      minutes === 0 ? t("Idle auto-lock turned off") : t("Auto-lock after {minutes} minutes idle", { minutes }),
    );
  };

  // changeVaultPassword runs from PasswordChangeForm: it verifies the current
  // password, then sets the new one. An empty new password removes password
  // protection; errors are thrown so the form shows them inline.
  const changeVaultPassword = async (old: string, next: string) => {
    await vaultApi.unlock(old);
    if (next === "" && systemProtection) {
      await vaultApi.initDpapi(old);
      pushToast("success", t("Password protection turned off · credentials are now protected by a system-level key"));
    } else {
      await vaultApi.changePassword(old, next);
      // On iOS/Android the enrolled biometric material is the old password and is replaced here; Android asks for the
      // fingerprint or face to encrypt it. The backend removes the old material first, so a failure turns it off.
      if (next !== "" && isMobileShell()) {
        const enrolled = await biometricApi.status().then((bio) => bio.canEvaluate && bio.hasMaterial, () => false);
        try {
          if (enrolled) await biometricApi.enable(next);
        } catch {
          pushToast("info", t("Biometric quick unlock was turned off, because the new password was not saved for it. You can turn it on again the next time you unlock."));
        }
      }
      pushToast(
        "success",
        next === ""
          ? t("Password protection turned off · credentials are not affected")
          : vaultPasswordless
            ? t("Password protection turned on · credentials are not affected")
            : t("Password changed · credentials are not affected"),
      );
    }
    setVaultPasswordOpen(false);
    refreshVault();
  };

  const disableVaultEncryption = async () => {
    const ok = await ask(t("Turn off encryption?\nOnce off, credentials are protected by a system-level key and can be used without a password."));
    if (!ok) return;
    await run(() => vaultApi.initDpapi(""), t("Encryption turned off · credentials are now protected by a system-level key"));
  };

  const disablePasswordProtection = async () => {
    const promptMessage = systemProtection
      ? t("Turn off password protection?\nOnce off, credentials are protected by a system-level key and can be used without a password.\n\nEnter the current protection password:")
      : t("Turn off password protection?\nOnce off, credentials can be used without a password, but anyone who obtains the data directory can decrypt them.\n\nEnter the current protection password:");
    const old = await promptText(promptMessage, "", { secret: true });
    if (old === null) return;
    await run(
      () => (systemProtection ? vaultApi.initDpapi(old) : vaultApi.changePassword(old, "")),
      t("Password protection turned off"),
    );
  };

  return (
    <section id="settings-vault" className="nx-card scroll-mt-12">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconLock size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Credential protection")}</span>
        {vault &&
          (managed ? (
            <span className="nx-badge">{t("Server-managed")}</span>
          ) : vaultPasswordProtected ? (
            <span className="nx-badge nx-badge-green">{t("On")}</span>
          ) : vault.mode === "not_init" ? (
            <span className="nx-badge nx-badge-amber">{t("Not initialized")}</span>
          ) : vaultPasswordless ? (
            <span className="nx-badge nx-badge-amber">{t("Encryption enabled · no password set")}</span>
          ) : (
            <span className="nx-badge">{t("Not enabled")}</span>
          ))}
        {busy && (
          <span className="nx-hint" role="status">
            {t("Working…")}
          </span>
        )}
      </div>

      {managed ? (
        <>
          <p className="nx-hint mt-1" data-setting="vault-managed">
            {t("The server credential vault is managed by the server. There is no need to initialize it, set a password or lock it here.")}
          </p>
          {vault && !vault.unlocked && (
            <p className="nx-hint mt-1.5 text-amber-300" role="alert" data-setting="vault-managed-locked">
              {t("The server credential vault could not be unlocked. Contact your administrator.")}
            </p>
          )}
        </>
      ) : (
        <>
          <label className="flex cursor-pointer items-start gap-3">
            <div className="min-w-0 flex-1">
              <div className="text-[12.5px] text-neutral-200" data-setting="vault-password">{t("Protect credentials with a password")}</div>
              <p className="nx-hint mt-0.5">
                {vaultPasswordProtected
                  ? t("On: the password is required at every launch before credentials can be used.")
                  : vault?.mode === "not_init"
                    ? t("Not initialized yet: you can save passwords or private keys only after enabling protection.")
                    : vaultPasswordless
                      ? t("Enabled: credentials are stored encrypted and work without a password, but anyone with the data directory can decrypt them. Set a password to require it at every launch.")
                      : t("Off: no password is needed, credentials are protected by a system-level key and used directly after launch.")}
              </p>
            </div>
            <input
              type="checkbox"
              className="mt-0.5 h-4 w-4 shrink-0"
              checked={vaultPasswordProtected}
              disabled={busy}
              onChange={() => {
                if (vaultPasswordProtected) {
                  void disablePasswordProtection();
                } else if (vaultPasswordless) {
                  setVaultPasswordOpen(true);
                } else {
                  setProtPwd("");
                  setPendingEnable(true);
                }
              }}
            />
          </label>

          {pendingEnable && !vaultPasswordProtected && (
            <div className="mt-3 flex flex-wrap items-center gap-2">
              <div className="w-full max-w-[240px]">
                <SecretInput
                  kind="password"
                  aria-label={t("Protection password")}
                  placeholder={t("8+ chars (optional)")}
                  value={protPwd}
                  autoComplete="off"
                  disabled={busy}
                  onChange={setProtPwd}
                />
              </div>
              <button
                type="button"
                className="nx-btn nx-btn-primary"
                disabled={busy || (protPwd.length > 0 && protPwd.length < 8)}
                title={protPwd.length > 0 && protPwd.length < 8 ? t("Password must be at least 8 characters") : undefined}
                onClick={() =>
                  void run(
                    () => vaultApi.initMaster(protPwd),
                    protPwd === "" ? t("Initialization complete, no password set") : t("Password protection turned on"),
                  ).then((ok) => {
                    if (ok) setPendingEnable(false);
                  })
                }
              >
                {busy ? t("Enabling…") : t("Enable protection")}
              </button>
              <button type="button" className="nx-btn nx-btn-ghost" disabled={busy} onClick={() => setPendingEnable(false)}>
                {t("Cancel")}
              </button>
              {protPwd.length > 0 && protPwd.length < 8 && (
                <p className="nx-hint w-full text-[11px] text-amber-300" role="alert">
                  {t("At least 8 characters")}
                </p>
              )}
              <p className="nx-hint w-full text-[11px]">
                {t("The protection password applies only to this device's credential vault and is not synced. Leave it blank for no password; anyone with the data directory can then decrypt credentials. If you forget it, saved credentials cannot be recovered.")}
              </p>
            </div>
          )}

          {vault?.mode === "master" && vaultPasswordOpen && (
            <div className="mt-3">
              <PasswordChangeForm
                requireCurrent={!vaultPasswordless}
                submitLabel={vaultPasswordless ? t("Set password") : t("Confirm change")}
                allowEmpty={!vaultPasswordless}
                emptyLabel={t("Turn off password protection")}
                emptyHint={t("If both new password fields are left empty, this will turn off password protection.")}
                onSubmit={changeVaultPassword}
                onCancel={() => setVaultPasswordOpen(false)}
              />
              <p className="nx-hint mt-1.5 text-[11px]">{t("The protection password is used only for this machine's credential vault. If you forget it, saved credentials cannot be recovered.")}</p>
            </div>
          )}

          {vault?.mode === "master" && !vaultPasswordOpen && (
            <div className="mt-3 flex flex-wrap items-center gap-2">
              {!vaultPasswordless && <span className="nx-hint">{t("Lock and unlock on the \"Credentials\" page")}</span>}
              <button
                type="button"
                className={`nx-btn nx-btn-sm ${vaultPasswordless ? "nx-btn-primary" : "nx-btn-outline"}`}
                disabled={busy}
                onClick={() => setVaultPasswordOpen(true)}
              >
                {vaultPasswordless ? t("Set password") : t("Change password")}
              </button>
              {vaultPasswordless && systemProtection && (
                <button
                  type="button"
                  className="nx-btn nx-btn-outline nx-btn-sm"
                  disabled={busy}
                  onClick={() => void disableVaultEncryption()}
                >
                  {t("Turn off encryption")}
                </button>
              )}
            </div>
          )}

          {vaultPasswordProtected && (
            <div className="mt-3 border-t border-neutral-800/60 pt-3">
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-[12.5px] text-neutral-200" data-setting="vault-auto-lock">{t("Auto-lock when idle")}</span>
                <input
                  type="number"
                  className="nx-input nx-input-sm w-[96px]"
                  aria-label={t("Idle auto-lock minutes")}
                  min={0}
                  max={1440}
                  step={1}
                  value={autoLockDraft}
                  disabled={busy}
                  onChange={(e) => setAutoLockDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.preventDefault();
                      if (!autoLockUnchanged) saveAutoLock();
                    }
                  }}
                />
                <span className="nx-hint">{t("minutes; 0 disables auto-lock")}</span>
                <button
                  type="button"
                  className="nx-btn nx-btn-outline nx-btn-sm"
                  disabled={busy || autoLockUnchanged}
                  title={autoLockUnchanged ? t("No changes yet") : undefined}
                  onClick={saveAutoLock}
                >
                  {t("Save")}
                </button>
              </div>
              <p className="nx-hint mt-1.5">
                {t("The vault locks automatically after this idle time; enter the protection password to use it again.")}
              </p>
            </div>
          )}
        </>
      )}
    </section>
  );
}
