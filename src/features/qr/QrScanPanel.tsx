import { useEffect, useRef, useState } from "react";
import { WEB } from "../../ipc/env";
import { t } from "../../i18n";
import { openCameraSettings, qrScanUnsupportedReason, scanQrCode, type QrScanResult } from "./qrScan";
import "./qr.css";

type Problem = Exclude<QrScanResult, { kind: "scanned" }>;

function problemText(problem: Problem): string {
  switch (problem.kind) {
    case "cancelled":
      return t("The scan was cancelled.");
    case "permission-denied":
      return t("NexTerm needs the camera to scan the QR code. Tap the scan button again to allow it.");
    case "permission-blocked":
      return t("NexTerm is not allowed to use the camera. Allow the camera in the system settings, then scan again.");
    case "permission-restricted":
      return t("This device does not allow apps to use the camera. Parental controls or your organization may have turned it off.");
    case "no-camera":
      return t("This device has no camera that NexTerm can use.");
    case "failed":
      return t("The camera could not be started. Close other apps that use it, then try again.");
    case "unsupported":
      return problem.reason;
  }
}

/**
 * The scan step of a flow: a Scan button, what went wrong, and the way on without a camera. The host places it in its
 * own dialog and supplies that other way. It keeps no copy of the scanned text.
 */
export function QrScanPanel({
  onScanned,
  onContinueWithoutCamera,
}: {
  onScanned: (text: string) => void;
  onContinueWithoutCamera: () => void;
}) {
  const [unsupported] = useState(qrScanUnsupportedReason);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<Problem | null>(unsupported === null ? null : { kind: "unsupported", reason: unsupported });
  const [settingsFailed, setSettingsFailed] = useState(false);
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const scan = async () => {
    if (busy) return;
    setBusy(true);
    setProblem(null);
    setSettingsFailed(false);
    const result = await scanQrCode();
    // The flow was closed while the scanner was open: nobody waits for the secret any more.
    if (!mounted.current) return;
    setBusy(false);
    if (result.kind === "scanned") onScanned(result.text);
    else setProblem(result);
  };

  const openSettings = async () => {
    const opened = await openCameraSettings();
    if (mounted.current) setSettingsFailed(!opened);
  };

  const retryable = problem?.kind !== "unsupported" && problem?.kind !== "no-camera" && problem?.kind !== "permission-restricted";
  return (
    <div className="nx-qr-scan">
      {problem && (
        <div role={problem.kind === "cancelled" || problem.kind === "unsupported" ? "status" : "alert"} className="nx-alert nx-alert-info">
          {problemText(problem)}
          {settingsFailed && <div className="mt-1">{t("The system settings did not open. Open them yourself and allow the camera for NexTerm.")}</div>}
        </div>
      )}
      <div className="nx-qr-scan-actions">
        {retryable && (
          <button type="button" className="nx-btn nx-btn-primary" disabled={busy} aria-busy={busy} onClick={() => void scan()}>
            {busy ? t("Scanning…") : t("Scan QR code")}
          </button>
        )}
        {problem?.kind === "permission-blocked" && (
          <button type="button" className="nx-btn nx-btn-outline" onClick={() => void openSettings()}>
            {t("Open settings")}
          </button>
        )}
        {/* The browser takes part in no flow that ends with a scanned secret, so it gets the reason only. */}
        {!WEB && (
          <button type="button" className="nx-btn nx-btn-outline" disabled={busy} onClick={onContinueWithoutCamera}>
            {t("Continue without a camera")}
          </button>
        )}
      </div>
    </div>
  );
}
