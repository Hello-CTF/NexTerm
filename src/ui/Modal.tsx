import { useEffect, useRef, type HTMLAttributes, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "./DialogHost";

type ModalProps = Omit<HTMLAttributes<HTMLDivElement>, "onClick" | "onKeyDown" | "tabIndex"> & {
  /** Escape, Android back and a click beside the dialog; null while it cannot be closed. */
  onClose: (() => void) | null;
  /** False where a stray click must not close the dialog, such as one that holds typed text. */
  closeOnBackdrop?: boolean;
  /** Defaults to the first control; gets the dialog's element. */
  initialFocus?: (dialog: HTMLElement | null) => HTMLElement | null;
  selectInitial?: boolean;
};

/**
 * The shell of a modal dialog: the overlay, focus in and back, the Tab trap, Escape and the inert background. The
 * caller gives the size as className, a name (aria-label or aria-labelledby) and the content, and wraps it in a
 * portal where the dialog must leave its parent.
 */
export function Modal({ onClose, closeOnBackdrop = true, initialFocus, selectInitial, role = "dialog", className = "", children, ...rest }: ModalProps) {
  const ref = useRef<HTMLDivElement>(null);
  const layer = useOverlayFocus(true, ref, { initialFocus: initialFocus && (() => initialFocus(ref.current)), selectInitial });
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  // The focus falls to the page when the focused button is disabled or removed; Escape has to work then too.
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      const target = event.target;
      if (target instanceof Node && target !== document.body && target !== document.documentElement) {
        // The dialog itself handles the key; any other element belongs to a layer that is not this dialog.
        if (ref.current?.contains(target) || !ref.current?.closest(".nx-overlay")?.contains(target)) return;
      }
      if (event.key !== "Escape" || event.repeat || isImeKeyEvent(event) || !layer.isTopmost()) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      onCloseRef.current?.();
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [layer]);

  const onKeyDown = (event: ReactKeyboardEvent) => {
    event.stopPropagation();
    if (!layer.isTopmost()) return;
    if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
      // A control inside that used Escape itself, such as the search panel of an editor, keeps the dialog open.
      if (event.defaultPrevented) return;
      event.preventDefault();
      onClose?.();
      return;
    }
    trapOverlayTab(event, ref.current);
  };

  return (
    <div
      className="nx-overlay"
      onClick={(event) => {
        event.stopPropagation();
        if (closeOnBackdrop) onClose?.();
      }}
    >
      <div
        {...rest}
        ref={ref}
        className={`nx-modal ${className}`}
        role={role}
        aria-modal="true"
        tabIndex={-1}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={onKeyDown}
      >
        {children}
      </div>
    </div>
  );
}
