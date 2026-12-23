import { useEffect, useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import type { E2EEDisableCheckResult, E2EEProblem, E2EEUnreadable } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { useScreenProtect } from "../../app/screenProtect";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";
import { E2eeDialog } from "./E2eeDialog";
import { plainKey, SecretCopy, twoGroups, TypeBack } from "./NewAccountKey";
import { Notice, ProblemNotice, useGuardedPress } from "./parts";
import { KindCounts, SignInAgain, SwitchProgress, UnreadableChoices, unreadableKey, useSwitchProgress } from "./switchParts";

type Step = "about" | "check" | "key" | "type" | "confirm" | "run" | "done" | "stopped" | "watch";

const OPEN_ATTEMPT = new Set(["unreadable_objects", "conflict", "switch_moved"]);

/**
 * Turns encryption off: explain, check, save the recovery key of the ordinary account, ask for the password, copy, switch.
 * `cancel` opens it to end an attempt that was left behind.
 */
export function DisableDialog({ account, cancel = false, onReplaceKey, onClose }: {
  account: string;
  cancel?: boolean;
  onReplaceKey: () => void;
  onClose: () => void;
}) {
  const [step, setStep] = useState<Step>(cancel ? "stopped" : "about");
  const [checked, setChecked] = useState<E2EEDisableCheckResult | null>(null);
  const [unreadable, setUnreadable] = useState<readonly E2EEUnreadable[]>([]);
  const [given, setGiven] = useState<ReadonlySet<string>>(new Set());
  // Every attempt has a recovery key of its own. `proved` is set after the user typed parts of it back.
  const [recovery, setRecovery] = useState<{ id: string; text: string; ask: [number, number]; proved: boolean } | null>(null);
  const [wrong, setWrong] = useState(false);
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [sure, setSure] = useState(false);
  const [begun, setBegun] = useState(false);
  const [ended, setEnded] = useState<{ cancelled: boolean; entryValid: boolean } | null>(null);
  const [problem, setProblem] = useState<E2EEProblem | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [stopping, setStopping] = useState(false);
  const live = useRef(true);
  useScreenProtect(recovery !== null);

  async function ask<T extends { problem?: E2EEProblem | null }>(command: () => Promise<T>): Promise<T | null> {
    setBusy(true);
    setProblem(null);
    setError(null);
    try {
      const result = await command();
      if (!live.current) return null;
      setProblem(result.problem ?? null);
      return result;
    } catch (cause) {
      if (live.current) setError(describeError(cause));
      return null;
    } finally {
      if (live.current) setBusy(false);
    }
  }

  const stop = async () => {
    setStopping(true);
    setError(null);
    try {
      const result = await e2eeApi.disableCancel();
      if (!live.current) return;
      setProblem(result.problem ?? null);
      setEnded({ cancelled: result.cancelled, entryValid: result.entryValid });
      if (result.cancelled) {
        setBegun(false);
        setRecovery(null);
      }
      setStep("stopped");
    } catch (cause) {
      if (live.current) setError(describeError(cause));
    } finally {
      if (live.current) setStopping(false);
    }
  };
  const stopRef = useRef(stop);
  stopRef.current = stop;
  const asked = useRef(false);
  useEffect(() => {
    live.current = true;
    if (cancel && !asked.current) {
      asked.current = true;
      void stopRef.current();
    }
    return () => {
      live.current = false;
    };
  }, [cancel]);

  const check = async () => {
    setStep("check");
    setChecked(null);
    const status = await e2eeApi.switchStatus().catch(() => null);
    if (!live.current) return;
    if (status?.progress) return setStep("watch");
    const result = await ask(() => e2eeApi.disableCheck());
    if (!result) return;
    setChecked(result);
    setUnreadable(result.unreadable);
  };
  const progress = useSwitchProgress((step === "check" && busy) || step === "run" || step === "watch", step === "watch" ? () => void check() : undefined);

  const prepare = async () => {
    const result = await ask(() => e2eeApi.disablePrepare());
    if (result?.id && result.recoveryKey) {
      setSure(false); // The tick was about another key.
      setRecovery({ id: result.id, text: result.recoveryKey, ask: twoGroups(result.recoveryKey.split("-").length), proved: false });
      setWrong(false);
      setStep("key");
    }
  };

  const start = async () => {
    if (!recovery) return;
    setStep("run");
    const giveUp = unreadable.filter((item) => given.has(unreadableKey(item)));
    const secrets = begun ? { password: "" } : { password, ...(code.trim() ? { code: code.trim() } : {}) };
    setPassword("");
    setCode("");
    const result = await ask(() => e2eeApi.disableStart({ id: recovery.id, ...secrets, giveUp }));
    if (!live.current) return;
    if (result?.done) {
      setRecovery(null);
      return setStep("done");
    }
    const reason = result?.problem?.reason ?? "";
    setBegun(OPEN_ATTEMPT.has(reason));
    if (reason === "unreadable_objects" && result) {
      setUnreadable(result.unreadable);
      return setStep("check");
    }
    if (reason === "switch_expired") setRecovery(null); // The next attempt has a recovery key of its own.
    setStep((now) => (now !== "run" ? now : reason === "switch_expired" ? "check" : "confirm"));
  };

  const typeBack = (typed: string[]) => {
    if (!recovery) return;
    const groups = recovery.text.split("-");
    if (recovery.ask.some((group, i) => plainKey(typed[i]) !== plainKey(groups[group]))) return setWrong(true);
    setRecovery({ ...recovery, proved: true });
    setStep("confirm");
  };

  const guarded = useGuardedPress(step);
  const allGiven = unreadable.every((item) => given.has(unreadableKey(item)));
  const checkReady = checked !== null && (!problem || problem.reason === "unreadable_objects" || problem.reason === "switch_expired");
  const running = step === "run" || step === "watch";
  const atSwitch = progress?.step === "switching";
  const otherAttempt = !!checked?.running && !checked.own;

  const close = (text: string) => <button type="button" className="nx-btn nx-btn-ghost" disabled={(busy && step !== "check") || stopping} onClick={onClose}>{text}</button>;
  const back = (to: Step) => <button type="button" className="nx-btn nx-btn-outline" disabled={busy} onClick={() => setStep(to)}>{t("Back")}</button>;
  const footer = () => {
    switch (step) {
      case "about":
        return <><button type="button" className="nx-btn nx-btn-outline" onClick={() => void check()}>{t("Check this account")}</button>{close(t("Cancel"))}</>;
      case "check":
        return (
          <>
            {!busy && !checkReady && <button type="button" className="nx-btn nx-btn-outline" onClick={() => void check()}>{t("Check again")}</button>}
            {checkReady && !otherAttempt && (
              <button type="button" className="nx-btn nx-btn-primary" onClick={() => (recovery ? setStep(recovery.proved ? "confirm" : "key") : void prepare())} {...disabledReasonProps(allGiven && !busy, busy ? t("Working…") : t("Decide about every item in the list first."))}>{t("Continue")}</button>
            )}
            {close(t("Cancel"))}
          </>
        );
      case "key":
        return <><button type="button" className="nx-btn nx-btn-primary" onClick={guarded(() => { setWrong(false); setStep("type"); })}>{t("I have saved the key")}</button>{back("check")}{close(t("Cancel"))}</>;
      case "type":
        return close(t("Cancel"));
      case "confirm":
        return (
          <>
            <button type="button" className="nx-btn nx-btn-danger" onClick={guarded(() => void start())} {...disabledReasonProps(sure && (begun || password !== "") && !busy, sure ? t("Enter the password first.") : t("Confirm the note above first."))}>{begun ? t("Try again") : t("Turn off encryption")}</button>
            {back("key")}
            {begun ? <button type="button" className="nx-btn nx-btn-outline" disabled={stopping} onClick={() => void stop()}>{t("Keep encryption on")}</button> : close(t("Cancel"))}
          </>
        );
      case "run":
      case "watch":
        return <button type="button" className="nx-btn nx-btn-outline" onClick={guarded(() => void stop())} {...disabledReasonProps(!stopping && !atSwitch, stopping ? t("Stopping…") : t("The switch itself cannot be stopped."))}>{stopping ? t("Stopping…") : t("Stop")}</button>;
      case "stopped":
        return (
          <>
            {!stopping && (!ended?.cancelled || ended.entryValid) && <button type="button" className="nx-btn nx-btn-primary" onClick={() => void stop()}>{t("Try again")}</button>}
            {ended?.cancelled && <button type="button" className="nx-btn nx-btn-outline" disabled={stopping} onClick={onReplaceKey}>{t("Replace the account key…")}</button>}
            {close(t("Close"))}
          </>
        );
      default:
        return <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(onClose)}>{t("Done")}</button>;
    }
  };

  return (
    <E2eeDialog title={t("Turn off end-to-end encryption")} step={step} onClose={running || stopping || (busy && step !== "check") ? null : onClose} footer={footer()}>
      <ProblemNotice problem={step === "stopped" && problem?.reason === "cancelled" ? null : problem} error={error} />
      {step === "about" ? (
        <>
          <p>{t("The account becomes an ordinary one again. The server, and whoever runs it, can then read all synced data: hosts, credentials, snippets, AI settings, session records and the rest.")}</p>
          <p>{t("The browser works again for this account. Your devices stay signed in, and each one asks you to confirm the change before it sends anything.")}</p>
          <Notice tone="warning">{t("During the change the server receives a copy of your data that your sign-in password opens. If you cancel, the server is told to delete the copy, but nobody can check that it does.")}</Notice>
          <p>{t("An attempt that you cancel can also leave the server with a signed permission to end the encryption. NexTerm takes it back. Replacing the account key after you cancel makes it useless in any case.")}</p>
          <p className="nx-hint">{t("While the change runs, your devices can read the synced data but not change it. You need the sign-in password and, if the account uses one, a two-factor code.")}</p>
        </>
      ) : step === "check" ? (
        <>
          {busy && <SwitchProgress progress={progress} />}
          {checked && !busy && <KindCounts kinds={checked.kinds} />}
          {otherAttempt && !busy && (
            <Notice tone="warning">
              <p>{t("Another device has started to change the encryption of this account and has not finished.")}</p>
              <button type="button" className="nx-btn nx-btn-outline nx-btn-sm mt-2" disabled={stopping} onClick={() => void stop()}>{t("End the attempt of the other device")}</button>
            </Notice>
          )}
          {checkReady && !otherAttempt && unreadable.length > 0 && <UnreadableChoices items={unreadable} given={given} onChange={setGiven} />}
        </>
      ) : step === "key" && recovery ? (
        <>
          <Notice tone="warning">{t("Only this key counts. Delete recovery keys from earlier attempts.")}</Notice>
          <SecretCopy
            secret={recovery.text}
            label={t("Recovery key")}
            fileName="nexterm-recovery-key.txt"
            fileText={(key) => `${t("NexTerm recovery key")}\n${account}\n\n${key}\n`}
            intro={t("Save this recovery key now. After the change it opens the account if you forget the sign-in password, and the account key no longer works. Nobody can show it to you again.")}
          />
        </>
      ) : step === "type" && recovery ? (
        <TypeBack groups={recovery.ask.map((group) => group + 1)} wrong={wrong} onChange={() => setWrong(false)} onBack={() => { setWrong(false); setStep("key"); }} onSubmit={typeBack} />
      ) : step === "confirm" ? (
        <>
          {begun
            ? <p className="nx-hint">{t("The attempt is still open. NexTerm goes on without asking for the password again.")}</p>
            : <SignInAgain password={password} code={code} disabled={busy} onPassword={setPassword} onCode={setCode} />}
          <label className="flex items-start gap-2">
            <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" checked={sure} onChange={(event) => setSure(event.target.checked)} />
            <span>{t("I have saved the recovery key, and I want the server to be able to read my data again.")}</span>
          </label>
        </>
      ) : running ? (
        <>
          <SwitchProgress progress={progress} />
          <p className="nx-hint">{t("Keep NexTerm open and in front. If it closes, the account stays encrypted, and you can continue or cancel later.")}</p>
        </>
      ) : step === "stopped" ? (
        stopping || (!ended && !error) ? (
          <p role="status">{t("Stopping…")}</p>
        ) : ended?.cancelled ? (
          <>
            <Notice tone="success">{t("The account stays end-to-end encrypted. The recovery key you saved is not used; delete your copies of it.")}</Notice>
            {ended.entryValid && <Notice tone="warning">{t("NexTerm could not take back the signed permission to end the encryption yet. Try again.")}</Notice>}
            <p>{t("The server may have kept the copy it received. If you do not trust it, replace the account key now. Then change your sign-in password and the passwords and keys stored in the account.")}</p>
          </>
        ) : null
      ) : step === "done" ? (
        <>
          <Notice tone="success">{t("End-to-end encryption is off. The server can read the synced data of this account again.")}</Notice>
          <p>{t("Each of your other devices asks you to confirm this before it syncs. The account key no longer works; keep the recovery key.")}</p>
        </>
      ) : null}
    </E2eeDialog>
  );
}
