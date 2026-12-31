import { describe, expect, it } from "vitest";
import {
  IMAGE_ZOOMS,
  PDF_MAX_FIT_WIDTH,
  PDF_MIN_ZOOM,
  PDF_ZOOMS,
  anchoredScroll,
  clampZoom,
  computeFitScale,
  computeFitWidthScale,
  stepZoom,
  wheelZoomFactor,
} from "../../features/files/viewerZoom";

describe("viewerZoom helpers", () => {
  it("computes fit scale without upscaling small images", () => {
    expect(computeFitScale(524, 524, 2000, 1000)).toBeCloseTo(0.25, 4);
    expect(computeFitScale(524, 324, 1000, 1000)).toBeCloseTo(0.3, 4);
    expect(computeFitScale(800, 600, 200, 150)).toBe(1);
    expect(computeFitScale(0, 0, 200, 150)).toBe(1);
  });

  it("computes PDF fit-width scale clamped between min and max fit width", () => {
    expect(computeFitWidthScale(384, 600)).toBeCloseTo(0.6, 4);
    expect(computeFitWidthScale(100, 1000)).toBe(PDF_MIN_ZOOM);
    expect(computeFitWidthScale(3000, 600)).toBe(PDF_MAX_FIT_WIDTH);
    expect(computeFitWidthScale(0, 600)).toBe(1);
  });

  it("steps cleanly from intermediate fit scales", () => {
    expect(stepZoom(0.32, 1, IMAGE_ZOOMS)).toBe(0.5);
    expect(stepZoom(0.32, -1, IMAGE_ZOOMS)).toBe(0.25);
    expect(stepZoom(0.1, -1, IMAGE_ZOOMS)).toBe(0.1);
    expect(stepZoom(8, 1, IMAGE_ZOOMS)).toBe(8);
    expect(stepZoom(0.6, 1, PDF_ZOOMS)).toBe(0.75);
    expect(stepZoom(0.6, -1, PDF_ZOOMS)).toBe(0.5);
  });

  it("keeps the anchor point stationary when computing anchored scroll", () => {
    // Viewport offset 200 with scroll 100 -> content point 300 at 1x -> 600 at 2x -> new scroll 400.
    expect(anchoredScroll(100, 200, 1, 2)).toBeCloseTo(400, 4);
    expect(anchoredScroll(400, 200, 2, 1)).toBeCloseTo(100, 4);
    expect(anchoredScroll(0, 100, 2, 0.5)).toBe(0);
  });

  it("converts wheel deltas into bounded zoom factors", () => {
    expect(wheelZoomFactor(-50)).toBeGreaterThan(1);
    expect(wheelZoomFactor(50)).toBeLessThan(1);
    expect(wheelZoomFactor(-10000)).toBeCloseTo(wheelZoomFactor(-120), 6);
    expect(clampZoom(Number.NaN, 0.1, 8)).toBe(1);
  });
});
