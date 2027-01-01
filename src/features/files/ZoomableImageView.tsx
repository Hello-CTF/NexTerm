import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { IconMaximize, IconMinus, IconPlus } from "../../ui/icons";
import { t } from "../../i18n";
import {
  IMAGE_MAX_ZOOM,
  IMAGE_MIN_ZOOM,
  IMAGE_ZOOMS,
  anchoredScroll,
  clampZoom,
  computeFitScale,
  stepZoom,
  useZoomGestures,
  type ZoomAnchor,
} from "./viewerZoom";

export interface ZoomableImageViewProps {
  url: string;
  alt: string;
  onError: () => void;
  /** Test ID for the zoom readout badge (defaults to "image-zoom"). */
  zoomTestId?: string;
}

export function ZoomableImageView({ url, alt, onError, zoomTestId = "image-zoom" }: ZoomableImageViewProps) {
  const scrollRef = useRef<HTMLDivElement>(null);
  const imgRef = useRef<HTMLImageElement>(null);
  const [zoom, setZoom] = useState<number | "fit">("fit");
  const [natural, setNatural] = useState<{ w: number; h: number } | null>(null);
  const [viewport, setViewport] = useState<{ w: number; h: number }>({ w: 0, h: 0 });
  const pendingScrollRef = useRef<{ oldScale: number; newScale: number; anchor: ZoomAnchor; prevW: number; prevH: number } | null>(null);

  useEffect(() => {
    const img = imgRef.current;
    if (img && img.complete && img.naturalWidth > 0 && img.naturalHeight > 0) {
      setNatural({ w: img.naturalWidth, h: img.naturalHeight });
    } else {
      setNatural(null);
    }
  }, [url]);

  useEffect(() => {
    const el = scrollRef.current;
    if (!el) return;
    const measure = () => setViewport({ w: el.clientWidth, h: el.clientHeight });
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  const fitScale = natural ? computeFitScale(viewport.w, viewport.h, natural.w, natural.h) : 1;
  const effectiveScale = zoom === "fit" ? fitScale : zoom;
  const effectiveScaleRef = useRef(effectiveScale);
  effectiveScaleRef.current = effectiveScale;

  const naturalRef = useRef(natural);
  naturalRef.current = natural;

  const applyZoom = useCallback((nextScale: number, anchor?: ZoomAnchor) => {
    const clamped = clampZoom(nextScale, IMAGE_MIN_ZOOM, IMAGE_MAX_ZOOM);
    const oldScale = effectiveScaleRef.current;
    if (anchor && Math.abs(clamped - oldScale) >= 1e-4) {
      const nat = naturalRef.current;
      pendingScrollRef.current = {
        oldScale,
        newScale: clamped,
        anchor,
        prevW: nat ? nat.w * oldScale : 0,
        prevH: nat ? nat.h * oldScale : 0,
      };
    }
    setZoom(clamped);
  }, []);

  const step = useCallback(
    (dir: 1 | -1) => {
      const next = stepZoom(effectiveScaleRef.current, dir, IMAGE_ZOOMS);
      const el = scrollRef.current;
      const anchor = el ? { x: el.clientWidth / 2, y: el.clientHeight / 2 } : undefined;
      applyZoom(next, anchor);
    },
    [applyZoom],
  );

  const resetFit = useCallback(() => {
    pendingScrollRef.current = null;
    setZoom("fit");
  }, []);

  const actualSize = useCallback(() => {
    const el = scrollRef.current;
    const anchor = el ? { x: el.clientWidth / 2, y: el.clientHeight / 2 } : undefined;
    applyZoom(1, anchor);
  }, [applyZoom]);

  const toggleDoubleClick = useCallback(
    (event: React.MouseEvent<HTMLDivElement>) => {
      const el = scrollRef.current;
      const rect = el?.getBoundingClientRect();
      const anchor = rect ? { x: event.clientX - rect.left, y: event.clientY - rect.top } : undefined;
      if (zoom === "fit") {
        // Small images already render at 100% in fit mode, so double-clicking zooms to 200%.
        applyZoom(fitScale >= 0.95 ? 2 : 1, anchor);
      } else {
        resetFit();
      }
    },
    [zoom, fitScale, applyZoom, resetFit],
  );

  useLayoutEffect(() => {
    const pending = pendingScrollRef.current;
    const el = scrollRef.current;
    if (!pending || !el) return;
    pendingScrollRef.current = null;
    const pad = 12;
    const oldOffsetX = pending.prevW > 0 ? Math.max(pad, (el.clientWidth - pending.prevW) / 2) : pad;
    const oldOffsetY = pending.prevH > 0 ? Math.max(pad, (el.clientHeight - pending.prevH) / 2) : pad;
    const ratio = pending.oldScale > 0 ? pending.newScale / pending.oldScale : 1;
    const newW = pending.prevW * ratio;
    const newH = pending.prevH * ratio;
    const newOffsetX = newW > 0 ? Math.max(pad, (el.clientWidth - newW) / 2) : pad;
    const newOffsetY = newH > 0 ? Math.max(pad, (el.clientHeight - newH) / 2) : pad;
    if (pending.prevW > 0 && pending.prevH > 0) {
      const contentX = el.scrollLeft + pending.anchor.x - oldOffsetX;
      const contentY = el.scrollTop + pending.anchor.y - oldOffsetY;
      el.scrollLeft = Math.max(0, contentX * ratio + newOffsetX - pending.anchor.x);
      el.scrollTop = Math.max(0, contentY * ratio + newOffsetY - pending.anchor.y);
    } else {
      el.scrollLeft = anchoredScroll(el.scrollLeft, pending.anchor.x, pending.oldScale, pending.newScale);
      el.scrollTop = anchoredScroll(el.scrollTop, pending.anchor.y, pending.oldScale, pending.newScale);
    }
  }, [zoom]);

  const { dragging } = useZoomGestures({
    containerRef: scrollRef,
    getScale: () => effectiveScaleRef.current,
    minScale: IMAGE_MIN_ZOOM,
    maxScale: IMAGE_MAX_ZOOM,
    onZoom: applyZoom,
    onStep: step,
    onResetFit: resetFit,
    onActualSize: actualSize,
    enableDragPan: true,
  });

  const canZoomOut = effectiveScale > IMAGE_MIN_ZOOM + 1e-3;
  const canZoomIn = effectiveScale < IMAGE_MAX_ZOOM - 1e-3;
  const isOverflowing =
    zoom !== "fit" &&
    natural !== null &&
    (natural.w * effectiveScale + 24 > viewport.w || natural.h * effectiveScale + 24 > viewport.h);

  const cursorClass = dragging ? "cursor-grabbing select-none" : isOverflowing ? "cursor-grab" : "";

  return (
    <div className="flex h-full flex-col">
      <div className="flex min-h-[30px] shrink-0 flex-wrap items-center gap-1 border-b border-neutral-800/60 px-2 py-0.5 text-[10.5px] text-neutral-500">
        <button
          type="button"
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Zoom out")}
          aria-label={t("Zoom out")}
          disabled={!canZoomOut}
          onClick={() => step(-1)}
        >
          <IconMinus size={12} />
        </button>
        <span className="min-w-[44px] text-center tabular-nums" data-testid={zoomTestId}>
          {zoom === "fit" ? t("Fit") : `${Math.round(zoom * 100)}%`}
        </span>
        <button
          type="button"
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Zoom in")}
          aria-label={t("Zoom in")}
          disabled={!canZoomIn}
          onClick={() => step(1)}
        >
          <IconPlus size={12} />
        </button>
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-xs"
          aria-pressed={zoom === "fit"}
          onClick={resetFit}
          title={t("Fit to window")}
        >
          <IconMaximize size={11} />
          {t("Fit")}
        </button>
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-xs"
          aria-pressed={zoom === 1}
          onClick={actualSize}
        >
          1:1
        </button>
        {natural && natural.w > 0 && natural.h > 0 && (
          <span className="ml-auto tabular-nums">
            {natural.w} × {natural.h}
          </span>
        )}
      </div>
      <div
        ref={scrollRef}
        tabIndex={0}
        className={`min-h-0 flex-1 overflow-auto outline-none ${cursorClass}`}
        style={{ touchAction: "pan-x pan-y" }}
        onDoubleClick={toggleDoubleClick}
      >
        {/* Use margin:auto instead of flex items-center/justify-center when zoomed so oversized images grow strictly
            toward positive scroll coordinates instead of clipping past the top/left edges. */}
        <div
          className={
            zoom === "fit"
              ? "flex h-full w-full items-center justify-center p-3"
              : "flex min-h-full min-w-full w-max p-3"
          }
        >
          {url && (
            <img
              ref={imgRef}
              src={url}
              alt={alt}
              draggable={false}
              className={zoom === "fit" ? "max-h-full max-w-full object-contain" : "m-auto block max-w-none shrink-0"}
              style={
                zoom === "fit" || !natural || natural.w <= 0 || natural.h <= 0
                  ? undefined
                  : { width: natural.w * zoom, height: natural.h * zoom }
              }
              onLoad={(event) => {
                const el = scrollRef.current;
                if (el) setViewport({ w: el.clientWidth, h: el.clientHeight });
                const w = event.currentTarget.naturalWidth || event.currentTarget.clientWidth;
                const h = event.currentTarget.naturalHeight || event.currentTarget.clientHeight;
                if (w > 0 && h > 0) setNatural({ w, h });
              }}
              onError={onError}
            />
          )}
        </div>
      </div>
    </div>
  );
}
