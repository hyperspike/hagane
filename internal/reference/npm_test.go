package reference

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestNPMFetcher: a package is verified against the registry's integrity
// hash and extracted, its declarations preferred, with package.json's
// entry points as re-exports; a mismatch and a tarball elsewhere than the
// registry are refused.
func TestNPMFetcher(t *testing.T) {
	good := crateArchive(t, "package/", map[string]string{
		"package.json":     `{"name": "tinyui", "version": "1.0.0", "exports": {".": {"types": "./dist/index.d.ts", "import": "./dist/index.js"}, "./theme": "./dist/theme.js"}, "dependencies": {"clsx": "^2.0.0"}}`,
		"dist/index.js":    "export * from './button.js';\n",
		"dist/index.d.ts":  "export * from './button';\n",
		"dist/button.d.ts": "import { ClassValue } from 'clsx';\nexport declare class Button { click(): void }\nexport declare function cn(...inputs: ClassValue[]): string;\n",
		"dist/button.js":   "export class Button { click() {} }\n",
		"dist/theme.d.ts":  "export declare const theme: string;\n",
		"README.md":        "# tinyui\n",
	})
	sri := func(b []byte) string {
		s := sha512.Sum512(b)
		return "sha512-" + base64.StdEncoding.EncodeToString(s[:])
	}
	var srvURL string
	docs := map[string]func() string{
		"/tinyui/1.0.0": func() string {
			return `{"name":"tinyui","version":"1.0.0","dist":{"tarball":"` + srvURL + `/tinyui/-/tinyui-1.0.0.tgz","integrity":"` + sri(good) + `"}}`
		},
		"/tinyui/1.0.1": func() string {
			return `{"name":"tinyui","version":"1.0.1","dist":{"tarball":"` + srvURL + `/tinyui/-/tinyui-1.0.0.tgz","integrity":"` + sri([]byte("x")) + `"}}`
		},
		"/tinyui/1.0.2": func() string {
			return `{"name":"tinyui","version":"1.0.2","dist":{"tarball":"https://evil.example/t.tgz","integrity":"` + sri(good) + `"}}`
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d, ok := docs[r.URL.Path]; ok {
			_, _ = w.Write([]byte(d()))
			return
		}
		if r.URL.Path == "/tinyui/-/tinyui-1.0.0.tgz" {
			_, _ = w.Write(good)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	srvURL = srv.URL
	f := &NPMFetcher{Registry: srv.URL}
	ctx := context.Background()
	m, err := f.Fetch(ctx, "tinyui", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	var entries []any
	for _, file := range m.Files {
		paths[file.Path] = true
		for _, n := range file.Nodes {
			if file.Path == "package.json" && n.Key == "package.json" {
				entries, _ = n.Attrs["reexports"].([]any)
			}
		}
	}
	if !paths["dist/index.d.ts"] || !paths["dist/button.d.ts"] || paths["dist/button.js"] || m.Verified != VerifiedIntegrity {
		t.Errorf("extracted %v (%s)", paths, m.Verified)
	}
	want := map[string]string{".::*": "file:dist/index.d.ts::*", "theme::*": "file:dist/theme.d.ts::*"}
	for _, e := range entries {
		p := e.([]any)
		if want[p[0].(string)] != p[1].(string) {
			t.Errorf("entry %v", p)
		}
		delete(want, p[0].(string))
	}
	if len(want) != 0 {
		t.Errorf("entries missing: %v (got %v)", want, entries)
	}
	// package.json is read, so the package's uses of its dependencies are
	// kept.
	if got := usesOf(m, "clsx"); len(got) == 0 || got[0].Target != ".::ClassValue" {
		t.Errorf("uses of clsx: %+v", got)
	}
	if _, err := f.Fetch(ctx, "tinyui", "1.0.1"); !errors.Is(err, ErrHashMismatch) {
		t.Errorf("integrity mismatch: %v", err)
	}
	if _, err := f.Fetch(ctx, "tinyui", "1.0.2"); err == nil {
		t.Error("a tarball off the registry was fetched")
	}
	if _, err := f.Fetch(ctx, "../evil", "1.0.0"); err == nil {
		t.Error("a name with a path accepted")
	}
}
