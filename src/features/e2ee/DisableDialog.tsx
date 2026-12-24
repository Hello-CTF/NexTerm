import { useEffect, useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import type { E2EEDisableCheckResult, E2EEProblem, E2EEUnreadable } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { useScreenProtect } from "../../app/screenProtect";
import { describeError } from "../../ui/errorText";
import { t, translateMessage } from "../../i18n";
import { E2eeDialog } from "./E2eeDialog";
import { plainKey, SecretCopy, twoGroups, TypeBack } from "./NewAccountKey";
import { Notice, ProblemNotice, useGuardedPress } from "./parts";
import { switchOutcome, type Outcome } from "./switchOutcome";
import { CopiedCounts, KindCounts, OutcomeLine, SignInAgain, SwitchProgress, UnreadableChoices, unreadableKey, useSwitchProgress } from "./switchParts";

type Step = "about" | "check" | "key" | "type" | "confirm" | "run" | "done" | "stopped" | "watch" | "unknown" | "damaged" | "off";

const OPEN_ATTEMPT = new Set(["unreadable_objects", "conflict", "switch_moved"]);

type SwitchResult = Awaited<ReturnType<typeof e2eeApi.disableStart>>;

/**
 * Turns encryption off: explain, check, save the recovery key of the ordinary account, ask for the password, copy, switch.
 * `begin` opens it to end an attempt that was left behind, or to ask what became of one.
 */
export function DisableDialog({ account, begin, onReplaceKey, onDecide, onClose }: {
  account: string;
  begin?: "cancel" | "resume";
  onReplaceKey: () => void;
  onDecide: (decision: "disabled" | "damaged") => void;
  onClose: () => void;
}) {
  const [step, setStep] = useState<Step>(begin === "cancel" ? "stopped" : begin === "resume" ? "unknown" : "about");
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
  const [outcome, setOutcome] = useState<Outcome>("on");
  const [result, setResult] = useState<SwitchResult | null>(null);
  // The number of changes the user agreed to lose; another number is another question.
  const [agreed, setAgreed] = useState(0);
  const finished = useRef(false);
  const [ended, setEnded] = useState<{ cancelled: boolean; entryValid: boolean } | null>(null);
  const [problem, setProblem] = useState<E2EEProblem | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [stopping, setStopping] = useState(false);
  const live = useRef(true);
  useScreenProtect(recovery !== null);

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

  /** After a failure: notes whether encryption is on, and returns the step for an account that is not simply unchanged. */
  const landing = async (last: E2EEProblem | null, sent: boolean): Promise<Step | null> => {
    const status = await e2eeApi.switchStatus().catch(() => null);
    const next = switchOutcome(true, last, status, sent);
    if (live.current) setOutcome(next);
    if (next === "on") return null;
    if (next === "unknown") return "unknown";
    return last?.reason === "copy_damaged" ? "damaged" : "off";
  };

  /** Where to go after the server was asked to switch, or asked what became of it. */
  const settle = async (answer: SwitchResult | null) => {
    if (!live.current) return;
    if (answer?.done) {
      finished.current = true;
      setRecovery(null);
      setProblem(null);
      setResult(answer);
      return setStep("done");
    }
    const go = (next: Step) => setStep((now) => (now === "run" || now === "unknown" || now === "damaged" ? next : now));
    const reason = answer?.problem?.reason ?? "";
    const next = await landing(answer?.problem ?? null, true);
    if (!live.current || finished.current) return;
    if (next === "unknown" && step === "damaged") {
      // It was already known that encryption is off; only the copy could not be read.
      setOutcome("off");
      setProblem(null);
      return setError(t("The server did not answer. Try again later."));
    }
    if (next) return go(next);
    setBegun(OPEN_ATTEMPT.has(reason));
    if (reason === "unreadable_objects" && answer) {
      setUnreadable(answer.unreadable);
      setChecked((last) => last && { ...last, unreadable: answer.unreadable });
      return go("check");
    }
    if (reason === "unexpected_objects") return void check();
    if (reason === "switch_expired") setRecovery(null); // The next attempt has a recovery key of its own.
    go(reason === "switch_expired" || !recovery ? "check" : "confirm");
  };
  const askAgain = async () => settle(await ask(() => e2eeApi.switchResume()));

  const stop = async () => {
    setStopping(true);
    setError(null);
    try {
      const result = await e2eeApi.disableCancel();
      if (!live.current || finished.current) return;
      // The request of this device had already taken effect, and the copy is complete.
      if (result.off) return await settle({ done: true, unreadable: [], copied: 0, leftOut: 0, retired: 0, earlierKey: false });
      setProblem(result.problem ?? null);
      setEnded({ cancelled: result.cancelled, entryValid: result.entryValid });
      if (result.cancelled) {
        setOutcome("on");
        setBegun(false);
        setRecovery(null);
      } else {
        const next = await landing(result.problem ?? null, true);
        if (!live.current || finished.current) return;
        if (next) return setStep(next);
      }
      setStep("stopped");
    } catch (cause) {
      if (!live.current || finished.current) return;
      setError(describeError(cause));
      const next = await landing(null, true);
      if (live.current && !finished.current) setStep(next ?? "stopped");
    } finally {
      if (live.current) setStopping(false);
    }
  };
  const beginRef = useRef(() => {});
  beginRef.current = () => void (begin === "resume" ? askAgain() : stop());
  const asked = useRef(false);
  useEffect(() => {
    live.current = true;
    if (begin && !asked.current) {
      asked.current = true;
      beginRef.current();
    }
    return () => {
      live.current = false;
    };
  }, [begin]);

  const check = async () => {
    setStep("check");
    setChecked(null);
    setAgreed(0);
    // Without it a request whose outcome is open would go unnoticed, so its failure ends the check.
    const status = await ask(() => e2eeApi.switchStatus());
    if (!status) return;
    if (status.progress) return setStep("watch");
    if (status.unconfirmed) return setStep("unknown");
    const result = await ask(() => e2eeApi.disableCheck());
    if (!result || result.problem) {
      const next = await landing(result?.problem ?? null, false);
      if (!live.current) return;
      if (next) return setStep(next);
    }
    if (!result) return;
    setChecked(result);
    setUnreadable(result.unreadable);
  };
  const progress = useSwitchProgress(((step === "check" || step === "unknown" || step === "damaged") && busy) || step === "run" || step === "watch", step === "watch" ? () => void check() : undefined);

  const prepare = async () => {
    const result = await ask(() => e2eeApi.disablePrepare());
    if (result?.id && result.recoveryKey) {
      setSure(false); // The tick was about another key.
      setRecovery({ id: result.id, text: result.recoveryKey, ask: twoGroups(result.recoveryKey.split("-").length), proved: false });
      setWrong(false);
      setStep("key");
      return;
    }
    const next = await landing(result?.problem ?? null, false);
    if (next && live.current) setStep(next);
  };

  const start = async () => {
    if (!recovery) return;
    setStep("run");
    const giveUp = unreadable.filter((item) => given.has(unreadableKey(item)));
    const secrets = begun ? { password: "" } : { password, ...(code.trim() ? { code: code.trim() } : {}) };
    setPassword("");
    setCode("");
    await settle(await ask(() => e2eeApi.disableStart({ id: recovery.id, ...secrets, giveUp, ...(agreed > 0 ? { discardUnexpected: agreed } : {}) })));
  };

  const typeBack = (typed: string[]) => {
    if (!recovery) return;
    const groups = recovery.text.split("-");
    if (recovery.ask.some((group, i) => plainKey(typed[i]) !== plainKey(groups[group]))) return setWrong(true);
    setRecovery({ ...recovery, proved: true });
    setStep("confirm");
  };

  const guarded = useGuardedPress(step);
  const unexpected = checked?.unexpected ?? 0;
  const allGiven = unreadable.every((item) => given.has(unreadableKey(item))) && (unexpected === 0 || agreed === unexpected);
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
      case "unknown":
        return (
          <>
            <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(() => void askAgain())} {...disabledReasonProps(!busy && !stopping, t("Working…"))}>{busy ? t("Working…") : t("Ask the server again")}</button>
            <button type="button" className="nx-btn nx-btn-outline" onClick={guarded(() => void stop())} {...disabledReasonProps(!busy && !stopping, t("Working…"))}>{stopping ? t("Working…") : t("Keep encryption on")}</button>
            {close(t("Close"))}
          </>
        );
      case "damaged":
        return (
          <>
            <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(() => void askAgain())} {...disabledReasonProps(!busy, t("Working…"))}>{busy ? t("Working…") : t("Ask the server again")}</button>
            {close(t("Close and try later"))}
            <button type="button" className="nx-btn nx-btn-danger" disabled={busy} onClick={guarded(() => onDecide("damaged"))}>{t("Go on without the check…")}</button>
          </>
        );
      case "off":
        return (
          <>
            {problem?.reason === "switched_by_other" && <button type="button" className="nx-btn nx-btn-outline" onClick={guarded(() => onDecide("disabled"))}>{t("Sync without encryption…")}</button>}
            {close(t("Close"))}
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
    <E2eeDialog title={t("Turn off end-to-end encryption")} step={step} settled={["unknown", "damaged", "off", "stopped", "done"].includes(step)} onClose={running || stopping || (busy && step !== "check") ? null : onClose} footer={footer()}>
      {!(problem && (step === "unknown" || step === "damaged")) && <ProblemNotice problem={step === "stopped" && problem?.reason === "cancelled" ? null : problem} error={error} />}
      {(problem || error || step === "off") && !busy && !stopping && !(step === "stopped" && ended?.cancelled) && !["run", "unknown", "damaged"].includes(step) && <OutcomeLine outcome={outcome} />}
      {/* The two steps explain themselves, but not that asking again needs another sign-in. */}
      {problem?.reason === "sign_in_again" && !busy && (step === "unknown" || step === "damaged") && <ProblemNotice problem={problem} />}
      {step === "unknown" ? (
        <>
          <Notice tone="warning">{t("It is not known whether encryption is off. The server was asked to turn it off, but its answer did not arrive.")}</Notice>
          {busy && <SwitchProgress progress={progress} />}
          <p>{t("Keep the recovery key and the account key: either one may be the valid one. You can also close this window and continue later in the settings.")}</p>
          <p className="nx-hint">{t("\"Keep encryption on\" asks the server to cancel. If it has already turned encryption off, the window says so.")}</p>
        </>
      ) : step === "damaged" ? (
        <>
          <Notice tone="danger">{t("End-to-end encryption is off, but the server does not return the data as this device uploaded it. Some of it may be missing or damaged on the server.")}</Notice>
          <p>{t("This device keeps its keys and does not sync. It can be a false alarm if another device deleted something in the meantime. Wait a little, then ask the server again.")}</p>
          <p>{t("Until this is solved, keep this device, do not remove any other device, and keep both the account key and the new recovery key. The server keeps the encrypted data for 7 days or until encryption is turned on again, so do not turn it on before.")}</p>
        </>
      ) : step === "off" ? (
        problem?.reason === "switched_by_other"
          ? <p>{t("Do not rely on the recovery key you just saved. After you confirm the change here, create a new recovery key.")}</p>
          : <p>{t("The account is an ordinary one now. Close this window; the settings show the next step for this device.")}</p>
      ) : step === "about" ? (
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
          {checkReady && !otherAttempt && unexpected > 0 && (
            <div className="flex flex-col gap-2">
              <Notice tone="warning">{t("An older version of NexTerm stored changes on the server without encryption ({n}). No encrypted device has seen them. They are deleted for good as soon as turning encryption off begins, also if you cancel it later.", { n: unexpected })}</Notice>
              <label className="flex items-start gap-2">
                <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" checked={agreed === unexpected} onChange={(event) => setAgreed(event.target.checked ? unexpected : 0)} />
                <span>{t("Delete these changes ({n})", { n: unexpected })}</span>
              </label>
            </div>
          )}
          {checkReady && !otherAttempt && unreadable.length > 0 && <UnreadableChoices items={unreadable} given={given} onChange={setGiven} />}
        </>
      ) : step === "key" && recovery ? (
        <>
          <Notice tone="warning">{t("This key replaces the recovery keys of earlier attempts. Delete those only once encryption is off.")}</Notice>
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
            <Notice tone="success">{t("The account stays end-to-end encrypted. A recovery key saved for this attempt is not used; delete your copies of it.")}</Notice>
            {ended.entryValid && <Notice tone="warning">{t("NexTerm could not take back the signed permission to end the encryption yet. Try again.")}</Notice>}
            <p>{t("The server may have kept the copy it received. If you do not trust it, replace the account key now. Then change your sign-in password and the passwords and keys stored in the account.")}</p>
          </>
        ) : null
      ) : step === "done" ? (
        <>
          <Notice tone="success">{t("End-to-end encryption is off. The server can read the synced data of this account again.")}</Notice>
          {result && <CopiedCounts result={result} />}
          {/* An earlier request took effect: the recovery key shown last is not the valid one. */}
          {result?.message && <Notice tone="warning">{translateMessage(result.message)}</Notice>}
          <p>{result?.earlierKey ? t("Each of your other devices asks you to confirm this before it syncs. The account key no longer works.") : t("Each of your other devices asks you to confirm this before it syncs. The account key no longer works; keep the recovery key.")}</p>
        </>
      ) : null}
    </E2eeDialog>
  );
}
