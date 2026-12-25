// Vite builds the SPA into web/dist, which the Go binary embeds (web.go).
// The dev server is for localhost only (docs/research/ui-security.md §2.5):
// it proxies the API and sign-in to `make serve` on :8080. With
// HAGANE_DEV_SESSION set (`make web-dev` uses the fixture's sess-alice), the
// proxy sends that session cookie, so no IdP is needed in development.
import { fileURLToPath, URL } from "node:url";
import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";

const backend = process.env.HAGANE_DEV_BACKEND ?? "http://127.0.0.1:8080";
const session = process.env.HAGANE_DEV_SESSION;

const proxy = {
  target: backend,
  configure: (p: { on: (e: "proxyReq", f: (req: { setHeader: (k: string, v: string) => void }) => void) => void }) => {
    if (session) p.on("proxyReq", (req) => req.setHeader("Cookie", `__Host-session=${session}`));
  },
};

export default defineConfig({
  root: fileURLToPath(new URL(".", import.meta.url)),
  plugins: [vue()],
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  define: {
    // Composition API only, and no devtools hooks in production.
    __VUE_OPTIONS_API__: "false",
    __VUE_PROD_DEVTOOLS__: "false",
    __VUE_PROD_HYDRATION_MISMATCH_DETAILS__: "false",
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
    // No inline polyfill script, and no data: URIs for assets: the CSP
    // allows only same-origin files.
    modulePreload: { polyfill: false },
    assetsInlineLimit: 0,
    sourcemap: false,
    target: "es2022",
    // Two pages: the SPA, and the sandbox Mermaid draws in, which web.go
    // serves at an opaque origin (web/sandbox/mermaid.ts).
    rolldownOptions: {
      input: {
        main: fileURLToPath(new URL("./index.html", import.meta.url)),
        mermaid: fileURLToPath(new URL("./sandbox/mermaid.html", import.meta.url)),
      },
    },
  },
  server: {
    host: "127.0.0.1",
    port: 5173,
    strictPort: true,
    // /login itself is the SPA's sign-in page; /login/{idp} is the server's.
    proxy: { "/api/ui/sync": { ...proxy, ws: true }, "/api/ui": proxy, "^/login/": proxy, "/logout": proxy, "/unsubscribe/": proxy },
  },
});
