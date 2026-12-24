import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import { syncApi } from "../../ipc/commands";
import { useUi } from "../../app/store";
import type { E2EEDevicesResult, E2EEMember, E2EEProblem, E2EESwitchStatus, E2EEWaiting } from "../../ipc/generated/types";
import type { SyncStatus } from "../../ipc/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { describeError } from "../../ui/errorText";
import { IconRefresh, IconShieldCheck } from "../../ui/icons";
import { joinNames } from "../../ui/listText";
import { t } from "../../i18n";
import { reportSettingVisible } from "../settings/settingsIndex";
import { AccountMoved, APPROVED, JOINING, movedFrom, SIGNED_OUT } from "./accountMoved";
import { DecisionDialog, FORGETTABLE, type Decision } from "./Decisions";
import { DisableDialog } from "./DisableDialog";
import { E2eeDialog } from "./E2eeDialog";
import { encryptionStateText, problemText, uncheckedStateText, unknownStateText } from "./e2eeText";
import { EnableDialog } from "./EnableDialog";
import { ForgotPasswordDialog } from "./ForgotPassword";
import { CheckKeyDialog, RemoveDeviceDialog, ReplaceKeyDialog, useChange } from "./KeyDialogs";
import { PairDialog } from "./PairDialog";
import { DeviceList, Notice, ProblemNotice } from "./parts";
import { ServerDataDialog } from "./ServerDataDialog";
import { ServerDataSection } from "./ServerDataSection";
import { pairingOver } from "./usePairing";
import { UnexpectedObjects } from "./UnexpectedObjects";
import { useSyncEncryption } from "./useSyncEncryption";
import { WaitingRequests } from "./WaitingRequests";

type Open =
  | { kind: "pair"; approver: boolean; requestId?: string; resume?: boolean }
  | { kind: "remove"; memberId: string; members: readonly E2EEMember[] }
  | { kind: "replace-key"; /** Devices of earlier attempts that a new key shuts out. */ shutsOut?: readonly string[] }
  | { kind: "check-key" }
  | { kind: "reset-password" }
  | { kind: "ask-join" };

/** The states a decision is about. The others go with every state. */
const DECIDED_IN: Partial<Record<Decision, readonly string[]>> = {
  restored: ["restored"],
  ordinary: ["unconfirmed_ordinary"],
  resume: ["switching"],
  "give-up": ["switching"],
  // The window that turned encryption off leads to these two before the state is read again.
  disabled: ["disabled", "active"],
  damaged: ["disabled", "active"],
  "forget-attempt": [""],
  forget: [...FORGETTABLE],
};

/** The windows that outlive the state they started in: the account is another kind of account when they end. */
type Change = { kind: "enable" } | { kind: "disable"; begin?: "cancel" | "resume" } | { kind: "decide"; decision: Decision } | { kind: "server-data" };

function showPasswordCard(): void {
  const card = document.querySelector<HTMLElement>('[data-setting="account-password"]');
  card?.scrollIntoView({ block: "center" });
  card?.querySelector<HTMLElement>("button, input")?.focus({ preventScroll: true });
}

/**
 * Rises when another account takes the place of the shown one. The id is missing while a session starts, and an open
 * window with a new account key must survive that, so only a change from one known id to another counts.
 */
function useAccountGeneration(userId: string | undefined): number {
  const [known, setKnown] = useState({ userId, generation: 0 });
  if (!userId || userId === known.userId) return known.generation;
  const generation = known.generation + (known.userId ? 1 : 0);
  setKnown({ userId, generation });
  return generation;
}

const NOTHING_KNOWN: E2EESwitchStatus = { phase: "", started: false, disable: false, unconfirmed: false, elsewhere: false };

/** What is known about a change of the encryption. The backend asks the server at most once a minute. */
function useUnfinishedSwitch(enabled: boolean, version: number): E2EESwitchStatus | null {
  const [status, setStatus] = useState<E2EESwitchStatus | null>(null);
  useEffect(() => {
    if (!enabled) return;
    let current = true;
    e2eeApi.switchStatus().then(
      (next) => current && setStatus(next),
      // The windows ask again and report errors. A card that waits for this answer must not wait forever.
      () => current && setStatus((last) => last ?? NOTHING_KNOWN),
    );
    return () => {
      current = false;
    };
  }, [enabled, version]);
  return enabled ? status : null;
}

/** The end-to-end encryption of the linked account: turning it on, its devices and keys, and turning it off. */
export function EncryptionCard() {
  const { status, latest, version, reload } = useSyncEncryption();
  // Before the sign-in there is no account to encrypt, and a locked vault hides which kind it is.
  const offered = !!latest?.loggedIn && !latest.paused;
  const visible = status !== null || offered;
  useEffect(() => reportSettingVisible("account-encryption", visible), [visible]);
  useEffect(() => () => reportSettingVisible("account-encryption", false), []);
  const generation = useAccountGeneration((status ?? latest)?.userId);
  return <AccountEncryption key={generation} status={status} latest={offered ? latest : null} signedOut={!!latest && !latest.loggedIn && !latest.paused} version={version} reload={reload} />;
}

/**
 * Tells the window inside when the account left the states in which the window works. The state in which it was opened is
 * no change: right after a change of the encryption the last status can still be the one before it.
 */
function WhileAccount({ works, state = "", signedOut = false, children }: { works?: readonly string[]; state?: string; signedOut?: boolean; children: ReactNode }) {
  const [opened] = useState(state);
  const moved = works && state !== opened ? movedFrom(works, state) : null;
  return <AccountMoved.Provider value={moved === "" && signedOut ? SIGNED_OUT : moved}>{children}</AccountMoved.Provider>;
}

function AccountEncryption({ status, latest, signedOut, version, reload }: { status: SyncStatus | null; /** Set for a signed-in account whose kind is known. */
  latest: SyncStatus | null; signedOut: boolean; version: number; reload: () => void }) {
  const ordinary = !status && latest !== null;
  const unfinished = useUnfinishedSwitch(ordinary || status?.encryption === "active" || status?.encryption === "disabled", version);
  const [change, setChange] = useState<Change | null>(null);
  const [replaceKey, setReplaceKey] = useState(false);
  const [refused, setRefused] = useState("");
  // The reason of the server is up to a minute old, so "Check again" shows the button until a check says otherwise.
  const [recheck, setRecheck] = useState(false);
  // A window of the encrypted card stays open to tell why it cannot go on, so the card behind it stays as well.
  const [open, setOpen] = useState<Open | null>(null);
  const [last, setLast] = useState(status);
  if (status && status !== last) setLast(status);
  const shown = status ?? (open ? last : null);
  const account = (status ?? latest)?.username ?? "";
  const close = () => {
    setChange(null);
    reload();
  };
  const works = change?.kind === "enable" ? ["", "switching", "active"] : change?.kind === "decide" ? DECIDED_IN[change.decision] : APPROVED;
  return (
    <>
      {shown ? (
        <EncryptedAccount
          status={shown}
          now={status?.encryption}
          signedOut={signedOut}
          open={open}
          setOpen={setOpen}
          version={version}
          reload={reload}
          changing={change !== null}
          unfinished={unfinished}
          onChange={setChange}
        />
      ) : ordinary ? (
        <OrdinaryAccount
          unfinished={unfinished}
          refused={refused || (!recheck && unfinished?.refusal ? problemText(unfinished.refusal) : "")}
          onEnable={() => setChange({ kind: "enable" })}
          onRetry={() => {
            setRefused("");
            setRecheck(true);
          }}
          reload={reload}
        />
      ) : null}
      {change && <WhileAccount key={change.kind === "decide" ? change.decision : change.kind} works={works} state={status?.encryption} signedOut={signedOut}>
      {change?.kind === "enable" && <EnableDialog account={account} onRefused={setRefused} onForget={() => setChange({ kind: "decide", decision: "forget-attempt" })} onServerData={() => { setChange({ kind: "server-data" }); reload(); }} onClose={close} />}
      {change?.kind === "server-data" && <ServerDataDialog onClose={close} />}
      {change?.kind === "disable" && (
        <DisableDialog
          key={change.begin}
          account={account}
          begin={change.begin}
          onDecide={(decision) => setChange({ kind: "decide", decision })}
          onReplaceKey={() => {
            close();
            setReplaceKey(true);
          }}
          onClose={close}
        />
      )}
      {change?.kind === "decide" && (status ?? latest) && (
        <DecisionDialog key={change.decision} decision={change.decision} status={(status ?? latest)!} onDecide={(decision) => setChange({ kind: "decide", decision })} onClose={close} />
      )}
      </WhileAccount>}
      {replaceKey && <WhileAccount works={APPROVED} state={status?.encryption} signedOut={signedOut}><ReplaceKeyDialog account={account} onClose={() => { setReplaceKey(false); reload(); }} /></WhileAccount>}
    </>
  );
}

/** The offer to turn encryption on. It says up front that this is a preview, and the window explains the rest. */
function OrdinaryAccount({ unfinished: known, refused, onEnable, onRetry, reload }: {
  unfinished: E2EESwitchStatus | null;
  /** Why this server or account cannot do it, once known. */
  refused: string;
  onEnable: () => void;
  onRetry: () => void;
  reload: () => void;
}) {
  const change = useChange();
  const elsewhere = !!known?.elsewhere;
  const unfinished = known?.phase === "prepared" || !!known?.progress;
  const givenUp = known?.phase === "cancelled" && !known.progress;
  // Also when the server refuses to go on: the attempt and its keys are still there.
  const cancel = unfinished && (
    <button type="button" className="nx-btn nx-btn-ghost" disabled={change.busy} onClick={() => void change.run(() => e2eeApi.enableCancel(), reload)}>{t("Cancel the attempt")}</button>
  );
  return (
    <section className="nx-card" data-setting="account-encryption" data-encryption="off">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconShieldCheck size={15} className="text-neutral-400" />
        <h2 className="nx-card-title">{t("End-to-end encryption")}</h2>
        <span className="nx-badge">{unfinished ? t("Not finished") : t("Off")}</span>
        <span className="nx-badge">{t("Preview feature")}</span>
      </div>
      <p className="nx-hint">{t("Your data is stored encrypted, and whoever runs the server could still read it. With end-to-end encryption only your own devices can.")}</p>
      {refused ? (
        <div className="mt-3 flex flex-col items-start gap-2">
          <p className="text-[12.5px] text-neutral-200" role="status">{refused}</p>
          <ProblemNotice problem={change.problem} error={change.error} />
          <div className="flex flex-wrap gap-2">
            <button type="button" className="nx-btn nx-btn-outline" disabled={change.busy} onClick={onRetry}>{t("Check again")}</button>
            {cancel}
          </div>
        </div>
      ) : (
        <>
          {elsewhere && (
            <div className="mt-2">
              <Notice tone="warning">
                <p>{t("Another device started to turn encryption on and has not finished. Until then encryption is off, and the account syncs as before.")}</p>
                <button type="button" className="nx-btn nx-btn-outline nx-btn-sm mt-2" disabled={change.busy} onClick={() => void change.run(() => e2eeApi.enableCancel(), reload)}>{t("End the attempt of the other device")}</button>
              </Notice>
            </div>
          )}
          {givenUp && <p className="mt-2 text-[12.5px] text-amber-300" role="status">{t("An earlier attempt was given up. Encryption is off, but the server may still carry out that request. Keep the account key of that attempt.")}</p>}
          {unfinished && <p className="mt-2 text-[12.5px] text-amber-300" role="status">{t("Turning on encryption was started here and is not finished. The account is unchanged and syncs as before.")}</p>}
          <div className="mt-2 empty:hidden"><ProblemNotice problem={change.problem} error={change.error} /></div>
          <div className="mt-3 flex flex-wrap gap-2">
            <button type="button" className="nx-btn nx-btn-outline" disabled={change.busy} onClick={onEnable}>{unfinished ? t("Continue…") : t("Turn on end-to-end encryption…")}</button>
            {!elsewhere && cancel}
          </div>
        </>
      )}
    </section>
  );
}

/**
 * The browser cannot offer the switch: it never holds the keys, and the server refuses it there. An account that has
 * encryption never gets this far in the browser (EncryptedAccountPage).
 */
export function BrowserEncryptionNote() {
  return (
    <section className="nx-card" data-testid="browser-encryption-note">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconShieldCheck size={15} className="text-neutral-400" />
        <h2 className="nx-card-title">{t("End-to-end encryption")}</h2>
        <span className="nx-badge">{t("Off")}</span>
        <span className="nx-badge">{t("Preview feature")}</span>
      </div>
      <p className="nx-hint">{t("With end-to-end encryption the server can no longer read your data. If this server and your account allow it, you turn it on in the NexTerm app, because a browser cannot keep the keys. Afterwards the browser can only manage the account.")}</p>
    </section>
  );
}

/** By account, for as long as the app runs: the backend has forgotten them, and the settings may be closed in between. */
const leftoverDevices = new Map<string, readonly string[]>();

function EncryptedAccount({ status, now, signedOut, open, setOpen, version, reload, changing, unfinished: known, onChange }: {
  status: SyncStatus;
  /** The state of the account now. `status` is the last known one while a window outlives the encrypted account. */
  now: string | undefined;
  signedOut: boolean;
  open: Open | null;
  setOpen: (open: Open | null) => void;
  version: number;
  reload: () => void;
  /** A window about the whole account is open. */
  changing: boolean;
  /** Null until it is read. */
  unfinished: E2EESwitchStatus | null;
  onChange: (change: Change) => void;
}) {
  const active = status.encryption === "active";
  const disabling = active && !!known?.started && known.disable;
  const elsewhere = active && known !== null && !disabling && (!!status.encryptionEnding || known.elsewhere);
  // The request of this device took effect, and its copy was not read back yet.
  const unchecked = status.encryption === "disabled" && !!known?.unconfirmed && known.disable;
  const state = unchecked ? uncheckedStateText() : disabling && known.unconfirmed ? unknownStateText() : encryptionStateText(status.encryption ?? "");
  const [unfinished, setUnfinished] = useState<{ approver: boolean } | null>(null);
  // Devices that earlier attempts with the typed key may have added, until the user has shut them out.
  const userId = status.userId ?? "";
  const [leftover, setLeftover] = useState<readonly string[]>(() => leftoverDevices.get(userId) ?? []);
  const keepLeftover = (ids: readonly string[]) => {
    leftoverDevices.set(userId, ids);
    setLeftover(ids);
  };
  const settle = (ids: readonly string[]) => keepLeftover(leftover.filter((id) => !ids.includes(id)));
  const live = useRef(true);

  // An approval that was already decided when the settings were closed still has to be finished.
  const findUnfinished = useCallback(async () => {
    try {
      const { pairing } = await e2eeApi.pairPoll();
      if (!live.current) return;
      const matters = pairing && (!pairingOver(pairing) || !!pairing.problem?.memberId || (!!pairing.code && pairing.expiresInMs > 0));
      setUnfinished(matters ? { approver: pairing.approver } : null);
    } catch {
      // The windows report errors themselves.
    }
  }, []);
  useEffect(() => {
    live.current = true;
    void findUnfinished();
    return () => {
      live.current = false;
    };
  }, [findUnfinished]);

  const close = () => {
    setOpen(null);
    reload();
    void findUnfinished();
  };

  const account = status.username ?? "";
  const otherAddresses = status.encryptionElsewhere ?? [];
  return (
    <section className="nx-card" data-setting="account-encryption" data-encryption={status.encryption}>
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconShieldCheck size={15} className="text-neutral-400" />
        <h2 className="nx-card-title">{t("Encrypted account")}</h2>
        <span className={`nx-badge nx-badge-${state.tone}`}>{state.badge}</span>
        <span className="nx-badge">{t("Preview feature")}</span>
      </div>
      <p className="nx-hint">{state.text}</p>
      {state.next && <p className="mt-2 text-[12.5px] text-neutral-200">{state.next}</p>}
      {status.encryption === "restored" && status.encryptionServer?.removalLost && (
        <div className="mt-2">
          <Notice tone="warning">{t("The server forgot that you removed a device or replaced the key. A removed device may have written to it since then.")}</Notice>
        </div>
      )}
      {otherAddresses.length > 0 && (
        <p className="nx-hint mt-2">{t("This device also keeps keys of this account for another address, which it does not use here: {addresses}", { addresses: joinNames(otherAddresses.map((item) => item.url)) })}</p>
      )}
      {otherAddresses.length > 0 && (
        <div className="mt-2 flex flex-wrap gap-2">
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => onChange({ kind: "decide", decision: "rejoin" })}>{t("Use these keys here…")}</button>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => onChange({ kind: "decide", decision: "forget-everywhere" })}>{t("Remove these keys…")}</button>
        </div>
      )}
      {disabling && (
        <div className="mt-3 flex flex-wrap items-center gap-2" role="status">
          {!known?.unconfirmed && <span className="w-full text-[12.5px] text-amber-300">{t("Turning off encryption was started and is not finished. The account is still encrypted, and its data can be read but not changed.")}</span>}
          {known?.unconfirmed
            ? <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => onChange({ kind: "disable", begin: "resume" })}>{t("Ask the server again")}</button>
            : <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => onChange({ kind: "disable" })}>{t("Continue…")}</button>}
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => onChange({ kind: "disable", begin: "cancel" })}>{t("Keep encryption on")}</button>
        </div>
      )}
      {elsewhere && (
        <div className="mt-3 flex flex-wrap items-center gap-2" role="status">
          <span className="w-full text-[12.5px] text-amber-300">{t("Another device started to turn encryption off. Encryption is still on, but your changes are not being sent.")}</span>
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => onChange({ kind: "disable", begin: "cancel" })}>{t("Keep encryption on")}</button>
        </div>
      )}

      {active && <UnexpectedObjects count={known?.unexpected ?? 0} />}

      {unfinished && !open && (
        <div className="mt-3 flex flex-wrap items-center gap-2" role="status">
          <span className="min-w-0 flex-1 text-[12.5px] text-amber-300">{t("The approval of a device is not finished.")}</span>
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => setOpen({ kind: "pair", approver: unfinished.approver, resume: true })}>{t("Continue…")}</button>
        </div>
      )}

      {unchecked && (
        <div className="mt-3">
          <button type="button" className="nx-btn nx-btn-primary" onClick={() => onChange({ kind: "disable", begin: "resume" })}>{t("Ask the server again")}</button>
        </div>
      )}
      {/* Confirming the end of encryption is no first step while a request of this device may still need its check. */}
      {!unchecked && (status.encryption !== "disabled" || known !== null) && <StateActions state={status.encryption ?? ""} shown={!!status.encryptionServer} onDecide={(decision) => onChange({ kind: "decide", decision })} join={state.join} onJoin={() => setOpen(state.join === "ask" ? { kind: "ask-join" } : { kind: "pair", approver: false })} />}
      {active && (
        <Devices version={version} leftover={leftover} paused={open !== null || changing} onOpen={setOpen} />
      )}
      {active && (
        <ServerDataSection paused={changing} ending={disabling || elsewhere} onOpen={() => onChange({ kind: "server-data" })} />
      )}
      {active && !disabling && !elsewhere && (
        <div className="mt-4 flex flex-col items-start gap-1">
          <h3 className="text-[12.5px] font-medium text-neutral-200">{t("Turn off encryption")}</h3>
          <p className="nx-hint">{t("The account becomes an ordinary one, and the server can read its data again.")}</p>
          <button type="button" className="nx-btn nx-btn-ghost mt-1" onClick={() => onChange({ kind: "disable" })}>{t("Turn off end-to-end encryption…")}</button>
        </div>
      )}

      {open && <WhileAccount key={open.kind} works={open.kind === "ask-join" ? ["switched_elsewhere"] : open.kind === "pair" && !open.approver ? JOINING : APPROVED} state={now} signedOut={signedOut}>
      {open?.kind === "pair" && (
        <PairDialog
          approver={open.approver}
          requestId={open.requestId}
          resume={open.resume}
          onClose={close}
          onRemove={(memberId) => setOpen({ kind: "remove", memberId, members: [] })}
          onLeftover={(ids) => keepLeftover([...new Set([...leftover, ...ids])])}
        />
      )}
      {open?.kind === "remove" && (
        <RemoveDeviceDialog
          account={account}
          memberId={open.memberId}
          members={open.members}
          onClose={close}
          onRemoved={() => settle([open.memberId])}
          onReplaceKey={() => setOpen({ kind: "replace-key", shutsOut: [open.memberId] })}
          onChangePassword={() => {
            close();
            requestAnimationFrame(showPasswordCard);
          }}
        />
      )}
      {open?.kind === "replace-key" && <ReplaceKeyDialog account={account} onReplaced={() => settle(open.shutsOut ?? [])} onClose={close} />}
      {open?.kind === "check-key" && <CheckKeyDialog onClose={close} />}
      {open?.kind === "reset-password" && <ForgotPasswordDialog onClose={close} />}
      {open?.kind === "ask-join" && (
        <E2eeDialog
          title={t("Did you turn on encryption?")}
          step="ask"
          onClose={close}
          footer={
            <>
              <button type="button" className="nx-btn nx-btn-outline" onClick={() => setOpen({ kind: "pair", approver: false })}>{t("Yes, on another device")}</button>
              <button type="button" className="nx-btn nx-btn-primary" onClick={close}>{t("No, keep the keys")}</button>
            </>
          }
        >
          <p>{t("If you turned on encryption for this account on another of your devices, that device can approve this one. The keys kept here are then replaced.")}</p>
          <p>{t("If you did not, choose No and ask whoever runs the server. Your keys and data stay on this device.")}</p>
        </E2eeDialog>
      )}
      </WhileAccount>}
    </section>
  );
}

/** The way out of a state in which this device does not sync. */
function StateActions({ state, join, shown, onDecide, onJoin }: {
  state: string;
  join?: "yes" | "ask";
  /** The backend has told what the restored server shows; only that can be accepted. */
  shown: boolean;
  onDecide: (decision: Decision) => void;
  onJoin: () => void;
}) {
  const pushToast = useUi((s) => s.pushToast);
  const [busy, setBusy] = useState(false);
  if (state === "active") return null;

  const again = async () => {
    setBusy(true);
    try {
      await syncApi.wake(true);
      pushToast("info", t("NexTerm asks the server again. This page changes when the answer is different."));
    } catch (error) {
      pushToast("error", describeError(error));
    } finally {
      setBusy(false);
    }
  };

  const decide: { decision: Decision; label: string } | null =
    state === "restored" ? { decision: "restored", label: t("A backup was restored: continue…") }
      : state === "disabled" ? { decision: "disabled", label: t("I turned it off: sync without encryption…") }
        : state === "unconfirmed_ordinary" ? { decision: "ordinary", label: t("Use this account without encryption…") }
          : state === "switching" ? { decision: "resume", label: t("Continue…") }
            : null;
  return (
    <div className="mt-3 flex flex-wrap gap-2">
      {join ? (
        // Where the server may be wrong, joining would give up the keys on this device: that is no main action.
        <button type="button" className={`nx-btn ${join === "yes" ? "nx-btn-primary" : "nx-btn-outline"}`} onClick={onJoin}>
          {join === "yes" ? t("Get this device approved") : t("Get this device approved…")}
        </button>
      ) : null}
      {decide && (
        // None of these is the main action: each gives up some protection. Only finishing a switch does not.
        <button
          type="button"
          className={`nx-btn ${state === "switching" ? "nx-btn-primary" : "nx-btn-outline"}`}
          onClick={() => onDecide(decide.decision)}
          {...disabledReasonProps(state !== "restored" || shown, t("Choose \"Check again\" first. NexTerm has not seen the server since it started."))}
        >
          {decide.label}
        </button>
      )}
      {join !== "yes" && (
        <button type="button" className="nx-btn nx-btn-outline" disabled={busy} onClick={() => void again()}>
          <IconRefresh size={12} />
          {t("Check again")}
        </button>
      )}
      {FORGETTABLE.has(state) && (
        <button type="button" className="nx-btn nx-btn-ghost" onClick={() => onDecide("forget")}>{t("Remove the encryption keys here…")}</button>
      )}
    </div>
  );
}

function Devices({ version, leftover, paused, onOpen }: { version: number; leftover: readonly string[]; paused: boolean; onOpen: (open: Open) => void }) {
  const [devices, setDevices] = useState<E2EEDevicesResult | null>(null);
  const [problem, setProblem] = useState<E2EEProblem | null>(null);
  const [error, setError] = useState<string | null>(null);
  const sequence = useRef(0);

  const load = useCallback(async () => {
    const mine = ++sequence.current;
    try {
      const result = await e2eeApi.devices();
      if (mine !== sequence.current) return;
      setProblem(result.problem ?? null);
      setError(null);
      // After a failure the last verified list stays on screen, under the message.
      if (!result.problem) setDevices(result);
    } catch (cause) {
      if (mine === sequence.current) setError(describeError(cause));
    }
  }, []);
  useEffect(() => {
    void load();
    return () => {
      sequence.current += 1;
    };
  }, [load, version]);

  // A dishonest server can hide a device it was sent; a new account key shuts such a device out.
  const unlisted = devices ? leftover.filter((id) => !devices.members.some((member) => member.id === id)) : [];
  const listed = devices ? leftover.length - unlisted.length : 0;
  const replaceKey = () => onOpen({ kind: "replace-key", shutsOut: unlisted });

  return (
    <div className="mt-3 flex flex-col gap-4">
      <div className="flex flex-col gap-1">
        <h3 className="text-[12.5px] font-medium text-neutral-200">{t("Your devices")}</h3>
        {listed > 0 && <Notice tone="warning">{t("An earlier attempt to add this device left another one behind. It is marked in the list, and its keys no longer exist. Remove it.")}</Notice>}
        {unlisted.length > 0 && (
          <Notice tone="warning">
            <p>{t("An earlier attempt to add this device may have added one that the server does not list. Replace the account key to shut it out of new data.")}</p>
            <button type="button" className="nx-btn nx-btn-outline nx-btn-sm mt-2" onClick={replaceKey}>{t("Replace the account key…")}</button>
          </Notice>
        )}
        <ProblemNotice problem={problem} error={error} />
        {(problem || error) && (
          <div>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => void load()}>
              <IconRefresh size={12} />
              {t("Load the list again")}
            </button>
          </div>
        )}
        {!devices && !problem && !error && <p className="nx-hint" role="status">{t("Reading the devices…")}</p>}
        {devices && (
          <>
            <DeviceList
              members={devices.members}
              isLeftover={(member) => leftover.includes(member.id)}
              action={(member) =>
                member.thisDevice ? null : (
                  <button
                    type="button"
                    className="nx-btn nx-btn-outline nx-btn-sm"
                    aria-label={t("Remove \"{name}\"", { name: member.label })}
                    onClick={() => onOpen({ kind: "remove", memberId: member.id, members: devices.members })}
                  >
                    {t("Remove…")}
                  </button>
                )
              }
            />
            <p className="nx-hint">{t("A device gets new check characters with every approval. To remove this device, sign out here and remove it on another one.")}</p>
            {devices.unlinkedSessions > 0 && (
              <p className="nx-hint">{t("{count} signed-in apps belong to none of these devices. They may be waiting for approval, and they cannot read your data.", { count: devices.unlinkedSessions })}</p>
            )}
          </>
        )}
        <div className="mt-2">
          <button type="button" className="nx-btn nx-btn-primary" onClick={() => onOpen({ kind: "pair", approver: true })}>{t("Approve a new device…")}</button>
        </div>
      </div>

      {/* The window has its own list; one of them asking the server is enough. */}
      {!paused && <WaitingRequests onPick={(request: E2EEWaiting) => onOpen({ kind: "pair", approver: true, requestId: request.id })} />}

      <div className="flex flex-col gap-1">
        <h3 className="text-[12.5px] font-medium text-neutral-200">{t("Account key")}</h3>
        <p className="nx-hint">{t("With it you can add a device when no other one is at hand, and reset a forgotten sign-in password. If you lost it or someone else saw it, replace it.")}</p>
        <div className="mt-1 flex flex-wrap gap-2">
          <button type="button" className="nx-btn nx-btn-outline" onClick={replaceKey}>{t("Replace the account key…")}</button>
          <button type="button" className="nx-btn nx-btn-outline" onClick={() => onOpen({ kind: "check-key" })}>{t("Check an account key…")}</button>
          <button type="button" className="nx-btn nx-btn-ghost" onClick={() => onOpen({ kind: "reset-password" })}>{t("Forgot the sign-in password…")}</button>
        </div>
      </div>
    </div>
  );
}
