import { useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import type { E2EEMember, E2EEProblem } from "../../ipc/generated/types";
import { useScreenProtect } from "../../app/screenProtect";
import { disabledReasonProps } from "../../app/disabledReason";
import { formatTime } from "../../ui/format";
import { IconAlert } from "../../ui/icons";
import { joinStats } from "../../ui/listText";
import { t } from "../../i18n";
import { problemText, sameNames } from "./e2eeText";
import { OpenSignIn } from "./openSignIn";

export function Notice({ tone, children }: { tone: "danger" | "warning" | "info" | "success"; children: ReactNode }) {
  const role = tone === "danger" || tone === "warning" ? "alert" : "status";
  return <div role={role} className={`nx-alert ${tone === "warning" ? "" : `nx-alert-${tone}`}`}>{children}</div>;
}

export function ProblemNotice({ problem, error }: { problem?: E2EEProblem | null; error?: string | null }) {
  const openSignIn = useContext(OpenSignIn);
  if (error) return <Notice tone="danger">{error}</Notice>;
  if (!problem) return null;
  // These two reasons say themselves that the device was, or may have been, added.
  const alsoAdded = !!problem.memberId && problem.reason !== "already_added" && problem.reason !== "unconfirmed";
  return (
    <Notice tone={problem.reason === "not_verified" ? "danger" : "warning"}>
      {problemText(problem)}
      {alsoAdded && <> {t("The new device may already be in the device list of the account. Remove it there if you do not want it.")}</>}
      {problem.reason === "sign_in_again" && openSignIn && (
        <div className="mt-2"><button type="button" className="nx-btn nx-btn-outline nx-btn-sm pointer-coarse:min-h-11" onClick={openSignIn}>{t("Sign in again…")}</button></div>
      )}
    </Notice>
  );
}

const SETTLE_MS = 1000;

/**
 * False for a moment after a step appears. The steps change by themselves, and a press that was meant for the previous
 * one must not decide the next.
 */
export function useSettled(step: string): () => boolean {
  const shown = useRef({ step: "", at: 0 });
  useLayoutEffect(() => {
    if (shown.current.step !== step) shown.current = { step, at: performance.now() };
  }, [step]);
  return useCallback(() => performance.now() - shown.current.at >= SETTLE_MS, []);
}

/** Drops a press that was meant for the step before, for buttons whose action cannot be taken back. */
export function useGuardedPress(step: string): (action: () => void) => () => void {
  const settled = useSettled(step);
  return useCallback((action) => () => {
    if (settled()) action();
  }, [settled]);
}

/**
 * Twelve characters that two screens show during one approval, for comparing only: nothing asks for them. The device gets
 * new ones when it is approved again, so they are not shown as an identity of the device.
 */
export function CheckCharacters({ value, afterCode = false }: { value: string; /** Typed codes are the check here. */ afterCode?: boolean }) {
  return (
    <div>
      <div className="nx-hint">{t("Check characters of this approval")}</div>
      <span className="nx-e2ee-check-chars nx-e2ee-check-chars-large">{value}</span>
      <p className="nx-hint mt-1">{afterCode
        ? t("The typed codes already make sure that it is the right device. You can also compare these characters on both devices; you do not type them anywhere.")
        : t("Both devices show them. Compare all 12; you do not type them anywhere. If one differs, do not continue.")}</p>
    </div>
  );
}

/** Counts down what the server left. It only informs: the backend ends the approval itself. */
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
  useScreenProtect(true);
  const groups = code.match(/.{1,4}/g) ?? [];
  return (
    <div className="nx-e2ee-code" role="img" aria-label={t("Code {code}", { code: [...code].join(" ") })}>
      {groups.map((group, i) => <span key={i}>{group}</span>)}
    </div>
  );
}

export function CodeEntry({ digits, label, submitLabel, busy, wrong, onSubmit }: {
  digits: number;
  label: string;
  submitLabel: string;
  busy: boolean;
  /** The last code did not match. */
  wrong: boolean;
  onSubmit: (code: string) => void;
}) {
  const id = useId();
  const [text, setText] = useState("");
  const code = text.normalize("NFKC").replace(/\D/g, "");
  const complete = code.length === digits;
  const [sent, setSent] = useState("");
  // Sending the same wrong code again would only use up an attempt.
  const refused = wrong && code === sent;
  const ready = complete && !busy && !refused;
  return (
    <form
      className="flex flex-col gap-2"
      onSubmit={(event) => {
        event.preventDefault();
        if (!ready) return;
        setSent(code);
        onSubmit(code);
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
        onKeyDown={(event) => {
          if (event.key === "Enter" && event.repeat) event.preventDefault();
        }}
      />
      <div>
        <button type="submit" className="nx-btn nx-btn-primary" aria-busy={busy} {...disabledReasonProps(ready, busy ? t("Working…") : refused ? t("This code was wrong. Type the code again.") : t("Type the whole code first."))}>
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

const PLATFORMS: Record<string, string> = { darwin: "macOS", macos: "macOS", windows: "Windows", linux: "Linux", android: "Android", ios: "iOS", ipados: "iPadOS" };

/** The name of an operating system; the backend sends the one Go uses. */
export function platformName(platform: string | undefined): string {
  return platform ? PLATFORMS[platform.toLowerCase()] ?? platform : "";
}

function facts(member: E2EEMember): string[] {
  const list: string[] = [];
  if (member.platform) list.push(platformName(member.platform));
  if (member.addedAt) list.push(t("Added {time}", { time: formatTime(member.addedAt) }));
  if (member.lastSeenAt) list.push(t("Last seen {time}", { time: formatTime(member.lastSeenAt) }));
  return list;
}

/** The devices of an account. `action` renders what can be done with one of them. */
export function DeviceList({ members, isNew, isLeftover, action }: {
  members: readonly E2EEMember[];
  /** Added by an attempt whose keys are gone, so nobody uses it. */
  isLeftover?: (member: E2EEMember) => boolean;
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
              {isLeftover?.(member) && <span className="nx-badge nx-badge-amber">{t("From an earlier attempt")}</span>}
            </div>
            <div className="nx-hint">
              {t("Check characters")} <span className="nx-e2ee-check-chars">{member.fingerprint}</span>
            </div>
            {/* Without a time nothing is claimed: the device may be signed out, or its sign-ins could not be read. */}
            {facts(member).length > 0 && <div className="nx-hint">{joinStats(facts(member))}</div>}
            {(member.nameTaken || ambiguous.has(member.label)) && (
              <div className="nx-hint flex items-start gap-1 text-amber-300">
                <IconAlert size={12} className="mt-0.5 shrink-0" />
                {t("Another device has the same name. Tell them apart by the check characters.")}
              </div>
            )}
          </div>
          {action?.(member)}
        </li>
      ))}
    </ul>
  );
}
