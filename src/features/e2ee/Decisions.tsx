import { useEffect, useRef, useState, type ReactNode } from "react";
import { syncApi } from "../../ipc/commands";
import { e2eeApi } from "../../ipc/e2eeApi";
import type { E2EEActionResult, E2EEAddress, E2EEKeptAddresses, E2EEProblem, E2EEUnknownObjects } from "../../ipc/generated/types";
import type { SyncStatus } from "../../ipc/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { describeError } from "../../ui/errorText";
import { t, translateMessage } from "../../i18n";
import { E2eeDialog } from "./E2eeDialog";
import { useChange } from "./KeyDialogs";
import { Notice, ProblemNotice, useGuardedPress } from "./parts";
import { switchOutcome, type Outcome } from "./switchOutcome";
import { kindLabel, OutcomeLine, SwitchProgress, useSwitchProgress } from "./switchParts";

export type Decision = "restored" | "disabled" | "ordinary" | "forget" | "forget-everywhere" | "rejoin" | "resume" | "give-up" | "damaged" | "forget-attempt";

/** The states whose way out is to give up the keys on this device. */
export const FORGETTABLE = new Set(["other_account", "unreadable_keys", "downgraded", "rollback"]);

/** The linked account as the user is shown it. The decision is refused if another one is linked by then. */
function useShownAccount(): { account: E2EEAddress | null; error: string | null } {
  const [read, setRead] = useState<{ account: E2EEAddress | null; error: string | null }>({ account: null, error: null });
  useEffect(() => {
    let current = true;
    syncApi.linkGet().then(
      (link) => current && setRead({ account: { url: link.url, username: link.username }, error: null }),
      (cause: unknown) => current && setRead({ account: null, error: describeError(cause) }),
    );
    return () => {
      current = false;
    };
  }, []);
  return read;
}

function AccountLine({ account }: { account: E2EEAddress }) {
  return <p className="nx-hint break-all">{t("Account: {username} at {url}", { username: account.username, url: account.url })}</p>;
}

/** One question, one tick, one button. The answer counts only for the account on screen. */
function ConfirmDialog({ title, tick, action, danger = false, done, run, onProblem, children, onClose }: {
  title: string;
  tick: string;
  action: string;
  danger?: boolean;
  done: string;
  run: (account: E2EEAddress) => Promise<E2EEActionResult & { message?: string }>;
  /** Another window may explain a failure better. */
  onProblem?: (problem: E2EEProblem) => void;
  children: ReactNode;
  onClose: () => void;
}) {
  const shown = useShownAccount();
  const change = useChange();
  const [sure, setSure] = useState(false);
  const [finished, setFinished] = useState(false);
  const [message, setMessage] = useState("");
  const { account } = shown;
  const guarded = useGuardedPress(finished ? "done" : "ask");
  return (
    <E2eeDialog
      title={title}
      step={finished ? "done" : "ask"}
      settled={finished || change.unsure}
      onClose={change.busy ? null : onClose}
      footer={finished ? (
        <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(onClose)}>{t("Done")}</button>
      ) : (
        <>
          <button
            type="button"
            className={`nx-btn ${danger ? "nx-btn-danger" : "nx-btn-primary"}`}
            onClick={guarded(() => { if (account) void change.run(async () => {
              const result = await run(account);
              if (change.live.current) setMessage(result.message ?? "");
              return result;
            }, () => setFinished(true), async (problem) => onProblem?.(problem)); })}
            {...disabledReasonProps(sure && account !== null && !change.busy, change.busy || !account ? t("Working…") : t("Confirm the note above first."))}
          >
            {change.busy ? t("Working…") : action}
          </button>
          <button type="button" className="nx-btn nx-btn-ghost" disabled={change.busy} onClick={onClose}>{t("Cancel")}</button>
        </>
      )}
    >
      <ProblemNotice problem={change.problem} error={change.error ?? shown.error} />
      {finished ? (
        <>
          <Notice tone="success">{done}</Notice>
          {message && <Notice tone="warning">{translateMessage(message)}</Notice>}
        </>
      ) : (
        <>
          {children}
          {account && <AccountLine account={account} />}
          <label className="flex items-start gap-2">
            <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" checked={sure} onChange={(event) => setSure(event.target.checked)} />
            <span>{tick}</span>
          </label>
        </>
      )}
    </E2eeDialog>
  );
}

/** Continues with a server that shows an older or different state, and decides about data of a removed device. */
function RestoredDialog({ status, onClose }: { status: SyncStatus; onClose: () => void }) {
  const change = useChange();
  // The state the user was shown when the window opened; the server refuses it when it shows another one by then.
  const [server] = useState(status.encryptionServer);
  const [sure, setSure] = useState(false);
  const [unknown, setUnknown] = useState<E2EEUnknownObjects | null>(null);
  const [choice, setChoice] = useState<"accept" | "remove" | null>(null);
  const [finished, setFinished] = useState(false);
  const accept = () => {
    if (!server) return;
    void change.run(async () => {
      const result = await e2eeApi.acceptRestored({ token: server.token, ...(unknown && choice ? { unknown: choice, unknownToken: unknown.token } : {}) });
      if (!result.problem && change.live.current) {
        setUnknown(result.unknown ?? null);
        setChoice(null);
        if (!result.unknown) setFinished(true);
      }
      return result;
    }, () => undefined);
  };
  const ready = unknown ? choice !== null : sure;
  const step = finished ? "done" : unknown ? "unknown" : "ask";
  const guarded = useGuardedPress(step);
  // An answer counts only for the state on screen. The own command changes the state, too.
  const shown = status.encryptionServer?.token;
  const outdated = !finished && !change.busy && (status.encryption !== "restored" || (!!shown && shown !== server?.token));
  return (
    <E2eeDialog
      title={t("Continue with this server?")}
      step={step}
      settled={finished || change.unsure}
      onClose={change.busy ? null : onClose}
      footer={finished ? (
        <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(onClose)}>{t("Done")}</button>
      ) : (
        <>
          <button type="button" className="nx-btn nx-btn-danger" onClick={guarded(accept)} {...disabledReasonProps(ready && !!server && !outdated && !change.busy, outdated ? t("Close this window and open it again.") : change.busy ? t("Working…") : unknown ? t("Choose one of the two first.") : t("Confirm the note above first."))}>
            {change.busy ? t("Working…") : t("Continue with this server")}
          </button>
          <button type="button" className="nx-btn nx-btn-ghost" disabled={change.busy} onClick={onClose}>{t("Cancel")}</button>
        </>
      )}
    >
      <ProblemNotice problem={change.problem} error={change.error} />
      {outdated && <Notice tone="warning">{t("The server shows something else than when this window was opened. Close the window and look at the settings again.")}</Notice>}
      {finished ? (
        <Notice tone="success">{t("This device syncs with the server again. It sends what the server lost, as far as this device has it.")}</Notice>
      ) : unknown ? (
        <>
          <p>{t("The server has items that are new to this device ({n}). A device you removed may have written them.", { n: unknown.count })}</p>
          {unknown.switchedOff > 0 && <p className="nx-hint">{t("Some belong to data this device does not sync ({n}). They may well be old data of your other devices.", { n: unknown.switchedOff })}</p>}
          <ul className="nx-e2ee-lost">
            {unknown.objects.map((item) => (
              <li key={item.id}>{item.name || item.id}<span className="nx-hint block">{kindLabel(item.kind)}</span></li>
            ))}
          </ul>
          {unknown.count > unknown.objects.length && <p className="nx-hint">{t("The list is shortened.")}</p>}
          <fieldset className="flex flex-col gap-2">
            <legend className="mb-1 font-medium text-neutral-200">{t("What should happen to them?")}</legend>
            <label className="nx-e2ee-choice">
              <input type="radio" name="restored-unknown" className="mt-1 h-4 w-4 shrink-0" checked={choice === "remove"} onChange={() => setChoice("remove")} />
              <span>
                <span className="nx-e2ee-choice-title">{t("Delete them")}</span>
                <span className="nx-hint block">{t("They disappear from the account and from all your devices.")}</span>
              </span>
            </label>
            <label className="nx-e2ee-choice">
              <input type="radio" name="restored-unknown" className="mt-1 h-4 w-4 shrink-0" checked={choice === "accept"} onChange={() => setChoice("accept")} />
              <span>
                <span className="nx-e2ee-choice-title">{t("Keep them")}</span>
                <span className="nx-hint block">{t("Choose this only if you recognize them.")}</span>
              </span>
            </label>
          </fieldset>
        </>
      ) : (
        <>
          <p>{t("Continue only if whoever runs the server confirms that a backup was restored. This device then sends the changes the server has lost, as far as it has them. Changes that only other devices have come back when those devices sync.")}</p>
          {server?.removalLost && <Notice tone="warning">{t("The server forgot that you removed a device or replaced the key. Afterwards, check the device list, remove the device again and replace the account key.")}</Notice>}
          <label className="flex items-start gap-2">
            <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" checked={sure} onChange={(event) => setSure(event.target.checked)} />
            <span>{t("I know why the server shows an older copy.")}</span>
          </label>
        </>
      )}
    </E2eeDialog>
  );
}

function AddressList({ addresses }: { addresses: readonly E2EEAddress[] }) {
  return <ul className="nx-e2ee-lost">{addresses.map((item) => <li key={`${item.url} ${item.username}`} className="break-all">{t("{username} at {url}", { username: item.username, url: item.url })}</li>)}</ul>;
}

/** Removes the keys of this account at every address. The backend first says which addresses that concerns. */
function ForgetEverywhereDialog({ onClose }: { onClose: () => void }) {
  const { account, error } = useShownAccount();
  const change = useChange();
  const [found, setFound] = useState<E2EEKeptAddresses | null>(null);
  const [sure, setSure] = useState(false);
  const [finished, setFinished] = useState(false);
  // Another list of addresses is another question.
  const guarded = useGuardedPress(finished ? "done" : `ask:${JSON.stringify(found)}`);
  const forget = (address: E2EEAddress, confirmed?: E2EEKeptAddresses) =>
    void change.run(async () => {
      const result = await e2eeApi.forgetEverywhere(address, confirmed);
      if (!result.problem && change.live.current) {
        // Something else than what was confirmed: nothing was removed, and the question is a new one.
        setFound(result.unconfirmed ?? null);
        setSure(false);
        if (!result.unconfirmed) setFinished(true);
      }
      return result;
    }, () => undefined);
  const forgetRef = useRef(forget);
  forgetRef.current = forget;
  useEffect(() => {
    if (account) forgetRef.current(account);
  }, [account]);
  return (
    <E2eeDialog
      title={t("Remove the keys at every address")}
      step={finished ? "done" : "ask"}
      onClose={change.busy ? null : onClose}
      footer={finished ? (
        <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(onClose)}>{t("Done")}</button>
      ) : (
        <>
          <button type="button" className="nx-btn nx-btn-danger" onClick={guarded(() => { if (account && found) forget(account, found); })} {...disabledReasonProps(sure && !!found && !change.busy, change.busy ? t("Working…") : t("Confirm the note above first."))}>
            {change.busy ? t("Working…") : t("Remove the keys")}
          </button>
          <button type="button" className="nx-btn nx-btn-ghost" disabled={change.busy} onClick={onClose}>{t("Cancel")}</button>
        </>
      )}
    >
      <ProblemNotice problem={change.problem} error={change.error ?? error} />
      {finished ? <Notice tone="success">{t("The keys are gone from this device.")}</Notice> : (
        <>
          <p>{t("This device then needs a new approval at each address of this account before it can read the encrypted data again. The data on this device is kept.")}</p>
          {account && <AccountLine account={account} />}
          {found && found.addresses.length > 0 && (
            <>
              <p>{t("The keys are also used for:")}</p>
              <AddressList addresses={found.addresses} />
            </>
          )}
          {found?.unknown && <Notice tone="warning">{t("The record of the addresses is damaged, so there may be others.")}</Notice>}
          {found && (
            <label className="flex items-start gap-2">
              <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" checked={sure} onChange={(event) => setSure(event.target.checked)} />
              <span>{t("Remove the keys for all of these addresses.")}</span>
            </label>
          )}
        </>
      )}
    </E2eeDialog>
  );
}

/** Asks again what became of a switch whose answer was lost. */
function ResumeDialog({ onGiveUp, onClose }: { onGiveUp: () => void; onClose: () => void }) {
  const change = useChange();
  const [outcome, setOutcome] = useState<Outcome>("unknown");
  const [finished, setFinished] = useState(false);
  const progress = useSwitchProgress(change.busy);
  const settled = finished || outcome !== "unknown";
  const guarded = useGuardedPress(settled ? "done" : "ask");
  const resume = () => void change.run(() => e2eeApi.switchResume(), () => setFinished(true), async (problem) => {
    const status = await e2eeApi.switchStatus().catch(() => null);
    if (change.live.current) setOutcome(switchOutcome(false, problem, status, true));
  });
  return (
    <E2eeDialog
      title={t("Turning on encryption is not finished")}
      step={settled ? "done" : "ask"}
      settled={settled || change.unsure}
      onClose={change.busy ? null : onClose}
      footer={settled ? (
        <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(onClose)}>{finished ? t("Done") : t("Close")}</button>
      ) : (
        <>
          <button type="button" className="nx-btn nx-btn-primary" disabled={change.busy} onClick={guarded(resume)}>
            {change.busy ? t("Working…") : t("Ask the server again")}
          </button>
          <button type="button" className="nx-btn nx-btn-outline" disabled={change.busy} onClick={guarded(onGiveUp)}>{t("Give up…")}</button>
          <button type="button" className="nx-btn nx-btn-ghost" disabled={change.busy} onClick={onClose}>{t("Close")}</button>
        </>
      )}
    >
      {finished ? (
        <Notice tone="success">{t("End-to-end encryption is on. Only your approved devices can read your data now.")}</Notice>
      ) : change.busy ? (
        <SwitchProgress progress={progress} />
      ) : settled ? (
        <>
          <ProblemNotice problem={change.problem} error={change.error} />
          <OutcomeLine outcome={outcome} />
          <p>{t("Close this window and continue in the settings.")}</p>
        </>
      ) : (
        <>
          {change.error && <ProblemNotice error={change.error} />}
          {(change.problem || change.error) && <Notice tone="warning">{t("The server has not answered this clearly yet. Try again later, or give up.")}</Notice>}
          <p>{t("The server was asked to turn encryption on, and the answer was lost. It is not known whether encryption is on. Until then this device sends nothing. Keep the account key.")}</p>
        </>
      )}
    </E2eeDialog>
  );
}

export function DecisionDialog({ decision, status, onDecide, onClose }: {
  decision: Decision;
  status: SyncStatus;
  onDecide: (decision: Decision) => void;
  onClose: () => void;
}) {
  switch (decision) {
    case "restored":
      return <RestoredDialog status={status} onClose={onClose} />;
    case "forget-everywhere":
      return <ForgetEverywhereDialog onClose={onClose} />;
    case "resume":
      return <ResumeDialog onGiveUp={() => onDecide("give-up")} onClose={onClose} />;
    case "give-up":
      return (
        <ConfirmDialog
          title={t("Give up turning on encryption?")}
          tick={t("I know that this device sends readable data to the server again.")}
          action={t("Give up")}
          danger
          done={t("This device treats the account as an ordinary one again. Encryption is off, unless the server still carries out the earlier request. Keep the account key: the next attempt asks for it.")}
          run={() => e2eeApi.switchGiveUp()}
          onClose={onClose}
        >
          <p>{t("NexTerm asks the server to cancel and then syncs without encryption. Nothing proves that the server did not turn encryption on. If it did, your other devices may show the account as encrypted.")}</p>
        </ConfirmDialog>
      );
    case "disabled":
      return (
        <ConfirmDialog
          title={t("Sync without encryption?")}
          tick={t("I turned encryption off myself, and the server may read the data of this account.")}
          action={t("Sync without encryption")}
          danger
          done={t("This device syncs with the ordinary account now.")}
          onProblem={(problem) => {
            if (problem.reason === "copy_damaged") onDecide("damaged");
          }}
          run={(account) => e2eeApi.confirmDisabled(account)}
          onClose={onClose}
        >
          <p>{t("Another device of this account turned encryption off, and its signature is valid. After you confirm, this device sends its data in a form the server can read, and removes its encryption keys for this account.")}</p>
        </ConfirmDialog>
      );
    case "damaged":
      return (
        <ConfirmDialog
          title={t("Sync without checking the data?")}
          tick={t("I know that data may be missing for good and that this device removes its encryption keys.")}
          action={t("Go on without the check")}
          danger
          done={t("This device syncs with the ordinary account now. Compare its data with your other devices before you delete anything.")}
          run={(account) => e2eeApi.confirmDisabled(account, true)}
          onClose={onClose}
        >
          <Notice tone="danger">{t("The server did not return the data this device uploaded. NexTerm does not check it again after this step. What only other devices had may be lost, and the server can read what this device sends.")}</Notice>
          <p>{t("It is better to cancel, try again later, and keep this device, the account key and the new recovery key until then.")}</p>
        </ConfirmDialog>
      );
    case "forget-attempt":
      return (
        <ConfirmDialog
          title={t("Remove the keys of the given up attempt?")}
          tick={t("I no longer have the account key of that attempt.")}
          action={t("Remove the keys")}
          danger
          done={t("The keys of the earlier attempt are gone from this device. You can turn on encryption again with a new account key.")}
          run={(account) => e2eeApi.forget(account)}
          onClose={onClose}
        >
          <Notice tone="warning">{t("If the server still carries out the earlier request, the account becomes encrypted with keys that nobody has. Its data on the server could then not be read any more.")}</Notice>
          <p className="nx-hint">{t("The data on this device is kept.")}</p>
        </ConfirmDialog>
      );
    case "ordinary":
      return (
        <ConfirmDialog
          title={t("Use this account without encryption?")}
          tick={t("The server of this account may read the data of this device.")}
          action={t("Sync without encryption")}
          danger
          done={t("This device syncs with the ordinary account now.")}
          run={(account) => e2eeApi.confirmOrdinary(account)}
          onClose={onClose}
        >
          <p>{t("This device also holds data and keys of an encrypted account. If it syncs with this ordinary account, that data goes to its server in readable form.")}</p>
        </ConfirmDialog>
      );
    case "forget":
      return (
        <ConfirmDialog
          title={t("Remove the encryption keys here?")}
          tick={status.encryption === "unreadable_keys" ? t("I have no backup to restore.") : t("I have asked whoever runs the server, or I know the reason myself.")}
          action={t("Remove the keys")}
          danger
          done={t("The keys for this address are gone from this device. NexTerm asks the server again how the account is protected.")}
          run={(account) => e2eeApi.forget(account)}
          onClose={onClose}
        >
          <p>{status.encryption === "unreadable_keys"
            ? t("The damaged keys can no longer be used. Do this only if you have no backup of this device to restore.")
            : t("Do this only if the account was deleted and created again, or if its encryption was turned off and this device cannot verify that.")}</p>
          <Notice tone="warning">{t("Afterwards the server alone says whether the account is encrypted. If it says no, this device sends its data in readable form. If it says yes, this device needs a new approval.")}</Notice>
          <p className="nx-hint">{t("The data on this device is kept.")}</p>
        </ConfirmDialog>
      );
    case "rejoin":
      return (
        <ConfirmDialog
          title={t("Use the kept keys here?")}
          tick={t("Both addresses belong to the same server and account.")}
          action={t("Use the keys")}
          done={t("The keys fit. This device syncs with the encrypted account here.")}
          run={(account) => e2eeApi.rejoin(account)}
          onClose={onClose}
        >
          <p>{t("NexTerm checks that this server continues the same encrypted account. If it does not, nothing changes.")}</p>
          <AddressList addresses={status.encryptionElsewhere ?? []} />
        </ConfirmDialog>
      );
  }
}
