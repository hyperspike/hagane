// Package webui embeds the portal's Vue web UI (web/, built by Vite into
// dist/) when the binary is built with -tags webui, and a stand-in page
// otherwise. internal/portal serves it; see docs/decisions/web-ui.md.
package webui
