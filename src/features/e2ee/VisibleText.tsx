import { Fragment } from "react";
import { t } from "../../i18n";
import { visibleParts } from "./exactText";

/**
 * A text that somebody else may have written, in full and in the order in which a program reads it. What would be
 * invisible or turn the direction around is shown as a mark.
 */
export function VisibleText({ text, block = false }: { text: string; block?: boolean }) {
  const parts = visibleParts(text);
  const shown = parts.map((part, index) => ("text" in part
    ? <Fragment key={index}>{part.text}</Fragment>
    : <Fragment key={index}><span className="nx-e2ee-mark text-amber-300">{part.count > 1 ? `${part.mark} ×${part.count}` : part.mark}</span>{part.breaks && <br />}</Fragment>));
  if (!block) return <span className="nx-e2ee-exact" dir="ltr">{shown}</span>;
  return (
    <>
      <code className="nx-e2ee-exact nx-e2ee-exact-block" dir="ltr">{shown}</code>
      {parts.some((part) => "mark" in part && !part.breaks) && <span className="block text-amber-300">{t("This text contains characters that are normally invisible. They are shown as framed marks.")}</span>}
    </>
  );
}
