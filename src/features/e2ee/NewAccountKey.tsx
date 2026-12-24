import { useEffect, useId, useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import { logTailApi } from "../../ipc/logTailApi";
import type { E2EEProblem } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { useScreenProtect } from "../../app/screenProtect";
import { useCoarsePointer } from "../../app/shell";
import { clearsSecretCopies, copySecretText } from "../../ui/clipboardSecret";
import { announceMobileSave, pickSavePath } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { IconCopy, IconDownload } from "../../ui/icons";
import { t } from "../../i18n";
import { Notice, ProblemNotice } from "./parts";

/** How the backend reads a typed key: any case, and the letters that look like digits. */
export function plainKey(text: string): string {
  return text.toUpperCase().replace(/[\s-]/g, "").replace(/O/g, "0").replace(/[IL]/g, "1");
}

/** Which two groups to ask back, counted from 0. */
export function twoGroups(count: number): [number, number] {
  const random = crypto.getRandomValues(new Uint32Array(2));
  const first = random[0] % count;
  const second = (first + 1 + (random[1] % (count - 1))) % count;
  return first < second ? [first, second] : [second, first];
}

/** A secret the backend tells only once, with the ways to keep a copy. It is protected from pictures of the screen. */
export function SecretCopy({ secret, label, fileName, fileText, intro }: {
  secret: string;
  label: string;
  fileName: string;
  /** The words around the secret in the file. */
  fileText: (secret: string) => string;
  intro: string;
}) {
  const [note, setNote] = useState<{ ok: boolean; text: string } | null>(null);
  const live = useRef(true);
  useScreenProtect(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  const copy = () =>
    copySecretText(secret).then(
      () => live.current && setNote({
        ok: true,
        text: clearsSecretCopies()
          ? t("Copied. Paste it into your password manager now. NexTerm clears the clipboard after a minute if the key is still in it and the app is open. It cannot clear a clipboard history or a clipboard shared with other devices.")
          : t("Copied. Paste it into your password manager now, and then copy something else. NexTerm cannot clear the clipboard here, and your other Apple devices may share it."),
      }),
      () => live.current && setNote({ ok: false, text: t("Copying did not work. Write the key down or save it to a file.") }),
    );
  const save = async () => {
    try {
      const path = await pickSavePath(fileName);
      if (!path) return;
      await logTailApi.save(path, fileText(secret));
      await announceMobileSave(path, fileName, { share: false });
      if (live.current) setNote({ ok: true, text: t("Saved. Move the file to a safe place, away from this device.") });
    } catch (cause) {
      if (live.current) setNote({ ok: false, text: describeError(cause) });
    }
  };
  return (
    <div className="flex flex-col gap-3">
      <p tabIndex={-1} data-step-focus="" className="outline-none">{intro}</p>
      <ol className="nx-e2ee-key" aria-label={label}>
        {secret.split("-").map((group, i) => (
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
      <p className="nx-hint">{t("A saved file is not protected: whoever can open it can read all data of the account.")}</p>
      {note && <Notice tone={note.ok ? "info" : "warning"}>{note.text}</Notice>}
    </div>
  );
}

/** A new account key, shown once. */
export function AccountKeyCopy({ account, accountKey }: { account: string; accountKey: string }) {
  return (
    <SecretCopy
      secret={accountKey}
      label={t("Account key")}
      fileName="nexterm-account-key.txt"
      fileText={(key) => `${t("NexTerm account key")}\n${account}\n\n${key}\n\n${t("Whoever has this key can read all synced data of this account. Type it only in the NexTerm app.")}\n`}
      intro={t("Save this key now, for example in a password manager or on paper. Nobody can show it to you again.")}
    />
  );
}

/** Asks for parts of a saved key, counted from 1, as proof that the copy is complete. */
export function TypeBack({ groups, wrong, busy = false, onChange, onBack, onSubmit }: {
  groups: readonly number[];
  wrong: boolean;
  busy?: boolean;
  onChange: () => void;
  onBack: () => void;
  onSubmit: (typed: string[]) => void;
}) {
  const id = useId();
  // Focusing a field on a touch screen would open the keyboard over the text that explains it.
  const coarse = useCoarsePointer();
  const [typed, setTyped] = useState<string[]>(() => groups.map(() => ""));
  const complete = typed.every((part) => plainKey(part).length === 4);
  return (
    <form
      className="flex flex-col gap-3"
      onSubmit={(event) => {
        event.preventDefault();
        if (complete && !busy) onSubmit(typed);
      }}
    >
      <p tabIndex={-1} data-step-focus={coarse ? "" : undefined}>{t("Type these parts of the key from the copy you saved. This shows that the copy is complete.")}</p>
      {groups.map((group, i) => (
        <div key={group} className="flex flex-col gap-1">
          <label htmlFor={`${id}-${i}`}>{t("Group {n} of the key", { n: group })}</label>
          <input
            id={`${id}-${i}`}
            data-step-focus={i === 0 && !coarse ? "" : undefined}
            data-no-dictation=""
            className="nx-input nx-e2ee-code-input"
            autoComplete="off"
            autoCapitalize="characters"
            spellCheck={false}
            maxLength={8}
            value={typed[i]}
            onChange={(event) => {
              const value = event.target.value;
              onChange();
              setTyped((parts) => parts.map((part, n) => (n === i ? value : part)));
            }}
          />
        </div>
      ))}
      {wrong && <Notice tone="warning">{t("This does not match the new key. Check your copy, or go back and save the key again.")}</Notice>}
      <div className="flex flex-wrap gap-2">
        <button type="button" className="nx-btn nx-btn-outline" disabled={busy} onClick={onBack}>{t("Show the key again")}</button>
        <button type="submit" className="nx-btn nx-btn-primary" {...disabledReasonProps(complete && !busy, busy ? t("Working…") : t("Type all parts first."))}>{t("Check")}</button>
      </div>
    </form>
  );
}

/**
 * Shows a new account key once and calls onSaved with its id after the user typed two parts of it back. The account
 * does not use the key until the caller's next step. The key lives in the state of this component only.
 */
export function NewAccountKey({ account, onSaved }: { account: string; onSaved: (keyId: string) => void }) {
  const [created, setCreated] = useState<{ id: string; key: string } | null>(null);
  const [asked, setAsked] = useState<[number, number] | null>(null);
  const [wrong, setWrong] = useState(false);
  const [problem, setProblem] = useState<E2EEProblem | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const live = useRef(true);
  // A second call would make the key that is already on screen useless.
  const requested = useRef(false);
  const root = useRef<HTMLDivElement>(null);
  useScreenProtect(created !== null);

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

  if (!asked) {
    return (
      <div ref={root} className="flex flex-col gap-3">
        <AccountKeyCopy account={account} accountKey={created.key} />
        <div>
          <button type="button" className="nx-btn nx-btn-primary" onClick={() => setAsked(twoGroups(created.key.split("-").length))}>{t("I have saved the key")}</button>
        </div>
      </div>
    );
  }

  return (
    <div ref={root}>
      <TypeBack
        groups={asked.map((group) => group + 1)}
        wrong={wrong}
        onChange={() => setWrong(false)}
        onBack={() => { setAsked(null); setWrong(false); }}
        onSubmit={(typed) => {
          const groups = created.key.split("-");
          if (asked.some((group, i) => plainKey(typed[i]) !== plainKey(groups[group]))) return setWrong(true);
          const { id } = created;
          setCreated(null);
          onSaved(id);
        }}
      />
    </div>
  );
}
