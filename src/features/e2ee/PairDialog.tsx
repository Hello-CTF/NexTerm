import { useEffect, useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import type { E2EEPairing, E2EEProblem, E2EEWaiting } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { IconEdit, IconGrid, IconKey, IconSearch } from "../../ui/icons";
import { t } from "../../i18n";
import { QrCode } from "../qr/QrCode";
import { QrScanPanel } from "../qr/QrScanPanel";
import { qrScanUnsupportedReason } from "../qr/qrScan";
import { useScreenProtect } from "../../app/screenProtect";
import { E2eeDialog } from "./E2eeDialog";
import { deviceNameRequired, suggestedDeviceName } from "./e2eeText";
import { KeyJoin } from "./KeyJoin";
import { BigCode, CheckCharacters, CodeEntry, Countdown, DeviceNameField, Notice, ProblemNotice, useSettled } from "./parts";
import { pairingOver, usePairing, type PairingFlow } from "./usePairing";
import { WaitingRequests } from "./WaitingRequests";

type Way = "choose" | "code" | "qr" | "scan" | "key";

function Choice({ icon: Icon, title, hint, disabledReason = null, onClick }: {
  icon: typeof IconKey;
  title: string;
  hint: string;
  disabledReason?: string | null;
  onClick: () => void;
}) {
  return (
    <button type="button" className="nx-e2ee-choice" onClick={onClick} {...disabledReasonProps(disabledReason === null, disabledReason ?? "")}>
      <Icon size={16} className="mt-1 shrink-0" />
      <span className="min-w-0">
        <span className="nx-e2ee-choice-title">{title}</span>
        {/* The reason is written out: a title alone tells a touch user nothing. */}
        <span className="nx-hint block">{disabledReason ?? hint}</span>
      </span>
    </button>
  );
}

function WaitingStep({ flow, pairing, way }: { flow: PairingFlow; pairing: E2EEPairing; way: Way }) {
  useScreenProtect(flow.qrText !== "");
  if (flow.qrText) {
    return (
      <div className="nx-e2ee-qr">
        <QrCode payload={flow.qrText} label={t("QR code for approving a device")} />
        <div className="flex flex-col gap-3">
          <ol className="nx-e2ee-steps">
            <li>{pairing.approver ? t("On the new device, open NexTerm and sign in to this account.") : t("Take a phone or tablet that already syncs this account and open NexTerm.")}</li>
            <li>{t("Go to \"Settings > Account and sync\" and find \"Encrypted account\".")}</li>
            <li>{pairing.approver ? t("Choose \"Get this device approved\", then \"Scan a QR code\".") : t("Choose \"Approve a new device\", then \"Scan a QR code\".")}</li>
          </ol>
          <p className="nx-hint">{t("Show this QR code only to your own device. It works once.")}</p>
          <Countdown until={flow.until} />
        </div>
      </div>
    );
  }
  if (!pairing.approver && way === "code") {
    return (
      <>
        <ol className="nx-e2ee-steps">
          <li>{t("Open NexTerm on a device that already syncs this account.")}</li>
          <li>{t("Go to \"Settings > Account and sync\" and find \"Encrypted account\".")}</li>
          <li>{pairing.label
            ? t("Under \"Waiting for approval\", choose \"{name}\". If the list shows no such name, choose the last entry: the newest one is at the bottom.", { name: pairing.label })
            : t("Under \"Waiting for approval\", choose the last entry: the newest one is at the bottom.")}</li>
        </ol>
        <p className="nx-hint" role="status">{t("Waiting for the other device. A code appears here next.")}</p>
        <Countdown until={flow.until} />
      </>
    );
  }
  return (
    <>
      <p role="status">{t("Waiting for the other device…")}</p>
      {way === "choose" && <p className="nx-hint">{t("This approval was started before. If it does not go on, cancel it and start again.")}</p>}
      <Countdown until={flow.until} />
    </>
  );
}

/** One step of an open approval, as the backend describes it. */
function FlowStep({ flow, pairing, way, compared, onCompared }: {
  flow: PairingFlow;
  pairing: E2EEPairing;
  way: Way;
  /** The user has compared the check characters. */
  compared: boolean;
  onCompared: (compared: boolean) => void;
}) {
  const enter = (code: string) => void flow.run(() => e2eeApi.pairEnterCode(pairing.id, code));
  // Typed codes belong to the short code only; the QR code has none, and where Approve is the comparison is the check.
  const byCode = way === "code" || pairing.state === "enter_code" || !!pairing.code;
  const characters = pairing.fingerprint ? <CheckCharacters value={pairing.fingerprint} afterCode={byCode && pairing.state !== "confirm_device"} /> : null;
  const own = pairing.approver ? null : characters;
  switch (pairing.state) {
    case "waiting":
      return (
        <>
          <WaitingStep flow={flow} pairing={pairing} way={way} />
          {own}
        </>
      );
    case "show_code":
      return (
        <>
          <p>{t("Type this code on the device that already syncs:")}</p>
          <BigCode code={pairing.code ?? ""} />
          <p className="nx-hint">{t("Never read this code to someone else or type it on a website.")}</p>
          <Countdown until={flow.until} />
          {own}
        </>
      );
    case "enter_code":
      return (
        <>
          <CodeEntry
            key={pairing.id}
            digits={pairing.approver ? 8 : 4}
            label={pairing.approver ? t("Type the 8-digit code that the new device shows") : t("Type the 4-digit code that the other device shows now")}
            submitLabel={pairing.approver ? t("Approve with this code") : t("Finish")}
            busy={flow.busy}
            wrong={flow.problem?.reason === "wrong_code"}
            onSubmit={enter}
          />
          {pairing.approver && <p className="nx-hint">{t("The right code approves the device at once. Type it only if the new device is in front of you.")}</p>}
          {!!pairing.attemptsLeft && pairing.attemptsLeft < 3 && <p className="nx-hint text-amber-300">{t("Attempts left: {n}", { n: pairing.attemptsLeft })}</p>}
          <Countdown until={flow.until} />
          {own}
        </>
      );
    case "confirm_device":
      return (
        <>
          <p>{t("This device wants to read and change all data of your account:")}</p>
          <div className="nx-e2ee-name">{pairing.label}</div>
          {pairing.nameTaken && <Notice tone="warning">{t("One of your devices already has this name. Continue only if you are setting up a device with that name right now.")}</Notice>}
          {characters}
          <label className="flex items-start gap-2">
            <input type="checkbox" className="mt-1 h-4 w-4 shrink-0" checked={compared} disabled={flow.busy} onChange={(event) => onCompared(event.target.checked)} />
            <span>{t("The check characters are the same on both devices.")}</span>
          </label>
          <Countdown until={flow.until} />
        </>
      );
    case "finishing":
      return <p role="status">{pairing.approver ? t("Approving the device…") : t("Setting up this device…")}</p>;
    case "done":
      return pairing.approver ? (
        <>
          <p>{t("\"{name}\" was added to your account.", { name: pairing.label ?? "" })}</p>
          {pairing.code && (
            <>
              <p>{t("Now type this code on the new device to finish:")}</p>
              <BigCode code={pairing.code} />
            </>
          )}
          {characters}
          <p className="nx-hint">{t("If this was not your device, remove it in the device list.")}</p>
        </>
      ) : (
        <Notice tone="success">{t("This device is approved. It syncs from now on.")}</Notice>
      );
    default:
      return <ProblemNotice problem={pairing.problem ?? { reason: "no_request", message: "" }} />;
  }
}

/**
 * Approving a device, on either side. The approved device picks a request, shows a QR code or scans one; the new device
 * can also type the account key. Nothing is approved without a press on Approve or the code the user types.
 */
export function PairDialog({ approver, requestId, resume = false, onClose, onRemove, onLeftover }: {
  approver: boolean;
  /** The waiting request the user pressed. */
  requestId?: string;
  /** Shows the approval that is already open. */
  resume?: boolean;
  onClose: () => void;
  /** Leads to the removal of a device that turned out to be added. */
  onRemove: (memberId: string) => void;
  onLeftover: (memberIds: readonly string[]) => void;
}) {
  const flow = usePairing();
  const { pairing, run } = flow;
  const [way, setWay] = useState<Way>("choose");
  const [name, setName] = useState(suggestedDeviceName);
  // What a cancelled approval left behind.
  const [left, setLeft] = useState<E2EEProblem | null>(null);
  const [cancelFailed, setCancelFailed] = useState(false);
  // The approval whose check characters the user has confirmed. Another one starts unconfirmed.
  const [comparedId, setComparedId] = useState<string | null>(null);
  const started = useRef(false);

  const nameMissing = !approver && deviceNameRequired() && name.trim() === "";
  const nameReason = nameMissing ? t("Give this device a name first.") : null;
  const label = approver ? undefined : name.trim() || undefined;

  useEffect(() => {
    if (started.current) return;
    started.current = true;
    // Both follow a press of the user in the card: picking a request, or continuing an open approval.
    if (requestId) {
      setWay("code");
      void run(() => e2eeApi.pairCode({ requestId }));
    } else if (resume) {
      void run(() => e2eeApi.pairPoll());
    }
  }, [requestId, resume, run]);

  const start = (next: Way, action: Parameters<PairingFlow["run"]>[0]) => {
    setWay(next);
    void run(action);
  };
  const back = () => setWay("choose");

  const cancel = async () => {
    if (!pairing) return onClose();
    setCancelFailed(false);
    const wasOver = pairingOver(pairing);
    const result = await run(() => e2eeApi.pairCancel(pairing.id));
    if (wasOver) return onClose(); // The backend only forgets the ended flow.
    if (result?.problem?.reason === "no_request") return onClose(); // It had ended before.
    if (!result || result.problem?.reason === "syncing") return setCancelFailed(true);
    if (!result.problem && !result.pairing) return onClose();
    if (!result.pairing) return setLeft(result.problem ?? null);
    setCancelFailed(true); // It stays open, because it is not known whether the device was added.
  };

  const shownProblem = left ?? (pairing && pairingOver(pairing) ? pairing.problem : null);
  // Any failure can name a device that was, or may have been, added; also one that opened no approval.
  const removable = approver ? (shownProblem ?? flow.problem)?.memberId ?? null : null;
  const over = left !== null || pairingOver(pairing);
  const step = left ? "left" : pairing ? `${pairing.id}:${pairing.state}` : way;
  // Escape or the back gesture must not lose the code that the new device still asks for. The card leads back to it; only
  // Done forgets it.
  const codeStillNeeded = pairing?.state === "done" && !!pairing.code;
  const settled = useSettled(step);
  const compared = pairing !== null && comparedId === pairing.id;
  const restart = async () => {
    setLeft(null);
    if (pairing) await run(() => e2eeApi.pairCancel(pairing.id));
    back();
  };

  const remove = async (memberId: string) => {
    if (pairing) await run(() => e2eeApi.pairCancel(pairing.id)); // The backend forgets the ended flow.
    onRemove(memberId);
  };

  const close = (
    <button type="button" className="nx-btn nx-btn-ghost" onClick={() => void cancel()} disabled={flow.busy}>
      {pairing?.state === "confirm_device" ? t("Refuse") : t("Cancel")}
    </button>
  );
  const removeButton = removable && (
    <button type="button" className="nx-btn nx-btn-danger" disabled={flow.busy} onClick={() => void remove(removable)}>{t("Remove this device…")}</button>
  );
  // The button that leaves the window without deciding anything is the last one in every step. The steps change by
  // themselves, so Approve must never appear where Cancel was.
  const footer = over ? (
    <>
      {shownProblem && !removable && <button type="button" className="nx-btn nx-btn-outline" disabled={flow.busy} onClick={() => void restart()}>{t("Start again")}</button>}
      {removeButton}
      <button
        type="button"
        className={`nx-btn ${removable ? "nx-btn-ghost" : "nx-btn-primary"}`}
        disabled={flow.busy}
        onClick={() => {
          if (codeStillNeeded && !settled()) return;
          if (left) onClose();
          else void cancel();
        }}
      >
        {removable ? (shownProblem?.reason === "already_added" ? t("Keep it") : t("Close")) : codeStillNeeded ? t("I have typed the code") : t("Done")}
      </button>
    </>
  ) : (
    <>
      {removeButton}
      {pairing?.state === "confirm_device" && (
        <button
          type="button"
          className="nx-btn nx-btn-primary"
          onClick={() => {
            if (settled()) void run(() => e2eeApi.pairConfirm(pairing.id));
          }}
          {...disabledReasonProps(compared && !flow.busy, flow.busy ? t("Working…") : t("Compare the check characters first."))}
        >
          {flow.busy ? t("Working…") : t("Approve")}
        </button>
      )}
      {!pairing && way === "scan" && !flow.busy && <button type="button" className="nx-btn nx-btn-outline" onClick={back}>{t("Back")}</button>}
      {cancelFailed && <button type="button" className="nx-btn nx-btn-outline" onClick={onClose}>{t("Close anyway")}</button>}
      {close}
    </>
  );

  if (!approver && way === "key" && !pairing) {
    return <KeyJoin label={label} onBack={back} onLeftover={onLeftover} onClose={onClose} />;
  }

  const scanReason = qrScanUnsupportedReason();
  return (
    <E2eeDialog
      title={approver ? t("Approve a new device") : t("Get this device approved")}
      step={step}
      settled={over || cancelFailed || pairing?.state === "finishing"}
      wide={flow.qrText !== ""}
      onClose={flow.busy ? null : () => void (left || codeStillNeeded ? onClose() : cancel())}
      footer={footer}
    >
      {!left && <ProblemNotice problem={pairingOver(pairing) ? null : flow.problem} error={flow.error} />}
      {left ? (
        <ProblemNotice problem={left} />
      ) : pairing ? (
        <FlowStep flow={flow} pairing={pairing} way={way} compared={compared} onCompared={(on) => setComparedId(on ? pairing.id : null)} />
      ) : way === "scan" ? (
        <>
          <p>{approver ? t("Let the new device show its QR code, then scan it.") : t("Let a device that already syncs show a QR code, then scan it.")}</p>
          <QrScanPanel onScanned={(text) => void run(() => e2eeApi.pairScan(text, label))} onContinueWithoutCamera={back} />
        </>
      ) : flow.busy ? (
        <p role="status">{t("Working…")}</p>
      ) : approver ? (
        <>
          <p>{t("Sign in on the new device first and choose \"Get this device approved\" there. Then use one of these ways:")}</p>
          <WaitingRequests onPick={(request: E2EEWaiting) => start("code", () => e2eeApi.pairCode({ requestId: request.id }))} />
          <Choice icon={IconGrid} title={t("Show a QR code")} hint={t("The new device is a phone or tablet and scans it.")} onClick={() => start("qr", () => e2eeApi.pairShow())} />
          <Choice icon={IconSearch} title={t("Scan a QR code")} hint={t("The new device shows a QR code.")} disabledReason={scanReason} onClick={() => setWay("scan")} />
        </>
      ) : (
        <>
          <DeviceNameField value={name} required={deviceNameRequired()} onChange={setName} />
          <Choice icon={IconEdit} title={t("Use a short code")} hint={t("Works with every device. You type a code on both.")} disabledReason={nameReason} onClick={() => start("code", () => e2eeApi.pairCode({ label }))} />
          <Choice icon={IconGrid} title={t("Show a QR code")} hint={t("A phone or tablet that already syncs scans it.")} disabledReason={nameReason} onClick={() => start("qr", () => e2eeApi.pairShow(label))} />
          <Choice icon={IconSearch} title={t("Scan a QR code")} hint={t("A device that already syncs shows a QR code.")} disabledReason={nameReason ?? scanReason} onClick={() => setWay("scan")} />
          <Choice icon={IconKey} title={t("Type the account key")} hint={t("Use this if no other device is at hand.")} disabledReason={nameReason} onClick={() => setWay("key")} />
        </>
      )}
    </E2eeDialog>
  );
}
