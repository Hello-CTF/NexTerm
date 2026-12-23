import { describe, expect, it } from "vitest";
import { WheelAccumulator } from "../../features/remote/wheelSteps";

const wheel = (init: { deltaX?: number; deltaY?: number; deltaMode?: number; wheelDeltaX?: number; wheelDeltaY?: number; isTrusted?: boolean }) => ({
  deltaX: 0,
  deltaY: 0,
  deltaMode: 0,
  isTrusted: true,
  ...init,
});

describe("WheelAccumulator", () => {
  it("sends one step per mouse notch whatever distance the browser reports for it", () => {
    const wheels = new WheelAccumulator();
    expect(wheels.add(wheel({ deltaY: 100, wheelDeltaY: -120 }))).toEqual({ vertical: true, steps: -1 });
    expect(wheels.add(wheel({ deltaY: -53, wheelDeltaY: 120 }))).toEqual({ vertical: true, steps: 1 });
    expect(wheels.add(wheel({ deltaX: 100, wheelDeltaX: -120 }))).toEqual({ vertical: false, steps: 1 });
  });

  it("loses no trackpad distance", () => {
    const wheels = new WheelAccumulator();
    let steps = 0;
    for (let i = 0; i < 100; i += 1) steps += wheels.add(wheel({ deltaY: 7, wheelDeltaY: -21 }))?.steps ?? 0;
    expect(steps).toBe(-Math.trunc(2100 / 120));
  });

  it("starts from zero when the direction turns", () => {
    const wheels = new WheelAccumulator();
    expect(wheels.add(wheel({ deltaY: 39 }))).toBeNull();
    expect(wheels.add(wheel({ deltaY: -40 }))).toEqual({ vertical: true, steps: 1 });
  });

  it("follows the dominant direction only", () => {
    const wheels = new WheelAccumulator();
    for (let i = 0; i < 20; i += 1) expect(wheels.add(wheel({ deltaX: 5, deltaY: 40 }))?.vertical).toBe(true);
    expect(wheels.add(wheel({ deltaX: 40, deltaY: 5 }))).toEqual({ vertical: false, steps: 1 });
  });

  it("counts lines, pages and finger distances", () => {
    expect(new WheelAccumulator().add(wheel({ deltaY: 3, deltaMode: 1 }))).toEqual({ vertical: true, steps: -1 });
    expect(new WheelAccumulator().add(wheel({ deltaY: 1, deltaMode: 2 }))).toEqual({ vertical: true, steps: -1 });
    expect(new WheelAccumulator().add(wheel({ deltaY: 40, wheelDeltaY: -40, isTrusted: false }))).toEqual({ vertical: true, steps: -1 });
  });

  it("limits a violent flick instead of queueing it", () => {
    const wheels = new WheelAccumulator();
    expect(wheels.add(wheel({ deltaY: 100000 }))).toEqual({ vertical: true, steps: -10 });
    expect(wheels.add(wheel({ deltaY: 0 }))).toBeNull();
  });
});
