import { useId, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import { logTailApi } from "../../ipc/logTailApi";
import type { E2EEProblem, E2EESwitchProgress, E2EESwitchResult, E2EEUnreadable } from "../../ipc/generated/types";
import { usePolling } from "../../app/usePolling";
import { announceMobileSave, pickSavePath } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { formatBytes } from "../../ui/format";
import { joinNames, joinStats, labeled } from "../../ui/listText";
import { SecretInput } from "../../ui/SecretInput";
import { t } from "../../i18n";
import { COMPARE_KIND_LABELS } from "../settings/syncCompareRows";
import { Notice, ProblemNotice } from "./parts";
import type { Outcome } from "./switchOutcome";

const RETIRED_LABELS: Record<string, string> = { runbook_template: t("Runbook template of an old version") };

export const kindLabel = (kind: string) => (kind ? COMPARE_KIND_LABELS[kind] ?? RETIRED_LABELS[kind] ?? kind : t("Unreadable item"));

const OUTCOMES: Record<Outcome, string> = {
  on: t("End-to-end encryption is on for this account."),
  off: t("End-to-end encryption is off for this account."),
  unknown: t("It is not known whether end-to-end encryption is on for this account."),
};

/** Says after a failure where the account stands, so that nobody has to guess it from the error. */
export function OutcomeLine({ outcome }: { outcome: Outcome }) {
  return <p className="font-medium text-neutral-200" data-outcome={outcome}>{OUTCOMES[outcome]}</p>;
}

/** What a finished run carried over. A run that was settled later does not know it. */
export function CopiedCounts({ result }: { result: Pick<E2EESwitchResult, "copied" | "leftOut" | "retired"> }) {
  if (!(result.copied + result.leftOut > 0)) return null;
  return (
    <p className="nx-hint">
      {joinStats([
        t("Items carried over: {n}", { n: result.copied }),
        ...(result.leftOut > 0 ? [t("Items left out: {n}", { n: result.leftOut })] : []),
        ...(result.retired > 0 ? [t("Of these, old runbook templates: {n}", { n: result.retired })] : []),
      ])}
    </p>
  );
}

/** Which items of an account a change concerns, by kind. */
export function KindCounts({ kinds }: { kinds: Record<string, number> }) {
  const entries = Object.entries(kinds).filter(([, count]) => count > 0);
  const total = entries.reduce((sum, [, count]) => sum + count, 0);
  return (
    <div>
      <p>{t("Items on the server: {n}", { n: total })}</p>
      {total > 0 && <p className="nx-hint">{joinNames(entries.map(([kind, count]) => labeled(kindLabel(kind), String(count))))}</p>}
    </div>
  );
}

/** What names one decision: an item that changed since is another one. */
export const unreadableKey = (item: E2EEUnreadable) => `${item.id}\u0000${item.blobHash}`;

/**
 * The objects that would be lost. Each needs its own tick, or the one that covers the whole list on screen, because
 * nobody can bring them back afterwards.
 */
export function UnreadableChoices({ items, given, onChange }: {
  items: readonly E2EEUnreadable[];
  given: ReadonlySet<string>;
  onChange: (given: ReadonlySet<string>) => void;
}) {
  const [note, setNote] = useState<{ ok: boolean; text: string } | E2EEProblem | null>(null);
  const [busy, setBusy] = useState(false);
  const retired = items.some((item) => item.kind);
  const all = items.every((item) => given.has(unreadableKey(item)));

  const saveRetired = async () => {
    setBusy(true);
    setNote(null);
    try {
      const result = await e2eeApi.enableRetired();
      if (result.problem) return setNote(result.problem);
      const name = "nexterm-old-templates.json";
      const path = await pickSavePath(name);
      if (!path) return;
      await logTailApi.save(path, `${JSON.stringify(result.objects, null, 2)}\n`);
      await announceMobileSave(path, name, { share: false });
      setNote({ ok: true, text: t("Saved. The file is not encrypted.") });
    } catch (cause) {
      setNote({ ok: false, text: describeError(cause) });
    } finally {
      setBusy(false);
    }
  };

  return (
    <fieldset className="flex flex-col gap-2">
      <legend className="mb-1 font-medium text-neutral-200">{t("Items that would be lost")}</legend>
      <p className="nx-hint">{t("This device cannot carry these items over. An item it cannot read may belong to a newer version: update NexTerm and check again before you give it up.")}</p>
      {retired && (
        <div className="flex flex-col items-start gap-2">
          <p className="nx-hint">{t("Runbook templates belong to a feature that no longer exists. You can save their content to a file first.")}</p>
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={busy} onClick={() => void saveRetired()}>{busy ? t("Working…") : t("Save the old templates…")}</button>
          {note && ("reason" in note ? <ProblemNotice problem={note} /> : <Notice tone={note.ok ? "info" : "warning"}>{note.text}</Notice>)}
        </div>
      )}
      {items.length > 1 && (
        <label className="flex items-start gap-2">
          <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" checked={all} onChange={() => onChange(new Set(all ? [] : items.map(unreadableKey)))} />
          <span>{t("Give up all items in the list ({n})", { n: items.length })}</span>
        </label>
      )}
      <ul className="nx-e2ee-lost">
        {items.map((item) => {
          const key = unreadableKey(item);
          return (
            <li key={key}>
              <label className="flex items-start gap-2">
                <input
                  type="checkbox"
                  className="mt-0.5 h-4 w-4 shrink-0"
                  checked={given.has(key)}
                  onChange={(event) => {
                    const next = new Set(given);
                    if (event.target.checked) next.add(key);
                    else next.delete(key);
                    onChange(next);
                  }}
                />
                <span className="min-w-0">
                  {t("Give up: {name}", { name: kindLabel(item.kind ?? "") })}
                  <span className="nx-hint block break-all">{joinStats([formatBytes(item.bytes), item.id])}</span>
                  {item.tooLarge && <span className="block text-amber-300">{t("Too large to be carried over. Make it smaller on a device, let it sync and check again, or give it up.")}</span>}
                </span>
              </label>
            </li>
          );
        })}
      </ul>
    </fieldset>
  );
}

/** The password and second factor, asked again because the account changes for good. They live in the caller's state only. */
export function SignInAgain({ password, code, disabled, onPassword, onCode }: {
  password: string;
  code: string;
  disabled: boolean;
  onPassword: (value: string) => void;
  onCode: (value: string) => void;
}) {
  const id = useId();
  return (
    <div className="flex flex-col gap-2">
      <label htmlFor={id}>{t("Sign-in password of the account")}</label>
      <SecretInput id={id} kind="password" data-autofocus="" autoComplete="current-password" value={password} disabled={disabled} onChange={onPassword} />
      <label htmlFor={`${id}-code`}>{t("Two-factor code, if the account uses one")}</label>
      <input id={`${id}-code`} className="nx-input" data-no-dictation="" inputMode="text" autoComplete="one-time-code" autoCapitalize="none" spellCheck={false} value={code} disabled={disabled} onChange={(event) => onCode(event.target.value)} />
    </div>
  );
}

/** Asks this device, not the server, how far the run is. */
export function useSwitchProgress(active: boolean, onIdle?: () => void): E2EESwitchProgress | null {
  const [progress, setProgress] = useState<E2EESwitchProgress | null>(null);
  usePolling(async () => {
    try {
      const status = await e2eeApi.switchStatus();
      setProgress(status.progress ?? null);
      if (!status.progress) onIdle?.();
    } catch {
      // The command that runs reports the error.
    }
  }, { intervalMs: 1000, enabled: active });
  return active ? progress : null;
}

export function SwitchProgress({ progress }: { progress: E2EESwitchProgress | null }) {
  const text = !progress
    ? t("Working…")
    : progress.step === "switching"
      ? t("The server changes the account now…")
      : progress.step === "reading"
        ? t("Reading the account: {done} of {total}", { done: progress.done, total: progress.total })
        : t("Copying the account: {done} of {total}", { done: progress.done, total: progress.total });
  const counted = progress && progress.step !== "switching" && progress.total > 0;
  return (
    <div className="flex flex-col gap-1.5">
      <p role="status">{text}</p>
      <progress className="nx-e2ee-progress" aria-label={text} max={counted ? progress.total : undefined} value={counted ? progress.done : undefined} />
    </div>
  );
}
