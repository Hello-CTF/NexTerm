import { useMemo } from "react";
import { t } from "../../i18n";
import { encodeQr } from "./qrEncode";
import "./qr.css";

// The light margin a reader needs around the code, in modules.
const QUIET_ZONE = 4;

function drawing(payload: string): { size: number; path: string } | null {
  try {
    const modules = encodeQr(payload);
    let path = "";
    modules.forEach((row, y) => {
      for (let x = 0; x < row.length; x += 1) {
        if (!row[x]) continue;
        const start = x;
        while (row[x + 1]) x += 1;
        path += `M${start + QUIET_ZONE} ${y + QUIET_ZONE}h${x + 1 - start}v1H${start + QUIET_ZONE}z`;
      }
    });
    return { size: modules.length + QUIET_ZONE * 2, path };
  } catch {
    // The error is dropped: the payload may be a secret.
    return null;
  }
}

/**
 * Shows the payload as a QR code, drawn here without any request. It is dark on light in every theme, because many
 * readers refuse an inverted code. The payload may be a one-time secret: it reaches the page only as the drawing, so
 * the label must not contain it.
 */
export function QrCode({ payload, label, className = "" }: { payload: string; label: string; className?: string }) {
  const code = useMemo(() => drawing(payload), [payload]);
  if (!code) return <div role="alert" className="nx-alert nx-alert-danger">{t("The QR code could not be created.")}</div>;
  return (
    <svg className={`nx-qr ${className}`} role="img" aria-label={label} viewBox={`0 0 ${code.size} ${code.size}`} shapeRendering="crispEdges">
      <rect width={code.size} height={code.size} fill="#fff" />
      <path d={code.path} fill="#000" />
    </svg>
  );
}
