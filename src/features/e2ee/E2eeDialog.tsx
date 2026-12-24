import { useContext, useEffect, useId, useRef, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { useCoarsePointer } from "../../app/shell";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { t } from "../../i18n";
import { AccountMoved, SIGNED_OUT } from "./accountMoved";
import { encryptionStateText } from "./e2eeText";
import { OpenSignIn } from "./openSignIn";
import "./e2ee.css";

function MovedText({ state }: { state: string }) {
  const signedOut = state === SIGNED_OUT;
  const { text, next } = encryptionStateText(state);
  return (
    <div className="flex flex-col gap-2" role="status">
      <p className="text-amber-300">{signedOut ? t("This device is no longer signed in to the account, so this cannot go on here.") : t("The account changed while this window was open, so this cannot go on here.")}</p>
      {signedOut ? null : state === "" ? <p>{t("The account is not end-to-end encrypted now.")}</p> : <><p>{text}</p>{next && <p>{next}</p>}</>}
      <p className="nx-hint">{t("Close this window and continue in the settings.")}</p>
    </div>
  );
}

/**
 * The window of every flow around an encrypted account. A click beside it does not close it, because that would end an
 * approval or drop a new key. When `step` changes, the focus moves to the field marked data-autofocus, or to the
 * heading, which a screen reader then announces: a button that approves something never gets the focus by itself.
 */
export function E2eeDialog({
  title,
  step: ownStep,
  wide = false,
  settled = false,
  done,
  onClose,
  footer: ownFooter,
  children,
}: {
  title: string;
  step: string;
  wide?: boolean;
  /** Shows a result, or a change whose outcome is not known. That stays on screen when the state of the account changes. */
  settled?: boolean;
  /** What the window has already done; it stays readable when the window cannot go on. */
  done?: ReactNode;
  /** Escape and the back gesture; null while closing is not possible. */
  onClose: (() => void) | null;
  footer: ReactNode;
  children: ReactNode;
}) {
  const titleId = useId();
  const state = useContext(AccountMoved);
  // Something that runs still brings its own result.
  const moved = state !== null && !settled && onClose !== null;
  const step = moved ? "account-moved" : ownStep;
  const footer = moved ? <button type="button" className="nx-btn nx-btn-primary" onClick={onClose}>{t("Close")}</button> : ownFooter;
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
        <div className="nx-modal-body nx-e2ee-body"><OpenSignIn.Provider value={leaveToSignIn}>{moved ? <>{done}<MovedText state={state} /></> : children}</OpenSignIn.Provider></div>
        <div className="nx-modal-footer">{footer}</div>
      </div>
    </div>,
    document.body,
  );
}
