import { describe, expect, it } from "vitest";
import { WheelAccumulator } from "../../features/remote/wheelSteps";

type Init = { deltaX?: number; deltaY?: number; deltaMode?: number; wheelDeltaX?: number; wheelDeltaY?: number; ctrlKey?: boolean; isTrusted?: boolean; timeStamp?: number };
const wheel = (init: Init) => ({ deltaX: 0, deltaY: 0, deltaMode: 0, ctrlKey: false, isTrusted: true, timeStamp: 0, ...init });

// total sends count equal events, 16 ms apart unless told otherwise, and adds up the steps.
function total(count: number, init: Init, gap = 16): number {
  const wheels = new WheelAccumulator();
  let steps = 0;
  for (let i = 0; i < count; i += 1) steps += wheels.add(wheel({ ...init, timeStamp: i * gap }))?.steps ?? 0;
  return steps;
}

describe("WheelAccumulator", () => {
  it("sends one step per mouse notch whatever distance the browser reports for it", () => {
    // Chromium on Windows and Linux, WebView2 with another line setting, Chrome on macOS, WebKitGTK.
    for (const [deltaY, wheelDeltaY] of [[100, -120], [53, -120], [33, -120], [4, -120], [40, -120], [133.3, -120], [333, -120]]) {
      expect(total(1, { deltaY, wheelDeltaY })).toBe(-1);
      expect(total(5, { deltaY, wheelDeltaY })).toBe(-5);
    }
    expect(new WheelAccumulator().add(wheel({ deltaX: 100, wheelDeltaX: -120 }))).toEqual({ vertical: false, steps: 1 });
    expect(new WheelAccumulator().add(wheel({ deltaY: -100, wheelDeltaY: 120 }))).toEqual({ vertical: true, steps: 1 });
  });

  it("scrolls a touchpad by distance on every engine", () => {
    // 250 px each: macOS counts 3 units per pixel, Chromium elsewhere 1, WebKitGTK on Wayland 48.
    for (const unitsPerPixel of [3, 1, 48]) {
      const steps = total(20, { deltaY: 12.5, wheelDeltaY: -12.5 * unitsPerPixel });
      expect(steps).toBeLessThanOrEqual(-6);
      expect(steps).toBeGreaterThanOrEqual(-7);
    }
  });

  it("does not turn a pinch into a burst of notches", () => {
    expect(total(10, { deltaY: -2.5, wheelDeltaY: 120, ctrlKey: true })).toBe(0);
    expect(total(1, { deltaY: 100, wheelDeltaY: -120, ctrlKey: true })).toBe(-1);
  });

  it("answers every notch of a mouse wheel that macOS reports as a few pixels", () => {
    for (const gap of [400, 250, 150, 100]) expect(total(20, { deltaY: 4, wheelDeltaY: -12 }, gap)).toBe(-20);
    expect(total(20, { deltaY: 5.2, wheelDeltaY: -15 }, 150)).toBe(-20);
  });

  it("adds the parts of a high-resolution mouse wheel up to its notches", () => {
    // Eight or four events per notch, 100 px or 85 px each.
    for (const [parts, deltaY, wheelDeltaY] of [[8, 12.5, -15], [4, 25, -30], [8, 10.625, -15], [8, 16.7, -15]]) {
      expect(total(parts, { deltaY, wheelDeltaY })).toBe(-1);
      expect(total(parts * 5, { deltaY, wheelDeltaY })).toBe(-5);
      expect(total(parts * 2, { deltaY, wheelDeltaY }, 100)).toBe(-2);
    }
  });

  it("sends nothing extra for the small movement at the start of a touch pinch", () => {
    expect(total(3, { deltaY: 4, isTrusted: false })).toBe(0);
  });

  it("ignores a resting finger", () => {
    expect(total(3, { deltaY: 1, wheelDeltaY: -3 })).toBe(0);
  });

  it("starts from zero when the direction turns", () => {
    const wheels = new WheelAccumulator();
    expect(wheels.add(wheel({ deltaY: 40 }))?.steps).toBe(-1);
    expect(wheels.add(wheel({ deltaY: 39 }))).toBeNull();
    expect(wheels.add(wheel({ deltaY: -39 }))).toBeNull();
    expect(wheels.add(wheel({ deltaY: -1 }))).toEqual({ vertical: true, steps: 1 });
  });

  it("follows the dominant direction only", () => {
    const wheels = new WheelAccumulator();
    for (let i = 0; i < 20; i += 1) expect(wheels.add(wheel({ deltaX: 5, deltaY: 40 }))?.vertical).toBe(true);
    expect(wheels.add(wheel({ deltaX: 40, deltaY: 5 }))).toEqual({ vertical: false, steps: 1 });
  });

  it("counts lines, pages and finger distances", () => {
    expect(total(1, { deltaY: 3, deltaMode: 1 })).toBe(-1);
    expect(total(1, { deltaY: 1, deltaMode: 2 })).toBe(-1);
    expect(total(3, { deltaY: 40, wheelDeltaY: -120, isTrusted: false })).toBe(-3);
  });

  it("limits a violent flick instead of queueing it", () => {
    const wheels = new WheelAccumulator();
    expect(wheels.add(wheel({ deltaY: 100000 }))).toEqual({ vertical: true, steps: -10 });
    expect(wheels.add(wheel({ deltaY: 0 }))).toBeNull();
  });
});
