import { useContext, useEffect, useId, useRef, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { useCoarsePointer } from "../../app/shell";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { OpenSignIn } from "./openSignIn";
import "./e2ee.css";

/**
 * The window of every flow around an encrypted account. A click beside it does not close it, because that would end an
 * approval or drop a new key. When `step` changes, the focus moves to the field marked data-autofocus, or to the
 * heading, which a screen reader then announces: a button that approves something never gets the focus by itself.
 */
export function E2eeDialog({
  title,
  step,
  wide = false,
  onClose,
  footer,
  children,
}: {
  title: string;
  step: string;
  wide?: boolean;
  /** Escape and the back gesture; null while closing is not possible. */
  onClose: (() => void) | null;
  footer: ReactNode;
  children: ReactNode;
}) {
  const titleId = useId();
  const openSignIn = useContext(OpenSignIn);
  const leaveToSignIn = openSignIn && onClose ? () => { onClose(); openSignIn(); } : null;
  const modalRef = useRef<HTMLDivElement>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const coarse = useCoarsePointer();
  // On a touch screen focusing a field would open the keyboard over the text that explains it.
  const first = () => {
    const field = coarse ? null : modalRef.current?.querySelector<HTMLElement>("[data-autofocus]");
    return field ?? headingRef.current;
  };
  const layer = useOverlayFocus(true, modalRef, { initialFocus: first });
  const shownStep = useRef(step);
  useEffect(() => {
    if (shownStep.current === step) return;
    shownStep.current = step;
    if (layer.isTopmost()) first()?.focus({ preventScroll: true });
    modalRef.current?.querySelector(".nx-modal-body")?.scrollTo?.({ top: 0 });
  });

  return createPortal(
    <div className="nx-overlay">
      <div
        ref={modalRef}
        className={`nx-modal ${wide ? "nx-modal-md" : "nx-modal-sm"}`}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onKeyDown={(event) => {
          event.stopPropagation();
          if (!layer.isTopmost()) return;
          if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
            event.preventDefault();
            onClose?.();
            return;
          }
          trapOverlayTab(event, modalRef.current);
        }}
      >
        <div className="nx-modal-header">
          <h2 id={titleId} ref={headingRef} tabIndex={-1} className="nx-e2ee-title">{title}</h2>
        </div>
        <div className="nx-modal-body nx-e2ee-body"><OpenSignIn.Provider value={leaveToSignIn}>{children}</OpenSignIn.Provider></div>
        <div className="nx-modal-footer">{footer}</div>
      </div>
    </div>,
    document.body,
  );
}
