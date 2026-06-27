import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// Build to web/dist; the Go binary embeds this directory in Phase 2+.
// During dev, proxy API calls to the loopback Go server.
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: "dist",
    emptyOutDir: true,
    // Disable asset inlining so no data: URIs are emitted — keeps the CSP
    // strict (img-src/font-src 'self', no data:). Small assets become real
    // same-origin files instead.
    assetsInlineLimit: 0,
  },
  server: {
    port: 5173,
    proxy: {
      // ws: true so the terminal WebSocket (/api/terminal/ws) proxies in dev too.
      "/api": { target: "http://127.0.0.1:8765", ws: true },
      "/healthz": "http://127.0.0.1:8765",
    },
  },
});
