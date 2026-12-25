// Account gate: first-time init / login / register / reset_required forced password change / one-time recovery key display.
// Mounted by WebRoot, so only in the browser. Renders a fullscreen overlay while the gate asks for something; the
// "ready" and "account" states show their own page.

import { useEffect, useState, type FormEvent } from "react";
import { useAuth, type RecoveryKeyIssue } from "./store";
import { appError, describeError } from "../../ui/errorText";
import { copyText } from "../../ui/clipboard";
import { authApi, type TotpSetup } from "../../ipc/authApi";
import {
  IconCheckCircle,
  IconCopy,
  IconInfo,
  IconKey,
  IconLock,
  IconRefresh,
  IconShield,
  IconXCircle,
} from "../../ui/icons";
import { t } from "../../i18n";

type Screen = "setup" | "login" | "register" | "reset_required" | "recovery" | "mfa_enroll";

export function AuthGate() {
  const gate = useAuth((s) => s.gate);
  const status = useAuth((s) => s.status);
  const pendingRecoveryKey = useAuth((s) => s.pendingRecoveryKey);
  const clearPendingRecoveryKey = useAuth((s) => s.clearPendingRecoveryKey);
  const droppedKeyNotice = useAuth((s) => s.droppedKeyNotice);
  const clearDroppedKeyNotice = useAuth((s) => s.clearDroppedKeyNotice);
  const pendingMfa = useAuth((s) => s.pendingMfa);

  const [screen, setScreen] = useState<Screen | null>(null);
  const [recoveryIssue, setRecoveryIssue] = useState<RecoveryKeyIssue | null>(null);

  useEffect(() => {
    void useAuth.getState().refresh();
  }, []);

  useEffect(() => {
    if (gate === "setup") setScreen("setup");
    else if (gate === "login") setScreen("login");
    else if (gate === "reset_required") setScreen("reset_required");
    else if (gate === "mfa_enroll") setScreen("mfa_enroll");
    else setScreen(null);
    // The second factor of a sign-in after a password recovery is asked for on the sign-in page.
  }, [gate, pendingMfa]);

  if (droppedKeyNotice) {
    return (
      <div className="nx-auth-gate fixed inset-0 z-50 flex items-center justify-center bg-neutral-950/85 p-4 backdrop-blur-sm">
        <div className="nx-card w-full max-w-[420px]">
          <p className="nx-alert nx-alert-info" role="alert">{droppedKeyNotice}</p>
          <button type="button" className="nx-btn nx-btn-primary mt-4 w-full" onClick={clearDroppedKeyNotice}>{t("OK")}</button>
        </div>
      </div>
    );
  }

  // The one-time recovery key issued after successful init/register/password change takes display precedence over the gate state
  const issue = recoveryIssue ?? pendingRecoveryKey;
  if (issue) {
    return (
      <div className="nx-auth-gate fixed inset-0 z-50 flex items-center justify-center bg-neutral-950/85 p-4 backdrop-blur-sm">
        <div className="nx-card w-full max-w-[420px]">
          <RecoveryKeyScreen
            issue={issue}
            onDone={() => {
              setRecoveryIssue(null);
              clearPendingRecoveryKey();
            }}
          />
        </div>
      </div>
    );
  }

  if (gate === "loading") {
    return (
      <div className="nx-auth-gate fixed inset-0 z-50 flex items-center justify-center bg-neutral-950/85 p-4 backdrop-blur-sm">
        <div className="nx-card flex w-full max-w-[420px] items-center justify-center">
          <IconRefresh size={18} className="animate-spin text-neutral-400" />
        </div>
      </div>
    );
  }
  if (gate === "ready" || gate === "account" || screen === null) return null;

  return (
    <div className="nx-auth-gate fixed inset-0 z-50 flex items-center justify-center bg-neutral-950/85 p-4 backdrop-blur-sm">
      <div className="nx-card w-full max-w-[420px]">
        {screen === "setup" && <SetupForm />}
        {screen === "login" && (pendingMfa ? <TotpChallengeForm /> : <LoginForm onNavigate={setScreen} registrationOpen={status?.registration_open ?? false} />)}
        {screen === "register" && <RegisterForm onBack={() => setScreen("login")} />}
        {screen === "reset_required" && <ResetRequiredForm />}
        {screen === "recovery" && <RecoveryForm onBack={() => setScreen("login")} />}
        {screen === "mfa_enroll" && <MfaEnrollForm />}
      </div>
    </div>
  );
}

function GateError({ error }: { error: { code: string; message: string } | null }) {
  if (!error) return null;
  return (
    <div className="nx-alert nx-alert-danger mt-3 flex items-start gap-2" role="alert">
      <IconXCircle size={13} className="mt-0.5 shrink-0" />
      <span className="min-w-0 flex-1 break-words">{describeError(error)}</span>
    </div>
  );
}

function Field(props: {
  label: string;
  value: string;
  onChange: (v: string) => void;
  type?: string;
  placeholder?: string;
  autoComplete?: string;
  mono?: boolean;
  /** A code or key shown as text: voice input never targets it. */
  secret?: boolean;
}) {
  return (
    <label className="mt-3 block">
      <span className="mb-1 block text-[12px] text-neutral-400">{props.label}</span>
      <input
        className={`nx-input w-full ${props.mono ? "font-mono" : ""}`}
        type={props.type ?? "text"}
        value={props.value}
        placeholder={props.placeholder}
        autoComplete={props.autoComplete}
        data-no-dictation={props.secret ? "" : undefined}
        onChange={(e) => props.onChange(e.target.value)}
      />
    </label>
  );
}

function SetupForm() {
  const initSuperadmin = useAuth((s) => s.initSuperadmin);
  const status = useAuth((s) => s.status);
  const error = useAuth((s) => s.error);
  const clearError = useAuth((s) => s.clearError);
  const [code, setCode] = useState("");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [busy, setBusy] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setFormError(null);
    clearError();
    if (password.length < 8) {
      setFormError(t("Password must be at least 8 characters"));
      return;
    }
    if (password !== confirm) {
      setFormError(t("The two passwords do not match"));
      return;
    }
    setBusy(true);
    try {
      await initSuperadmin(code.trim(), username.trim(), password);
    } catch {
      // The error is already surfaced in the store
    } finally {
      setBusy(false);
    }
  };

  return (
    <form onSubmit={(e) => void submit(e)}>
      <div className="mb-1 flex items-center gap-2">
        <IconShield size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Initialize NexTerm")}</span>
      </div>
      <p className="nx-hint">{t("Enter the one-time setup code printed in the server console to create the super administrator.")}</p>
      <Field label={t("Initialization code")} value={code} onChange={setCode} mono secret placeholder={t("Initialization code printed in the console")} autoComplete="off" />
      <Field label={t("Username")} value={username} onChange={setUsername} placeholder={t("Super administrator username")} autoComplete="username" />
      <Field label={t("Password")} value={password} onChange={setPassword} type="password" placeholder={t("At least 8 characters")} autoComplete="new-password" />
      <Field label={t("Confirm password")} value={confirm} onChange={setConfirm} type="password" placeholder={t("Enter again")} autoComplete="new-password" />
      {formError && <GateError error={appError("bad_param", formError)} />}
      <GateError error={error} />
      <button className="nx-btn nx-btn-primary mt-4 w-full" disabled={busy || !code.trim() || !username.trim()}>
        {busy ? t("Creating…") : t("Create super administrator")}
      </button>
      {status?.auth === "loopback" && (
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-sm mt-3 w-full"
          onClick={() => useAuth.setState({ gate: "ready" })}
        >
          {t("Skip setup and use anonymously")}
        </button>
      )}
      {status?.auth === "off" && (
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-sm mt-3 w-full"
          onClick={() => useAuth.setState({ gate: "ready" })}
        >
          {t("Accounts are turned off. Back to the app.")}
        </button>
      )}
    </form>
  );
}

function LoginForm({ onNavigate, registrationOpen }: { onNavigate: (s: Screen) => void; registrationOpen: boolean }) {
  const login = useAuth((s) => s.login);
  const error = useAuth((s) => s.error);
  const clearError = useAuth((s) => s.clearError);
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    clearError();
    setBusy(true);
    try {
      await login(username.trim(), password);
    } catch {
      // The error is already surfaced in the store
    } finally {
      setBusy(false);
    }
  };

  return (
    <form onSubmit={(e) => void submit(e)}>
      <div className="mb-1 flex items-center gap-2">
        <IconLock size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Sign in")}</span>
      </div>
      <Field label={t("Username")} value={username} onChange={setUsername} autoComplete="username" />
      <Field label={t("Password")} value={password} onChange={setPassword} type="password" autoComplete="current-password" />
      <GateError error={error} />
      <button className="nx-btn nx-btn-primary mt-4 w-full" disabled={busy || !username.trim() || !password}>
        {busy ? t("Signing in…") : t("Sign in")}
      </button>
      <div className="mt-3 flex flex-wrap items-center justify-between gap-x-2 gap-y-1 text-[12px]">
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => onNavigate("recovery")}>
          {t("Reset password with recovery key")}
        </button>
        {registrationOpen && (
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => onNavigate("register")}>
            {t("Register a new account")}
          </button>
        )}
      </div>
    </form>
  );
}

function TotpChallengeForm() {
  const verifyMfa = useAuth((s) => s.verifyMfa);
  const cancelMfa = useAuth((s) => s.cancelMfa);
  const error = useAuth((s) => s.error);
  const clearError = useAuth((s) => s.clearError);
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    clearError();
    setBusy(true);
    try {
      await verifyMfa(code.trim());
    } catch {
      // The error is already surfaced in the store
    } finally {
      setBusy(false);
    }
  };

  return (
    <form onSubmit={(e) => void submit(e)}>
      <div className="mb-1 flex items-center gap-2">
        <IconShield size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Two-factor authentication")}</span>
      </div>
      <p className="nx-hint">{t("Enter the 6-digit code from your authenticator, or an unused recovery code.")}</p>
      <Field label={t("Verification code / recovery code")} value={code} onChange={setCode} mono placeholder={t("6-digit code or recovery code")} autoComplete="one-time-code" />
      <GateError error={error} />
      <button className="nx-btn nx-btn-primary mt-4 w-full" disabled={busy || !code.trim()}>
        {busy ? t("Verifying…") : t("Verify and sign in")}
      </button>
      <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm mt-3 w-full" onClick={cancelMfa}>
        {t("Back to sign-in")}
      </button>
    </form>
  );
}

// MfaEnrollForm is the forced enrollment gate for unenrolled sessions under the mfa_required policy:
// the server locks such sessions to enrollment only; TOTP binding (and saving the recovery codes) must complete before entering the app.
function MfaEnrollForm() {
  const encrypted = useAuth((s) => s.encrypted);
  const finishMfaEnrollment = useAuth((s) => s.finishMfaEnrollment);
  const logout = useAuth((s) => s.logout);
  const [setup, setSetup] = useState<TotpSetup | null>(null);
  const [code, setCode] = useState("");
  const [recoveryCodes, setRecoveryCodes] = useState<string[] | null>(null);
  const [copied, setCopied] = useState(false);
  const [confirmed, setConfirmed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const startSetup = async () => {
    setBusy(true);
    setError(null);
    try {
      setSetup(await authApi.totpSetup());
      setCode("");
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(false);
    }
  };

  useEffect(() => {
    void startSetup();
  }, []);

  const submitConfirm = async (e: FormEvent) => {
    e.preventDefault();
    if (code.trim().length !== 6) {
      setError(t("Enter the 6-digit code from your authenticator"));
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const r = await authApi.totpConfirm(code.trim());
      setRecoveryCodes(r.recovery_codes);
      setCopied(false);
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  };

  const finish = async () => {
    setBusy(true);
    setError(null);
    try {
      await finishMfaEnrollment();
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(false);
    }
  };

  const copyRecoveryCodes = async () => {
    setCopied(false);
    setError(null);
    try {
      await copyText(recoveryCodes?.join("\n") ?? "");
      setCopied(true);
      setConfirmed(true);
    } catch {
      setConfirmed(true);
      setError(t("Copy failed. Copy the recovery codes manually."));
    }
  };

  const copySetupValue = async (value: string) => {
    setError(null);
    try {
      await copyText(value);
    } catch {
      setError(t("Copy failed. Copy it manually."));
    }
  };

  if (recoveryCodes) {
    return (
      <div>
        <div className="mb-1 flex items-center gap-2">
          <IconShield size={15} className="text-amber-300" />
          <span className="nx-card-title">{t("Save recovery codes")}</span>
        </div>
        <p className="nx-hint">{t("If you cannot use your authenticator, sign in with a recovery code. Each code can be used only once. You cannot view them again after closing.")}</p>
        <div className="nx-alert nx-alert-danger mt-3 flex flex-col gap-2">
          <div className="grid grid-cols-2 gap-x-4 gap-y-0.5 font-mono text-[12.5px]">
            {recoveryCodes.map((recoveryCode) => (
              <code key={recoveryCode}>{recoveryCode}</code>
            ))}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              className="nx-btn nx-btn-outline nx-btn-sm"
              onClick={() => void copyRecoveryCodes()}
            >
              <IconCopy size={12} />
              {copied ? t("Copied") : t("Copy all")}
            </button>
          </div>
        </div>
        {error && <GateError error={appError("internal", error)} />}
        <button className="nx-btn nx-btn-primary mt-4 w-full" disabled={busy || !confirmed} onClick={() => void finish()}>
          <IconCheckCircle size={12} />
          {encrypted ? t("Continue") : t("Saved, enter the app")}
        </button>
        {!confirmed && <p className="nx-hint mt-2 text-center text-[11px]">{t("Copy or manually save the recovery code first")}</p>}
      </div>
    );
  }

  if (!setup) {
    return (
      <div>
        <div className="mb-1 flex items-center gap-2">
          <IconShield size={15} className="text-amber-300" />
          <span className="nx-card-title">{t("Two-factor authentication must be enabled")}</span>
        </div>
        <p className="nx-hint">{t("The super administrator requires TOTP two-factor authentication for all accounts. Other features are unavailable until binding is complete.")}</p>
        {error && <GateError error={appError("internal", error)} />}
        <button className="nx-btn nx-btn-primary mt-4 w-full" disabled={busy} onClick={() => void startSetup()}>
          {busy ? t("Generating…") : t("Retry")}
        </button>
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm mt-3 w-full" onClick={() => void logout()}>
          {t("Sign out")}
        </button>
      </div>
    );
  }

  return (
    <form onSubmit={(e) => void submitConfirm(e)}>
      <div className="mb-1 flex items-center gap-2">
        <IconShield size={15} className="text-amber-300" />
        <span className="nx-card-title">{t("Two-factor authentication must be enabled")}</span>
      </div>
      <p className="nx-hint">{t("Other features are unavailable until binding is complete; import the binding link in your authenticator app or enter the key manually.")}</p>
      <div className="nx-alert nx-alert-info mt-3 flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <code className="nx-code break-all font-mono text-[12.5px]">{setup.otpauth_uri}</code>
          <button
            type="button"
            className="nx-btn nx-btn-outline nx-btn-sm"
            onClick={() => void copySetupValue(setup.otpauth_uri)}
          >
            <IconCopy size={12} />
            {t("Copy")}
          </button>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <code className="nx-code font-mono text-[12.5px]">{setup.secret.replace(/(.{4})/g, "$1 ").trim()}</code>
          <button
            type="button"
            className="nx-btn nx-btn-outline nx-btn-sm"
            onClick={() => void copySetupValue(setup.secret)}
          >
            <IconCopy size={12} />
            {t("Copy")}
          </button>
        </div>
      </div>
      <Field label={t("Verification code")} value={code} onChange={setCode} mono placeholder={t("Enter the 6-digit code to finish binding")} autoComplete="one-time-code" />
      <GateError error={error ? appError("internal", error) : null} />
      <button className="nx-btn nx-btn-primary mt-4 w-full" disabled={busy || code.trim().length === 0}>
        {busy ? t("Confirming…") : t("Confirm binding")}
      </button>
      <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm mt-3 w-full" onClick={() => void logout()}>
        {t("Sign out")}
      </button>
    </form>
  );
}

function RegisterForm({ onBack }: { onBack: () => void }) {
  const register = useAuth((s) => s.register);
  const error = useAuth((s) => s.error);
  const clearError = useAuth((s) => s.clearError);
  const [username, setUsername] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [busy, setBusy] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setFormError(null);
    clearError();
    if (password.length < 8) {
      setFormError(t("Password must be at least 8 characters"));
      return;
    }
    if (password !== confirm) {
      setFormError(t("The two passwords do not match"));
      return;
    }
    setBusy(true);
    try {
      await register(username.trim(), password, displayName.trim());
    } catch {
      // The error is already surfaced in the store
    } finally {
      setBusy(false);
    }
  };

  return (
    <form onSubmit={(e) => void submit(e)}>
      <div className="mb-1 flex items-center gap-2">
        <IconKey size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Register")}</span>
      </div>
      <p className="nx-hint">{t("The super administrator has opened registration. You can create a regular user account.")}</p>
      <Field label={t("Username")} value={username} onChange={setUsername} autoComplete="username" />
      <Field label={t("Display name (optional)")} value={displayName} onChange={setDisplayName} />
      <Field label={t("Password")} value={password} onChange={setPassword} type="password" placeholder={t("At least 8 characters")} autoComplete="new-password" />
      <Field label={t("Confirm password")} value={confirm} onChange={setConfirm} type="password" placeholder={t("Enter again")} autoComplete="new-password" />
      {formError && <GateError error={appError("bad_param", formError)} />}
      <GateError error={error} />
      <button className="nx-btn nx-btn-primary mt-4 w-full" disabled={busy || !username.trim()}>
        {busy ? t("Registering…") : t("Register and sign in")}
      </button>
      <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm mt-3 w-full" onClick={onBack}>
        {t("Back to sign-in")}
      </button>
    </form>
  );
}

function ResetRequiredForm() {
  const encrypted = useAuth((s) => s.encrypted);
  const completeResetRequired = useAuth((s) => s.completeResetRequired);
  const error = useAuth((s) => s.error);
  const clearError = useAuth((s) => s.clearError);
  const [tempPassword, setTempPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [busy, setBusy] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setFormError(null);
    clearError();
    if (newPassword.length < 8) {
      setFormError(t("The new password must be at least 8 characters"));
      return;
    }
    if (newPassword !== confirm) {
      setFormError(t("The two passwords do not match"));
      return;
    }
    setBusy(true);
    try {
      await completeResetRequired(tempPassword, newPassword);
    } catch {
      // The error is already surfaced in the store
    } finally {
      setBusy(false);
    }
  };

  return (
    <form onSubmit={(e) => void submit(e)}>
      <div className="mb-1 flex items-center gap-2">
        <IconShield size={15} className="text-amber-300" />
        <span className="nx-card-title">{t("You must set a new password first")}</span>
      </div>
      <p className="nx-hint">
        {encrypted
          ? t("The current temporary password is for this verification only. Sessions and two-factor authentication have been cleared; your encrypted data is kept.")
          : t("The current temporary password is for this verification only. The data key, sessions and two-factor authentication have been cleared; sync again from a device that still holds the data.")}
      </p>
      <Field label={t("Current temporary password")} value={tempPassword} onChange={setTempPassword} type="password" autoComplete="current-password" />
      <Field label={t("New password")} value={newPassword} onChange={setNewPassword} type="password" placeholder={t("At least 8 characters")} autoComplete="new-password" />
      <Field label={t("Confirm new password")} value={confirm} onChange={setConfirm} type="password" placeholder={t("Enter again")} autoComplete="new-password" />
      {formError && <GateError error={appError("bad_param", formError)} />}
      <GateError error={error} />
      <button className="nx-btn nx-btn-primary mt-4 w-full" disabled={busy || !tempPassword || !newPassword}>
        {busy ? t("Setting up…") : t("Set new password")}
      </button>
    </form>
  );
}

function RecoveryForm({ onBack }: { onBack: () => void }) {
  const recoveryReset = useAuth((s) => s.recoveryReset);
  const error = useAuth((s) => s.error);
  const clearError = useAuth((s) => s.clearError);
  const [username, setUsername] = useState("");
  const [recoveryKey, setRecoveryKey] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [busy, setBusy] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setFormError(null);
    clearError();
    if (newPassword.length < 8) {
      setFormError(t("The new password must be at least 8 characters"));
      return;
    }
    if (newPassword !== confirm) {
      setFormError(t("The two passwords do not match"));
      return;
    }
    setBusy(true);
    try {
      await recoveryReset(username.trim(), recoveryKey, newPassword);
    } catch {
      // The error is already surfaced in the store
    } finally {
      setBusy(false);
    }
  };

  return (
    <form onSubmit={(e) => void submit(e)}>
      <div className="mb-1 flex items-center gap-2">
        <IconKey size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Reset with recovery key")}</span>
      </div>
      <p className="nx-hint">
        {t("After the reset, the old password, the data key and all sessions become invalid. Two-factor authentication stays on. Resync the server ciphertext from a device that still holds the data.")}
      </p>
      <p className="nx-hint mt-2">
        {t("This does not work for an end-to-end encrypted account: set its new password in the NexTerm app with the account key.")}
      </p>
      <Field label={t("Username")} value={username} onChange={setUsername} autoComplete="username" />
      <Field label={t("Recovery key")} value={recoveryKey} onChange={setRecoveryKey} mono secret placeholder="XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX" autoComplete="off" />
      <Field label={t("New password")} value={newPassword} onChange={setNewPassword} type="password" placeholder={t("At least 8 characters")} autoComplete="new-password" />
      <Field label={t("Confirm new password")} value={confirm} onChange={setConfirm} type="password" placeholder={t("Enter again")} autoComplete="new-password" />
      {formError && <GateError error={appError("bad_param", formError)} />}
      <GateError error={error} />
      <button className="nx-btn nx-btn-primary mt-4 w-full" disabled={busy || !username.trim() || !recoveryKey.trim() || !newPassword}>
        {busy ? t("Resetting…") : t("Reset password and sign in")}
      </button>
      <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm mt-3 w-full" onClick={onBack}>
        {t("Back to sign-in")}
      </button>
    </form>
  );
}

function RecoveryKeyScreen({ issue, onDone }: { issue: RecoveryKeyIssue; onDone: () => void }) {
  const [revealed, setRevealed] = useState(false);
  const [copied, setCopied] = useState(false);
  const [confirmed, setConfirmed] = useState(false);
  const [copyError, setCopyError] = useState<string | null>(null);

  const copy = async () => {
    setCopied(false);
    setCopyError(null);
    try {
      await copyText(issue.formatted);
      setCopied(true);
      setConfirmed(true);
    } catch {
      setRevealed(true);
      setConfirmed(true);
      setCopyError(t("Copy failed. Copy the recovery key manually."));
    }
  };

  return (
    <div>
      <div className="mb-1 flex items-center gap-2">
        <IconShield size={15} className="text-amber-300" />
        <span className="nx-card-title">{t("Recovery key (shown only once)")}</span>
      </div>
      {issue.note && <p className="nx-alert nx-alert-info mb-2" role="status">{issue.note}</p>}
      <p className="nx-hint">{t("The only credential for recovering the account. You cannot view it again after closing, so store it in a password manager.")}</p>
      <div className="nx-alert nx-alert-danger mt-3 flex flex-col gap-2">
        <code className="nx-code break-all font-mono text-[13px]">{revealed ? issue.formatted : "•".repeat(39)}</code>
        <div className="flex flex-wrap items-center gap-2">
          <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => setRevealed((v) => !v)}>
            {revealed ? t("Hide") : t("Show")}
          </button>
          <button className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => void copy()}>
            <IconCopy size={12} />
            {copied ? t("Copied") : t("Copy")}
          </button>
        </div>
      </div>
      {copyError && (
        <div className="nx-alert nx-alert-danger mt-3 flex items-start gap-2" role="alert">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span>{copyError}</span>
        </div>
      )}
      <div className="nx-alert nx-alert-info mt-3 flex items-start gap-2">
        <IconInfo size={14} className="mt-0.5 shrink-0" />
        <div>
          {t("The recovery key is used only to reset the account if you forget your password; day-to-day decryption uses the password. Keep both secret.")}
        </div>
      </div>
      <button className="nx-btn nx-btn-primary mt-4 w-full" disabled={!confirmed} onClick={onDone}>
        <IconCheckCircle size={12} />
        {t("Saved, enter the app")}
      </button>
      {!confirmed && <p className="nx-hint mt-2 text-center text-[11px]">{t("Copy or save the recovery key first")}</p>}
    </div>
  );
}
