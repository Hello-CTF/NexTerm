import { useCallback, useEffect, useRef, useState } from "react";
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
import { DecisionDialog, FORGETTABLE, type Decision } from "./Decisions";
import { DisableDialog } from "./DisableDialog";
import { E2eeDialog } from "./E2eeDialog";
import { encryptionStateText } from "./e2eeText";
import { EnableDialog } from "./EnableDialog";
import { ForgotPasswordDialog } from "./ForgotPassword";
import { CheckKeyDialog, RemoveDeviceDialog, ReplaceKeyDialog, useChange } from "./KeyDialogs";
import { PairDialog } from "./PairDialog";
import { DeviceList, Notice, ProblemNotice } from "./parts";
import { pairingOver } from "./usePairing";
import { useSyncEncryption } from "./useSyncEncryption";
import { WaitingRequests } from "./WaitingRequests";

type Open =
  | { kind: "pair"; approver: boolean; requestId?: string; resume?: boolean }
  | { kind: "remove"; memberId: string; members: readonly E2EEMember[] }
  | { kind: "replace-key"; /** Devices of earlier attempts that a new key shuts out. */ shutsOut?: readonly string[] }
  | { kind: "check-key" }
  | { kind: "reset-password" }
  | { kind: "ask-join" };

/** The windows that outlive the state they started in: the account is another kind of account when they end. */
type Change = { kind: "enable" } | { kind: "disable"; cancel?: boolean } | { kind: "decide"; decision: Decision };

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

/** What this device knows about an unfinished change of the encryption. It asks no server. */
function useUnfinishedSwitch(enabled: boolean, version: number): E2EESwitchStatus | null {
  const [status, setStatus] = useState<E2EESwitchStatus | null>(null);
  useEffect(() => {
    if (!enabled) return;
    let current = true;
    e2eeApi.switchStatus().then(
      (next) => current && setStatus(next),
      () => undefined, // The commands of the windows report errors.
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
  return <AccountEncryption key={generation} status={status} latest={offered ? latest : null} version={version} reload={reload} />;
}

function AccountEncryption({ status, latest, version, reload }: { status: SyncStatus | null; /** Set for a signed-in account whose kind is known. */
  latest: SyncStatus | null; version: number; reload: () => void }) {
  const ordinary = !status && latest !== null;
  const unfinished = useUnfinishedSwitch(ordinary || status?.encryption === "active", version);
  const [change, setChange] = useState<Change | null>(null);
  const [replaceKey, setReplaceKey] = useState(false);
  const [refused, setRefused] = useState("");
  const account = (status ?? latest)?.username ?? "";
  const close = () => {
    setChange(null);
    reload();
  };
  return (
    <>
      {status ? (
        <EncryptedAccount
          status={status}
          version={version}
          reload={reload}
          changing={change !== null}
          disabling={!!unfinished?.started && unfinished.disable}
          onChange={setChange}
        />
      ) : ordinary ? (
        <OrdinaryAccount
          prepared={unfinished?.phase === "prepared"}
          running={!!unfinished?.progress}
          refused={refused}
          onEnable={() => setChange({ kind: "enable" })}
          onRetry={() => setRefused("")}
          reload={reload}
        />
      ) : null}
      {change?.kind === "enable" && <EnableDialog account={account} onRefused={setRefused} onClose={close} />}
      {change?.kind === "disable" && (
        <DisableDialog
          key={String(change.cancel)}
          account={account}
          cancel={change.cancel}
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
      {replaceKey && <ReplaceKeyDialog account={account} onClose={() => { setReplaceKey(false); reload(); }} />}
    </>
  );
}

/** The offer to turn encryption on. It says up front that this is a preview, and the window explains the rest. */
function OrdinaryAccount({ prepared, running, refused, onEnable, onRetry, reload }: {
  prepared: boolean;
  running: boolean;
  /** Why this server or account cannot do it, once known. */
  refused: string;
  onEnable: () => void;
  onRetry: () => void;
  reload: () => void;
}) {
  const change = useChange();
  const unfinished = prepared || running;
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
          {unfinished && <p className="mt-2 text-[12.5px] text-amber-300" role="status">{t("Turning on encryption was started here and is not finished. The account is unchanged and syncs as before.")}</p>}
          <div className="mt-2 empty:hidden"><ProblemNotice problem={change.problem} error={change.error} /></div>
          <div className="mt-3 flex flex-wrap gap-2">
            <button type="button" className="nx-btn nx-btn-outline" disabled={change.busy} onClick={onEnable}>{unfinished ? t("Continue…") : t("Turn on end-to-end encryption…")}</button>
            {cancel}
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

function EncryptedAccount({ status, version, reload, changing, disabling, onChange }: {
  status: SyncStatus;
  version: number;
  reload: () => void;
  /** A window about the whole account is open. */
  changing: boolean;
  /** This device started to turn encryption off and has not finished. */
  disabling: boolean;
  onChange: (change: Change) => void;
}) {
  const state = encryptionStateText(status.encryption ?? "");
  const active = status.encryption === "active";
  const [open, setOpen] = useState<Open | null>(null);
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
  const elsewhere = status.encryptionElsewhere ?? [];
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
      {elsewhere.length > 0 && (
        <p className="nx-hint mt-2">{t("This device also keeps keys of this account for another address, which it does not use here: {addresses}", { addresses: joinNames(elsewhere.map((item) => item.url)) })}</p>
      )}
      {elsewhere.length > 0 && (
        <div className="mt-2 flex flex-wrap gap-2">
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => onChange({ kind: "decide", decision: "rejoin" })}>{t("Use these keys here…")}</button>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => onChange({ kind: "decide", decision: "forget-everywhere" })}>{t("Remove these keys…")}</button>
        </div>
      )}
      {disabling && (
        <div className="mt-3 flex flex-wrap items-center gap-2" role="status">
          <span className="w-full text-[12.5px] text-amber-300">{t("Turning off encryption was started and is not finished. The account is still encrypted, and its data can be read but not changed.")}</span>
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => onChange({ kind: "disable" })}>{t("Continue…")}</button>
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => onChange({ kind: "disable", cancel: true })}>{t("Keep encryption on")}</button>
        </div>
      )}

      {unfinished && !open && (
        <div className="mt-3 flex flex-wrap items-center gap-2" role="status">
          <span className="min-w-0 flex-1 text-[12.5px] text-amber-300">{t("The approval of a device is not finished.")}</span>
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => setOpen({ kind: "pair", approver: unfinished.approver, resume: true })}>{t("Continue…")}</button>
        </div>
      )}

      <StateActions state={status.encryption ?? ""} shown={!!status.encryptionServer} onDecide={(decision) => onChange({ kind: "decide", decision })} join={state.join} onJoin={() => setOpen(state.join === "ask" ? { kind: "ask-join" } : { kind: "pair", approver: false })} />
      {active && (
        <Devices version={version} leftover={leftover} paused={open !== null || changing} onOpen={setOpen} />
      )}
      {active && (
        <div className="mt-4 flex flex-col gap-1">
          <h3 className="text-[12.5px] font-medium text-neutral-200">{t("Data from the browser")}</h3>
          <p className="nx-hint">{t("What you created in the browser before encryption was turned on, such as hosts, conversations and recordings, is still on the server in readable form. NexTerm cannot show or delete it here yet.")}</p>
        </div>
      )}
      {active && !disabling && (
        <div className="mt-4 flex flex-col items-start gap-1">
          <h3 className="text-[12.5px] font-medium text-neutral-200">{t("Turn off encryption")}</h3>
          <p className="nx-hint">{t("The account becomes an ordinary one, and the server can read its data again.")}</p>
          <button type="button" className="nx-btn nx-btn-ghost mt-1" onClick={() => onChange({ kind: "disable" })}>{t("Turn off end-to-end encryption…")}</button>
        </div>
      )}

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
      await syncApi.wake();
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
