// Turns browser wheel events into whole RDP wheel steps.
//
// RDP counts rotation in units of 120 per wheel notch and carries at most 255 of them in one event. Servers differ in
// what they do with a fraction of a notch: Windows scrolls a little, some drop it, some scroll a whole notch for every
// event. A trackpad reports many small distances, so they are added up here and only whole notches are sent, which
// every server treats alike.

export const WHEEL_STEP_UNITS = 120;
// Browsers report 120 units for 40 CSS pixels; used where the event does not carry its own units.
const UNITS_PER_PIXEL = 3;
const UNITS_PER_LINE = 40;
// One event never sends more than this many steps; the rest of a violent flick is dropped instead of queued.
const MAX_STEPS_PER_EVENT = 10;

// steps is positive for up and right, as RDP counts them.
export interface WheelSteps {
  vertical: boolean;
  steps: number;
}

type WheelInput = Pick<WheelEvent, "deltaX" | "deltaY" | "deltaMode" | "isTrusted"> & { wheelDeltaX?: number; wheelDeltaY?: number };

// unitsOf returns the rotation in RDP units, positive down and right, as the DOM counts them.
function unitsOf(event: WheelInput, vertical: boolean): number {
  const delta = vertical ? event.deltaY : event.deltaX;
  // The browser's own count knows the device, so one mouse notch is 120 whatever distance the page would scroll.
  // Events the touch layer creates carry a finger distance only; browsers fill this field in differently for them.
  const native = vertical ? event.wheelDeltaY : event.wheelDeltaX;
  if (event.isTrusted && native) return -native;
  if (event.deltaMode === 1) return delta * UNITS_PER_LINE;
  if (event.deltaMode === 2) return delta * WHEEL_STEP_UNITS;
  return delta * UNITS_PER_PIXEL;
}

export class WheelAccumulator {
  private rest = { x: 0, y: 0 };

  // Only the dominant direction counts, so a vertical two-finger scroll does not drift sideways.
  add(event: WheelInput): WheelSteps | null {
    const x = unitsOf(event, false);
    const y = unitsOf(event, true);
    if (!Number.isFinite(x) || !Number.isFinite(y) || (x === 0 && y === 0)) return null;
    const vertical = Math.abs(y) >= Math.abs(x);
    const axis = vertical ? "y" : "x";
    const units = vertical ? y : x;
    // Turning around starts from zero, so the new direction responds at once.
    const total = (this.rest[axis] * units < 0 ? 0 : this.rest[axis]) + units;
    const whole = Math.trunc(total / WHEEL_STEP_UNITS);
    this.rest[axis] = total - whole * WHEEL_STEP_UNITS;
    if (whole === 0) return null;
    const steps = Math.max(-MAX_STEPS_PER_EVENT, Math.min(MAX_STEPS_PER_EVENT, whole));
    return { vertical, steps: vertical ? -steps : steps };
  }
}
