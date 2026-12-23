// Package web serves the SPA: the Vite build in web/dist, embedded in the
// binary (`make web` builds it; without a build the page says so). Every
// path that isn't a built file gets index.html, so the client router owns
// the URL space under / that the API, sign-in and SCIM mounts don't claim.
//
// Responses carry the strict CSP from docs/research/ui-security.md §2.3:
// only same-origin scripts and styles, no inline anything, and Trusted
// Types, with Vue's own policy ("vue") the only one allowed so far.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var dist embed.FS

// CSP is the Content-Security-Policy on every SPA response.
const CSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
	"connect-src 'self'; font-src 'self'; manifest-src 'self'; frame-ancestors 'none'; " +
	"base-uri 'none'; form-action 'self' https://github.com; require-trusted-types-for 'script'; trusted-types vue hagane-html dompurify"

// Handler serves the embedded build.
func Handler() http.Handler {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return handler(sub)
}

func handler(files fs.FS) http.Handler {
	index, _ := fs.ReadFile(files, "index.html")
	static := http.FileServerFS(files)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", CSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		// Hashed build output: cached for good, and never the SPA fallback,
		// so a stale tab asking for an old chunk gets a 404, not HTML.
		if name == "assets" || strings.HasPrefix(name, "assets/") {
			if !isFile(files, name) {
				http.NotFound(w, r)
				return
			}
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
			static.ServeHTTP(w, r)
			return
		}
		// Other top-level files from web/public (the favicon).
		if name != "" && name != "index.html" && !strings.Contains(name, "/") && isFile(files, name) {
			h.Set("Cache-Control", "public, max-age=3600")
			static.ServeHTTP(w, r)
			return
		}
		if index == nil {
			h.Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("The web UI isn't built into this binary: run `make web`, then rebuild.\n"))
			return
		}
		// The shell holds no user data, but it names the current asset
		// hashes, so it is revalidated on every load.
		h.Set("Cache-Control", "no-cache")
		h.Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(index)
	})
}

func isFile(files fs.FS, name string) bool {
	st, err := fs.Stat(files, name)
	return err == nil && !st.IsDir()
}
