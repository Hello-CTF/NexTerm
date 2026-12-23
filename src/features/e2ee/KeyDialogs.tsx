import { useEffect, useId, useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import type { E2EEActionResult, E2EEProblem } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { describeError } from "../../ui/errorText";
import { SecretInput } from "../../ui/SecretInput";
import { t } from "../../i18n";
import { E2eeDialog } from "./E2eeDialog";
import { NewAccountKey } from "./NewAccountKey";
import { DeviceList, Notice, ProblemNotice, type DeviceEntry } from "./parts";

/** One change of the account and what came of it. A problem leaves everything in place, so the call can be repeated. */
function useChange() {
  const [problem, setProblem] = useState<E2EEProblem | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // The answer to a change with a new key was lost once: either key may be the valid one until a later answer arrives.
  const [unsure, setUnsure] = useState(false);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const run = async (action: () => Promise<E2EEActionResult>, done: () => void, onProblem?: (problem: E2EEProblem) => Promise<void>) => {
    if (busy) return;
    setBusy(true);
    setError(null);
    setProblem(null);
    try {
      const result = await action();
      if (!live.current) return;
      if (!result.problem) {
        setUnsure(false);
        done();
        return;
      }
      setProblem(result.problem);
      if (result.problem.reason === "unconfirmed") setUnsure(true);
      await onProblem?.(result.problem);
    } catch (cause) {
      if (!live.current) return;
      setError(describeError(cause));
      setUnsure(true);
    } finally {
      if (live.current) setBusy(false);
    }
  };
  return { problem, error, busy, unsure, live, run };
}

function KeepBoth() {
  return <Notice tone="warning">{t("Keep both account keys, the old one and the new one. Try again to find out which one counts.")}</Notice>;
}

/** Replaces the account key without removing a device. */
export function ReplaceKeyDialog({ account, onClose }: { account: string; onClose: () => void }) {
  const change = useChange();
  const [keyId, setKeyId] = useState<string | null>(null);
  const [done, setDone] = useState(false);
  const startOver = change.problem?.reason === "key_not_prepared";
  return (
    <E2eeDialog
      title={t("Replace the account key")}
      step={done ? "done" : keyId ? "confirm" : "key"}
      onClose={change.busy ? null : onClose}
      footer={done ? (
        <button type="button" className="nx-btn nx-btn-primary" onClick={onClose}>{t("Done")}</button>
      ) : (
        <>
          <button type="button" className="nx-btn nx-btn-ghost" disabled={change.busy} onClick={onClose}>{change.unsure ? t("Close") : t("Cancel")}</button>
          {keyId && !startOver && (
            <button type="button" className="nx-btn nx-btn-primary" disabled={change.busy} onClick={() => void change.run(() => e2eeApi.keyReplace(keyId), () => setDone(true))}>
              {change.busy ? t("Working…") : change.problem || change.error ? t("Try again") : t("Replace the account key")}
            </button>
          )}
        </>
      )}
    >
      <ProblemNotice problem={change.problem} error={change.error} />
      {change.unsure && <KeepBoth />}
      {done ? (
        <Notice tone="success">{t("The new account key is valid. The old one no longer works; delete your copies of it.")}</Notice>
      ) : keyId ? (
        <p>{t("The new key takes the place of the old one now. Your devices stay approved and keep syncing.")}</p>
      ) : (
        <NewAccountKey account={account} onSaved={setKeyId} />
      )}
    </E2eeDialog>
  );
}

/** Tells whether a saved key is the current one. */
export function CheckKeyDialog({ onClose }: { onClose: () => void }) {
  const id = useId();
  const [typed, setTyped] = useState("");
  const [current, setCurrent] = useState<boolean | null>(null);
  const change = useChange();
  const check = () =>
    void change.run(async () => {
      const result = await e2eeApi.keyCheck(typed);
      if (!result.problem && change.live.current) {
        setCurrent(result.current);
        setTyped("");
      }
      return result;
    }, () => undefined);
  return (
    <E2eeDialog
      title={t("Check an account key")}
      step="check"
      onClose={onClose}
      footer={
        <>
          <button type="button" className="nx-btn nx-btn-ghost" onClick={onClose}>{t("Close")}</button>
          <button type="submit" form={`${id}-form`} className="nx-btn nx-btn-primary" {...disabledReasonProps(typed.trim() !== "" && !change.busy, change.busy ? t("Working…") : t("Type the account key first."))}>
            {change.busy ? t("Working…") : t("Check")}
          </button>
        </>
      }
    >
      <form
        id={`${id}-form`}
        className="flex flex-col gap-2"
        onSubmit={(event) => {
          event.preventDefault();
          if (typed.trim() && !change.busy) check();
        }}
      >
        <p>{t("Find out whether a key you saved is the one this account uses now. Nothing is changed, and the key does not leave this device.")}</p>
        <label htmlFor={id}>{t("Account key")}</label>
        <SecretInput id={id} data-autofocus="" value={typed} disabled={change.busy} spellCheck={false} autoCapitalize="characters" onChange={(value) => { setTyped(value); setCurrent(null); }} />
      </form>
      <ProblemNotice problem={change.problem} error={change.error} />
      {current === true && <Notice tone="success">{t("This is the current account key. Keep it safe.")}</Notice>}
      {current === false && <Notice tone="warning">{t("This key is not valid any more. If you have a newer one, check that one before you delete this copy.")}</Notice>}
    </E2eeDialog>
  );
}

/** Removes another device: a lost one together with a new account key, or one the user still has and retires. */
export function RemoveDeviceDialog({ account, memberId, members: seen, onChangePassword, onClose }: {
  account: string;
  memberId: string;
  /** The devices on screen when the user chose this one. */
  members: readonly DeviceEntry[];
  onChangePassword: () => void;
  onClose: () => void;
}) {
  const group = useId();
  const change = useChange();
  const [members, setMembers] = useState(seen);
  const [fresh, setFresh] = useState<ReadonlySet<string>>(new Set());
  // Set when the list has to be read again before the user can decide.
  const [listStale, setListStale] = useState(!seen.some((member) => member.id === memberId));
  const [listProblem, setListProblem] = useState<{ problem?: E2EEProblem | null; error?: string } | null>(null);
  const [lost, setLost] = useState(true);
  const [chosen, setChosen] = useState(false);
  const [keyId, setKeyId] = useState<string | null>(null);
  const [done, setDone] = useState(false);
  const member = members.find((item) => item.id === memberId);
  const name = member?.label ?? t("Unnamed device");

  const reload = async () => {
    setListProblem(null);
    try {
      const result = await e2eeApi.devices();
      if (!change.live.current) return;
      if (result.problem) return setListProblem({ problem: result.problem });
      const before = new Set(members.map((item) => item.id));
      setFresh(new Set(before.size ? result.members.filter((item) => !before.has(item.id)).map((item) => item.id) : []));
      setMembers(result.members);
      setListStale(false);
    } catch (cause) {
      if (change.live.current) setListProblem({ error: describeError(cause) });
    }
  };
  const reloadRef = useRef(reload);
  reloadRef.current = reload;
  useEffect(() => {
    // A device named by an approval may be missing in the list the card has read.
    if (!seen.some((item) => item.id === memberId)) void reloadRef.current();
  }, [seen, memberId]);

  const remove = () =>
    void change.run(
      () => e2eeApi.removeDevice({ memberId, seenMemberIds: members.map((item) => item.id), ...(lost ? { keyId: keyId ?? "" } : { keepAccountKey: true }) }),
      () => setDone(true),
      async (problem) => {
        if (problem.reason === "key_not_prepared") setKeyId(null);
        if (problem.reason !== "members_changed") return;
        setListStale(true);
        await reload();
      },
    );

  const ready = chosen && (!lost || keyId !== null);
  const step = done ? "done" : !chosen ? "choose" : ready ? "confirm" : "key";
  return (
    <E2eeDialog
      title={t("Remove a device")}
      step={step}
      onClose={change.busy ? null : onClose}
      footer={done ? (
        <>
          {lost && <button type="button" className="nx-btn nx-btn-outline" onClick={onClose}>{t("Later")}</button>}
          <button type="button" className="nx-btn nx-btn-primary" onClick={lost ? onChangePassword : onClose}>{lost ? t("Change the sign-in password") : t("Done")}</button>
        </>
      ) : (
        <>
          <button type="button" className="nx-btn nx-btn-ghost" disabled={change.busy} onClick={onClose}>{change.unsure ? t("Close") : t("Cancel")}</button>
          {!chosen && <button type="button" className="nx-btn nx-btn-primary" onClick={() => setChosen(true)}>{t("Continue")}</button>}
          {ready && (listStale ? (
            <button type="button" className="nx-btn nx-btn-outline" disabled={change.busy} onClick={() => void reload()}>{t("Load the list again")}</button>
          ) : (
            <button type="button" className="nx-btn nx-btn-danger" disabled={change.busy} onClick={remove}>
              {change.busy ? t("Working…") : change.problem || change.error ? t("Try again") : t("Remove \"{name}\"", { name })}
            </button>
          ))}
        </>
      )}
    >
      <ProblemNotice problem={change.problem} error={change.error} />
      <ProblemNotice problem={listProblem?.problem} error={listProblem?.error} />
      {change.unsure && lost && <KeepBoth />}
      {done ? (
        <>
          <Notice tone="success">{t("\"{name}\" was removed and signed out. It gets no new data.", { name })}</Notice>
          <p>{t("It keeps what it had already received.")}</p>
          {lost && (
            <>
              <p>{t("Now change your sign-in password. It may be saved on the lost device, and whoever knows it can sign in again, although without reading your data.")}</p>
              <p>{t("The new account key is valid. The old one no longer works; delete your copies of it.")}</p>
              <p className="nx-hint">{t("If someone could open the device, also replace the passwords and keys of your hosts.")}</p>
            </>
          )}
        </>
      ) : !chosen ? (
        <fieldset className="flex flex-col gap-2">
          <legend className="mb-2">{t("What happened to \"{name}\"?", { name })}</legend>
          <label className="nx-e2ee-choice">
            <input type="radio" name={group} className="mt-1 h-4 w-4 shrink-0" checked={lost} onChange={() => setLost(true)} />
            <span>
              <span className="nx-e2ee-choice-title">{t("It is lost, was stolen, or I do not know it")}</span>
              <span className="nx-hint block">{t("Removes it and replaces the account key. Choose this if you are not sure.")}</span>
            </span>
          </label>
          <label className="nx-e2ee-choice">
            <input type="radio" name={group} className="mt-1 h-4 w-4 shrink-0" checked={!lost} onChange={() => setLost(false)} />
            <span>
              <span className="nx-e2ee-choice-title">{t("I still have it and no longer use it")}</span>
              <span className="nx-hint block">{t("Removes it and keeps the account key.")}</span>
            </span>
          </label>
        </fieldset>
      ) : !ready ? (
        <NewAccountKey account={account} onSaved={setKeyId} />
      ) : (
        <>
          <p>{lost ? t("\"{name}\" is removed and the new account key becomes valid in one step.", { name }) : t("\"{name}\" is removed. The account key stays the same.", { name })}</p>
          {member && <p className="nx-hint">{t("Fingerprint")} <span className="nx-e2ee-fingerprint">{member.fingerprint}</span></p>}
          {(fresh.size > 0 || listStale || change.problem?.reason === "members_changed") && (
            <>
              <p>{t("These are the devices of your account now:")}</p>
              <DeviceList members={members} isNew={(item) => fresh.has(item.id)} />
              {fresh.size > 0 && <p className="nx-hint text-amber-300">{t("A lost device may have added others. Remove every device you do not know, too.")}</p>}
            </>
          )}
        </>
      )}
    </E2eeDialog>
  );
}
