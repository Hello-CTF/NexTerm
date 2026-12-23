import { useCallback, useEffect, useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import { syncApi } from "../../ipc/commands";
import { useUi } from "../../app/store";
import type { E2EEDevicesResult, E2EEProblem, E2EEWaiting } from "../../ipc/generated/types";
import type { SyncStatus } from "../../ipc/types";
import { describeError } from "../../ui/errorText";
import { IconRefresh, IconShieldCheck } from "../../ui/icons";
import { joinNames } from "../../ui/listText";
import { t } from "../../i18n";
import { reportSettingVisible } from "../settings/settingsIndex";
import { encryptionStateText } from "./e2eeText";
import { CheckKeyDialog, RemoveDeviceDialog, ReplaceKeyDialog } from "./KeyDialogs";
import { PairDialog } from "./PairDialog";
import { DeviceList, Notice, ProblemNotice, type DeviceEntry } from "./parts";
import { pairingOver } from "./usePairing";
import { useSyncEncryption } from "./useSyncEncryption";
import { WaitingRequests } from "./WaitingRequests";

type Open =
  | { kind: "pair"; approver: boolean; requestId?: string; resume?: boolean }
  | { kind: "remove"; memberId: string; members: readonly DeviceEntry[] }
  | { kind: "replace-key" }
  | { kind: "check-key" };

function showPasswordCard(): void {
  const card = document.querySelector<HTMLElement>('[data-setting="account-password"]');
  card?.scrollIntoView({ block: "center" });
  card?.querySelector<HTMLElement>("button, input")?.focus({ preventScroll: true });
}

/**
 * The devices and the account key of an end-to-end encrypted account. It shows nothing for an ordinary account.
 *
 * Step 8 (turning encryption on and off) adds its entry for ordinary accounts where this returns null.
 */
export function EncryptionCard() {
  const { status, version, reload } = useSyncEncryption();
  const visible = status !== null;
  useEffect(() => reportSettingVisible("account-encryption", visible), [visible]);
  useEffect(() => () => reportSettingVisible("account-encryption", false), []);
  if (!status) return null;
  // Another account starts from nothing: no list and no window of the previous one stays.
  return <EncryptedAccount key={`${status.username ?? ""}\u0000${status.userId ?? ""}`} status={status} version={version} reload={reload} />;
}

function EncryptedAccount({ status, version, reload }: { status: SyncStatus; version: number; reload: () => void }) {
  const state = encryptionStateText(status.encryption ?? "");
  const active = status.encryption === "active";
  const [open, setOpen] = useState<Open | null>(null);
  const [unfinished, setUnfinished] = useState<{ approver: boolean } | null>(null);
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
          <Notice tone="warning">{t("The server also lost the removal of a device or of an old account key. A device you removed may have written to it since then.")}</Notice>
        </div>
      )}
      {elsewhere.length > 0 && (
        <p className="nx-hint mt-2">{t("This device also keeps keys of this account for another address, which it does not use here: {addresses}", { addresses: joinNames(elsewhere.map((item) => item.url)) })}</p>
      )}

      {unfinished && !open && (
        <div className="mt-3 flex flex-wrap items-center gap-2" role="status">
          <span className="min-w-0 flex-1 text-[12.5px] text-amber-300">{t("The approval of a device is not finished.")}</span>
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => setOpen({ kind: "pair", approver: unfinished.approver, resume: true })}>{t("Continue…")}</button>
        </div>
      )}

      <StateActions state={status.encryption ?? ""} join={state.join ?? false} onJoin={() => setOpen({ kind: "pair", approver: false })} />
      {active && (
        <Devices version={version} paused={open !== null} onOpen={setOpen} />
      )}

      {open?.kind === "pair" && (
        <PairDialog
          approver={open.approver}
          requestId={open.requestId}
          resume={open.resume}
          onClose={close}
          onRemove={(memberId) => setOpen({ kind: "remove", memberId, members: [] })}
        />
      )}
      {open?.kind === "remove" && (
        <RemoveDeviceDialog
          account={account}
          memberId={open.memberId}
          members={open.members}
          onClose={close}
          onChangePassword={() => {
            close();
            requestAnimationFrame(showPasswordCard);
          }}
        />
      )}
      {open?.kind === "replace-key" && <ReplaceKeyDialog account={account} onClose={close} />}
      {open?.kind === "check-key" && <CheckKeyDialog onClose={close} />}
    </section>
  );
}

/** The way out of a state in which this device does not sync. */
function StateActions({ state, join, onJoin }: { state: string; join: boolean; onJoin: () => void }) {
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

  // STEP 8 (feat/e2ee-switch): the confirmations of these states get their buttons here, before "Check again":
  //   restored -> accept the restored server; disabled -> confirm that encryption was turned off;
  //   unconfirmed_ordinary -> confirm the ordinary account; switching -> continue or cancel turning encryption on;
  //   other_account, unreadable_keys and downgraded -> remove the keys here; keys kept for another address -> use or remove them.
  return (
    <div className="mt-3 flex flex-wrap gap-2">
      {join ? (
        <button type="button" className="nx-btn nx-btn-primary" onClick={onJoin}>{t("Approve this device")}</button>
      ) : (
        <button type="button" className="nx-btn nx-btn-outline" disabled={busy} onClick={() => void again()}>
          <IconRefresh size={12} />
          {t("Check again")}
        </button>
      )}
    </div>
  );
}

function Devices({ version, paused, onOpen }: { version: number; paused: boolean; onOpen: (open: Open) => void }) {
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

  return (
    <div className="mt-3 flex flex-col gap-4">
      <div className="flex flex-col gap-1">
        <h3 className="text-[12.5px] font-medium text-neutral-200">{t("Your devices")}</h3>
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
            <p className="nx-hint">{t("The fingerprint belongs to one approval: a device gets a new one when it is approved again. To remove this device, sign out here and remove it on another device.")}</p>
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
          <button type="button" className="nx-btn nx-btn-outline" onClick={() => onOpen({ kind: "replace-key" })}>{t("Replace the account key…")}</button>
          <button type="button" className="nx-btn nx-btn-outline" onClick={() => onOpen({ kind: "check-key" })}>{t("Check an account key…")}</button>
        </div>
      </div>
    </div>
  );
}
