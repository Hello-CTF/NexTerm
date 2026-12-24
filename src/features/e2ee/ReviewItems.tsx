import { useState, type ReactNode } from "react";
import type { E2EEWorkspaceReview } from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { labeled } from "../../ui/listText";
import { t } from "../../i18n";
import { E2eeDialog } from "./E2eeDialog";
import { useGuardedPress } from "./parts";
import { reviewFieldText, reviewKey } from "./reviewFields";
import { dataKindLabel, itemKey, itemName } from "./serverData";
import { VisibleText } from "./VisibleText";

const PAGE = 50;

/** Everything an item holds that acts on its own, in full, with what it can do. */
export function ReviewFields({ item }: { item: E2EEWorkspaceReview }) {
  return (
    <ul className="flex flex-col gap-2">
      {item.fields.map(({ field, text }, index) => {
        const known = reviewFieldText(field);
        return (
          <li key={index} className="flex min-w-0 flex-col gap-1">
            <span className="text-neutral-200">{known ? known.label : <VisibleText text={field} />}</span>
            <span className="nx-hint">{known ? known.effect : t("This version of NexTerm does not know this option and cannot say what it does. Another version may use it.")}</span>
            <VisibleText text={text} block />
          </li>
        );
      })}
    </ul>
  );
}

/**
 * The items that were not copied because they hold a command, a check that would be off or something this version does
 * not know. Each has its own tick below its text. The button for all of them stands below the last one.
 */
export function ReviewItems({ frame, top, items, onLater, onApprove }: {
  frame: { title: string; step: string; settled: boolean; done: ReactNode; onClose: () => void };
  top: ReactNode;
  items: readonly E2EEWorkspaceReview[];
  onLater: () => void;
  onApprove: (approved: readonly E2EEWorkspaceReview[], passed: readonly E2EEWorkspaceReview[]) => void;
}) {
  const [ticked, setTicked] = useState<ReadonlySet<string>>(new Set());
  const [pages, setPages] = useState(1);
  const guarded = useGuardedPress("review");
  const shown = items.slice(0, pages * PAGE);
  const approved = items.filter((item) => ticked.has(reviewKey(item)));
  return (
    <E2eeDialog
      {...frame}
      footer={
        <>
          <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(() => onApprove(approved, items.filter((item) => !ticked.has(reviewKey(item)))))} {...disabledReasonProps(approved.length > 0, t("Tick the items you want to copy first."))}>{t("Copy the ticked items ({n})", { n: approved.length })}</button>
          <button type="button" className="nx-btn nx-btn-ghost" onClick={onLater}>{t("Decide later")}</button>
        </>
      }
    >
      {top}
      <p>{t("These items were not copied yet ({n}). They hold commands, turn off a check, or change something you rely on. Look at each one before you copy it.", { n: items.length })}</p>
      <p className="text-amber-300">{t("The texts come from the server. A manipulated server can have changed or invented them. Copy only what you recognize.")}</p>
      <ul className="flex flex-col gap-4">
        {shown.map((item) => {
          const key = reviewKey(item);
          return (
            <li key={key}>
              <fieldset className="flex min-w-0 flex-col gap-2">
                <legend className="mb-1 font-medium text-neutral-200 [overflow-wrap:anywhere]">{labeled(dataKindLabel(item.kind), "")}<VisibleText text={itemName(item)} /></legend>
                <ReviewFields item={item} />
                <label className="flex items-start gap-2">
                  <input
                    type="checkbox"
                    className="mt-0.5 h-4 w-4 shrink-0"
                    data-review={itemKey(item)}
                    checked={ticked.has(key)}
                    onChange={(event) => {
                      const next = new Set(ticked);
                      if (event.target.checked) next.add(key);
                      else next.delete(key);
                      setTicked(next);
                    }}
                  />
                  <span>{t("I recognize this. Copy it.")}</span>
                </label>
              </fieldset>
            </li>
          );
        })}
      </ul>
      {shown.length < items.length && <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm self-start" onClick={() => setPages(pages + 1)}>{t("Show more")}</button>}
      {shown.length > 1 && <button type="button" className="nx-btn nx-btn-outline h-auto self-start whitespace-normal py-1.5 text-left" onClick={() => setTicked(new Set([...ticked, ...shown.map(reviewKey)]))}>{t("Tick all items shown above ({n})", { n: shown.length })}</button>}
      <p className="nx-hint">{t("What you do not tick stays without a decision. You can give it up in the overview.")}</p>
    </E2eeDialog>
  );
}
