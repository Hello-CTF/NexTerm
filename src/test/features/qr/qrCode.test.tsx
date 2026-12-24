// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { QrCode } from "../../../features/qr/QrCode";
import { encodeQr } from "../../../features/qr/qrEncode";
import { mount, type MountedView } from "../reactTestUtils";
import { readQr } from "./readQr";

// The shape of the longest approval code: internal/e2ee Invite.Text with a request id of 64 bytes.
const SECRET = `NXPAIR${"0123456789ABCDEFGHJKMNPQRSTVWXYZ".repeat(6).slice(0, 167)}`;

let mounted: MountedView | undefined;
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.restoreAllMocks();
});

// Paints the drawing onto a grid of modules, as the browser does.
function painted(svg: SVGSVGElement): boolean[][] {
  const size = Number(svg.getAttribute("viewBox")!.split(" ")[2]);
  const grid = Array.from({ length: size }, () => new Array<boolean>(size).fill(false));
  for (const [, x, y, width] of svg.querySelector("path")!.getAttribute("d")!.matchAll(/M(\d+) (\d+)h(\d+)v1H\d+z/g)) {
    for (let i = 0; i < Number(width); i += 1) grid[Number(y)][Number(x) + i] = true;
  }
  return grid;
}

describe("encodeQr", () => {
  it.each([
    ["alphanumeric, version 1", "HELLO WORLD"],
    ["alphanumeric, version 2", "A".repeat(38)],
    ["an approval code", SECRET],
    ["bytes, version 1", "nexterm"],
    ["other scripts", "终端 émoji 🔑"],
    ["bytes, version 5", "a".repeat(84)],
    ["version information, version 7", "b".repeat(122)],
    ["blocks of two lengths, version 8", "c".repeat(152)],
    ["a long length field, version 10", "d".repeat(210)],
  ])("draws a code that reads back: %s", (_name, text) => {
    expect(readQr(encodeQr(text))).toBe(text);
  });

  it("refuses a text that does not fit without repeating it", () => {
    const long = "secret".repeat(200);
    expect(() => encodeQr(long)).toThrow(RangeError);
    try {
      encodeQr(long);
    } catch (error) {
      expect(String(error)).not.toContain("secretsecret");
    }
  });
});

describe("QrCode", () => {
  it("shows the payload dark on light with a quiet zone and an accessible name", () => {
    mounted = mount(<QrCode payload={SECRET} label="Approval code" />);
    const svg = mounted.container.querySelector("svg")!;
    expect(svg.getAttribute("role")).toBe("img");
    expect(svg.getAttribute("aria-label")).toBe("Approval code");
    expect(svg.querySelector("rect")!.getAttribute("fill")).toBe("#fff");
    expect(svg.querySelector("path")!.getAttribute("fill")).toBe("#000");
    const grid = painted(svg);
    const quiet = grid.flatMap((row, y) => row.filter((_, x) => Math.min(x, y, grid.length - 1 - x, grid.length - 1 - y) < 4));
    expect(quiet).not.toContain(true);
    expect(readQr(grid.slice(4, -4).map((row) => row.slice(4, -4)))).toBe(SECRET);
  });

  it("keeps the payload out of the page text, the attributes, storage, the address and the console", () => {
    const calls = (["log", "info", "warn", "error", "debug"] as const).map((name) => vi.spyOn(console, name));
    mounted = mount(<QrCode payload={SECRET} label="Approval code" />);
    expect(document.documentElement.outerHTML).not.toContain(SECRET);
    expect(JSON.stringify({ ...window.localStorage }) + JSON.stringify({ ...window.sessionStorage })).not.toContain(SECRET);
    expect(window.location.href).not.toContain(SECRET);
    for (const call of calls) expect(call).not.toHaveBeenCalled();
  });

  it("says so when the payload does not fit, without showing it", () => {
    mounted = mount(<QrCode payload={"secret".repeat(200)} label="Approval code" />);
    expect(mounted.container.querySelector("svg")).toBeNull();
    expect(mounted.container.querySelector("[role='alert']")).not.toBeNull();
    expect(mounted.container.innerHTML).not.toContain("secretsecret");
  });
});
