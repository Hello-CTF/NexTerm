import { useId, useState } from "react";
import { createPortal } from "react-dom";
import { Modal } from "../../ui/Modal";
import { isNativeMobileShell } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";

const NOTICES_URL = "/THIRD_PARTY_NOTICES.txt";

// The mobile shells open no window of their own for a page of the app, so the text is shown in a dialog there.
export function ThirdPartyNotices() {
  const [text, setText] = useState<string | null>(null);
  const titleId = useId();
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
          <Modal className="max-w-[560px]" aria-labelledby={titleId} onClose={close}>
            <div id={titleId} className="nx-card-title mb-2">{label}</div>
            <pre className="max-h-[60vh] overflow-auto whitespace-pre-wrap break-words text-[12px]">{text}</pre>
            <div className="mt-3 flex justify-end">
              <button type="button" className="nx-btn nx-btn-outline" onClick={close}>{t("Close")}</button>
            </div>
          </Modal>,
          document.body,
        )}
    </>
  );
}
