import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { WEB } from "../ipc/env";
import { useAuth } from "../features/auth/store";
import { useUi } from "./store";
import { describeError } from "../ui/errorText";
import { IconLock, IconXCircle } from "../ui/icons";
import { biometricApi, systemApi, vaultApi } from "../ipc/commands";
import { t, translateMessage } from "../i18n";

export function DekUnlockBanner() {
  if (WEB) return <WebDekUnlockBanner />;
  return <NativeVaultUnlockBanner />;
}

// After a browser refresh, the session is restored via cookie but the DEK is gone with the cleared memory, so auto sync stalls silently;
// this persistent banner is the main-UI unlock entry besides the settings SyncCard, and stays until unlocked or dismissed.
function WebDekUnlockBanner() {
  const user = useAuth((s) => s.user);
  const dek = useAuth((s) => s.dek);
  const gate = useAuth((s) => s.gate);
  const unlockDEK = useAuth((s) => s.unlockDEK);
  const [dismissedFor, setDismissedFor] = useState<string | null>(null);
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  if (gate !== "ready" || !user || dek !== null || dismissedFor === user.id) return null;

  const submit = async () => {
    if (busy || !password) return;
    setError(null);
    setBusy(true);
    try {
      await unlockDEK(password);
      setPassword("");
      useUi.getState().pushToast("success", t("Unlocked; resuming sync"));
    } catch (e) {
      setError(describeError(e));
      setPassword("");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div
      className="flex h-[34px] shrink-0 items-center gap-2 border-b border-amber-500/20 bg-amber-500/10 px-3 text-xs text-amber-300"
      role="region"
      aria-label={t("Data key is locked")}
    >
      <IconLock size={13} className="shrink-0 text-amber-300" />
      <span className="min-w-0 truncate">
        {t("The data key is locked and sync is paused. Enter your account password to resume sync and restore encrypted content.")}
      </span>
      <div className="nx-spacer" />
      {error && (
        <span className="flex min-w-0 shrink items-center gap-1 text-red-300" role="alert">
          <IconXCircle size={12} className="shrink-0" />
          <span className="truncate" title={error}>
            {error}
          </span>
        </span>
      )}
      <input
        className="nx-input nx-input-sm w-40 shrink-0"
        type="password"
        placeholder={t("Account password")}
        aria-label={t("Account password")}
        autoComplete="current-password"
        value={password}
        disabled={busy}
        onChange={(e) => setPassword(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Enter") void submit();
        }}
      />
      <button
        type="button"
        className="nx-btn nx-btn-primary nx-btn-sm shrink-0"
        disabled={busy || !password}
        onClick={() => void submit()}
      >
        {busy ? t("Unlocking…") : t("Unlock")}
      </button>
      <button
        type="button"
        className="nx-btn nx-btn-outline nx-btn-sm shrink-0"
        onClick={() => setDismissedFor(user.id)}
      >
        {t("Later")}
      </button>
    </div>
  );
}

// Native (desktop and mobile) vault-locked banner: the vault master password protects sync link secrets and credentials; locked means sync stalls;
// after a successful unlock, the existing fireUnlocked → wake chain resumes sync automatically.
// Biometric quick unlock is iOS/Android only: the unlock material is that master password (iOS stores it in the Keychain bound to the current Face ID set,
// Android encrypts it with a Keystore key that only a successful prompt releases), verification goes through the system biometric prompt,
// and success still takes the existing vault_unlock path; cancel/failure keeps the password input. Desktop has only the password unlock branch.
const DONT_ASK_KEY = "nexterm.biometricUnlock.dontAsk";

function dontAskBiometricAgain(): boolean {
  try {
    return window.localStorage.getItem(DONT_ASK_KEY) === "1";
  } catch {
    return false;
  }
}

function NativeVaultUnlockBanner() {
  const qc = useQueryClient();
  const pushToast = useUi((s) => s.pushToast);
  const platform = useQuery({ queryKey: ["app-platform"], queryFn: () => systemApi.platform() });
  const mobile = platform.data === "ios" || platform.data === "android";
  const supported =
    mobile || platform.data === "darwin" || platform.data === "windows" || platform.data === "linux";
  const bioLabel = platform.data === "ios" ? t("Face ID") : t("Biometrics");
  const vault = useQuery({ queryKey: ["vault-status"], queryFn: () => vaultApi.status(), enabled: supported });
  const bio = useQuery({
    queryKey: ["biometric-status"],
    queryFn: () => biometricApi.status(),
    enabled: mobile,
  });

  const [dismissed, setDismissed] = useState(false);
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [offerEnable, setOfferEnable] = useState<string | null>(null);
  const [confirmDisable, setConfirmDisable] = useState(false);

  const st = vault.data;
  const locked = !!st?.initialized && !st.unlocked && st.mode === "master" && !st.passwordless;
  if (!supported || dismissed) return null;
  if (!locked && offerEnable === null) return null;

  const refreshUnlocked = async () => {
    await qc.invalidateQueries({ queryKey: ["vault-status"] });
    void qc.invalidateQueries({ queryKey: ["credentials"] });
  };

  const submit = async () => {
    if (busy || !password) return;
    const pw = password;
    setError(null);
    setNotice(null);
    setBusy(true);
    try {
      await vaultApi.unlock(pw);
      setPassword("");
      await refreshUnlocked();
      const b = bio.data;
      if (b?.canEvaluate && !b.hasMaterial && !dontAskBiometricAgain()) {
        setOfferEnable(pw);
      } else {
        pushToast("success", t("Unlocked; resuming sync"));
      }
    } catch (e) {
      setError(describeError(e));
      setPassword("");
    } finally {
      setBusy(false);
    }
  };

  const faceUnlock = async () => {
    if (busy) return;
    setError(null);
    setNotice(null);
    setBusy(true);
    try {
      const r = await biometricApi.unlock();
      if (!r.ok || !r.password) {
        setNotice(r.message ? translateMessage(r.message) : t("Verification failed. Unlock with your password."));
        // A changed fingerprint or face set turns quick unlock off.
        void qc.invalidateQueries({ queryKey: ["biometric-status"] });
        return;
      }
      await vaultApi.unlock(r.password);
      await refreshUnlocked();
      pushToast("success", t("Unlocked; resuming sync"));
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(false);
    }
  };

  const enableBiometric = async () => {
    if (busy || offerEnable === null) return;
    setBusy(true);
    setError(null);
    try {
      await biometricApi.enable(offerEnable);
      setOfferEnable(null);
      void qc.invalidateQueries({ queryKey: ["biometric-status"] });
      pushToast("success", t("Quick unlock with {bioLabel} turned on", { bioLabel }));
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(false);
    }
  };

  const disableBiometric = async () => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await biometricApi.disable();
      setConfirmDisable(false);
      void qc.invalidateQueries({ queryKey: ["biometric-status"] });
      pushToast("success", t("Quick unlock with {bioLabel} turned off", { bioLabel }));
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(false);
    }
  };

  if (offerEnable !== null) {
    return (
      <div
        className="flex h-[34px] shrink-0 items-center gap-2 border-b border-amber-500/20 bg-amber-500/10 px-3 text-xs text-amber-300"
        role="region"
        aria-label={t("Enable quick unlock with {bioLabel}", { bioLabel })}
      >
        <IconLock size={13} className="shrink-0 text-amber-300" />
        <span className="min-w-0 truncate">{t("Unlocked. Enable quick unlock with {bioLabel}? After verification you won't need to type the password", { bioLabel })}</span>
        <div className="nx-spacer" />
        {error && (
          <span className="flex min-w-0 shrink items-center gap-1 text-red-300" role="alert">
            <IconXCircle size={12} className="shrink-0" />
            <span className="truncate" title={error}>
              {error}
            </span>
          </span>
        )}
        <button
          type="button"
          className="nx-btn nx-btn-primary nx-btn-sm shrink-0"
          disabled={busy}
          onClick={() => void enableBiometric()}
        >
          {t("Enable {bioLabel}", { bioLabel })}
        </button>
        <button
          type="button"
          className="nx-btn nx-btn-outline nx-btn-sm shrink-0"
          disabled={busy}
          onClick={() => setOfferEnable(null)}
        >
          {t("Not now")}
        </button>
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
          disabled={busy}
          onClick={() => {
            try {
              window.localStorage.setItem(DONT_ASK_KEY, "1");
            } catch {
              // Ignore
            }
            setOfferEnable(null);
          }}
        >
          {t("Do not show again")}
        </button>
      </div>
    );
  }

  const canFaceUnlock = !!bio.data?.canEvaluate && !!bio.data?.hasMaterial;

  return (
    <div
      className="flex h-[34px] shrink-0 items-center gap-2 border-b border-amber-500/20 bg-amber-500/10 px-3 text-xs text-amber-300"
      role="region"
      aria-label={t("Credential vault locked")}
    >
      <IconLock size={13} className="shrink-0 text-amber-300" />
      <span className="min-w-0 truncate">
        {mobile
          ? t("The credential vault is locked and sync is paused; enter the protection password or unlock with {bioLabel}", { bioLabel })
          : t("The credential vault is locked and sync is paused; enter the protection password to resume sync and use credentials")}
      </span>
      <div className="nx-spacer" />
      {error && (
        <span className="flex min-w-0 shrink items-center gap-1 text-red-300" role="alert">
          <IconXCircle size={12} className="shrink-0" />
          <span className="truncate" title={error}>
            {error}
          </span>
        </span>
      )}
      {notice && !error && (
        <span className="min-w-0 shrink truncate text-amber-300" role="status">
          {notice}
        </span>
      )}
      {canFaceUnlock &&
        (confirmDisable ? (
          <>
            <span className="min-w-0 shrink truncate text-amber-300">{t("After turning this off, you must enter the protection password to unlock next time")}</span>
            <button
              type="button"
              className="nx-btn nx-btn-outline nx-btn-sm shrink-0"
              disabled={busy}
              onClick={() => void disableBiometric()}
            >
              {t("Confirm turning off")}
            </button>
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
              disabled={busy}
              onClick={() => setConfirmDisable(false)}
            >
              {t("Cancel")}
            </button>
          </>
        ) : (
          <>
            <button
              type="button"
              className="nx-btn nx-btn-primary nx-btn-sm shrink-0"
              disabled={busy}
              onClick={() => void faceUnlock()}
            >
              {busy ? t("Verifying…") : t("Unlock with {bioLabel}", { bioLabel })}
            </button>
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
              disabled={busy}
              title={t("Delete unlock material saved on this machine")}
              onClick={() => setConfirmDisable(true)}
            >
              {t("Turn off {bioLabel}", { bioLabel })}
            </button>
          </>
        ))}
      <input
        className="nx-input nx-input-sm w-40 shrink-0"
        type="password"
        placeholder={t("Protection password")}
        aria-label={t("Protection password")}
        autoComplete="current-password"
        value={password}
        disabled={busy}
        onChange={(e) => setPassword(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Enter") void submit();
        }}
      />
      <button
        type="button"
        className="nx-btn nx-btn-outline nx-btn-sm shrink-0"
        disabled={busy || !password}
        onClick={() => void submit()}
      >
        {t("Unlock")}
      </button>
      <button
        type="button"
        className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
        disabled={busy}
        onClick={() => setDismissed(true)}
      >
        {t("Later")}
      </button>
    </div>
  );
}
