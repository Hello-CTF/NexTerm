import { useEffect, useId, useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import { logTailApi } from "../../ipc/logTailApi";
import type { E2EEProblem } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { copyText } from "../../ui/clipboard";
import { announceMobileSave, pickSavePath } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { IconCopy, IconDownload } from "../../ui/icons";
import { t } from "../../i18n";
import { Notice, ProblemNotice } from "./parts";

const FILE_NAME = "nexterm-account-key.txt";

/** How the backend reads a typed key: any case, and the letters that look like digits. */
function plain(text: string): string {
  return text.toUpperCase().replace(/[\s-]/g, "").replace(/O/g, "0").replace(/[IL]/g, "1");
}

function twoGroups(count: number): [number, number] {
  const random = crypto.getRandomValues(new Uint32Array(2));
  const first = random[0] % count;
  const second = (first + 1 + (random[1] % (count - 1))) % count;
  return first < second ? [first, second] : [second, first];
}

/**
 * Shows a new account key once and calls onSaved with its id after the user typed two parts of it back. The account
 * does not use the key until the caller's next step. The key lives in the state of this component only.
 */
export function NewAccountKey({ account, onSaved }: { account: string; onSaved: (keyId: string) => void }) {
  const inputId = useId();
  const [created, setCreated] = useState<{ id: string; key: string } | null>(null);
  const [asked, setAsked] = useState<[number, number] | null>(null);
  const [typed, setTyped] = useState<[string, string]>(["", ""]);
  const [wrong, setWrong] = useState(false);
  const [note, setNote] = useState<{ ok: boolean; text: string } | null>(null);
  const [problem, setProblem] = useState<E2EEProblem | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const live = useRef(true);
  // A second call would make the key that is already on screen useless.
  const requested = useRef(false);
  const root = useRef<HTMLDivElement>(null);

  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  // The pressed button is gone, so the focus moves on with the user.
  const shown = asked ? "type" : created ? "key" : "intro";
  useEffect(() => {
    if (shown !== "intro") root.current?.querySelector<HTMLElement>("[data-step-focus]")?.focus();
  }, [shown]);

  const create = async () => {
    if (requested.current) return;
    requested.current = true;
    setBusy(true);
    setError(null);
    setProblem(null);
    try {
      const result = await e2eeApi.keyNew();
      if (!live.current) return;
      if (result.id && result.accountKey) setCreated({ id: result.id, key: result.accountKey });
      else {
        requested.current = false;
        setProblem(result.problem ?? { reason: "unknown", message: "" });
      }
    } catch (cause) {
      requested.current = false;
      if (live.current) setError(describeError(cause));
    } finally {
      if (live.current) setBusy(false);
    }
  };

  if (!created) {
    return (
      <div ref={root} className="flex flex-col gap-3">
        <p>{t("You need the account key to add a device when no other device is at hand, and to reset a forgotten sign-in password. NexTerm shows the new key only once.")}</p>
        <p className="nx-hint">{t("Creating a key changes nothing yet. The old key stays valid until the last step.")}</p>
        <ProblemNotice problem={problem} error={error} />
        <div>
          <button type="button" className="nx-btn nx-btn-primary" disabled={busy} onClick={() => void create()}>
            {busy ? t("Working…") : t("Create a new account key")}
          </button>
        </div>
      </div>
    );
  }

  const groups = created.key.split("-");
  const copy = () =>
    copyText(created.key).then(
      () => live.current && setNote({ ok: true, text: t("Copied. Paste it into your password manager now, and then copy something else so that it does not stay in the clipboard.") }),
      () => live.current && setNote({ ok: false, text: t("Copying did not work. Write the key down or save it to a file.") }),
    );
  const save = async () => {
    try {
      const path = await pickSavePath(FILE_NAME);
      if (!path) return;
      const text = `${t("NexTerm account key")}\n${account}\n\n${created.key}\n\n${t("Whoever has this key can read all synced data of this account. Type it only in the NexTerm app.")}\n`;
      await logTailApi.save(path, text);
      await announceMobileSave(path, FILE_NAME);
      if (live.current) setNote({ ok: true, text: t("Saved. The file is not protected: move it to a safe place, away from this device.") });
    } catch (cause) {
      if (live.current) setNote({ ok: false, text: describeError(cause) });
    }
  };

  if (!asked) {
    return (
      <div ref={root} className="flex flex-col gap-3">
        <p tabIndex={-1} data-step-focus="" className="outline-none">{t("Save this key now, for example in a password manager or on paper. Nobody can show it to you again.")}</p>
        <ol className="nx-e2ee-key" aria-label={t("Account key")}>
          {groups.map((group, i) => (
            <li key={i}>
              <span className="nx-e2ee-key-number" aria-hidden="true">{i + 1}</span>
              <span>{group}</span>
            </li>
          ))}
        </ol>
        <div className="flex flex-wrap gap-2">
          <button type="button" className="nx-btn nx-btn-outline" onClick={() => void copy()}>
            <IconCopy size={13} />
            {t("Copy")}
          </button>
          <button type="button" className="nx-btn nx-btn-outline" onClick={() => void save()}>
            <IconDownload size={13} />
            {t("Save to a file")}
          </button>
        </div>
        {note && <Notice tone={note.ok ? "info" : "warning"}>{note.text}</Notice>}
        <div>
          <button type="button" className="nx-btn nx-btn-primary" onClick={() => setAsked(twoGroups(groups.length))}>{t("I have saved the key")}</button>
        </div>
      </div>
    );
  }

  const complete = typed.every((part) => plain(part).length === 4);
  return (
    <div ref={root}>
      <form
        className="flex flex-col gap-3"
        onSubmit={(event) => {
          event.preventDefault();
          if (!complete) return;
          if (asked.some((group, i) => plain(typed[i]) !== plain(groups[group]))) return setWrong(true);
          const { id } = created;
          setCreated(null);
          setTyped(["", ""]);
          onSaved(id);
        }}
      >
        <p>{t("Type two parts of the key from the copy you saved. This shows that the copy is complete.")}</p>
        {asked.map((group, i) => (
          <div key={group} className="flex flex-col gap-1">
            <label htmlFor={`${inputId}-${i}`}>{t("Group {n} of the key", { n: group + 1 })}</label>
            <input
              id={`${inputId}-${i}`}
              data-step-focus={i === 0 ? "" : undefined}
              data-no-dictation=""
              className="nx-input nx-e2ee-code-input"
              autoComplete="off"
              autoCapitalize="characters"
              spellCheck={false}
              maxLength={8}
              value={typed[i]}
              onChange={(event) => {
                const value = event.target.value;
                setWrong(false);
                setTyped((parts) => (i === 0 ? [value, parts[1]] : [parts[0], value]));
              }}
            />
          </div>
        ))}
        {wrong && <Notice tone="warning">{t("This does not match the new key. Check your copy, or go back and save the key again.")}</Notice>}
        <div className="flex flex-wrap gap-2">
          <button type="button" className="nx-btn nx-btn-outline" onClick={() => { setAsked(null); setTyped(["", ""]); setWrong(false); }}>{t("Show the key again")}</button>
          <button type="submit" className="nx-btn nx-btn-primary" {...disabledReasonProps(complete, t("Type both groups first."))}>{t("Check")}</button>
        </div>
      </form>
    </div>
  );
}
