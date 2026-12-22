import { useUi } from "./store";

// A disabled control gets no click, and its title only shows on hover, so with a finger it stays silent about why it
// is disabled. Tapping one shows its data-disabled-reason, or a title that says more than the control's name.

const TAP_SLOP_PX = 10;
const DISABLED = ":disabled, [aria-disabled='true']";

/** The props of a control that is disabled for a reason the user should be able to read, with a mouse or a finger. */
export function disabledReasonProps(enabled: boolean, reason: string): { disabled: boolean; title?: string; "data-disabled-reason"?: string } {
  return enabled ? { disabled: false } : { disabled: true, title: reason, "data-disabled-reason": reason };
}

function reasonOf(control: HTMLElement): string {
  if (!control.isConnected || !control.matches(DISABLED)) return "";
  const given = control.dataset.disabledReason;
  if (given) return given;
  // "Redo (Ctrl+Y)" only repeats what the control is called.
  const title = control.title.trim();
  const name = (control.getAttribute("aria-label") ?? control.textContent ?? "").trim();
  return name !== "" && title.toLowerCase().startsWith(name.toLowerCase()) ? "" : title;
}

function explainedControl(x: number, y: number): HTMLElement | null {
  const control = document.elementFromPoint(x, y)?.closest<HTMLElement>("[data-disabled-reason], button[title], [aria-disabled][title]");
  return control && reasonOf(control) ? control : null;
}

/** Shows the reason of a disabled control when it is tapped; returns the uninstall function. */
export function installDisabledReasonTap(): () => void {
  let start: { x: number; y: number; control: HTMLElement } | null = null;
  // A disabled button swallows clicks, and engines differ in what else it lets through, so the press is followed by
  // touch and the control looked up by position.
  const onStart = (event: TouchEvent) => {
    const touch = event.touches[0];
    const control = event.touches.length === 1 && touch ? explainedControl(touch.clientX, touch.clientY) : null;
    start = control && touch ? { x: touch.clientX, y: touch.clientY, control } : null;
  };
  const onEnd = (event: TouchEvent) => {
    const began = start;
    start = null;
    const touch = event.changedTouches[0];
    if (!began || !touch || Math.hypot(touch.clientX - began.x, touch.clientY - began.y) > TAP_SLOP_PX) return;
    const reason = reasonOf(began.control);
    if (reason) useUi.getState().pushToast("info", reason);
  };
  const onCancel = () => {
    start = null;
  };
  const options = { capture: true, passive: true } as const;
  window.addEventListener("touchstart", onStart, options);
  window.addEventListener("touchend", onEnd, options);
  window.addEventListener("touchcancel", onCancel, options);
  return () => {
    window.removeEventListener("touchstart", onStart, options);
    window.removeEventListener("touchend", onEnd, options);
    window.removeEventListener("touchcancel", onCancel, options);
  };
}
