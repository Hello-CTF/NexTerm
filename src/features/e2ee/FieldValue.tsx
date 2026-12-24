import type { E2EEWorkspaceItemRef, E2EEWorkspaceReviewField } from "../../ipc/generated/types";
import { labeled } from "../../ui/listText";
import { t } from "../../i18n";
import { punycode } from "./exactText";
import { comparedLabel, fieldLabel } from "./reviewFields";
import { dataKindLabel, itemName } from "./serverData";
import { VisibleText } from "./VisibleText";

const ADDRESSES = new Set(["address", "jumpHost", "proxy"]);

/** The kind and the name of an item. The server chose the name, so nothing in it stays invisible (see itemName). */
export function ItemTitle({ item }: { item: E2EEWorkspaceItemRef & { name: string } }) {
  return <span dir="ltr" className="[overflow-wrap:anywhere]">{labeled(dataKindLabel(item.kind), itemName(item))}</span>;
}

export function FieldName({ field, compared = false }: { field: string; compared?: boolean }) {
  return <span className="text-neutral-200">{(compared ? comparedLabel : fieldLabel)(field) || <VisibleText text={field} />}</span>;
}

/** How an address with letters of other scripts is looked up. */
export function LookedUp({ field, text }: { field: string; text: string }) {
  const looked = ADDRESSES.has(field) ? punycode(text) : "";
  return looked ? <span className="block text-amber-300">{t("Looked up as {name}", { name: looked })}</span> : null;
}

/** What the value of a field says about itself: where the entry it names comes from, and that a part of it is missing here. */
export function FieldNotes({ field, text, cut, inTransfer, missing }: Partial<E2EEWorkspaceReviewField> & { field: string; text: string }) {
  return (
    <>
      <LookedUp field={field} text={text} />
      {cut && <span className="block text-amber-300">{t("Only a part of this text is shown.")}</span>}
      {inTransfer && <span className="nx-hint block">{t("This entry comes from the server as well.")}</span>}
      {missing && <span className="block text-amber-300">{t("Neither your devices nor the server have an entry with this id.")}</span>}
    </>
  );
}
