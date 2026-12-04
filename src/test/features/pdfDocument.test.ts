/** @vitest-environment jsdom */

import { beforeAll, describe, expect, it } from "vitest";
import { openPdf } from "../../features/files/pdfDocument";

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

  it("rejects bytes that are not a PDF", async () => {
    const task = openPdf(new TextEncoder().encode("not a pdf"));
    await expect(task.promise).rejects.toThrow();
    await task.destroy();
  });
});
