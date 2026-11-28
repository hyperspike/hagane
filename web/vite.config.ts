import { fileURLToPath } from 'node:url'
import { defineConfig } from 'vitest/config'
import vue from '@vitejs/plugin-vue'

const backend = 'http://127.0.0.1:8080'

// The app is served by the Go binary under the portal base path, which is
// only known at run time: index.html carries <base href="<base>/">, and every
// asset URL is relative so it resolves against that element.
export default defineConfig({
  base: './',
  plugins: [vue()],
  resolve: {
    alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) },
  },
  build: {
    outDir: '../internal/webui/dist',
    emptyOutDir: true,
    assetsDir: 'assets',
    // Inlined assets become data: URLs; keep every asset a file.
    assetsInlineLimit: 0,
    // The polyfill is an inline script, which the CSP forbids.
    modulePreload: { polyfill: false },
    cssCodeSplit: true,
    sourcemap: false,
    target: 'es2022',
    chunkSizeWarningLimit: 800,
  },
  server: {
    proxy: {
      '/portal/api': backend,
      '/portal/login': backend,
      '/portal/logout': backend,
      '/portal/account/link': backend,
    },
  },
  test: {
    environment: 'jsdom',
    include: ['tests/**/*.test.ts'],
  },
})
