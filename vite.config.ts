import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { acceptanceWatchIgnored } from "./scripts/lib/vite-watch-ignores.mjs";
import { olderEnginesCss } from "./scripts/lib/vite-older-engines.mjs";
import { pdfjsAssetsPlugin } from "./scripts/lib/vite-pdfjs-assets.mjs";

const root = path.dirname(fileURLToPath(import.meta.url));

const config = defineConfig({
  plugins: [react(), tailwindcss(), pdfjsAssetsPlugin(root)],
  css: { postcss: { plugins: [olderEnginesCss()] } },
  clearScreen: false,
  server: {
    port: 1420,
    strictPort: true,
    // The root accumulates artifact dirs like .tower/target (up to millions of
    // files in the main checkout): vite dev watches the whole root by default
    // and would walk all of them, blowing past a 2GB heap into OOM (M238).
    // The ignore rules anchor on the root itself, reusing the shared helper in
    // scripts/lib/vite-watch-ignores.mjs.
    watch: { ignored: acceptanceWatchIgnored(root) },
  },
  // Dep scanning collects entries via **/*.html by default and would also walk
  // into artifact dirs; pin it to the single HTML entry.
  // optimizeDeps and server only affect dev; the production build output is
  // unaffected.
  optimizeDeps: { entries: ["index.html"] },
  envPrefix: ["VITE_"],
  // pdf.js starts its worker as a module and, where a worker cannot start, imports the same file for its export,
  // which Vite drops from a worker.
  worker: {
    format: "es",
    plugins: () => [{ name: "nexterm-worker-exports", options: (options) => ({ ...options, preserveEntrySignatures: "strict" }) }],
  },
  build: {
    // The oldest engines the apps start on: Android WebView 105 and the WebKit of iOS 15 and macOS 12. The target
    // rewrites syntax only; what else those engines lack is in scripts/lib/vite-older-engines.mjs, and
    // src/main.tsx says so where the interface cannot be shown at all.
    target: ["chrome105", "safari15"],
    sourcemap: false,
    // Default limit: the entry and every lazy chunk stay under it, so size regressions show up in the build log.
    chunkSizeWarningLimit: 500,
    rolldownOptions: {
      output: {
        // Vendor groups keep their content hash across app-only releases. Language packs
        // (@codemirror/legacy-modes) and the AI change review's merge view (@codemirror/merge) are
        // deliberately left out so each loads on demand.
        codeSplitting: {
          groups: [
            { name: "vendor-react", test: /node_modules[\\/](react|react-dom|scheduler)[\\/]/, priority: 30 },
            { name: "vendor-xterm", test: /node_modules[\\/]@xterm[\\/]xterm[\\/]/, priority: 20 },
            {
              name: "vendor-codemirror",
              test: /node_modules[\\/](@codemirror[\\/](?!legacy-modes|merge)[^\\/]+|@lezer[\\/][^\\/]+|style-mod|w3c-keyname|crelt)[\\/]/,
              priority: 10,
            },
          ],
        },
      },
    },
  },
  test: {
    // CI runners are small; a larger local host can raise this with VITEST_MAX_WORKERS.
    maxWorkers: Number(process.env.VITEST_MAX_WORKERS) || 2,
    environment: "node",
    include: ["src/test/**/*.test.ts", "src/test/**/*.test.tsx"],
    setupFiles: ["src/test/setup.ts"],
    clearMocks: true,
    restoreMocks: true,
    unstubGlobals: true,
  },
});

export default config;
