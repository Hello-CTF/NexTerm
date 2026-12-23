import { useEffect, useId, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { e2eeApi } from "../../ipc/e2eeApi";
import { remoteLinkApi } from "../../ipc/remoteApi";
import type { E2EEProblem } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { describeError } from "../../ui/errorText";
import { MIN_PASSWORD_LENGTH } from "../../ui/PasswordChangeForm";
import { SecretInput } from "../../ui/SecretInput";
import { t } from "../../i18n";
import { refreshDesktopSyncAccess } from "../auth/syncStatusAccess";
import { E2eeDialog } from "./E2eeDialog";
import { Notice, ProblemNotice } from "./parts";

type Step = "ways" | "form" | "mfa" | "changed" | "done";

/**
 * The quiet link of the sign-in form. It explains both ways without asking the server anything, and the server refuses
 * an unknown name, an account that is not encrypted and a wrong key alike, so nothing here tells them apart either.
 */
export function ForgotPassword({ show, url, username, disabled }: {
  /** Whether the sign-in form is on screen. The window stays when signing in at its end replaces the form. */
  show: boolean;
  url: string;
  username: string;
  disabled: boolean;
}) {
  const [open, setOpen] = useState(false);
  return (
    <>
      {show && (
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm mt-2 -ml-2" disabled={disabled} aria-haspopup="dialog" onClick={() => setOpen(true)}>
          {t("Forgot your password?")}
        </button>
      )}
      {open && <ForgotPasswordDialog url={url} username={username} onClose={() => setOpen(false)} />}
    </>
  );
}

function ForgotPasswordDialog({ url: savedUrl, username: savedName, onClose }: { url: string; username: string; onClose: () => void }) {
  const id = useId();
  const qc = useQueryClient();
  const [step, setStep] = useState<Step>("ways");
  const [url, setUrl] = useState(savedUrl);
  const [username, setUsername] = useState(savedName);
  const [accountKey, setAccountKey] = useState("");
  const [password, setPassword] = useState("");
  const [repeated, setRepeated] = useState("");
  const [code, setCode] = useState("");
  const [problem, setProblem] = useState<E2EEProblem | null>(null);
  const [error, setError] = useState<string | null>(null);
  // The answer was lost or unreadable, so the new password may be valid already.
  const [unsure, setUnsure] = useState(false);
  const [busy, setBusy] = useState(false);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const forget = () => {
    setAccountKey("");
    setPassword("");
    setRepeated("");
  };
  const signedIn = () => {
    void qc.invalidateQueries({ queryKey: ["sync-link"] });
    refreshDesktopSyncAccess();
    if (live.current) setStep("done");
  };
  const attempt = async (action: () => Promise<void>, failed?: () => void) => {
    if (busy) return;
    setBusy(true);
    setProblem(null);
    setError(null);
    setUnsure(false);
    try {
      await action();
    } catch (cause) {
      if (!live.current) return;
      setError(describeError(cause));
      failed?.();
    } finally {
      if (live.current) setBusy(false);
    }
  };

  const reset = () =>
    void attempt(async () => {
      const result = await e2eeApi.resetPassword({ url: url.trim(), username: username.trim(), accountKey, newPassword: password });
      if (!live.current) return;
      setProblem(result.problem ?? null);
      if (!result.reset) {
        setUnsure(result.problem?.reason === "offline" || result.problem?.reason === "unconfirmed");
        return;
      }
      forget();
      if (result.link?.connect === "mfa_required") setStep("mfa");
      else if (result.link?.connect === "connected") signedIn();
      else setStep("changed");
    }, () => setUnsure(true));
  const verify = () =>
    void attempt(async () => {
      await remoteLinkApi.mfa(code.trim());
      if (live.current) setCode("");
      signedIn();
    });

  const missing =
    !url.trim() || !username.trim() ? t("Enter the server and the username first.")
    : !accountKey.trim() ? t("Type the account key first.")
    : password.length < MIN_PASSWORD_LENGTH ? t("The new password must be at least 8 characters")
    : password !== repeated ? t("The two passwords do not match")
    : null;
  const submitReason = busy ? t("Working…") : step === "mfa" ? (code.trim() ? null : t("Enter the verification code first.")) : missing;
  const over = step === "changed" || step === "done";
  const plainHttp = /^http:\/\//i.test(url.trim());

  return (
    <E2eeDialog
      title={t("Forgot your password?")}
      step={step}
      onClose={busy ? null : onClose}
      footer={over || step === "ways" ? (
        <button type="button" className={`nx-btn ${over ? "nx-btn-primary" : "nx-btn-ghost"}`} onClick={onClose}>{over ? t("Done") : t("Close")}</button>
      ) : (
        <>
          <button type="button" className="nx-btn nx-btn-ghost" disabled={busy} onClick={onClose}>{step === "mfa" ? t("Later") : t("Cancel")}</button>
          {step === "form" && (
            <button type="button" className="nx-btn nx-btn-outline" disabled={busy} onClick={() => { forget(); setProblem(null); setError(null); setUnsure(false); setStep("ways"); }}>{t("Back")}</button>
          )}
          <button type="submit" form={`${id}-form`} className="nx-btn nx-btn-primary" {...disabledReasonProps(submitReason === null, submitReason ?? "")}>
            {busy ? t("Working…") : step === "mfa" ? t("Verify and sign in") : t("Set new password")}
          </button>
        </>
      )}
    >
      {problem?.reason === "wrong_key" && step === "form" ? (
        <Notice tone="warning">{t("The server did not accept this. Check the server, the username and the account key. This way works only for accounts with end-to-end encryption.")}</Notice>
      ) : (
        <ProblemNotice problem={problem} error={error} />
      )}
      {unsure && step === "form" && <Notice tone="warning">{t("It is not known whether the password was changed. Try to sign in with the new password first; if that fails, repeat this step.")}</Notice>}
      {step === "ways" && (
        <>
          <section className="flex flex-col gap-1">
            <h3 className="nx-e2ee-choice-title">{t("If you have an account key")}</h3>
            <p>{t("Accounts with end-to-end encryption have an account key with 14 groups of 4 characters. With it you can set a new password here, and your data stays readable.")}</p>
            <div className="mt-1">
              <button type="button" className="nx-btn nx-btn-outline" onClick={() => setStep("form")}>{t("Use the account key…")}</button>
            </div>
          </section>
          <section className="flex flex-col gap-1">
            <h3 className="nx-e2ee-choice-title">{t("If you have a recovery key, or no key at all")}</h3>
            <p>{t("Open the server's address in a browser and choose \"Reset password with recovery key\" there. Without a recovery key, ask the administrator of the server to reset the password.")}</p>
          </section>
          <p className="nx-hint">{t("Never type an account key on a website.")}</p>
        </>
      )}
      {step === "form" && (
        <form
          id={`${id}-form`}
          className="flex flex-col gap-3"
          onSubmit={(event) => {
            event.preventDefault();
            if (submitReason === null) reset();
          }}
        >
          <div className="flex flex-col gap-1">
            <label htmlFor={`${id}-url`}>{t("Server")}</label>
            <input id={`${id}-url`} className="nx-input" value={url} autoComplete="url" autoCapitalize="none" spellCheck={false} placeholder="nexterm.example.com" disabled={busy} onChange={(event) => setUrl(event.target.value)} />
            {plainHttp && <p className="nx-hint text-amber-300">{t("This address does not use HTTPS, so others in the network could read the new password.")}</p>}
          </div>
          <div className="flex flex-col gap-1">
            <label htmlFor={`${id}-user`}>{t("Username")}</label>
            <input id={`${id}-user`} className="nx-input" value={username} autoComplete="username" autoCapitalize="none" spellCheck={false} disabled={busy} onChange={(event) => setUsername(event.target.value)} />
          </div>
          <div className="flex flex-col gap-1">
            <label htmlFor={`${id}-key`}>{t("Account key")}</label>
            <SecretInput id={`${id}-key`} value={accountKey} disabled={busy} spellCheck={false} autoCapitalize="characters" onChange={setAccountKey} />
          </div>
          <div className="flex flex-col gap-1">
            <label htmlFor={`${id}-new`}>{t("New password")}</label>
            <SecretInput id={`${id}-new`} kind="password" value={password} disabled={busy} autoComplete="new-password" placeholder={t("At least 8 characters")} onChange={setPassword} />
          </div>
          <div className="flex flex-col gap-1">
            <label htmlFor={`${id}-repeat`}>{t("Confirm new password")}</label>
            <SecretInput id={`${id}-repeat`} kind="password" value={repeated} disabled={busy} autoComplete="new-password" onChange={setRepeated} />
          </div>
          <p className="nx-hint">{t("All devices are signed out and need the new password. They stay approved, and no data is lost.")}</p>
        </form>
      )}
      {step === "mfa" && (
        <form
          id={`${id}-form`}
          className="flex flex-col gap-2"
          onSubmit={(event) => {
            event.preventDefault();
            if (submitReason === null) verify();
          }}
        >
          <Notice tone="success">{t("Your password was changed.")}</Notice>
          <label htmlFor={`${id}-code`}>{t("To sign in now, enter the 6-digit code from your authenticator app, or an unused recovery code.")}</label>
          <input id={`${id}-code`} data-autofocus="" className="nx-input nx-e2ee-code-input" value={code} disabled={busy} autoComplete="one-time-code" onChange={(event) => setCode(event.target.value)} />
        </form>
      )}
      {step === "changed" && (
        <>
          <Notice tone="success">{t("Your password was changed.")}</Notice>
          <p>{t("Signing in did not finish. Close this window and sign in with the new password.")}</p>
        </>
      )}
      {step === "done" && <Notice tone="success">{t("Your password was changed and you are signed in. Your other devices ask for the new password.")}</Notice>}
    </E2eeDialog>
  );
}
