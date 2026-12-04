// Ships the data files pdf.js loads at runtime (CMaps for CJK text, standard fonts, image decoders, ICC profiles)
// under assets/pdfjs-<version>/, so a PDF renders without reaching any CDN. The version in the path keeps the
// immutable asset caching of the browser-mode server correct across pdf.js upgrades.
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";

const DIRS = ["cmaps", "standard_fonts", "wasm", "iccs"];
// QuickJS backs PDF scripting, which the viewer never enables.
const SKIP = /quickjs/i;

export function pdfjsPackage(root) {
  const require = createRequire(path.join(root, "package.json"));
  const manifest = require.resolve("pdfjs-dist/package.json");
  const { version } = JSON.parse(fs.readFileSync(manifest, "utf8"));
  return { dir: path.dirname(manifest), version };
}

export function pdfjsAssetFiles(pkgDir) {
  const files = [];
  for (const dir of DIRS) {
    const abs = path.join(pkgDir, dir);
    if (!fs.existsSync(abs)) continue;
    for (const name of fs.readdirSync(abs).sort()) {
      if (SKIP.test(name)) continue;
      const file = path.join(abs, name);
      if (fs.statSync(file).isFile()) files.push({ rel: `${dir}/${name}`, file });
    }
  }
  return files;
}

export function pdfjsAssetsPlugin(root) {
  const { dir, version } = pdfjsPackage(root);
  const prefix = `assets/pdfjs-${version}/`;
  const files = pdfjsAssetFiles(dir);
  const byPath = new Map(files.map((entry) => [prefix + entry.rel, entry.file]));
  return {
    name: "nexterm-pdfjs-assets",
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        const url = (req.url ?? "").split("?")[0].replace(/^\/+/, "");
        const file = byPath.get(url);
        if (!file) return next();
        res.setHeader("Content-Type", "application/octet-stream");
        fs.createReadStream(file).pipe(res);
      });
    },
    generateBundle() {
      for (const [fileName, file] of byPath) {
        this.emitFile({ type: "asset", fileName, source: fs.readFileSync(file) });
      }
    },
  };
}
