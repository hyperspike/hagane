package portal

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestPortal(t *testing.T, base string) *Portal {
	t.Helper()
	p, err := New(Options{Config: Config{BasePath: base}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The UI never answers for the API, the sign-in pages or, at the root,
// the server's other surfaces; unknown API paths get a JSON 404.
func TestSPAFallbackBoundaries(t *testing.T) {
	for _, base := range []string{"/portal", "/"} {
		p := newTestPortal(t, base)
		mux := http.NewServeMux()
		p.Register(mux)
		b := p.BasePath()
		for _, c := range []struct {
			method, path string
			status       int
			ctype        string
		}{
			{"GET", b + "/api/v1/nope", http.StatusUnauthorized, "application/json"},
			{"POST", b + "/api/v1/memories/x/approve", http.StatusUnauthorized, "application/json"},
			{"GET", b + "/m/123", http.StatusSeeOther, ""}, // client route: sign in first
			{"GET", b + "/assets/missing.js", http.StatusNotFound, ""},
			{"DELETE", b + "/m/123", http.StatusNotFound, "text/html"},
		} {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
			if rec.Code != c.status {
				t.Errorf("%s %s %s: status %d, want %d", base, c.method, c.path, rec.Code, c.status)
			}
			if c.ctype != "" && !strings.HasPrefix(rec.Header().Get("Content-Type"), c.ctype) {
				t.Errorf("%s %s %s: content type %q", base, c.method, c.path, rec.Header().Get("Content-Type"))
			}
		}
		if base == "/" {
			for _, path := range []string{"/rpc/x", "/mcp/x", "/oauth/x", "/.well-known/x"} {
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
				if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "__CODEBOARD") {
					t.Errorf("root %s: status %d", path, rec.Code)
				}
			}
		}
	}
}

func TestSPAIndexHasBase(t *testing.T) {
	s, err := newSPA("/team/portal")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(s.index), `<base href="/team/portal/">`) {
		t.Errorf("index lacks base: %s", s.index)
	}
}
