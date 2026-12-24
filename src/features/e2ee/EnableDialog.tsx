import { useEffect, useId, useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import type { E2EEEnableCheckResult, E2EEProblem, E2EEUnreadable } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { useScreenProtect } from "../../app/screenProtect";
import { describeError } from "../../ui/errorText";
import { SecretInput } from "../../ui/SecretInput";
import { t } from "../../i18n";
import { E2eeDialog } from "./E2eeDialog";
import { deviceNameRequired, problemText, suggestedDeviceName } from "./e2eeText";
import { AccountKeyCopy, TypeBack } from "./NewAccountKey";
import { DeviceNameField, Notice, ProblemNotice, useGuardedPress } from "./parts";
import { switchOutcome, type Outcome } from "./switchOutcome";
import { CopiedCounts, KindCounts, OutcomeLine, SignInAgain, SwitchProgress, UnreadableChoices, unreadableKey, useSwitchProgress } from "./switchParts";

type Step = "about" | "check" | "name" | "key" | "type" | "confirm" | "run" | "done" | "stopped" | "watch" | "unknown" | "already";

/** Reasons nothing on this device can change; the card shows them instead of its button. */
const REFUSED = new Set(["forbidden_by_operator", "platform_account", "server_outdated"]);

/** After these the attempt is open on the server, so the next try goes on without the password. */
const OPEN_ATTEMPT = new Set(["unreadable_objects", "conflict", "switch_moved"]);
/** About the account key of an attempt that was given up. */
const KEY_REASONS = new Set(["account_key_needed", "invalid_key", "wrong_key"]);
/** Answers of the server to a start, which it gets only after the key was found right. */
const AFTER_KEY = new Set([...OPEN_ATTEMPT, "wrong_password", "two_factor_code_required", "wrong_two_factor_code", "throttled"]);

type SwitchResult = Awaited<ReturnType<typeof e2eeApi.enableStart>>;

/** What changes, in plain words. Nothing has happened yet. */
function About() {
  return (
    <>
      <p>{t("Your data is encrypted on your devices before it is sent. The server stores it but can no longer read it.")}</p>
      <div>
        <h3 className="font-medium text-neutral-200">{t("What the server can no longer read")}</h3>
        <p>{t("Hosts, credentials, snippets, AI settings, session records and everything else that syncs.")}</p>
      </div>
      <div>
        <h3 className="font-medium text-neutral-200">{t("What it still sees")}</h3>
        <p>{t("Your account name, your devices and their addresses, when they sign in, and how many items you have, how large they are and when they change. Managed devices and terminals you share with registered users still pass through the server in readable form.")}</p>
      </div>
      <div>
        <h3 className="font-medium text-neutral-200">{t("What stops working in the browser")}</h3>
        <p>{t("Terminals, files, the AI assistant, live previews, managed devices and shared terminals. In the browser you can then only manage the account. Use the NexTerm app for the rest.")}</p>
      </div>
      <div>
        <h3 className="font-medium text-neutral-200">{t("What stops working everywhere")}</h3>
        <p>{t("You cannot create preview links or replay links for this account any more, not from the apps either.")}</p>
      </div>
      <Notice tone="warning">{t("If you lose the account key and all your devices, your data is gone. Nobody can restore it, not even whoever runs the server.")}</Notice>
      <p>{t("This is a preview. It has not been reviewed by outside cryptography experts yet. Try it with a test account first.")}</p>
      <p>{t("What you created in the browser, such as hosts, conversations and recordings, stays on the server in readable form at first. After the switch you can copy or save it and then have most of it deleted.")}</p>
      <p>{t("Copies made before the switch can stay readable: backups and logs of the server, what AI providers received, and data on other devices. After the switch, change important passwords and keys.")}</p>
      <p className="nx-hint">{t("At the switch all other sign-ins of the account end, and so do its MCP tokens and preview links. Every other device then needs your approval.")}</p>
    </>
  );
}

/**
 * Turns encryption on: explain, check, show and confirm the account key, ask for the password, copy, switch. Until the
 * switch the account stays an ordinary one and syncs as before.
 */
export function EnableDialog({ account, onRefused, onForget, onServerData, onClose }: {
  account: string;
  /** The server does not allow it for a reason that stays. */
  onRefused: (text: string) => void;
  /** The user no longer has the account key of the given up attempt. */
  onForget: () => void;
  /** Offered once, at the end: the readable data the server still holds. */
  onServerData: () => void;
  onClose: () => void;
}) {
  const [step, setStep] = useState<Step>("about");
  const [checked, setChecked] = useState<E2EEEnableCheckResult | null>(null);
  const [unreadable, setUnreadable] = useState<readonly E2EEUnreadable[]>([]);
  const [given, setGiven] = useState<ReadonlySet<string>>(new Set());
  const [vaultKnown, setVaultKnown] = useState(false);
  // Account keys this device has stored. "prepared" ones are replaced only after enableCancel dropped them: another key
  // shown meanwhile would be the one the user keeps, while the account gets the stored one. "kept" ones may still take
  // effect on the server.
  const [earlier, setEarlier] = useState<"prepared" | "kept" | null>(null);
  // The stored key was typed back in this window, so there is no need to speak of an earlier attempt.
  const [provedHere, setProvedHere] = useState(false);
  // The server may still carry out the request of a given up attempt, so its stored keys are used again. Without the
  // account key nobody could recover the account then: the backend asks for it once.
  const [typedKey, setTypedKey] = useState("");
  const [keyKnown, setKeyKnown] = useState(false);
  const [outcome, setOutcome] = useState<Outcome>("off");
  const [result, setResult] = useState<SwitchResult | null>(null);
  const keyId = useId();
  const [label, setLabel] = useState(suggestedDeviceName);
  const [key, setKey] = useState<{ id: string; text: string; ask: number[] } | null>(null);
  const [wrong, setWrong] = useState(false);
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [saved, setSaved] = useState(false);
  const [begun, setBegun] = useState(false);
  const [problem, setProblem] = useState<E2EEProblem | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [stopping, setStopping] = useState(false);
  const live = useRef(true);
  useScreenProtect(key !== null || typedKey !== "");
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  /** One command; an answer that arrives after the window closed is dropped. */
  async function ask<T extends object>(command: () => Promise<T>): Promise<T | null> {
    setBusy(true);
    setProblem(null);
    setError(null);
    try {
      const result = await command();
      if (!live.current) return null;
      setProblem((result as { problem?: E2EEProblem | null }).problem ?? null);
      return result;
    } catch (cause) {
      if (live.current) setError(describeError(cause));
      return null;
    } finally {
      if (live.current) setBusy(false);
    }
  }

  const check = async () => {
    setStep("check");
    setChecked(null);
    // Without it the keys this device has stored would go unnoticed, so its failure ends the check.
    const status = await ask(() => e2eeApi.switchStatus());
    if (!status) return;
    if (status.progress) return setStep("watch");
    if (status.phase === "switching") return setStep("unknown");
    setEarlier(status.phase === "prepared" ? "prepared" : status.phase === "cancelled" ? "kept" : null);
    const result = await ask(() => e2eeApi.enableCheck());
    if (!result || result.problem) {
      const next = await landing(result?.problem ?? null, false);
      if (!live.current) return;
      if (next) return setStep(next);
    }
    if (!result) return;
    setChecked(result);
    setUnreadable(result.unreadable);
    if (result.problem && REFUSED.has(result.problem.reason)) onRefused(problemText(result.problem));
  };
  const progress = useSwitchProgress(((step === "check" || step === "unknown") && busy) || step === "run" || step === "watch", step === "watch" ? () => void check() : undefined);

  const prepare = async () => {
    // The answer to an earlier confirmation may have been lost although the key was stored.
    const status = await ask(() => e2eeApi.switchStatus());
    if (!status) return;
    if (status.phase === "prepared") {
      setEarlier("prepared");
      setSaved(false);
      return setStep("confirm");
    }
    const result = await ask(() => e2eeApi.enablePrepare(label.trim() || undefined));
    if (result?.problem?.reason === "key_stored") {
      setProblem(null);
      setEarlier("prepared");
      setSaved(false);
      return setStep("confirm");
    }
    if (!result || result.problem) {
      const next = await landing(result?.problem ?? null, false);
      if (next && live.current) setStep(next);
      return;
    }
    setSaved(false); // The tick was about another key.
    if (result.keyKept) {
      setEarlier("kept");
      setStep("confirm");
    } else if (result.id && result.accountKey) {
      setEarlier(null);
      setKey({ id: result.id, text: result.accountKey, ask: result.askGroups ?? [] });
      setWrong(false);
      setStep("key");
    }
  };

  const confirmKey = async (typed: string[]) => {
    if (!key) return;
    const result = await ask(() => e2eeApi.enableConfirmKey(key.id, typed));
    if (!result) return;
    if (!result.problem) {
      setKey(null);
      setEarlier("prepared");
      setProvedHere(true);
      setStep("confirm");
    } else if (result.problem.reason === "key_not_confirmed") {
      setProblem(null);
      setWrong(true);
    } else if (result.problem.reason === "key_not_prepared" || result.problem.reason === "cancelled") {
      setKey(null);
      setStep("name");
    }
  };

  /** Drops the keys of an attempt, or ends the attempt of another device. */
  const cancelAttempt = async (next: () => void) => {
    const result = await ask(() => e2eeApi.enableCancel());
    if (result && !result.problem) {
      setBegun(false);
      setEarlier(null);
      setProvedHere(false);
      next();
    }
  };

  /** After a failure: notes whether encryption is on, and returns the step for an account that is not simply unchanged. */
  const landing = async (last: E2EEProblem | null, sent: boolean): Promise<Step | null> => {
    const status = await e2eeApi.switchStatus().catch(() => null);
    const next = switchOutcome(false, last, status, sent);
    if (live.current) setOutcome(next);
    return next === "unknown" ? "unknown" : next === "on" ? "already" : null;
  };

  /** Where to go after the server was asked to switch, or asked what became of it. */
  const settle = async (answer: SwitchResult | null) => {
    if (!live.current) return;
    if (answer?.done) {
      setResult(answer);
      return setStep("done");
    }
    const reason = answer?.problem?.reason ?? "";
    const next = await landing(answer?.problem ?? null, true);
    if (!live.current) return;
    if (next) return setStep((now) => (now === "run" || now === "unknown" ? next : now));
    setBegun(OPEN_ATTEMPT.has(reason));
    // The backend checks the key before it asks the server, and remembers that it was right.
    setKeyKnown((known) => !KEY_REASONS.has(reason) && (known || AFTER_KEY.has(reason)));
    if (reason === "account_key_needed") setEarlier("kept");
    if (reason === "unreadable_objects" && answer) {
      setUnreadable(answer.unreadable);
      setChecked((last) => last && { ...last, unreadable: answer.unreadable });
      return setStep("check");
    }
    if (reason === "key_not_prepared") {
      setEarlier(null);
      setProvedHere(false);
    }
    setStep((now) => (now !== "run" && now !== "unknown" ? now : reason === "key_not_prepared" ? "name" : "confirm"));
  };

  const needsKey = earlier === "kept" && !keyKnown;
  const start = async () => {
    setStep("run");
    const giveUp = unreadable.filter((item) => given.has(unreadableKey(item)));
    const secrets = {
      ...(begun ? {} : { password, ...(code.trim() ? { code: code.trim() } : {}) }),
      ...(needsKey ? { accountKey: typedKey.trim() } : {}),
    };
    setTypedKey("");
    setPassword("");
    setCode("");
    await settle(await ask(() => e2eeApi.enableStart({ ...secrets, giveUp })));
  };

  const stop = async () => {
    setStopping(true);
    try {
      const result = await e2eeApi.enableCancel();
      if (!live.current) return;
      setProblem(result.problem ?? null);
      setBegun(false);
      if (result.problem) {
        const next = await landing(result.problem, true);
        if (next && live.current) setStep(next);
        return;
      }
      // Keys that may still take effect on the server stay here, and the next attempt uses them again.
      const status = await e2eeApi.switchStatus().catch(() => null);
      if (!live.current) return;
      setEarlier(!status || status.phase === "cancelled" ? "kept" : null);
      setStep("stopped");
    } catch (cause) {
      if (live.current) setError(describeError(cause));
    } finally {
      if (live.current) setStopping(false);
    }
  };

  const allGiven = unreadable.every((item) => given.has(unreadableKey(item)));
  const vaultOpen = !!checked?.vaultUnprotected && !vaultKnown;
  const checkReady = checked !== null && !problem || problem?.reason === "unreadable_objects";
  const otherAttempt = !!checked?.running && !checked.own;
  const guarded = useGuardedPress(step);
  const named = !deviceNameRequired() || label.trim() !== "";
  const running = step === "run" || step === "watch";
  const atSwitch = progress?.step === "switching";

  const close = (text: string) => <button type="button" className="nx-btn nx-btn-ghost" disabled={busy && step !== "check"} onClick={onClose}>{text}</button>;
  const back = (to: Step) => <button type="button" className="nx-btn nx-btn-outline" disabled={busy} onClick={() => setStep(to)}>{t("Back")}</button>;
  const footer = () => {
    switch (step) {
      case "about":
        return <><button type="button" className="nx-btn nx-btn-primary" onClick={() => void check()}>{t("Check this account")}</button>{close(t("Cancel"))}</>;
      case "check":
        return (
          <>
            {!busy && !checkReady && <button type="button" className="nx-btn nx-btn-outline" onClick={() => void check()}>{t("Check again")}</button>}
            {checkReady && !otherAttempt && (
              <button
                type="button"
                className="nx-btn nx-btn-primary"
                onClick={() => setStep(earlier || begun ? "confirm" : "name")}
                {...disabledReasonProps(allGiven && !vaultOpen, !allGiven ? t("Decide about every item in the list first.") : t("Confirm the note about this device first."))}
              >
                {t("Continue")}
              </button>
            )}
            {close(t("Cancel"))}
          </>
        );
      case "name":
        return <><button type="button" className="nx-btn nx-btn-primary" onClick={() => void prepare()} {...disabledReasonProps(named && !busy, busy ? t("Working…") : t("Give this device a name first."))}>{t("Create the account key")}</button>{back("check")}{close(t("Cancel"))}</>;
      case "key":
        return <><button type="button" className="nx-btn nx-btn-primary" onClick={guarded(() => setStep("type"))}>{t("I have saved the key")}</button>{close(t("Cancel"))}</>;
      case "type":
        return close(t("Cancel"));
      case "confirm": {
        const ready = saved && (!needsKey || typedKey.trim() !== "") && (begun || password !== "");
        return (
          <>
            <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(() => void start())} {...disabledReasonProps(ready && !busy, !saved ? t("Confirm the note about the account key first.") : needsKey && !typedKey.trim() ? t("Type the account key first.") : t("Enter the password first."))}>{begun ? t("Try again") : t("Turn on encryption")}</button>
            {back("check")}
            {close(t("Later"))}
          </>
        );
      }
      case "unknown":
        return <><button type="button" className="nx-btn nx-btn-primary" disabled={busy} onClick={guarded(() => void ask(() => e2eeApi.switchResume()).then(settle))}>{busy ? t("Working…") : t("Ask the server again")}</button>{close(t("Close"))}</>;
      case "already":
        return <button type="button" className="nx-btn nx-btn-primary" onClick={onClose}>{t("Close")}</button>;
      case "run":
      case "watch":
        return <button type="button" className="nx-btn nx-btn-outline" onClick={guarded(() => void stop())} {...disabledReasonProps(!stopping && !atSwitch, stopping ? t("Stopping…") : t("The switch itself cannot be stopped."))}>{stopping ? t("Stopping…") : t("Stop")}</button>;
      default:
        return (
          <>
            <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(onClose)}>{t("Done")}</button>
            <button type="button" className="nx-btn nx-btn-ghost" onClick={guarded(onServerData)}>{t("Look at the data on the server…")}</button>
          </>
        );
    }
  };

  return (
    <E2eeDialog title={t("Turn on end-to-end encryption")} step={step} settled={["unknown", "already", "stopped", "done"].includes(step)} onClose={running || (busy && step !== "check") ? null : onClose} footer={footer()}>
      {problem?.reason === "key_not_prepared"
        // The usual text is about replacing a key that the account already has.
        ? <Notice tone="warning">{t("The account key of this attempt is no longer prepared on this device. Create a new one and delete your copies of the earlier one.")}</Notice>
                : problem?.reason === "wrong_key"
          ? <Notice tone="warning">{t("This is not the account key of the earlier attempt. If you no longer have that key, remove the keys of the attempt below.")}</Notice>
          : step !== "unknown" && <ProblemNotice problem={step === "stopped" && problem?.reason === "cancelled" ? null : problem} error={error} />}
      {(problem || error) && !busy && !["run", "stopped", "unknown"].includes(step) && <OutcomeLine outcome={outcome} />}
      {step === "unknown" ? (
        <>
          <Notice tone="warning">{t("It is not known whether encryption is on. The server was asked to turn it on, but its answer did not arrive.")}</Notice>
          {busy && <SwitchProgress progress={progress} />}
          {!busy && !["offline", "unconfirmed"].includes(problem?.reason ?? "") && <ProblemNotice problem={problem} error={error} />}
          <p>{t("Keep the account key. Until this is settled, this device sends nothing. You can also close this window and continue or give up later in the settings.")}</p>
        </>
      ) : step === "already" ? (
        <p>{t("If another device turned it on, this device needs an approval. Close this window; the settings show the next step.")}</p>
      ) : step === "about" ? (
        <About />
      ) : step === "check" ? (
        <>
          {busy && <SwitchProgress progress={progress} />}
          {checked && !busy && Object.keys(checked.kinds).length > 0 && <KindCounts kinds={checked.kinds} />}
          {!!checked?.missing?.length && !busy && (
            <Notice tone="warning">{t("The server no longer lists items that this device has synced before ({n}). If you or another device deleted them, all is well. If not, ask whoever runs the server before you continue. This device uploads its own copies again.", { n: checked.missing.length })}</Notice>
          )}
          {otherAttempt && !busy && (
            <Notice tone="warning">
              <p>{t("Another device has started to change the encryption of this account and has not finished.")}</p>
              <button type="button" className="nx-btn nx-btn-outline nx-btn-sm mt-2" onClick={() => void cancelAttempt(() => void check())}>{t("End the attempt of the other device")}</button>
            </Notice>
          )}
          {checkReady && !otherAttempt && unreadable.length > 0 && <UnreadableChoices items={unreadable} given={given} onChange={setGiven} />}
          {checkReady && !otherAttempt && checked?.vaultUnprotected && (
            <div className="flex flex-col gap-2">
              <Notice tone="warning">{t("Credentials on this device are not protected by a password. Whoever can read the files of NexTerm here can also read the encryption keys. Protect them with a password under \"Settings > Credential protection\".")}</Notice>
              <label className="flex items-start gap-2">
                <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" checked={vaultKnown} onChange={(event) => setVaultKnown(event.target.checked)} />
                <span>{t("I know this and want to continue.")}</span>
              </label>
            </div>
          )}
          {checkReady && !otherAttempt && unreadable.length === 0 && !checked?.vaultUnprotected && !checked?.missing?.length && <Notice tone="success">{t("This account is ready.")}</Notice>}
        </>
      ) : step === "name" ? (
        <>
          <p>{t("Next, NexTerm creates the account key. You need it to add a device when no other device is at hand, and to reset a forgotten sign-in password. NexTerm shows it only once.")}</p>
          <DeviceNameField value={label} required={deviceNameRequired()} onChange={setLabel} />
        </>
      ) : step === "key" && key ? (
        <AccountKeyCopy account={account} accountKey={key.text} />
      ) : step === "type" && key ? (
        <TypeBack groups={key.ask} wrong={wrong} busy={busy} onChange={() => setWrong(false)} onBack={() => { setWrong(false); setStep("key"); }} onSubmit={(typed) => void confirmKey(typed)} />
      ) : step === "confirm" ? (
        <>
          <p>{t("NexTerm now copies the account in encrypted form and then switches it. This can take a few minutes. Keep NexTerm open and in front. Until the switch nothing changes.")}</p>
          {(earlier === "kept" ? needsKey : earlier === "prepared" && !provedHere) && (
            <div className="flex flex-col items-start gap-2">
              <Notice tone="info">{earlier === "prepared"
                ? t("This goes on with the account key you saved in the earlier attempt.")
                : t("The earlier attempt may still take effect on the server, so its account key is used again. Type it once more: without it nobody could recover the account.")}</Notice>
              {earlier === "prepared" && (
                <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy} onClick={() => void cancelAttempt(() => { setSaved(false); setStep("name"); })}>{t("I no longer have it: create a new one")}</button>
              )}
              {earlier === "kept" && (
                <>
                  <label htmlFor={keyId}>{t("Account key of the earlier attempt")}</label>
                  <div className="w-full"><SecretInput id={keyId} value={typedKey} disabled={busy} spellCheck={false} autoCapitalize="characters" onChange={setTypedKey} /></div>
                  <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy} onClick={onForget}>{t("I no longer have it: remove the keys of the attempt…")}</button>
                </>
              )}
            </div>
          )}
          {begun
            ? <p className="nx-hint">{t("The attempt is still open. NexTerm goes on without asking for the password again.")}</p>
            : <SignInAgain password={password} code={code} disabled={busy} onPassword={setPassword} onCode={setCode} />}
          <label className="flex items-start gap-2">
            <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" checked={saved} onChange={(event) => setSaved(event.target.checked)} />
            <span>{t("I have the account key in a safe place. I know that without it and without an approved device nobody can restore my data.")}</span>
          </label>
        </>
      ) : running ? (
        <>
          <SwitchProgress progress={progress} />
          <p className="nx-hint">{t("Keep NexTerm open and in front. If it closes, nothing is lost, and you can continue later.")}</p>
        </>
      ) : step === "stopped" ? (
        <p>{earlier === "kept"
          ? t("Stopped. The account is unchanged and syncs as before. Keep the account key: the next attempt uses it again.")
          : t("Stopped. The account is unchanged and syncs as before. The account key you saved is not used; delete your copies of it.")}</p>
      ) : (
        <>
          <Notice tone="success">{t("End-to-end encryption is on. Only your approved devices can read your data now.")}</Notice>
          {result && <CopiedCounts result={result} />}
          <p>{t("On each of your other devices, sign in again and choose \"Get this device approved\". Then approve it here.")}</p>
          <p>{t("Copies made before the switch can still be readable: backups and logs of the server, what AI providers received, and data on other devices. Change important passwords and keys now.")}</p>
          <p className="nx-hint">{t("If you used the browser before, that data is still on the server in readable form. You can look at it now, or at any time later in the settings under \"Data from the browser\".")}</p>
        </>
      )}
    </E2eeDialog>
  );
}
