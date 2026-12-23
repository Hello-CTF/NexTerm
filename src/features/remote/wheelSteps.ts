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
// The browser's own count (wheelDelta) is 120 per notch of a mouse wheel, whatever distance the page would scroll, and
// high-resolution wheels split it into parts. Other devices fill it differently, which shows in the units per pixel:
// macOS trackpads have 3 like UNITS_PER_PIXEL, Chromium touchpads elsewhere 1, WebKitGTK touchpads on Wayland 48, and
// Chromium reports a whole notch for every small step of a pinch.
// The count is a whole number, so a match with a distance is within one unit.
const matches = (count: number, distance: number) => Math.abs(Math.abs(count) - Math.abs(distance)) <= 1;
// A slow notch in Chrome on macOS is a whole notch over 4 pixels.
const NOTCH_MAX_RATIO = 40;
const PART_MAX_RATIO = 12;
// A pinch arrives as Ctrl+wheel with a few pixels; a real wheel turned with Ctrl held reports far more.
const CTRL_MAX_RATIO = 4;
// WKWebView reports a slowly turned mouse wheel as a few pixels per notch, and a gentle scroll should not seem dead. So
// the start of a gesture, and an event that stands alone, send a step at once. A trackpad reports every few
// milliseconds; events further apart are wheel notches.
const START_UNITS = 12;
const LONE_EVENT_MS = 80;
const PAUSE_MS = 200;
// One event never sends more than this many steps; the rest of a violent flick is dropped instead of queued.
const MAX_STEPS_PER_EVENT = 10;

// steps is positive for up and right, as RDP counts them.
export interface WheelSteps {
  vertical: boolean;
  steps: number;
}

type WheelInput = Pick<WheelEvent, "deltaX" | "deltaY" | "deltaMode" | "ctrlKey" | "isTrusted" | "timeStamp"> & { wheelDeltaX?: number; wheelDeltaY?: number };

interface Rotation {
  // In RDP units, positive down and right, as the DOM counts them.
  units: number;
  // Taken from the browser's count of a mouse wheel, so it is exact.
  counted: boolean;
}

function rotationOf(event: WheelInput, vertical: boolean): Rotation {
  const delta = vertical ? event.deltaY : event.deltaX;
  if (event.deltaMode === 1) return { units: delta * UNITS_PER_LINE, counted: false };
  if (event.deltaMode === 2) return { units: delta * WHEEL_STEP_UNITS, counted: false };
  // Events the touch layer creates carry a distance only.
  const native = (event.isTrusted && (vertical ? event.wheelDeltaY : event.wheelDeltaX)) || 0;
  const ratio = Math.abs(native / delta);
  const notches = native % WHEEL_STEP_UNITS === 0;
  const limit = event.ctrlKey ? CTRL_MAX_RATIO : notches ? NOTCH_MAX_RATIO : PART_MAX_RATIO;
  // Notches of any length count, also the long ones of a wheel set to scroll many lines.
  if (native !== 0 && ratio <= limit && (notches || !matches(native, delta))) {
    return { units: -native, counted: !matches(native, delta * UNITS_PER_PIXEL) };
  }
  return { units: delta * UNITS_PER_PIXEL, counted: false };
}

export class WheelAccumulator {
  private rest = 0;
  private vertical = true;
  private started = false;
  private last = Number.NEGATIVE_INFINITY;

  // Only the dominant direction counts, so a vertical two-finger scroll does not drift sideways.
  add(event: WheelInput): WheelSteps | null {
    const x = rotationOf(event, false);
    const y = rotationOf(event, true);
    if (!Number.isFinite(x.units) || !Number.isFinite(y.units) || (x.units === 0 && y.units === 0)) return null;
    const vertical = Math.abs(y.units) >= Math.abs(x.units);
    const { units, counted } = vertical ? y : x;
    const gap = event.timeStamp - this.last;
    if (gap > PAUSE_MS) {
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
    const atOnce = (!this.started && Math.abs(total) >= START_UNITS) || (gap > LONE_EVENT_MS && Math.abs(units) >= START_UNITS);
    if (whole === 0 && atOnce && !counted && event.isTrusted && !event.ctrlKey) {
      whole = Math.sign(total);
      this.rest = 0;
    }
    if (whole === 0) return null;
    this.started = true;
    const steps = Math.max(-MAX_STEPS_PER_EVENT, Math.min(MAX_STEPS_PER_EVENT, whole));
    return { vertical, steps: vertical ? -steps : steps };
  }
}
