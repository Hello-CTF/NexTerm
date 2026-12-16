import { useEffect, useId, useState } from "react";
import type { PreviewViewerInfo } from "../../ipc/events";
import { previewViewerName } from "../sharing/previewViewerName";
import { t } from "../../i18n";

export interface PreviewGuestsBadgeProps {
  viewers: PreviewViewerInfo[];
  // When guests may type again after the owner took control back (Unix ms).
  blockedUntil?: number;
  onTakeBack: () => void;
  onKick: (viewerId: string) => void;
}

// PreviewGuestsBadge is the sharer's view of the anonymous viewers of a preview link, a compact chip on the terminal:
// how many watch, which guest controls the terminal with a one-click "Take back control", and, expanded, the viewer list with
// "Remove" per viewer and a note that names are self-reported. The wording matches the viewer page (PreviewViewersPanel). Taking control back keeps guests from typing for a short cooldown; kicking disconnects the viewer,
// who can open the link again unless it is revoked. Long names truncate so the chip fits a narrow pane.
export function PreviewGuestsBadge({ viewers, blockedUntil, onTakeBack, onKick }: PreviewGuestsBadgeProps) {
  const id = useId();
  const [expanded, setExpanded] = useState(false);
  // Ends the take-back notice when the cooldown runs out.
  const [expired, setExpired] = useState<number | null>(null);
  const blocked = blockedUntil !== undefined && blockedUntil > 0 && expired !== blockedUntil;
  useEffect(() => {
    if (blockedUntil === undefined || blockedUntil <= 0) return;
    const timer = window.setTimeout(() => setExpired(blockedUntil), Math.max(0, blockedUntil - Date.now()));
    return () => window.clearTimeout(timer);
  }, [blockedUntil]);
  const controller = viewers.find((viewer) => viewer.controlling);
  return (
    <div className="pointer-events-none flex max-w-full flex-col items-end gap-0.5" data-preview-guests="">
      <div className="flex max-w-full flex-wrap items-center justify-end gap-1 rounded border border-neutral-700/70 bg-neutral-900/85 px-1 py-0.5 text-[11px] text-neutral-300 shadow">
        <button
          type="button"
          className="pointer-events-auto flex shrink-0 items-center gap-1 rounded px-1 hover:bg-neutral-800 pointer-coarse:min-h-8"
          aria-expanded={expanded}
          aria-controls={`${id}-list`}
          title={t("Show preview guests")}
          data-preview-guests-toggle=""
          onClick={() => setExpanded((value) => !value)}
        >
          {t("{count} watching", { count: viewers.length })}
          <span aria-hidden="true" className="text-[9px] text-neutral-500" data-preview-guests-caret="">
            {expanded ? "\u25B4" : "\u25BE"}
          </span>
        </button>
        {controller && (
          <>
            <span role="status" className="min-w-0 max-w-[14rem] truncate text-amber-300" data-preview-guests-controller="">
              {t("{name} is in control", { name: previewViewerName(controller) })}
            </span>
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-sm pointer-events-auto pointer-coarse:min-h-8 shrink-0 px-1.5 py-0 text-[11px]"
              title={t("Take back control of the terminal; guests cannot type for a while")}
              data-preview-guests-take-back=""
              onClick={onTakeBack}
            >
              {t("Take back control")}
            </button>
          </>
        )}
        {!controller && blocked && (
          <span className="min-w-0 truncate text-neutral-400" data-preview-guests-blocked="">
            {t("Control taken back; guests cannot type for now")}
          </span>
        )}
      </div>
      {expanded && (
        <div
          id={`${id}-list`}
          className="pointer-events-auto flex max-h-48 w-64 max-w-full flex-col gap-0.5 overflow-y-auto rounded bg-neutral-900/90 px-2 py-1 text-[11px] text-neutral-300 shadow"
        >
          <ul className="flex min-w-0 flex-col gap-0.5" aria-label={t("Viewers")} data-preview-guests-list="">
            {viewers.map((viewer) => {
              const name = previewViewerName(viewer);
              return (
                <li key={viewer.id} className="flex min-w-0 items-center gap-1" data-preview-guest={viewer.id}>
                  <span className="min-w-0 flex-1 truncate">{name}</span>
                  {viewer.controlling && <span className="shrink-0 text-amber-300">{t("In control")}</span>}
                  <button
                    type="button"
                    className="nx-btn nx-btn-ghost nx-btn-sm pointer-coarse:min-h-8 shrink-0 px-1.5 py-0 text-[11px]"
                    aria-label={t("Remove {name}", { name })}
                    title={t("Disconnect this guest's preview")}
                    data-preview-guest-kick={viewer.id}
                    onClick={() => onKick(viewer.id)}
                  >
                    {t("Remove")}
                  </button>
                </li>
              );
            })}
          </ul>
          <p className="text-neutral-500" data-preview-guests-note="">
            {t("Each viewer chooses their own name; names are not verified.")}
          </p>
          <p className="text-neutral-500" data-preview-guests-rejoin="">
            {t("A removed viewer can rejoin unless the link is revoked.")}
          </p>
        </div>
      )}
    </div>
  );
}
