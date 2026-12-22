import { useId, useState, type FormEvent } from "react";
import { describeError } from "./errorText";
import { IconCheck, IconXCircle } from "./icons";
import { SecretInput } from "./SecretInput";
import { t } from "../i18n";
import { labeled } from "./listText";

export const MIN_PASSWORD_LENGTH = 8;

export interface PasswordChangeFormProps {
  // requireCurrent shows the current-password field; setting a first password skips it.
  requireCurrent: boolean;
  submitLabel: string;
  // allowEmpty lets both new fields stay empty to remove the password; emptyLabel names that action on the submit
  // button and emptyHint says what leaving the fields empty does.
  allowEmpty?: boolean;
  emptyLabel?: string;
  emptyHint?: string;
  onSubmit: (current: string, next: string) => Promise<void>;
  onCancel: () => void;
}

function Check({ ok, failed, children }: { ok: boolean; failed?: boolean; children: string }) {
  const tone = ok ? "text-green-400" : failed ? "text-red-400" : "text-neutral-500";
  return (
    <li className={`flex items-center gap-1 ${tone}`} aria-label={labeled(children, ok ? t("Met") : t("Not met"))}>
      {failed ? <IconXCircle size={11} /> : <IconCheck size={11} className={ok ? "" : "opacity-40"} />}
      {children}
    </li>
  );
}

// PasswordChangeForm collects the current and new password with live checks:
// the length rule and the confirmation match turn green as soon as they hold,
// and a mismatch turns red, so the submit button only enables on a valid pair.
export function PasswordChangeForm({ requireCurrent, submitLabel, allowEmpty = false, emptyLabel, emptyHint, onSubmit, onCancel }: PasswordChangeFormProps) {
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [confirm, setConfirm] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const checksId = useId();

  const removing = allowEmpty && next === "" && confirm === "";
  const longEnough = next.length >= MIN_PASSWORD_LENGTH;
  const matches = next !== "" && next === confirm;
  const mismatch = confirm !== "" && next !== confirm;
  const valid = (!requireCurrent || current !== "") && (removing || (longEnough && matches));

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (!valid || busy) return;
    setBusy(true);
    setError(null);
    try {
      await onSubmit(current, removing ? "" : next);
    } catch (cause) {
      setError(describeError(cause));
    } finally {
      setBusy(false);
    }
  };

  return (
    <form onSubmit={(event) => void submit(event)} className="flex max-w-[320px] flex-col gap-2">
      {requireCurrent && (
        <SecretInput
          kind="password"
          placeholder={t("Current password")}
          aria-label={t("Current password")}
          value={current}
          autoComplete="current-password"
          autoFocus
          onChange={setCurrent}
        />
      )}
      <SecretInput
        kind="password"
        placeholder={t("New password (at least {MIN_PASSWORD_LENGTH} characters)", { MIN_PASSWORD_LENGTH })}
        aria-label={t("New password")}
        aria-describedby={checksId}
        value={next}
        autoComplete="new-password"
        autoFocus={!requireCurrent}
        onChange={setNext}
      />
      <SecretInput
        kind="password"
        className={mismatch ? "border-red-500/60" : matches ? "border-green-500/50" : ""}
        placeholder={t("Enter the new password again")}
        aria-label={t("Confirm new password")}
        aria-invalid={mismatch}
        value={confirm}
        autoComplete="new-password"
        onChange={setConfirm}
      />
      {removing ? (
        <div id={checksId} className="text-[11px] text-amber-300">
          {emptyHint ?? t("If both new password fields are left empty, this will remove the password.")}</div>
      ) : (
        <ul id={checksId} className="flex flex-wrap gap-x-3 gap-y-0.5 text-[11px]">
          <Check ok={longEnough}>{t("At least {MIN_PASSWORD_LENGTH} characters", { MIN_PASSWORD_LENGTH })}</Check>
          <Check ok={matches} failed={mismatch}>{mismatch ? t("The two entries do not match") : t("The two entries match")}</Check>
        </ul>
      )}
      {error && (
        <div className="nx-alert nx-alert-danger flex items-start gap-2" role="alert">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span>{error}</span>
        </div>
      )}
      <div className="flex gap-1.5">
        <button type="submit" className={`nx-btn nx-btn-sm ${removing ? "nx-btn-danger" : "nx-btn-primary"}`} disabled={!valid || busy}>
          {busy ? t("Working…") : removing ? (emptyLabel ?? t("Remove password")) : submitLabel}
        </button>
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy} onClick={onCancel}>
          {t("Cancel")}
        </button>
      </div>
    </form>
  );
}
