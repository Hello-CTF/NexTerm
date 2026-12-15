import { useId, useState } from "react";
import { followerReadable, type FollowerScale, type FollowerZoom } from "./followerScale";
import { t } from "../../i18n";

export interface FollowerSizeBadgeProps {
  // How the view scales the PTY grid; null until it measured.
  scale: FollowerScale | null;
  // Another device owns the size (rather than nobody, briefly, between owners).
  ownedElsewhere: boolean;
  // This view stopped sending its size after other devices kept taking it; only "Use this device's size" sends it again.
  contended?: boolean;
  zoom: FollowerZoom;
  onZoom: (zoom: FollowerZoom) => void;
  // Takes the PTY size for this view without typing; absent where the terminal cannot hand its size over.
  onTakeSize?: () => void;
}

// FollowerSizeBadge is a compact chip on a terminal that renders the PTY size another device set: "Follow" · 62%" and a
// zoom toggle. The chip expands to explain that the PTY follows the device that typed last, so typing here takes the
// size, as does "Use this device's size". The zoom switches between the whole grid and a larger font that fits the
// rows and pans the columns (a pinch on the terminal does the same). While the size is contended a notice says this
// device stopped resizing the terminal on its own and offers "Use this device's size" in place of the chip's button.
export function FollowerSizeBadge({ scale, ownedElsewhere, contended = false, zoom, onZoom, onTakeSize }: FollowerSizeBadgeProps) {
  const id = useId();
  // A pinch is only suggested where a touch screen is the primary pointer.
  const touch = typeof window.matchMedia === "function" && window.matchMedia("(pointer: coarse)").matches;
  const [expanded, setExpanded] = useState(false);
  const percent = scale && scale.ratio < 1 ? Math.round(scale.ratio * 100) : null;
  const zoomable = zoom === "height" || percent !== null;
  const small = scale !== null && (scale.panY || (zoom === "fit" && !followerReadable(scale)));
  const state = ownedElsewhere ? t("Terminal size follows another device") : t("Terminal shown at its current size");
  const spoken = percent === null ? state : t("{state}, scaled to {percent}%", { state, percent });
  return (
    <div className="pointer-events-none flex max-w-full flex-col items-end gap-0.5" data-follower-size="" data-follower-zoom={zoom}>
      {/* Announced once when the view starts following; the chip's own label carries the scale. */}
      <span role="status" className="sr-only">
        {state}
      </span>
      <div className="flex items-center gap-1 rounded border border-neutral-700/70 bg-neutral-900/85 px-1 py-0.5 text-[11px] text-neutral-300 shadow">
        <button
          type="button"
          className="pointer-events-auto rounded px-1 pointer-coarse:min-h-8"
          aria-label={spoken}
          aria-expanded={expanded}
          aria-controls={`${id}-why`}
          title={spoken}
          data-follower-chip=""
          onClick={() => setExpanded((value) => !value)}
        >
          {t("Follow")}{percent !== null && ` · ${percent}%`}
        </button>
        {zoomable && (
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm pointer-events-auto pointer-coarse:min-h-8 px-1.5 py-0 text-[11px]"
            aria-pressed={zoom === "height"}
            title={zoom === "height" ? t("Press again to show the full terminal") : t("Enlarge text, swipe left or right to view")}
            data-follower-zoom-toggle=""
            onClick={() => onZoom(zoom === "height" ? "fit" : "height")}
          >
            {t("Enlarge text")}
          </button>
        )}
        {ownedElsewhere && onTakeSize && !contended && (
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm pointer-events-auto pointer-coarse:min-h-8 px-1.5 py-0 text-[11px]"
            title={t("Make the terminal use this device's size; the other device then shows it scaled")}
            data-follower-take-size=""
            onClick={onTakeSize}
          >
            {t("Use this device's size")}
          </button>
        )}
      </div>
      {contended && (
        <div
          className="pointer-events-auto flex max-w-[320px] items-center gap-2 rounded border border-amber-500/40 bg-neutral-900/90 px-2 py-1 text-[11px] text-amber-300 shadow"
          data-follower-contended=""
        >
          <span role="status">{t("Another device is using this terminal's size; this device has stopped resizing it automatically")}</span>
          {onTakeSize && (
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-sm pointer-coarse:min-h-8 shrink-0 px-1.5 py-0 text-[11px]"
              title={t("Make the terminal use this device's size; the other device then shows it scaled")}
              data-follower-take-size=""
              onClick={onTakeSize}
            >
              {t("Use this device's size")}
            </button>
          )}
        </div>
      )}
      {expanded && (
        <p
          id={`${id}-why`}
          className="pointer-events-auto max-w-[320px] rounded bg-neutral-900/90 px-2 py-1 text-right text-[11px] text-neutral-300"
          data-follower-why=""
        >
          {t("The terminal size follows the device that typed last. Type here or choose \"Use this device's size\" to switch to this device's size.")}
        </p>
      )}
      {small && (
        <span className="rounded bg-neutral-900/85 px-2 py-0.5 text-[11px] text-amber-300" data-follower-small="">
          {scale?.panY ? t("Text is at its smallest and the terminal still does not fit. Swipe up or down to view.") : touch ? t("Text is small. Pinch out or choose \"Enlarge text\".") : t("Text is small. Choose \"Enlarge text\".")}
        </span>
      )}
    </div>
  );
}
