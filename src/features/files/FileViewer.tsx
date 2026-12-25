import { useEffect, useRef, useState } from "react";
import { fsApi } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { IconClose, IconMaximize, IconMinus, IconPlus, IconRefresh } from "../../ui/icons";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";
import { bytesFromBase64 } from "./fileCodec";
import { beginFileEditorLoad, endFileEditorOperation, fileEditorCaseInsensitive } from "./editorGuards";
import { takeFileReveal } from "./fileReveal";
import { subscribeFsChanged, useFsWatch } from "./fsWatch";
import { baseName, parentOf } from "./pathUtils";
import { MAX_PREVIEW_BYTES, fileVisual, previewKind, previewMime, type FilePreviewKind } from "./fileTypes";
import type { PDFDocumentProxy, RenderTask } from "./pdfDocument";
import { formatBytes } from "../../ui/format";

export interface FileViewerProps {
  sessionId: string;
  path: string;
  onClose?: () => void;
}

type Loaded = { bytes: Uint8Array; size: number };
type ViewState =
  | { kind: "loading" }
  | { kind: "ready"; file: Loaded }
  | { kind: "tooLarge"; size: number }
  | { kind: "error"; message: string };

function sameBytes(a: Uint8Array, b: Uint8Array): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) if (a[i] !== b[i]) return false;
  return true;
}

// readWhole reads the file once its size is known to fit the viewer.
async function readWhole(sessionId: string, path: string): Promise<Loaded | { tooLarge: number }> {
  const probe = await fsApi.readRange(sessionId, path, 0, 1);
  if (probe.size > MAX_PREVIEW_BYTES) return { tooLarge: probe.size };
  const res = await fsApi.read(sessionId, path, probe.size + 1024);
  if (res.size > MAX_PREVIEW_BYTES) return { tooLarge: res.size };
  return { bytes: bytesFromBase64(res.contentBase64), size: res.size };
}

// useObjectUrl owns the blob URL of the bytes it shows and revokes it once they are replaced or unmounted.
function useObjectUrl(bytes: Uint8Array, mime: string): string {
  const [url, setUrl] = useState("");
  useEffect(() => {
    const next = URL.createObjectURL(new Blob([bytes.slice().buffer], { type: mime }));
    setUrl(next);
    return () => URL.revokeObjectURL(next);
  }, [bytes, mime]);
  return url;
}

// FileViewer shows an image, PDF, audio or video file of a session read-only. The tab is a files tab like the
// text editor, so renames and restores follow it; the caller remounts it when the path changes.
export function FileViewer({ sessionId, path, onClose }: FileViewerProps) {
  const pushToast = useUi((state) => state.pushToast);
  const caseInsensitive = useUi((state) =>
    fileEditorCaseInsensitive(state.sessions.find((session) => session.id === sessionId)?.kind ?? ""),
  );
  const kind = previewKind(path) as FilePreviewKind;
  const [state, setState] = useState<ViewState>({ kind: "loading" });
  const [reloadKey, setReloadKey] = useState(0);
  const currentRef = useRef<Loaded | null>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  // A line requested by a terminal path link has no meaning here; drop it so a later text editor ignores it too.
  useEffect(() => {
    takeFileReveal(sessionId, path);
  }, [sessionId, path]);

  useEffect(() => {
    const token = beginFileEditorLoad(sessionId, path, caseInsensitive);
    if (token === null) {
      // A reload that meets another read or a rename keeps what is shown; only a first load has nothing to show.
      if (currentRef.current) return;
      pushToast("info", t("A file read or rename is in progress. Reload after it finishes."));
      onCloseRef.current?.();
      return;
    }
    let cancelled = false;
    void (async () => {
      try {
        const result = await readWhole(sessionId, path);
        if (cancelled) return;
        if ("tooLarge" in result) {
          currentRef.current = null;
          setState({ kind: "tooLarge", size: result.tooLarge });
          return;
        }
        // An unchanged file keeps the view as it is, so a watch event does not restart a video or reset a PDF.
        if (currentRef.current && sameBytes(currentRef.current.bytes, result.bytes)) return;
        currentRef.current = result;
        setState({ kind: "ready", file: result });
      } catch (error) {
        if (cancelled) return;
        if (currentRef.current) {
          pushToast("error", t("Reload failed: {value}", { value: describeError(error) }));
          return;
        }
        setState({ kind: "error", message: describeError(error) });
      } finally {
        endFileEditorOperation(token);
      }
    })();
    return () => {
      cancelled = true;
      // The read only fetches; releasing the lock now lets a remount (StrictMode, a quick reload) start its own.
      endFileEditorOperation(token);
    };
  }, [sessionId, path, caseInsensitive, reloadKey, pushToast]);

  const parentDir = parentOf(path);
  useFsWatch(sessionId, parentDir ? [parentDir] : [], state.kind === "ready");
  useEffect(() => {
    if (!parentDir) return;
    const name = baseName(path);
    let timer = 0;
    const off = subscribeFsChanged((event) => {
      if (event.sessionId !== sessionId || event.dir !== parentDir) return;
      if (event.names?.length && !event.names.includes(name)) return;
      window.clearTimeout(timer);
      timer = window.setTimeout(() => setReloadKey((key) => key + 1), 500);
    });
    return () => {
      off();
      window.clearTimeout(timer);
    };
  }, [sessionId, path, parentDir]);

  const { Icon: FileIcon, tone } = fileVisual(path, "file");

  return (
    <div className="nx-pane bg-term" data-testid="file-viewer" data-kind={kind}>
      <div className="nx-toolbar nx-wrap-toolbar nx-files-editor-bar">
        <FileIcon size={14} className={`shrink-0 ${tone}`} />
        <span className="nx-toolbar-title truncate font-mono">{path}</span>
        {state.kind === "ready" && (
          <span className="shrink-0 text-[10.5px] text-neutral-500">{formatBytes(state.file.size)}</span>
        )}
        <span className="nx-badge shrink-0">{t("Read-only")}</span>
        <div className="nx-spacer" />
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Reload")}
          aria-label={t("Reload")}
          onClick={() => setReloadKey((key) => key + 1)}
        >
          <IconRefresh size={13} />
        </button>
        {onClose && (
          <button className="nx-icon-btn" onClick={onClose} title={t("Close")} aria-label={t("Close")}>
            <IconClose size={14} />
          </button>
        )}
      </div>
      <div className="relative min-h-0 flex-1 overflow-hidden">
        {state.kind === "loading" && <ViewerNotice text={t("Reading…")} />}
        {state.kind === "error" && <ViewerNotice text={t("Failed to open: {value}", { value: state.message })} />}
        {state.kind === "tooLarge" && (
          <ViewerNotice
            text={t("The file is {size}, above the {limit} preview limit; download it and open it locally", {
              size: formatBytes(state.size),
              limit: formatBytes(MAX_PREVIEW_BYTES),
            })}
          />
        )}
        {state.kind === "ready" && kind === "image" && <ImageView bytes={state.file.bytes} path={path} />}
        {state.kind === "ready" && (kind === "audio" || kind === "video") && (
          <MediaView bytes={state.file.bytes} path={path} kind={kind} />
        )}
        {state.kind === "ready" && kind === "pdf" && <PdfView bytes={state.file.bytes} />}
      </div>
    </div>
  );
}

function ViewerNotice({ text }: { text: string }) {
  return (
    <div className="flex h-full items-center justify-center p-6 text-center text-[12px] text-neutral-400" role="status">
      {text}
    </div>
  );
}

const ZOOMS = [0.1, 0.25, 0.5, 0.75, 1, 1.5, 2, 3, 4, 8];

function ImageView({ bytes, path }: { bytes: Uint8Array; path: string }) {
  const url = useObjectUrl(bytes, previewMime(path));
  const [zoom, setZoom] = useState<number | "fit">("fit");
  const [natural, setNatural] = useState<{ w: number; h: number } | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    setFailed(false);
  }, [url]);
  const step = (dir: 1 | -1) => {
    const current = zoom === "fit" ? 1 : zoom;
    const next = dir > 0 ? ZOOMS.find((z) => z > current) : [...ZOOMS].reverse().find((z) => z < current);
    if (next !== undefined) setZoom(next);
  };
  if (failed) return <ViewerNotice text={t("Cannot display this image: the format is not supported here or the file is damaged")} />;
  return (
    <div className="flex h-full flex-col">
      <div className="flex h-[26px] shrink-0 items-center gap-1 border-b border-neutral-800/60 px-2 text-[10.5px] text-neutral-500">
        <button className="nx-icon-btn nx-icon-btn-sm" title={t("Zoom out")} aria-label={t("Zoom out")} onClick={() => step(-1)}>
          <IconMinus size={12} />
        </button>
        <span className="w-[44px] text-center" data-testid="image-zoom">
          {zoom === "fit" ? t("Fit") : `${Math.round(zoom * 100)}%`}
        </span>
        <button className="nx-icon-btn nx-icon-btn-sm" title={t("Zoom in")} aria-label={t("Zoom in")} onClick={() => step(1)}>
          <IconPlus size={12} />
        </button>
        <button
          className="nx-btn nx-btn-ghost nx-btn-xs"
          aria-pressed={zoom === "fit"}
          onClick={() => setZoom("fit")}
          title={t("Fit to window")}
        >
          <IconMaximize size={11} />
          {t("Fit")}
        </button>
        <button className="nx-btn nx-btn-ghost nx-btn-xs" aria-pressed={zoom === 1} onClick={() => setZoom(1)}>
          1:1
        </button>
        {natural && <span className="ml-auto">{natural.w} × {natural.h}</span>}
      </div>
      <div className="min-h-0 flex-1 overflow-auto">
        <div className={zoom === "fit" ? "flex h-full w-full items-center justify-center p-3" : "inline-block p-3"}>
          {url && (
            <img
              src={url}
              alt={baseName(path)}
              draggable={false}
              className={zoom === "fit" ? "max-h-full max-w-full object-contain" : "max-w-none"}
              style={zoom === "fit" || !natural ? undefined : { width: natural.w * zoom, height: natural.h * zoom }}
              onLoad={(event) =>
                setNatural({ w: event.currentTarget.naturalWidth, h: event.currentTarget.naturalHeight })
              }
              onError={() => setFailed(true)}
            />
          )}
        </div>
      </div>
    </div>
  );
}

function MediaView({ bytes, path, kind }: { bytes: Uint8Array; path: string; kind: "audio" | "video" }) {
  const url = useObjectUrl(bytes, previewMime(path));
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    setFailed(false);
  }, [url]);
  if (failed) return <ViewerNotice text={t("This format cannot be played here; download it and open it locally")} />;
  if (!url) return null;
  return (
    <div className="flex h-full items-center justify-center p-4">
      {kind === "video" ? (
        <video src={url} controls className="max-h-full max-w-full" onError={() => setFailed(true)} />
      ) : (
        <audio src={url} controls className="w-full max-w-[560px]" onError={() => setFailed(true)} />
      )}
    </div>
  );
}

const PDF_SCALES = [0.5, 0.75, 1, 1.25, 1.5, 2, 3];

function PdfView({ bytes }: { bytes: Uint8Array }) {
  const [doc, setDoc] = useState<PDFDocumentProxy | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [scaleIndex, setScaleIndex] = useState(2);
  useEffect(() => {
    let cancelled = false;
    let destroy: (() => void) | null = null;
    setDoc(null);
    setError(null);
    void import("./pdfDocument")
      .then(({ openPdf }) => {
        if (cancelled) return null;
        // pdf.js transfers the buffer it gets to its worker, so it gets a copy.
        const task = openPdf(bytes.slice());
        destroy = () => void task.destroy();
        return task.promise;
      })
      .then(
        (loaded) => {
          if (!cancelled && loaded) setDoc(loaded);
        },
        (e) => {
          if (!cancelled) setError(describeError(e));
        },
      );
    return () => {
      cancelled = true;
      destroy?.();
    };
  }, [bytes]);
  if (error) return <ViewerNotice text={t("Cannot display this PDF: {value}", { value: error })} />;
  if (!doc) return <ViewerNotice text={t("Loading PDF…")} />;
  const scale = PDF_SCALES[scaleIndex] ?? 1;
  return (
    <div className="flex h-full flex-col">
      <div className="flex h-[26px] shrink-0 items-center gap-1 border-b border-neutral-800/60 px-2 text-[10.5px] text-neutral-500">
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Zoom out")}
          aria-label={t("Zoom out")}
          disabled={scaleIndex <= 0}
          onClick={() => setScaleIndex((i) => Math.max(0, i - 1))}
        >
          <IconMinus size={12} />
        </button>
        <span className="w-[44px] text-center">{Math.round(scale * 100)}%</span>
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Zoom in")}
          aria-label={t("Zoom in")}
          disabled={scaleIndex >= PDF_SCALES.length - 1}
          onClick={() => setScaleIndex((i) => Math.min(PDF_SCALES.length - 1, i + 1))}
        >
          <IconPlus size={12} />
        </button>
        <span className="ml-auto" data-testid="pdf-pages">
          {t("{count} pages", { count: doc.numPages })}
        </span>
      </div>
      <div className="min-h-0 flex-1 overflow-auto bg-neutral-900/60 p-3">
        <div className="flex flex-col items-center gap-3">
          {Array.from({ length: doc.numPages }, (_, i) => (
            <PdfPage key={i} doc={doc} pageNumber={i + 1} scale={scale} />
          ))}
        </div>
      </div>
    </div>
  );
}

// PdfPage renders its page once it scrolls near the view, so a long document does not rasterize every page up front.
function PdfPage({ doc, pageNumber, scale }: { doc: PDFDocumentProxy; pageNumber: number; scale: number }) {
  const holderRef = useRef<HTMLDivElement>(null);
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const [visible, setVisible] = useState(typeof IntersectionObserver === "undefined");
  const [size, setSize] = useState<{ w: number; h: number } | null>(null);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    const holder = holderRef.current;
    if (!holder || typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          setVisible(true);
          observer.disconnect();
        }
      },
      { rootMargin: "600px 0px" },
    );
    observer.observe(holder);
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    let cancelled = false;
    let task: RenderTask | null = null;
    let hideText: (() => void) | null = null;
    void doc.getPage(pageNumber).then(
      (page) => {
        if (cancelled) return;
        const viewport = page.getViewport({ scale });
        setSize({ w: viewport.width, h: viewport.height });
        const canvas = canvasRef.current;
        if (!visible || !canvas) return;
        const ratio = window.devicePixelRatio || 1;
        canvas.width = Math.floor(viewport.width * ratio);
        canvas.height = Math.floor(viewport.height * ratio);
        task = page.render({
          canvas,
          viewport,
          transform: ratio === 1 ? undefined : [ratio, 0, 0, ratio, 0, 0],
        });
        task.promise.catch((e: unknown) => {
          if (!cancelled && (e as { name?: string })?.name !== "RenderingCancelledException") setFailed(true);
        });
        void import("./pdfDocument").then(({ showPdfText }) => {
          if (!cancelled && holderRef.current) hideText = showPdfText(page, holderRef.current, scale);
        });
      },
      () => {
        if (!cancelled) setFailed(true);
      },
    );
    return () => {
      cancelled = true;
      task?.cancel();
      hideText?.();
    };
  }, [doc, pageNumber, scale, visible]);

  return (
    <div
      ref={holderRef}
      className="relative shrink-0 bg-white shadow"
      style={size ? { width: size.w, height: size.h } : { width: 600 * scale, height: 800 * scale }}
      data-testid="pdf-page"
    >
      <canvas ref={canvasRef} className="block h-full w-full" aria-label={t("Page {page}", { page: pageNumber })} />
      {failed && (
        <div className="absolute inset-0 flex items-center justify-center text-[11px] text-neutral-500">
          {t("This page failed to render")}
        </div>
      )}
    </div>
  );
}
