import { useEffect, useId, useState, type ReactNode } from "react";
import type { E2EEMember, E2EEProblem } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { formatTime } from "../../ui/format";
import { IconAlert } from "../../ui/icons";
import { t } from "../../i18n";
import { problemText, sameNames } from "./e2eeText";

export function Notice({ tone, children }: { tone: "danger" | "warning" | "info" | "success"; children: ReactNode }) {
  const role = tone === "danger" || tone === "warning" ? "alert" : "status";
  return <div role={role} className={`nx-alert ${tone === "warning" ? "" : `nx-alert-${tone}`}`}>{children}</div>;
}

export function ProblemNotice({ problem, error }: { problem?: E2EEProblem | null; error?: string | null }) {
  if (error) return <Notice tone="danger">{error}</Notice>;
  if (!problem) return null;
  return <Notice tone={problem.reason === "not_verified" ? "danger" : "warning"}>{problemText(problem)}</Notice>;
}

/** Twelve characters that two screens show during one approval. The device gets new ones when it is approved again. */
export function Fingerprint({ value }: { value: string }) {
  return (
    <div>
      <div className="nx-hint">{t("Check code of this approval")}</div>
      <span className="nx-e2ee-fingerprint text-[16px]">{value}</span>
      <p className="nx-hint mt-1">{t("Compare all 12 characters with the other device. If one of them differs, do not continue.")}</p>
    </div>
  );
}

/** Counts down from what the server left; `onExpired` is not needed, because the backend ends the approval itself. */
export function Countdown({ until }: { until: number }) {
  const [now, setNow] = useState(() => performance.now());
  useEffect(() => {
    setNow(performance.now());
    const timer = setInterval(() => setNow(performance.now()), 1000);
    return () => clearInterval(timer);
  }, [until]);
  const seconds = Math.max(0, Math.ceil((until - now) / 1000));
  if (seconds === 0) return <p className="nx-hint text-amber-300" role="status">{t("The time for this step is up.")}</p>;
  const time = `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`;
  return <p className="nx-hint" role="timer" aria-live="off">{t("Expires in {time}", { time })}</p>;
}

export function BigCode({ code }: { code: string }) {
  const groups = code.match(/.{1,4}/g) ?? [];
  return (
    <div className="nx-e2ee-code" role="img" aria-label={t("Code {code}", { code: [...code].join(" ") })}>
      {groups.map((group, i) => <span key={i}>{group}</span>)}
    </div>
  );
}

export function CodeEntry({ digits, label, submitLabel, busy, onSubmit }: {
  digits: number;
  label: string;
  submitLabel: string;
  busy: boolean;
  onSubmit: (code: string) => void;
}) {
  const id = useId();
  const [text, setText] = useState("");
  const code = text.normalize("NFKC").replace(/\D/g, "");
  const complete = code.length === digits;
  return (
    <form
      className="flex flex-col gap-2"
      onSubmit={(event) => {
        event.preventDefault();
        if (complete && !busy) onSubmit(code);
      }}
    >
      <label htmlFor={id}>{label}</label>
      <input
        id={id}
        data-autofocus=""
        data-no-dictation=""
        className="nx-input nx-e2ee-code-input"
        inputMode="numeric"
        autoComplete="off"
        value={text}
        maxLength={digits + 4}
        onChange={(event) => setText(event.target.value)}
      />
      <div>
        <button type="submit" className="nx-btn nx-btn-primary" aria-busy={busy} {...disabledReasonProps(complete && !busy, complete ? t("Working…") : t("Type all {digits} digits first", { digits }))}>
          {busy ? t("Working…") : submitLabel}
        </button>
      </div>
    </form>
  );
}

export function DeviceNameField({ value, required, onChange }: { value: string; required: boolean; onChange: (value: string) => void }) {
  const id = useId();
  return (
    <div className="flex flex-col gap-1">
      <label htmlFor={id}>{t("Name of this device")}</label>
      <input id={id} className="nx-input" value={value} maxLength={60} autoComplete="off" aria-describedby={`${id}-hint`} aria-required={required} onChange={(event) => onChange(event.target.value)} />
      <p id={`${id}-hint`} className="nx-hint">
        {required
          ? t("Your other devices show this name. Choose one you will recognize.")
          : t("Your other devices show this name. If you leave it empty, the name of this computer is used.")}
      </p>
    </div>
  );
}

/** The devices of an account. `action` renders what can be done with one of them. */
export function DeviceList({ members, isNew, action }: {
  members: readonly E2EEMember[];
  isNew?: (member: E2EEMember) => boolean;
  action?: (member: E2EEMember) => ReactNode;
}) {
  const ambiguous = sameNames(members.map((member) => member.label));
  return (
    <ul className="nx-e2ee-devices">
      {members.map((member) => (
        <li key={member.id} className="nx-e2ee-device" data-member={member.id}>
          <div className="nx-e2ee-device-main">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="font-medium text-neutral-100">{member.label}</span>
              {member.thisDevice && <span className="nx-badge nx-badge-blue">{t("This device")}</span>}
              {isNew?.(member) && <span className="nx-badge nx-badge-amber">{t("New in this list")}</span>}
            </div>
            <div className="nx-hint">
              {t("Check code")} <span className="nx-e2ee-fingerprint">{member.fingerprint}</span>
            </div>
            <div className="nx-hint">
              {member.lastSeenAt ? t("Last seen {time}", { time: formatTime(member.lastSeenAt) }) : t("Not signed in at the moment")}
            </div>
            {ambiguous.has(member.label) && (
              <div className="nx-hint flex items-start gap-1 text-amber-300">
                <IconAlert size={12} className="mt-0.5 shrink-0" />
                {t("Another device has the same name. Tell them apart by the check code.")}
              </div>
            )}
          </div>
          {action?.(member)}
        </li>
      ))}
    </ul>
  );
}
