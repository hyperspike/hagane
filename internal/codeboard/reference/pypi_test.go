package reference

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func wheel(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for p, body := range files {
		w, err := zw.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestPyPIFetcher: a pure wheel is preferred, verified against its digest
// and its package extracted without tests or metadata; a mismatch and a
// file elsewhere than the registry are refused.
func TestPyPIFetcher(t *testing.T) {
	whl := wheel(t, map[string]string{
		"tinyhttp/__init__.py":                   "from .sessions import Session\n",
		"tinyhttp/sessions.py":                   "import idna\n\nclass Session:\n    def get(self, url): return idna.encode(url)\n",
		"tinyhttp/tests/test_x.py":               "def test(): pass\n",
		"tinyhttp-1.0.0.dist-info/METADATA":      "Name: tinyhttp\nRequires-Dist: idna (>=2.5)\nRequires-Dist: pytest ; extra == 'test'\n\nRequires-Dist: not-a-header\n",
		"tinyhttp-1.0.0.dist-info/top_level.txt": "tinyhttp\n",
	})
	sum := sha256.Sum256(whl)
	var srvURL string
	docs := map[string]func() string{
		"/pypi/tinyhttp/1.0.0/json": func() string {
			return `{"info":{"version":"1.0.0"},"urls":[
 {"filename":"tinyhttp-1.0.0.tar.gz","url":"` + srvURL + `/files/tinyhttp-1.0.0.tar.gz","packagetype":"sdist","digests":{"sha256":"` + hex.EncodeToString(sum[:]) + `"}},
 {"filename":"tinyhttp-1.0.0-py3-none-any.whl","url":"` + srvURL + `/files/tinyhttp-1.0.0-py3-none-any.whl","packagetype":"bdist_wheel","digests":{"sha256":"` + hex.EncodeToString(sum[:]) + `"}}]}`
		},
		"/pypi/tinyhttp/1.0.1/json": func() string {
			return `{"urls":[{"filename":"tinyhttp-1.0.1-py3-none-any.whl","url":"` + srvURL + `/files/tinyhttp-1.0.0-py3-none-any.whl","packagetype":"bdist_wheel","digests":{"sha256":"` + hex.EncodeToString(make([]byte, 32)) + `"}}]}`
		},
		"/pypi/tinyhttp/1.0.2/json": func() string {
			return `{"urls":[{"filename":"tinyhttp-1.0.2-py3-none-any.whl","url":"https://evil.example/x.whl","packagetype":"bdist_wheel","digests":{"sha256":"` + hex.EncodeToString(sum[:]) + `"}}]}`
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d, ok := docs[r.URL.Path]; ok {
			_, _ = w.Write([]byte(d()))
			return
		}
		if r.URL.Path == "/files/tinyhttp-1.0.0-py3-none-any.whl" {
			_, _ = w.Write(whl)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	srvURL = srv.URL
	f := &PyPIFetcher{Registry: srv.URL}
	ctx := context.Background()
	m, err := f.Fetch(ctx, "tinyhttp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for _, file := range m.Files {
		paths[file.Path] = true
	}
	// METADATA's requirements are read (not an extra's, nor the
	// description), so the distribution's uses of idna are kept.
	if got := usesOf(m, "idna"); len(got) != 1 || got[0].Target != "idna.encode" {
		t.Errorf("uses of idna: %+v", got)
	}
	if !paths["tinyhttp/__init__.py"] || !paths["tinyhttp/sessions.py"] || paths["tinyhttp/tests/test_x.py"] || m.Verified != VerifiedDigest {
		t.Errorf("extracted %v (%s, from %s)", paths, m.Verified, m.CheckedBy)
	}
	if _, err := f.Fetch(ctx, "tinyhttp", "1.0.1"); !errors.Is(err, ErrHashMismatch) {
		t.Errorf("digest mismatch: %v", err)
	}
	if _, err := f.Fetch(ctx, "tinyhttp", "1.0.2"); err == nil {
		t.Error("a file off the registry was fetched")
	}
	if _, err := f.Fetch(ctx, "Tiny_HTTP", "1.0.0"); err == nil {
		t.Error("a name not in normal form accepted")
	}
}
