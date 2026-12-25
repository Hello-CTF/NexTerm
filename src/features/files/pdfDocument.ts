// Loaded on demand by the PDF viewer, so pdf.js stays out of every other chunk.
import "./pdfPolyfills";
import { GlobalWorkerOptions, getDocument, version, type PDFDocumentLoadingTask } from "pdfjs-dist/legacy/build/pdf.mjs";
import workerUrl from "./pdfWorker?worker&url";

export { showPdfText } from "./pdfTextLayer";
export type { PDFDocumentProxy, PDFPageProxy, RenderTask } from "pdfjs-dist/legacy/build/pdf.mjs";

// A worker that cannot start (some webviews refuse module workers from a custom scheme) makes pdf.js parse on the
// main thread instead, from the same script.
GlobalWorkerOptions.workerSrc = workerUrl;

// The data files emitted by scripts/lib/vite-pdfjs-assets.mjs.
function assetBase(dir: string): string {
  return new URL(`${import.meta.env.BASE_URL}assets/pdfjs-${version}/${dir}/`, window.location.href).href;
}

export function openPdf(data: Uint8Array): PDFDocumentLoadingTask {
  return getDocument({
    data,
    cMapUrl: assetBase("cmaps"),
    standardFontDataUrl: assetBase("standard_fonts"),
    wasmUrl: assetBase("wasm"),
    iccUrl: assetBase("iccs"),
    // The main thread fetches the data files like any app asset; a worker fetch from a custom scheme is not
    // guaranteed on every webview.
    useWorkerFetch: false,
    // XFA forms would need the form layer; the viewer shows the static pages only.
    enableXfa: false,
  });
}
