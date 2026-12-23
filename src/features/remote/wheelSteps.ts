// Turns browser wheel events into whole RDP wheel steps.
//
// RDP counts rotation in units of 120 per wheel notch and carries at most 255 of them in one event. Servers differ in
// what they do with a fraction of a notch: Windows scrolls a little, some drop it, some scroll a whole notch for every
// event. A trackpad reports many small distances, so they are added up here and only whole notches are sent, which
// every server treats alike.

export const WHEEL_STEP_UNITS = 120;
// 40 CSS pixels of scrolling make one notch, about the distance a notch scrolls on the remote side.
const UNITS_PER_PIXEL = 3;
const UNITS_PER_LINE = 40;
// The browser's own count (wheelDelta) is 120 per notch of a mouse wheel, whatever distance the page would scroll.
// Other devices fill it differently: WebKitGTK reports 48 units per pixel for a touchpad, Chromium a whole notch for
// every step of a pinch. It is used only for whole notches that fit the reported distance.
const MAX_UNITS_PER_PIXEL = 12;
// A pinch arrives as Ctrl+wheel with a few pixels; a real wheel turned with Ctrl held reports far more.
const MAX_UNITS_PER_PIXEL_CTRL = 4;
// The first movement after a pause sends a step at once: macOS reports a slowly turned mouse wheel as a few pixels
// per notch, and a gentle scroll should not seem dead. Anything shorter than this is a resting finger.
const START_UNITS = 12;
const PAUSE_MS = 200;
// One event never sends more than this many steps; the rest of a violent flick is dropped instead of queued.
const MAX_STEPS_PER_EVENT = 10;

// steps is positive for up and right, as RDP counts them.
export interface WheelSteps {
  vertical: boolean;
  steps: number;
}

type WheelInput = Pick<WheelEvent, "deltaX" | "deltaY" | "deltaMode" | "ctrlKey" | "isTrusted" | "timeStamp"> & { wheelDeltaX?: number; wheelDeltaY?: number };

// unitsOf returns the rotation in RDP units, positive down and right, as the DOM counts them.
function unitsOf(event: WheelInput, vertical: boolean): number {
  const delta = vertical ? event.deltaY : event.deltaX;
  if (event.deltaMode === 1) return delta * UNITS_PER_LINE;
  if (event.deltaMode === 2) return delta * WHEEL_STEP_UNITS;
  // Events the touch layer creates carry a distance only.
  const native = (event.isTrusted && (vertical ? event.wheelDeltaY : event.wheelDeltaX)) || 0;
  const limit = event.ctrlKey ? MAX_UNITS_PER_PIXEL_CTRL : MAX_UNITS_PER_PIXEL;
  if (native !== 0 && native % WHEEL_STEP_UNITS === 0 && Math.abs(native) <= limit * Math.abs(delta)) return -native;
  return delta * UNITS_PER_PIXEL;
}

export class WheelAccumulator {
  private rest = 0;
  private vertical = true;
  private started = false;
  private last = Number.NEGATIVE_INFINITY;

  // Only the dominant direction counts, so a vertical two-finger scroll does not drift sideways.
  add(event: WheelInput): WheelSteps | null {
    const x = unitsOf(event, false);
    const y = unitsOf(event, true);
    if (!Number.isFinite(x) || !Number.isFinite(y) || (x === 0 && y === 0)) return null;
    const vertical = Math.abs(y) >= Math.abs(x);
    const units = vertical ? y : x;
    if (event.timeStamp - this.last > PAUSE_MS) {
      this.started = false;
      this.rest = 0;
    }
    this.last = event.timeStamp;
    // Another direction starts from zero, so what was left of the previous one does not count against it.
    if (vertical !== this.vertical || this.rest * units < 0) this.rest = 0;
    this.vertical = vertical;
    const total = this.rest + units;
    let whole = Math.trunc(total / WHEEL_STEP_UNITS);
    this.rest = total - whole * WHEEL_STEP_UNITS;
    if (whole === 0 && !this.started && Math.abs(total) >= START_UNITS) {
      whole = Math.sign(total);
      this.rest = 0;
    }
    if (whole === 0) return null;
    this.started = true;
    const steps = Math.max(-MAX_STEPS_PER_EVENT, Math.min(MAX_STEPS_PER_EVENT, whole));
    return { vertical, steps: vertical ? -steps : steps };
  }
}
