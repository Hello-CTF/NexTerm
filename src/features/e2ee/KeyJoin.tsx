import { useEffect, useId, useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import type { E2EEKeyJoinResult, E2EEProblem } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { describeError } from "../../ui/errorText";
import { SecretInput } from "../../ui/SecretInput";
import { t } from "../../i18n";
import { useScreenProtect } from "../../app/screenProtect";
import { E2eeDialog } from "./E2eeDialog";
import { DeviceList, Notice, ProblemNotice } from "./parts";

// After these the backend has kept the typed key, so the same step can be repeated.
const REPEATABLE = new Set(["offline", "unconfirmed", "conflict", "vault_locked", "syncing", "members_changed", "too_many_devices"]);

/** Adds this device with the typed account key, after the user has recognized every device of the account. */
export function KeyJoin({ label, onBack, onLeftover, onClose }: {
  label?: string;
  onBack: () => void;
  /** Names devices that earlier attempts may have added; only an approved device can remove them. */
  onLeftover: (memberIds: readonly string[]) => void;
  onClose: () => void;
}) {
  const keyId = useId();
  const [typed, setTyped] = useState("");
  const [open, setOpen] = useState<E2EEKeyJoinResult | null>(null);
  const [known, setKnown] = useState(false);
  const [changed, setChanged] = useState<ReadonlySet<string>>(new Set());
  const [joined, setJoined] = useState(false);
  const [leftover, setLeftover] = useState<readonly string[]>([]);
  const [problem, setProblem] = useState<E2EEProblem | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [left, setLeft] = useState<E2EEProblem | null>(null);
  // The field can show what is typed.
  useScreenProtect(typed !== "");
  const live = useRef(true);
  const waiting = useRef(false);

  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
      if (waiting.current) void e2eeApi.keyJoinCancel().catch(() => undefined);
    };
  }, []);

  const step = async <T,>(action: () => Promise<T>, done: (result: T) => void) => {
    if (busy) return;
    setBusy(true);
    setError(null);
    setProblem(null);
    try {
      const result = await action();
      if (live.current) done(result);
      else if (waiting.current || (result as { id?: string }).id) void e2eeApi.keyJoinCancel().catch(() => undefined);
    } catch (cause) {
      if (live.current) setError(describeError(cause));
    } finally {
      if (live.current) setBusy(false);
    }
  };

  const check = () =>
    step(() => e2eeApi.keyJoinCheck(typed), (result) => {
      setProblem(result.problem ?? null);
      if (result.problem || !result.id) return;
      // From here on the backend holds the key; this page has no more use for it.
      setTyped("");
      setKnown(false);
      setChanged(new Set());
      setOpen(result);
      waiting.current = true;
    });

  const confirm = () => {
    if (!open?.id || !known) return;
    const { id, members } = open;
    void step(() => e2eeApi.keyJoinConfirm(id, label), (result) => {
      if (result.joined) {
        waiting.current = false;
        setJoined(true);
        // The backend names them for the last time here.
        setLeftover(result.unconfirmedIds ?? []);
        if (result.unconfirmedIds?.length) onLeftover(result.unconfirmedIds);
        return;
      }
      setProblem(result.problem ?? null);
      if (result.problem?.reason === "members_changed") {
        const before = new Set(members.map((member) => member.id));
        setChanged(new Set(result.members.filter((member) => !before.has(member.id)).map((member) => member.id)));
        setOpen(result);
        setKnown(false);
      } else if (result.problem && !REPEATABLE.has(result.problem.reason)) {
        waiting.current = false;
        setOpen(null);
      }
    });
  };

  const cancel = () => {
    if (!waiting.current) return onClose();
    void step(() => e2eeApi.keyJoinCancel(), (result) => {
      // Another step was still running: nothing was cancelled.
      if (result.problem?.reason === "syncing") return setProblem(result.problem);
      waiting.current = false;
      if (result.problem) setLeft(result.problem);
      else onClose();
    });
  };

  const earlier = open?.unconfirmedIds ?? [];
  const over = joined || left !== null;
  return (
    <E2eeDialog
      title={t("Type the account key")}
      step={over ? "over" : open ? `list:${open.id}` : "key"}
      settled={over || (open !== null && error !== null)}
      onClose={busy ? null : over ? onClose : cancel}
      footer={over ? (
        <button type="button" className="nx-btn nx-btn-primary" onClick={onClose}>{t("Done")}</button>
      ) : (
        <>
          {open ? (
            <button type="button" className="nx-btn nx-btn-primary" onClick={confirm} {...disabledReasonProps(known && !busy, busy ? t("Working…") : t("Confirm first that you know all these devices."))}>
              {busy ? t("Working…") : t("Add this device")}
            </button>
          ) : (
            <>
              <button type="submit" form={`${keyId}-form`} className="nx-btn nx-btn-primary" {...disabledReasonProps(typed.trim() !== "" && !busy, busy ? t("Working…") : t("Type the account key first."))}>
                {busy ? t("Working…") : t("Continue")}
              </button>
              <button type="button" className="nx-btn nx-btn-outline" disabled={busy} onClick={onBack}>{t("Back")}</button>
            </>
          )}
          <button type="button" className="nx-btn nx-btn-ghost" disabled={busy} onClick={cancel}>{t("Cancel")}</button>
        </>
      )}
    >
      <ProblemNotice problem={problem} error={error} />
      {joined ? (
        <>
          <Notice tone="success">{t("This device is approved. It syncs from now on.")}</Notice>
          {leftover.length > 0 && <Notice tone="warning">{t("An earlier attempt may have left a device behind in the account. Close this window; the settings show how to shut it out.")}</Notice>}
        </>
      ) : left ? (
        <ProblemNotice problem={left} />
      ) : open ? (
        <>
          <p>{t("These devices can read your account. Check that you know every one of them before this device joins.")}</p>
          <DeviceList members={open.members} isNew={(member) => changed.has(member.id)} isLeftover={(member) => earlier.includes(member.id)} />
          {earlier.length > 0 && (
            <Notice tone="warning">{earlier.every((id) => open.members.some((member) => member.id === id))
              ? t("An earlier attempt on this device was not answered, but the device was added. It is marked in the list, and its keys no longer exist. Remove it after this device has joined.")
              : t("An earlier attempt on this device was not answered. It may have added a device that the server does not list here. After this device has joined, replace the account key.")}</Notice>
          )}
          <label className="flex items-start gap-2">
            <input type="checkbox" className="mt-1 h-4 w-4 shrink-0" checked={known} disabled={busy} onChange={(event) => setKnown(event.target.checked)} />
            <span>{t("I know all of these devices, and none that I added recently is missing.")}</span>
          </label>
          <p className="nx-hint">{t("If something is wrong here, cancel. Someone else may have access, or the server shows an old state.")}</p>
        </>
      ) : (
        <form
          id={`${keyId}-form`}
          className="flex flex-col gap-2"
          onSubmit={(event) => {
            event.preventDefault();
            if (typed.trim() && !busy) void check();
          }}
        >
          <label htmlFor={keyId}>{t("Account key")}</label>
          <SecretInput id={keyId} data-autofocus="" value={typed} disabled={busy} spellCheck={false} autoCapitalize="characters" onChange={setTyped} />
          <p className="nx-hint">{t("The key has 14 groups of 4 characters. Hyphens, spaces and capital letters do not matter. Type it only in the NexTerm app, never on a website.")}</p>
        </form>
      )}
    </E2eeDialog>
  );
}
