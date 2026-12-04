import assert from "node:assert/strict";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { pdfjsAssetFiles, pdfjsAssetsPlugin, pdfjsPackage } from "./vite-pdfjs-assets.mjs";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

test("ships the data files a PDF needs and leaves out the scripting engine", () => {
  const { dir } = pdfjsPackage(root);
  const names = pdfjsAssetFiles(dir).map((entry) => entry.rel);
  for (const needed of ["cmaps/UniGB-UCS2-H.bcmap", "cmaps/LICENSE", "standard_fonts/FoxitSerif.pfb", "wasm/openjpeg.wasm"]) {
    assert.ok(names.includes(needed), `missing ${needed}`);
  }
  assert.equal(names.some((name) => /quickjs/i.test(name)), false);
});

test("emits every file under the versioned asset path the viewer requests", () => {
  const { version } = pdfjsPackage(root);
  const emitted = [];
  pdfjsAssetsPlugin(root).generateBundle.call({ emitFile: (file) => emitted.push(file) });
  assert.ok(emitted.length > 100);
  for (const file of emitted) {
    assert.equal(file.type, "asset");
    assert.ok(file.fileName.startsWith(`assets/pdfjs-${version}/`), file.fileName);
  }
});
