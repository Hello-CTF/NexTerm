import { useEffect, useRef } from "react";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { IconClose } from "../../ui/icons";
import { HelperOperationView, type HelperOperationViewProps } from "./HelperOperationView";
import { t } from "../../i18n";

export function HelperOperationDialog({ onClose, ...props }: HelperOperationViewProps & { onClose: () => void }) {
  const modalRef = useRef<HTMLDivElement>(null);
  const closeRef = useRef<HTMLButtonElement>(null);
  const layer = useOverlayFocus(true, modalRef, { initialFocus: () => closeRef.current });
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.repeat || isImeKeyEvent(event) || !layer.isTopmost()) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      onCloseRef.current();
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [layer]);
  return (
    <div className="nx-overlay" onClick={onClose}>
      <div
        ref={modalRef}
        role="dialog"
        aria-modal="true"
        aria-label={t("Persistent terminal component")}
        tabIndex={-1}
        className="nx-modal relative nx-modal-sm"
        onClick={(event) => event.stopPropagation()}
        onKeyDown={(event) => {
          event.stopPropagation();
          if (layer.isTopmost()) trapOverlayTab(event, modalRef.current);
        }}
      >
        <button ref={closeRef} type="button" aria-label={t("Close persistent terminal component window")} className="nx-icon-btn absolute top-2 right-2" onClick={onClose}>
          <IconClose size={14} />
        </button>
        <HelperOperationView {...props} />
      </div>
    </div>
  );
}
