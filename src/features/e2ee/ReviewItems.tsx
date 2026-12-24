import { useState, type ReactNode } from "react";
import type { E2EEWorkspaceReview, E2EEWorkspaceReviewField } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { t } from "../../i18n";
import { E2eeDialog } from "./E2eeDialog";
import { FieldName, FieldNotes, ItemTitle, PlainValue } from "./FieldValue";
import { useGuardedPress } from "./parts";
import { fieldLabel, isCut, isHostKey, isTarget, reviewFieldText, reviewKey } from "./reviewFields";
import { itemKey, LIST_ALONG, takesListAlong } from "./serverData";
import { VisibleText } from "./VisibleText";

const PAGE = 50;
const LINES = 500;

export function NameNotes({ item }: { item: { nameCut?: boolean; nameExists?: boolean } }) {
  return (
    <>
      {item.nameExists && <span className="block text-amber-300">{t("You have another entry with this name. Check that you do not mix them up.")}</span>}
      {item.nameCut && <span className="block text-amber-300">{t("Only a part of the name is shown.")}</span>}
    </>
  );
}

/** Values that run nothing and lower no check, one per line. */
function PlainFields({ fields, kind }: { fields: readonly E2EEWorkspaceReviewField[]; kind: string }) {
  return (
    <ul className="flex flex-col gap-1 text-[12px]">
      {fields.map((field, index) => (
        <li key={index} className="min-w-0 [overflow-wrap:anywhere]">
          <FieldName field={field.field} plain={kind} />{" "}
          {field.secret ? <span className="nx-hint">{t("Set, but not shown here.")}</span> : <PlainValue field={field.field} text={field.text} kind={kind} />}
          {!field.secret && <FieldNotes {...field} />}
        </li>
      ))}
    </ul>
  );
}

/** Everything an item holds: first what acts on its own, in full and with what it can do, then the other values. */
export function ReviewFields({ item }: { item: E2EEWorkspaceReview }) {
  const acts = item.fields.filter((field) => field.acts);
  const others = item.fields.filter((field) => !field.acts);
  return (
    <>
      {acts.length > 0 && (
        <ul className="flex flex-col gap-2">
          {acts.map((field, index) => (
            <li key={index} className="flex min-w-0 flex-col gap-1">
              <FieldName field={field.field} />
              <span className="nx-hint">{reviewFieldText(field.field)?.effect ?? t("This version of NexTerm does not know this option and cannot say what it does. Another version may use it.")}</span>
              {field.secret ? <span className="nx-hint">{t("Set, but not shown here.")}</span> : <><PlainValue field={field.field} text={field.text} kind={item.kind} block /><FieldNotes {...field} /></>}
            </li>
          ))}
        </ul>
      )}
      {others.length > 0 && <PlainFields fields={others} kind={item.kind} />}
    </>
  );
}

const EMPTY = new Set(["null", '""']);

/** Where it goes, with what: user@address:port, then the credential and what lies on the way. */
function TargetLine({ item }: { item: E2EEWorkspaceReview }) {
  // What lies on the way is named even when its value stays hidden.
  const of = (name: string) => item.fields.filter(({ field, text, secret }) => field === name && (secret ? field === "jumpHost" || field === "proxy" : !EMPTY.has(text)));
  const [address, user, port] = [of("address"), of("user"), of("port")];
  const single = address.length === 1 && user.length <= 1 && port.length <= 1;
  const first = single ? [...user, ...address, ...port] : [...address, ...user, ...port];
  const key = isHostKey(item);
  const fingerprint = key ? of("fingerprint") : [];
  const named = key ? of("keyType") : ["jumpHost", "proxy", "credential", "tls", "type"].flatMap(of);
  const shown = new Set([...first, ...named, ...fingerprint]);
  const rest = item.fields.filter((field) => !shown.has(field));
  return (
    <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
      <span className="text-neutral-200"><ItemTitle item={item} /></span>{" "}
      {single
        ? <span className="font-mono text-[12px]">{user[0] && <><VisibleText text={user[0].text} />@</>}{key && address[0].text.includes(":") ? <>[<VisibleText text={address[0].text} />]</> : <VisibleText text={address[0].text} />}{port[0] && <>:<VisibleText text={port[0].text} /></>}</span>
        : <PlainFields fields={first} kind={item.kind} />}
      {named.map((field, index) => (
        <span key={index} className="text-[12px]">{" · "}{fieldLabel(field.field)} {field.secret ? t("Set, but not shown here.") : <VisibleText text={field.text} />}</span>
      ))}
      {fingerprint.map((field, index) => <span key={index} className="block font-mono text-[12px] text-neutral-200"><VisibleText text={field.text} /></span>)}
      {!offered(item) && <span className="block text-amber-300">{t("The fingerprint cannot be shown here in full, so this key cannot be copied from here. NexTerm asks at the first connection.")}</span>}
      {[...(single ? first : []), ...named, ...fingerprint].filter((field) => !field.secret).map((field, index) => <FieldNotes key={index} {...field} />)}
      {item.fields.some(({ field, text }) => field === "clipboard" && text !== "false") && <span className="nx-hint block">{t("The clipboard is shared with this host.")}</span>}
      <NameNotes item={item} />
      {rest.some((field) => field.cut) && <span className="block text-amber-300">{t("Only a part of the other values is shown.")}</span>}
    </span>
  );
}

const flip = (set: ReadonlySet<string>, key: string, on: boolean) => {
  const next = new Set(set);
  if (on) next.add(key);
  else next.delete(key);
  return next;
};
/** A key whose fingerprint is not on screen in full cannot be checked, so the list does not offer it. */
const offered = (item: E2EEWorkspaceReview) => !isHostKey(item) || item.fields.some(({ field, text, cut, secret }) => field === "fingerprint" && text !== "" && !cut && !secret);
const included = (items: readonly E2EEWorkspaceReview[], left: ReadonlySet<string>) => items.filter((item) => offered(item) && !left.has(reviewKey(item)));

/** One line per item, and one tick for all of them that can be set only when the whole list is on screen. */
function TargetList({ name, items, title, text, agree, left, onLeft, seen, onSeen }: {
  name: string;
  items: readonly E2EEWorkspaceReview[];
  title: string;
  text: string;
  agree: (n: number) => string;
  left: ReadonlySet<string>;
  onLeft: (left: ReadonlySet<string>) => void;
  seen: boolean;
  onSeen: (seen: boolean) => void;
}) {
  const [lines, setLines] = useState(1);
  const listed = items.slice(0, lines * LINES);
  const whole = listed.length === items.length;
  const chosen = included(items, left);
  const cut = chosen.filter(isCut).length;
  return (
    <section className="flex flex-col gap-2">
      <h3 className="font-medium text-neutral-200">{title}</h3>
      <p>{text}</p>
      <ul className="nx-e2ee-targets" data-testid={`review-${name}`}>
        {listed.map((item) => {
          const key = reviewKey(item);
          return (
            <li key={key}>
              <label className="flex items-start gap-2">
                <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" data-review={itemKey(item)} checked={offered(item) && !left.has(key)} disabled={!offered(item)} onChange={(event) => onLeft(flip(left, key, !event.target.checked))} />
                <TargetLine item={item} />
              </label>
              <details className="pl-6">
                <summary className="nx-hint cursor-pointer">{t("All values ({n})", { n: item.fields.length })}</summary>
                <PlainFields fields={item.fields} kind={item.kind} />
              </details>
            </li>
          );
        })}
      </ul>
      {!whole && <button type="button" className="nx-btn nx-btn-outline nx-btn-sm self-start" onClick={() => setLines(lines + 1)}>{t("Show more")}</button>}
      {cut > 0 && <p className="text-amber-300">{t("Of these items only a part of the text is shown: {n}", { n: cut })}</p>}
      <label className="flex items-start gap-2">
        <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" data-testid={`approve-${name}`} checked={seen} disabled={!whole || chosen.length === 0} onChange={(event) => onSeen(event.target.checked)} />
        <span>
          {agree(chosen.length)}
          {!whole && <span className="nx-hint block">{t("First show the whole list: {n} of {total} are on screen.", { n: listed.length, total: items.length })}</span>}
        </span>
      </label>
    </section>
  );
}

/**
 * The items that were not copied because the user has to see them first. What acts on its own has a tick of its own below
 * its text. Addresses that get a credential, of which a user can have hundreds, are one list with one tick below its end,
 * and so are the host keys, which the user agrees to for another reason.
 */
export function ReviewItems({ frame, top, items, onLater, onApprove }: {
  frame: { title: string; step: string; settled: boolean; done: ReactNode; onClose: () => void };
  top: ReactNode;
  items: readonly E2EEWorkspaceReview[];
  onLater: () => void;
  onApprove: (approved: readonly E2EEWorkspaceReview[], passed: readonly E2EEWorkspaceReview[]) => void;
}) {
  const acting = items.filter((item) => !isTarget(item));
  const targets = items.filter(isTarget);
  const [ticked, setTicked] = useState<ReadonlySet<string>>(new Set());
  const [pages, setPages] = useState(1);
  const [left, setLeft] = useState<ReadonlySet<string>>(new Set());
  const [seenAddresses, setSeenAddresses] = useState(false);
  const [seenKeys, setSeenKeys] = useState(false);
  const guarded = useGuardedPress("review");
  const shown = acting.slice(0, pages * PAGE);
  const addresses = targets.filter((item) => !isHostKey(item));
  const keys = targets.filter(isHostKey);
  const agreed = new Set([...acting.filter((item) => ticked.has(reviewKey(item))), ...(seenAddresses ? included(addresses, left) : []), ...(seenKeys ? included(keys, left) : [])]);
  return (
    <E2eeDialog
      {...frame}
      wide
      footer={
        <>
          <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(() => onApprove(items.filter((item) => agreed.has(item)), items.filter((item) => !agreed.has(item))))} {...disabledReasonProps(agreed.size > 0, t("Tick the items you want to copy first."))}>{t("Copy the ticked items ({n})", { n: agreed.size })}</button>
          <button type="button" className="nx-btn nx-btn-ghost" onClick={onLater}>{t("Decide later")}</button>
        </>
      }
    >
      {top}
      <p className="text-amber-300">{t("The texts come from the server. A manipulated server can have changed or invented them. Copy only what you recognize.")}</p>
      {acting.length > 0 && <p>{t("These items were not copied yet ({n}). They hold commands, turn off a check, or change something you rely on. Look at each one before you copy it.", { n: acting.length })}</p>}
      {acting.length > 0 && (
        <ul className="flex flex-col gap-4">
          {shown.map((item) => {
            const key = reviewKey(item);
            return (
              <li key={key}>
                <fieldset className="flex min-w-0 flex-col gap-2">
                  <legend className="mb-1 font-medium text-neutral-200 [overflow-wrap:anywhere]"><ItemTitle item={item} /></legend>
                  <NameNotes item={item} />
                  <ReviewFields item={item} />
                  {takesListAlong(item) && <p className="nx-hint">{LIST_ALONG}</p>}
                  <label className="flex items-start gap-2">
                    <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" data-review={itemKey(item)} checked={ticked.has(key)} onChange={(event) => setTicked(flip(ticked, key, event.target.checked))} />
                    <span>{isCut(item) ? t("I know that a part of it is not shown. Copy it anyway.") : t("I recognize this. Copy it.")}</span>
                  </label>
                </fieldset>
              </li>
            );
          })}
        </ul>
      )}
      {shown.length < acting.length && <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm self-start" onClick={() => setPages(pages + 1)}>{t("Show more")}</button>}
      {/* A text that is cut is agreed to one by one. */}
      {shown.length > 1 && <button type="button" className="nx-btn nx-btn-outline h-auto self-start whitespace-normal py-1.5 text-left" onClick={() => setTicked(new Set([...ticked, ...shown.filter((item) => !isCut(item)).map(reviewKey)]))}>{t("Tick all items shown above ({n})", { n: shown.filter((item) => !isCut(item)).length })}</button>}
      {addresses.length > 0 && (
        <TargetList name="targets" items={addresses} left={left} seen={seenAddresses} onSeen={setSeenAddresses}
          onLeft={(next) => { setLeft(next); setSeenAddresses(false); }}
          title={t("Addresses that get a credential or your data: {n}", { n: addresses.length })}
          text={t("NexTerm signs in at these addresses, or sends there what you type or say. Look through the list and take out what you do not recognize.")}
          agree={(n) => t("I have looked through the list. Copy all items that are ticked in it: {n}", { n })} />
      )}
      {keys.length > 0 && (
        <TargetList name="keys" items={keys} left={left} seen={seenKeys} onSeen={setSeenKeys}
          onLeft={(next) => { setLeft(next); setSeenKeys(false); }}
          title={t("Keys of hosts that are new to your account and this device: {n}", { n: keys.length })}
          text={t("If you copy a key, your devices trust it and do not ask about it when they first connect to the host. With a wrong key, another computer can pretend to be the host. Compare each fingerprint on the host itself or ask whoever runs it, and take out what you cannot check. NexTerm then asks at the first connection.")}
          agree={(n) => t("I have checked the fingerprints. Trust all keys that are ticked in the list: {n}", { n })} />
      )}
      <p className="nx-hint">{t("What you do not tick stays without a decision. You can give it up in the overview.")}</p>
    </E2eeDialog>
  );
}
