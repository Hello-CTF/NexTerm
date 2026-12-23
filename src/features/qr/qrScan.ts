// Scanning a QR code with the camera of a phone or tablet. The scanner is a native full-screen view: QrScanner.java in
// the Android app (reached through window.wails), internal/qrscan in the iPhone and iPad app (reached over IPC). The
// scanned text may be a one-time secret: it is returned to the caller only, and never logged or put into an error.

import { currentDeviceSignals, isAndroidDevice, isMobileDevice } from "../../app/device";
import { t } from "../../i18n";
import { call } from "../../ipc/commands";
import { WEB } from "../../ipc/env";

export type QrScanResult =
  | { kind: "scanned"; text: string }
  /** The user closed the scanner, or the app closed it. */
  | { kind: "cancelled" }
  /** Refused this time; the next scan asks again. */
  | { kind: "permission-denied" }
  /** The system no longer asks; only its settings can allow the camera (openCameraSettings). */
  | { kind: "permission-blocked" }
  /** A device policy or parental controls forbid the camera; the user cannot allow it here. */
  | { kind: "permission-restricted" }
  | { kind: "no-camera" }
  /** The camera could not be started. A camera in use by another app is shown in the scanner, which waits for it. */
  | { kind: "failed" }
  | { kind: "unsupported"; reason: string };

/** The texts of the native scanner; the app's language can differ from the system's. */
interface ScannerLabels {
  hint: string;
  cancel: string;
  unavailable: string;
}

interface AndroidScanner {
  scanQr: (labels: ScannerLabels) => Promise<unknown>;
  openAppSettings: () => Promise<unknown>;
}

// Android answers a request for a blocked permission at once, without a dialog. It reports the same "no rationale" when
// the user dismisses the first dialog, which takes a person longer than this.
const BLOCKED_ANSWER_MS = 600;

function androidScanner(): AndroidScanner | null {
  if (typeof window === "undefined") return null;
  const host = (window as unknown as { wails?: Partial<AndroidScanner> }).wails;
  return typeof host?.scanQr === "function" ? (host as AndroidScanner) : null;
}

/** Why this device cannot scan, or null where it can. It asks for nothing and starts nothing. */
export function qrScanUnsupportedReason(): string | null {
  if (WEB) return t("The browser version cannot scan QR codes. Use the NexTerm app on a phone or tablet.");
  const signals = currentDeviceSignals();
  if (!isMobileDevice(signals)) return t("QR codes can be scanned only in the NexTerm app on a phone or tablet.");
  if (isAndroidDevice(signals) && !androidScanner()) return t("This version of the app cannot scan QR codes.");
  return null;
}

function resultOf(answer: unknown): QrScanResult {
  const value = (answer ?? {}) as { kind?: unknown; text?: unknown; rationaleBefore?: unknown; rationaleAfter?: unknown; elapsedMs?: unknown };
  switch (value.kind) {
    case "scanned":
      return typeof value.text === "string" && value.text !== "" ? { kind: "scanned", text: value.text } : { kind: "failed" };
    case "permission-denied": {
      // Android reports the facts around its answer; iOS knows which of the two it is.
      const refusedForGood = value.rationaleBefore === true || (typeof value.elapsedMs === "number" && value.elapsedMs < BLOCKED_ANSWER_MS);
      return { kind: value.rationaleAfter === false && refusedForGood ? "permission-blocked" : "permission-denied" };
    }
    case "cancelled":
    case "permission-blocked":
    case "permission-restricted":
    case "no-camera":
      return { kind: value.kind };
    case "unsupported":
      return { kind: "unsupported", reason: t("This version of the app cannot scan QR codes.") };
    default:
      return { kind: "failed" };
  }
}

/**
 * Opens the scanner and resolves when it has closed; it never rejects. Call it from a tap: it may ask for the camera
 * permission. Any QR code is accepted, so the caller checks that the text is one it expects.
 */
export async function scanQrCode(): Promise<QrScanResult> {
  const reason = qrScanUnsupportedReason();
  if (reason !== null) return { kind: "unsupported", reason };
  const labels: ScannerLabels = {
    hint: t("Point the camera at the QR code"),
    cancel: t("Cancel"),
    unavailable: t("The camera is not available right now. Another app may be using it."),
  };
  try {
    const android = androidScanner();
    return resultOf(await (android ? android.scanQr(labels) : call("qr_scan", { ...labels })));
  } catch {
    return { kind: "failed" };
  }
}

/** Opens the page of this app in the system settings, where the camera can be allowed. False when it did not open. */
export async function openCameraSettings(): Promise<boolean> {
  if (qrScanUnsupportedReason() !== null) return false;
  try {
    const android = androidScanner();
    return (await (android ? android.openAppSettings() : call("qr_open_settings"))) === true;
  } catch {
    return false;
  }
}
