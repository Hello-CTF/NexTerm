import { useId, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { isNativeMobileShell } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";

const NOTICES_URL = "/THIRD_PARTY_NOTICES.txt";

// The mobile shells open no window of their own for a page of the app, so the text is shown in a dialog there.
export function ThirdPartyNotices() {
  const [text, setText] = useState<string | null>(null);
  const titleId = useId();
  const modalRef = useRef<HTMLDivElement>(null);
  const layer = useOverlayFocus(text !== null, modalRef);
  const label = t("Third-party licenses");
  if (!isNativeMobileShell()) {
    return <a href={NOTICES_URL} target="_blank" rel="noreferrer" className="underline">{label}</a>;
  }
  const open = async () => {
    setText(t("Loading…"));
    try {
      const response = await fetch(NOTICES_URL);
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      setText(await response.text());
    } catch (error) {
      setText(describeError(error));
    }
  };
  const close = () => setText(null);
  return (
    <>
      <button type="button" className="underline" aria-haspopup="dialog" onClick={() => void open()}>{label}</button>
      {text !== null &&
        createPortal(
          <div className="nx-overlay" onClick={close}>
            <div
              ref={modalRef}
              className="nx-modal max-w-[560px]"
              role="dialog"
              aria-modal="true"
              aria-labelledby={titleId}
              tabIndex={-1}
              onClick={(event) => event.stopPropagation()}
              onKeyDown={(event) => {
                event.stopPropagation();
                if (!layer.isTopmost()) return;
                if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
                  event.preventDefault();
                  close();
                  return;
                }
                trapOverlayTab(event, modalRef.current);
              }}
            >
              <div id={titleId} className="nx-card-title mb-2">{label}</div>
              <pre className="max-h-[60vh] overflow-auto whitespace-pre-wrap break-words text-[12px]">{text}</pre>
              <div className="mt-3 flex justify-end">
                <button type="button" className="nx-btn nx-btn-outline" onClick={close}>{t("Close")}</button>
              </div>
            </div>
          </div>,
          document.body,
        )}
    </>
  );
}
