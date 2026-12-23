// @vitest-environment jsdom
import { act } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { flush, mount, type MountedView } from "../reactTestUtils";

const env = vi.hoisted(() => ({ WEB: false, call: vi.fn() }));
vi.mock("../../../ipc/env", async (original) => ({
  ...(await original<typeof import("../../../ipc/env")>()),
  get WEB() {
    return env.WEB;
  },
}));
vi.mock("../../../ipc/commands", () => ({ call: env.call }));

import { QrScanPanel } from "../../../features/qr/QrScanPanel";
import { openCameraSettings, qrScanUnsupportedReason, scanQrCode } from "../../../features/qr/qrScan";

const SECRET = "NXPAIR0123456789SECRET";
const PHONE = { userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)", platform: "iPhone", maxTouchPoints: 5 };
const IPAD = { userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", platform: "MacIntel", maxTouchPoints: 5 };
const MAC = { userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", platform: "MacIntel", maxTouchPoints: 0 };
const ANDROID = { userAgent: "Mozilla/5.0 (Linux; Android 16; Pixel Fold)", platform: "Linux aarch64", maxTouchPoints: 5 };

const android = { scanQr: vi.fn(), openAppSettings: vi.fn() };
let consoleSpies: { mock: unknown }[] = [];
let mounted: MountedView | undefined;

function device(signals: { userAgent: string; platform: string; maxTouchPoints: number }): void {
  for (const [name, value] of Object.entries(signals)) Object.defineProperty(navigator, name, { value, configurable: true });
  const host = window as unknown as { wails?: unknown };
  if (signals === ANDROID) host.wails = android;
  else delete host.wails;
}

beforeEach(() => {
  env.WEB = false;
  env.call.mockReset();
  android.scanQr.mockReset();
  android.openAppSettings.mockReset();
  device(PHONE);
  consoleSpies = (["log", "info", "warn", "error", "debug"] as const).map((name) => vi.spyOn(console, name));
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  for (const spy of consoleSpies) expect(spy).not.toHaveBeenCalled();
  vi.restoreAllMocks();
});

describe("scanQrCode", () => {
  it.each([
    ["an iPhone", PHONE],
    ["an iPad", IPAD],
  ])("scans over IPC on %s and passes the texts of the scanner", async (_name, signals) => {
    device(signals);
    env.call.mockResolvedValue({ kind: "scanned", text: SECRET });
    await expect(scanQrCode()).resolves.toEqual({ kind: "scanned", text: SECRET });
    expect(env.call).toHaveBeenCalledWith("qr_scan", { hint: expect.any(String), cancel: "Cancel", unavailable: expect.any(String) });
  });

  it("scans through the app shell on Android", async () => {
    device(ANDROID);
    android.scanQr.mockResolvedValue({ kind: "scanned", text: SECRET });
    await expect(scanQrCode()).resolves.toEqual({ kind: "scanned", text: SECRET });
    expect(android.scanQr).toHaveBeenCalledWith(expect.objectContaining({ cancel: "Cancel" }));
    expect(env.call).not.toHaveBeenCalled();
  });

  it.each(["cancelled", "permission-denied", "permission-blocked", "permission-restricted", "no-camera", "failed"])("passes %s on", async (kind) => {
    env.call.mockResolvedValue({ kind, text: SECRET });
    await expect(scanQrCode()).resolves.toEqual({ kind });
  });

  it.each([
    ["the first refusal", { rationaleBefore: false, rationaleAfter: true, elapsedMs: 3000 }, "permission-denied"],
    ["a dismissed first dialog", { rationaleBefore: false, rationaleAfter: false, elapsedMs: 3000 }, "permission-denied"],
    ["the second refusal", { rationaleBefore: true, rationaleAfter: false, elapsedMs: 3000 }, "permission-blocked"],
    ["a dismissed second dialog", { rationaleBefore: true, rationaleAfter: true, elapsedMs: 3000 }, "permission-denied"],
    ["an answer without a dialog", { rationaleBefore: false, rationaleAfter: false, elapsedMs: 80 }, "permission-blocked"],
  ])("tells on Android whether the system asks again after %s", async (_name, facts, kind) => {
    device(ANDROID);
    android.scanQr.mockResolvedValue({ kind: "permission-denied", ...facts });
    await expect(scanQrCode()).resolves.toEqual({ kind });
  });

  it.each([null, undefined, "text", { kind: "other" }, { kind: "scanned" }, { kind: "scanned", text: 5 }])("treats the answer %j as a failure", async (answer) => {
    env.call.mockResolvedValue(answer);
    await expect(scanQrCode()).resolves.toEqual({ kind: "failed" });
  });

  it("does not pass an error on, which could carry the text", async () => {
    env.call.mockRejectedValue(new Error(SECRET));
    await expect(scanQrCode()).resolves.toEqual({ kind: "failed" });
  });

  it("starts nothing on a desktop, in the browser or in an app shell without a scanner", async () => {
    device(MAC);
    const desktop = qrScanUnsupportedReason();
    await expect(scanQrCode()).resolves.toEqual({ kind: "unsupported", reason: desktop });
    await expect(openCameraSettings()).resolves.toBe(false);

    // A browser on a phone, too.
    device(ANDROID);
    env.WEB = true;
    const browser = qrScanUnsupportedReason();
    expect(browser).not.toBe(desktop);
    await expect(scanQrCode()).resolves.toEqual({ kind: "unsupported", reason: browser });
    await expect(openCameraSettings()).resolves.toBe(false);

    env.WEB = false;
    delete (window as unknown as { wails?: unknown }).wails;
    await expect(scanQrCode()).resolves.toMatchObject({ kind: "unsupported" });
    expect(env.call).not.toHaveBeenCalled();
    expect(android.scanQr).not.toHaveBeenCalled();
    expect(android.openAppSettings).not.toHaveBeenCalled();
  });
});

describe("QrScanPanel", () => {
  const onScanned = vi.fn();
  const onContinue = vi.fn();

  function show(): HTMLElement {
    onScanned.mockReset();
    onContinue.mockReset();
    mounted = mount(<QrScanPanel onScanned={onScanned} onContinueWithoutCamera={onContinue} />);
    return mounted.container;
  }
  const button = (name: string) => [...mounted!.container.querySelectorAll("button")].find((item) => item.textContent === name);
  async function press(name: string): Promise<void> {
    act(() => button(name)!.click());
    await flush();
  }

  it("asks for nothing before the tap and hands the text to the caller only", async () => {
    const container = show();
    await flush();
    expect(env.call).not.toHaveBeenCalled();
    env.call.mockResolvedValue({ kind: "scanned", text: SECRET });
    await press("Scan QR code");
    expect(onScanned).toHaveBeenCalledExactlyOnceWith(SECRET);
    expect(container.innerHTML).not.toContain(SECRET);
  });

  it.each([
    ["cancelled", true, false],
    ["permission-denied", true, false],
    ["permission-blocked", true, true],
    ["permission-restricted", false, false],
    ["no-camera", false, false],
    ["failed", true, false],
  ])("explains %s and always offers the way without a camera", async (kind, canRetry, canOpenSettings) => {
    const container = show();
    env.call.mockResolvedValue({ kind });
    await press("Scan QR code");
    expect(container.querySelector("[role='alert'], [role='status']")!.textContent).not.toBe("");
    expect(button("Scan QR code") !== undefined).toBe(canRetry);
    expect(button("Open settings") !== undefined).toBe(canOpenSettings);
    await press("Continue without a camera");
    expect(onContinue).toHaveBeenCalledOnce();
    expect(onScanned).not.toHaveBeenCalled();
  });

  it("opens the system settings and says when they did not open", async () => {
    const container = show();
    env.call.mockResolvedValue({ kind: "permission-blocked" });
    await press("Scan QR code");
    env.call.mockResolvedValue(true);
    await press("Open settings");
    expect(env.call).toHaveBeenLastCalledWith("qr_open_settings");
    expect(container.textContent).not.toContain("did not open");
    env.call.mockResolvedValue(false);
    await press("Open settings");
    expect(container.textContent).toContain("did not open");
  });

  it("drops the text when the flow was closed during the scan", async () => {
    show();
    let answer: (value: unknown) => void = () => {};
    env.call.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    await press("Scan QR code");
    expect(button("Scanning…")!.disabled).toBe(true);
    mounted!.unmount();
    mounted = undefined;
    answer({ kind: "scanned", text: SECRET });
    await flush();
    expect(onScanned).not.toHaveBeenCalled();
  });

  it("offers a desktop the other way and a browser only the reason", () => {
    device(MAC);
    show();
    expect(button("Scan QR code")).toBeUndefined();
    expect(button("Continue without a camera")).toBeDefined();
    mounted!.unmount();
    env.WEB = true;
    const container = show();
    expect(container.querySelector("button")).toBeNull();
    expect(container.querySelector("[role='status']")!.textContent).toContain("browser");
  });
});
