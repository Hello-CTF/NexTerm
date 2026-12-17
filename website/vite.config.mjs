import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

const root = new URL(".", import.meta.url).pathname;

export default defineConfig({
  root,
  publicDir: "public",
  plugins: [react()],
  build: {
    outDir: "../_site",
    emptyOutDir: true,
    // /en/ serves the same app with static English metadata for crawlers and link previews.
    rollupOptions: { input: { main: `${root}index.html`, en: `${root}en/index.html` } },
  },
});
