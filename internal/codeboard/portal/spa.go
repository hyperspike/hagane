package portal

import (
	"bytes"
	"errors"
	"html"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/webui"
)

// The web UI (internal/webui) is served at the base path. index.html is
// answered for every client route under it, so the UI's own URLs (/s/...,
// /m/..., /graph/...) load directly. Hashed assets are cached for a year;
// index.html is never cached, so a new release takes effect on the next
// load.

// basePlaceholder is replaced in index.html with the base path, so relative
// asset URLs and the router work under any mount point.
const basePlaceholder = "/__CODEBOARD_BASE__/"

type spa struct {
	files fs.FS
	index []byte
}

func newSPA(base string) (*spa, error) {
	files := webui.FS()
	raw, err := fs.ReadFile(files, "index.html")
	if err != nil {
		return nil, errors.New("web UI: index.html missing from the build")
	}
	if !bytes.Contains(raw, []byte(basePlaceholder)) {
		return nil, errors.New("web UI: index.html lacks the base placeholder")
	}
	// The base path is validated (no quotes or angle brackets); escape it
	// anyway, since it lands in an attribute.
	index := bytes.Replace(raw, []byte(basePlaceholder), []byte(html.EscapeString(base+"/")), 1)
	return &spa{files: files, index: index}, nil
}

// spaCSP extends the portal's policy for the UI's own scripts and API calls.
// base-uri 'self' admits the <base> element above; there is still no
// inline script or style and no eval.
func (p *Portal) buildSPACSP() string {
	form := []string{"'self'"}
	form = append(form, p.cfg.FormActionOrigins...)
	if p.o.SSO != nil {
		form = append(form, p.o.SSO.Origins()...)
	}
	csp := "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; " +
		"frame-ancestors 'none'; base-uri 'self'; form-action " + strings.Join(form, " ")
	if p.cfg.CSPExtra != "" {
		csp += "; " + p.cfg.CSPExtra
	}
	return csp
}

// reservedUnderBase are paths under the base that never fall back to the
// UI: the API answers its own 404s, and the server-rendered pages stay
// server-rendered.
var reservedUnderBase = []string{APIPrefix + "/", "/login", "/logout", "/static/", "/account/link/"}

// reservedRoot are the server's other surfaces, for a portal mounted at the
// root of its hostname.
var reservedRoot = []string{"/rpc/", "/mcp", "/oauth/", "/.well-known/", "/healthz", "/readyz", "/welcome"}

// serveSPA answers GET requests under the base path: a built file if one
// matches, else index.html for a signed-in viewer, else the sign-in page.
func (p *Portal) serveSPA(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, p.base)
	for _, x := range reservedUnderBase {
		if rel == strings.TrimSuffix(x, "/") || strings.HasPrefix(rel, x) {
			p.notFound(w, r)
			return
		}
	}
	if p.base == "" {
		for _, x := range reservedRoot {
			if r.URL.Path == strings.TrimSuffix(x, "/") || strings.HasPrefix(r.URL.Path, x) {
				http.NotFound(w, r)
				return
			}
		}
	}
	if p.spa == nil {
		p.notFound(w, r)
		return
	}
	if name := strings.TrimPrefix(path.Clean("/"+rel), "/"); name != "" && name != "index.html" {
		if b, err := fs.ReadFile(p.spa.files, name); err == nil {
			ct := mime.TypeByExtension(path.Ext(name))
			if ct == "" {
				ct = "application/octet-stream"
			}
			w.Header().Set("Content-Type", ct)
			if strings.HasPrefix(name, "assets/") {
				// Vite puts a content hash in every asset name.
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "public, max-age=3600")
			}
			_, _ = w.Write(b) //nolint:gosec // G705: a file from the embedded build, not request data
			return
		}
		if strings.HasPrefix(name, "assets/") || path.Ext(name) != "" && !strings.Contains(name, "/") {
			p.notFound(w, r)
			return
		}
	}
	// Client routes need a session; without one, sign in first and come
	// back here.
	ck, err := r.Cookie(p.cookieName())
	if err != nil {
		p.toLogin(w, r)
		return
	}
	if _, err := p.sess.lookup(r.Context(), ck.Value); err != nil {
		if !errors.Is(err, ErrNoSession) {
			p.log.Error("session lookup", "err", err, "request_id", memory.RequestID(r.Context()))
		}
		p.clearSessionCookie(w)
		p.toLogin(w, r)
		return
	}
	w.Header().Set("Content-Security-Policy", p.spaCSP)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(p.spa.index)
}
