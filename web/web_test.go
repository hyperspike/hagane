package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func get(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestHandler(t *testing.T) {
	h := handler(fstest.MapFS{
		"index.html":           {Data: []byte("<!doctype html><div id=app></div>")},
		"favicon.svg":          {Data: []byte("<svg/>")},
		"assets/index-abc.js":  {Data: []byte("console.log(1)")},
		"assets/index-abc.css": {Data: []byte("body{}")},
	})
	for _, tc := range []struct {
		target, cache, body string
		status              int
	}{
		{"/", "no-cache", "<!doctype html>", 200},
		{"/acme/widgets/tree/feature%2Fx/pkg", "no-cache", "<!doctype html>", 200},
		{"/acme/widgets/blob/main/README.md", "no-cache", "<!doctype html>", 200},
		{"/assets/index-abc.js", "public, max-age=31536000, immutable", "console.log(1)", 200},
		{"/assets/index-old.js", "", "", 404},
		{"/assets/", "", "", 404},
		{"/favicon.svg", "public, max-age=3600", "<svg/>", 200},
		{"/index.html", "no-cache", "<!doctype html>", 200},
	} {
		rec := get(t, h, http.MethodGet, tc.target)
		if rec.Code != tc.status {
			t.Errorf("%s: status %d, want %d", tc.target, rec.Code, tc.status)
			continue
		}
		if got := rec.Header().Get("Cache-Control"); got != tc.cache {
			t.Errorf("%s: Cache-Control %q, want %q", tc.target, got, tc.cache)
		}
		if !strings.HasPrefix(rec.Body.String(), tc.body) {
			t.Errorf("%s: body %q, want prefix %q", tc.target, rec.Body.String(), tc.body)
		}
		if rec.Header().Get("Content-Security-Policy") != CSP {
			t.Errorf("%s: no CSP", tc.target)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", tc.target)
		}
	}
	if rec := get(t, h, http.MethodPost, "/"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /: status %d, want 405", rec.Code)
	}
}

// TestSandbox: the Mermaid page runs at an opaque origin, framed only by
// the SPA, and the build's assets load from there.
func TestSandbox(t *testing.T) {
	h := handler(fstest.MapFS{
		"index.html":           {Data: []byte("<!doctype html>")},
		"sandbox/mermaid.html": {Data: []byte("<!doctype html><title>Diagram</title>")},
		"assets/mermaid-a.js":  {Data: []byte("x")},
	})
	rec := get(t, h, http.MethodGet, "/sandbox/mermaid.html")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Diagram") {
		t.Fatalf("sandbox: %d %q", rec.Code, rec.Body.String())
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.HasPrefix(csp, "sandbox allow-scripts;") || strings.Contains(csp, "allow-same-origin") || !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Errorf("sandbox CSP: %s", csp)
	}
	if rec.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Errorf("sandbox X-Frame-Options: %q", rec.Header().Get("X-Frame-Options"))
	}
	if got := get(t, h, http.MethodGet, "/assets/mermaid-a.js").Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("assets ACAO: %q", got)
	}
	// The SPA may frame its own pages, and no one may frame the SPA.
	if !strings.Contains(CSP, "frame-src 'self'") || get(t, h, http.MethodGet, "/").Header().Get("X-Frame-Options") != "DENY" {
		t.Error("the SPA's framing")
	}
}

func TestHandlerUnbuilt(t *testing.T) {
	rec := get(t, handler(fstest.MapFS{".keep": {}}), http.MethodGet, "/acme")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "make web") {
		t.Errorf("unbuilt: %d %q", rec.Code, rec.Body.String())
	}
}

func TestCSPIsStrict(t *testing.T) {
	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "*"} {
		if strings.Contains(CSP, bad) {
			t.Errorf("CSP allows %s", bad)
		}
	}
	for _, want := range []string{"default-src 'none'", "frame-ancestors 'none'", "require-trusted-types-for 'script'"} {
		if !strings.Contains(CSP, want) {
			t.Errorf("CSP lacks %s", want)
		}
	}
}

// TestFormAction: forms go to Hagane, and to GitHub for registering an App
// (EnterpriseImportNew.vue), and nowhere else.
func TestFormAction(t *testing.T) {
	for _, d := range strings.Split(CSP, ";") {
		if d = strings.TrimSpace(d); strings.HasPrefix(d, "form-action") {
			if d != "form-action 'self' https://github.com" {
				t.Errorf("CSP: %s", d)
			}
			return
		}
	}
	t.Error("CSP has no form-action")
}
