/** @vitest-environment jsdom */

import { beforeAll, describe, expect, it, vi } from "vitest";
import { openPdf, showPdfText } from "../../features/files/pdfDocument";

// A one-page PDF with a line in the standard Helvetica font.
function tinyPdf(): Uint8Array {
  const text = "BT /F1 24 Tf 20 150 Td (Hello PDF) Tj ET";
  const objects = [
    "<< /Type /Catalog /Pages 2 0 R >>",
    "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
    "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 200] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
    `<< /Length ${text.length} >>\nstream\n${text}\nendstream`,
    "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
  ];
  let out = "%PDF-1.4\n";
  const offsets: number[] = [];
  objects.forEach((body, i) => {
    offsets.push(out.length);
    out += `${i + 1} 0 obj\n${body}\nendobj\n`;
  });
  const xref = out.length;
  out += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n`;
  for (const offset of offsets) out += `${String(offset).padStart(10, "0")} 00000 n \n`;
  out += `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`;
  return new TextEncoder().encode(out);
}

describe("openPdf", () => {
  // Node has no worker for the bundled worker URL; pdf.js then uses a worker module already present on globalThis.
  beforeAll(async () => {
    const workerModule = "pdfjs-dist/legacy/build/pdf.worker.mjs";
    (globalThis as { pdfjsWorker?: unknown }).pdfjsWorker = await import(/* @vite-ignore */ workerModule);
  });

  it("parses a document with the bundled pdf.js", async () => {
    const task = openPdf(tinyPdf());
    try {
      const doc = await task.promise;
      expect(doc.numPages).toBe(1);
      const page = await doc.getPage(1);
      const text = (await page.getTextContent()).items.map((item) => ("str" in item ? item.str : "")).join("");
      expect(text).toContain("Hello PDF");
    } finally {
      await task.destroy();
    }
  });

  it("puts the text of a page over it until it is taken away", async () => {
    // jsdom has no canvas; pdf.js measures the width of the text with one.
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(function (this: HTMLCanvasElement) {
      return { canvas: this, measureText: () => ({ width: 100, fontBoundingBoxAscent: 8, fontBoundingBoxDescent: 2 }) } as unknown as null;
    });
    const task = openPdf(tinyPdf());
    const holder = document.body.appendChild(document.createElement("div"));
    try {
      const page = await (await task.promise).getPage(1);
      const hide = showPdfText(page, holder, 2);
      const layer = holder.querySelector<HTMLElement>(".nx-pdf-text")!;
      await vi.waitFor(() => expect(layer.textContent).toBe("Hello PDF"));
      expect([layer.style.width, layer.style.height]).toEqual(["600px", "400px"]);

      // A drag from the text into empty space: the end element stands behind the selected piece until the release.
      const piece = [...layer.querySelectorAll("span")].find((span) => span.textContent === "Hello PDF")!;
      await vi.waitFor(() => expect(layer.lastElementChild?.className).toBe("nx-pdf-text-end"));
      const end = layer.lastElementChild!;
      const after = layer.insertBefore(document.createElement("span"), end);
      after.textContent = "next piece";
      document.dispatchEvent(new Event("pointerdown"));
      document.getSelection()!.setBaseAndExtent(piece.firstChild!, 0, piece.firstChild!, 5);
      document.dispatchEvent(new Event("selectionchange"));
      expect(layer.classList).toContain("is-selecting");
      expect(piece.nextSibling).toBe(end);
      document.dispatchEvent(new Event("pointerup"));
      expect(layer.classList).not.toContain("is-selecting");
      expect(layer.lastElementChild).toBe(end);
      expect(document.getSelection()!.toString()).toBe("Hello");

      // Typing and selecting elsewhere leaves the pages alone, or a long document slows down every key.
      const touched = vi.spyOn(Element.prototype, "append");
      const outside = holder.appendChild(document.createElement("p"));
      outside.textContent = "outside";
      document.getSelection()!.selectAllChildren(outside);
      document.dispatchEvent(new Event("selectionchange"));
      document.dispatchEvent(new Event("keyup"));
      document.dispatchEvent(new Event("pointerup"));
      expect(touched).not.toHaveBeenCalled();
      touched.mockRestore();
      outside.remove();

      hide();
      expect(holder.childElementCount).toBe(0);
    } finally {
      holder.remove();
      await task.destroy();
    }
  });

  it("rejects bytes that are not a PDF", async () => {
    const task = openPdf(new TextEncoder().encode("not a pdf"));
    await expect(task.promise).rejects.toThrow();
    await task.destroy();
  });
});
