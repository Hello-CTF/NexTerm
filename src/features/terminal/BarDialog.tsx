import { useEffect, useLayoutEffect, useRef, type KeyboardEvent as ReactKeyboardEvent, type ReactNode, type RefObject } from "react";
import { createPortal } from "react-dom";
import { IconClose } from "../../ui/icons";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { t } from "../../i18n";

// The dialog the key bar and the terminal toolbar open on touch and narrow panes.
export function BarDialog({
  label,
  onClose,
  skipReturnFocus = false,
  initialFocus,
  footer,
  children,
}: {
  label: string;
  onClose: () => void;
  /** Set when the caller moves focus itself on close, so the dialog does not return it to the bar button. */
  skipReturnFocus?: boolean;
  initialFocus?: RefObject<HTMLElement | null>;
  footer?: ReactNode;
  children: ReactNode;
}) {
  const modalRef = useRef<HTMLDivElement>(null);
  const layer = useOverlayFocus(true, modalRef, {
    initialFocus: initialFocus ? () => initialFocus.current : undefined,
  });

  useLayoutEffect(() => {
    if (skipReturnFocus) layer.setReturnFocus(null);
  }, [layer, skipReturnFocus]);

  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.repeat || isImeKeyEvent(event) || !layer.isTopmost()) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      onClose();
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [layer, onClose]);

  const onModalKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    event.stopPropagation();
    if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
      event.preventDefault();
      onClose();
      return;
    }
    if (layer.isTopmost()) trapOverlayTab(event, modalRef.current);
  };

  return createPortal(
    <div className="nx-overlay" onClick={onClose}>
      <div
        ref={modalRef}
        className="nx-modal nx-modal-sm"
        role="dialog"
        aria-modal="true"
        aria-label={label}
        tabIndex={-1}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={onModalKeyDown}
      >
        <div className="nx-modal-header">
          <span className="truncate">{label}</span>
          <div className="nx-spacer" />
          <button type="button" className="nx-icon-btn nx-icon-btn-sm" aria-label={t("Close {label}", { label })} onClick={onClose}>
            <IconClose size={12} />
          </button>
        </div>
        <div className="nx-modal-body">{children}</div>
        {footer && <div className="nx-modal-footer">{footer}</div>}
      </div>
    </div>,
    document.body,
  );
}
