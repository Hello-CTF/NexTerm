// The worker of pdf.js goes through the build like the app's own code, because its class syntax is newer than the
// engines the app still runs on (WebKit before 16.4).
import "./pdfPolyfills";
// @ts-expect-error pdfjs-dist has no types for its worker.
export { WorkerMessageHandler } from "pdfjs-dist/legacy/build/pdf.worker.mjs";
