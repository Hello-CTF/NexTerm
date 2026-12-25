import { TextLayer } from "pdfjs-dist/legacy/build/pdf.mjs";
import type { PDFPageProxy } from "pdfjs-dist/legacy/build/pdf.mjs";
import "./pdfTextLayer.css";

// The layers on screen, each with the element that keeps a drag through empty space from selecting the whole page.
const layers = new Map<HTMLElement, HTMLElement>();
// The layers a selection has changed. A long document keeps hundreds, and every key typed anywhere in the app comes by
// here, so only these are put back.
const changed = new Set<HTMLElement>();
let stopFollowing: (() => void) | null = null;

function select(layer: HTMLElement): void {
  changed.add(layer);
  layer.classList.add("is-selecting");
}

function reset(layer: HTMLElement): void {
  changed.delete(layer);
  layer.classList.remove("is-selecting");
  const end = layers.get(layer);
  if (!end) return;
  layer.append(end);
  end.removeAttribute("style");
}

// followSelection is the selection handling of the pdf.js viewer (web/text_layer_builder.js, Apache-2.0): the end
// element moves next to the piece of text where the selection ends, because WebKit and Chromium otherwise extend a
// drag over empty space to the last element of the layer.
function followSelection(): () => void {
  let pointerDown = false;
  let previous: Range | null = null;
  const resetAll = () => changed.forEach(reset);
  const onDown = () => {
    pointerDown = true;
  };
  const onRelease = () => {
    pointerDown = false;
    resetAll();
  };
  const onKeyUp = () => {
    if (!pointerDown) resetAll();
  };
  const onSelection = () => {
    const selection = document.getSelection();
    const range = selection && selection.rangeCount > 0 ? selection.getRangeAt(0) : null;
    if (!range || (range.collapsed && !pointerDown)) {
      resetAll();
      return;
    }
    for (const layer of layers.keys()) {
      if (range.intersectsNode(layer)) select(layer);
      else if (changed.has(layer)) reset(layer);
    }
    const movesStart =
      !!previous &&
      (range.compareBoundaryPoints(Range.END_TO_END, previous) === 0 || range.compareBoundaryPoints(Range.START_TO_END, previous) === 0);
    previous = range.cloneRange();
    if (changed.size === 0) return;
    let anchor: Node | null = movesStart ? range.startContainer : range.endContainer;
    if (anchor.nodeType === Node.TEXT_NODE) anchor = anchor.parentNode;
    if (!movesStart && range.endOffset === 0) {
      do {
        while (anchor && !anchor.previousSibling) anchor = anchor.parentNode;
        anchor = anchor?.previousSibling ?? null;
      } while (anchor && !anchor.hasChildNodes());
    }
    const layer = anchor?.parentElement?.closest<HTMLElement>(".nx-pdf-text");
    const end = layer && layers.get(layer);
    if (!anchor || !end) return;
    changed.add(layer);
    end.style.userSelect = "text";
    end.style.setProperty("-webkit-user-select", "text");
    anchor.parentElement?.insertBefore(end, movesStart ? anchor : anchor.nextSibling);
  };
  document.addEventListener("pointerdown", onDown);
  document.addEventListener("pointerup", onRelease);
  document.addEventListener("pointercancel", onRelease);
  window.addEventListener("blur", onRelease);
  document.addEventListener("keyup", onKeyUp);
  document.addEventListener("selectionchange", onSelection);
  return () => {
    document.removeEventListener("pointerdown", onDown);
    document.removeEventListener("pointerup", onRelease);
    document.removeEventListener("pointercancel", onRelease);
    window.removeEventListener("blur", onRelease);
    document.removeEventListener("keyup", onKeyUp);
    document.removeEventListener("selectionchange", onSelection);
  };
}

/** Puts the text of a page as selectable, invisible text into holder. The returned function takes it away again. */
export function showPdfText(page: PDFPageProxy, holder: HTMLElement, scale: number): () => void {
  const layer = document.createElement("div");
  layer.className = "nx-pdf-text";
  const viewport = page.getViewport({ scale });
  const { pageWidth, pageHeight } = viewport.rawDims as { pageWidth: number; pageHeight: number };
  const sideways = viewport.rotation % 180 !== 0;
  // Includes the page's own unit, which getViewport() has applied.
  const total = (sideways ? viewport.height : viewport.width) / pageWidth;
  layer.style.setProperty("--total-scale-factor", String(total));
  const end = document.createElement("div");
  end.className = "nx-pdf-text-end";
  holder.append(layer);
  const text = new TextLayer({
    textContentSource: page.streamTextContent({ includeMarkedContent: true }),
    container: layer,
    viewport,
  });
  // pdf.js writes the size with round(), which older engines drop.
  layer.style.width = `${pageWidth * total}px`;
  layer.style.height = `${pageHeight * total}px`;
  text.render().then(
    () => {
      if (!layer.isConnected) return;
      layer.append(end);
      layers.set(layer, end);
      stopFollowing ??= followSelection();
    },
    // The drawn page stays readable without its text.
    () => layer.remove(),
  );
  layer.addEventListener("pointerdown", () => select(layer));
  return () => {
    text.cancel();
    layer.remove();
    layers.delete(layer);
    changed.delete(layer);
    if (layers.size === 0) {
      stopFollowing?.();
      stopFollowing = null;
    }
  };
}
