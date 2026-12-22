package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// pypiRegistry serves a PyPI JSON API stand-in for one wheel.
func pypiRegistry(t *testing.T, name, version string, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for p, body := range files {
		w, _ := zw.Create(p)
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	sum := sha256.Sum256(buf.Bytes())
	whl := name + "-" + version + "-py3-none-any.whl"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pypi/" + name + "/" + version + "/json":
			_, _ = w.Write([]byte(`{"info":{"version":"` + version + `"},"urls":[{"filename":"` + whl + `","url":"` + srv.URL + "/files/" + whl +
				`","packagetype":"bdist_wheel","digests":{"sha256":"` + hex.EncodeToString(sum[:]) + `"}}]}`))
		case "/files/" + whl:
			_, _ = w.Write(buf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestPyPIDependencies: a Python app's uses of a distribution its
// requirements pin resolve, once the reference worker has fetched the
// wheel, through the package's __init__ re-exports to its declarations.
func TestPyPIDependencies(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	if _, _, err := reference.InitTier(ctx, f.db.Operator); err != nil {
		t.Fatal(err)
	}
	url := pypiRegistry(t, "tinyhttp", "1.4.0", map[string]string{
		"tinyhttp/__init__.py":              "from .sessions import Session\nfrom .api import *\n",
		"tinyhttp/sessions.py":              "class Session:\n    \"\"\"A session.\"\"\"\n    def mount(self, prefix, adapter):\n        pass\n",
		"tinyhttp/api.py":                   "def get(url):\n    \"\"\"GET url.\"\"\"\n    pass\n",
		"tinyhttp/adapters.py":              "class HTTPAdapter:\n    pass\n",
		"tinyhttp-1.4.0.dist-info/METADATA": "Name: tinyhttp\n",
	})
	app := writeModule(t, map[string]string{
		"requirements.txt": "tinyhttp==1.4.0\n",
		"app/__init__.py":  "",
		"app/main.py": `import tinyhttp
from tinyhttp.adapters import HTTPAdapter

def fetch(url):
    s = tinyhttp.Session()
    s.mount("https://", HTTPAdapter())
    tinyhttp.missing()
    return tinyhttp.get(url)
`,
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemPyPI: &reference.PyPIFetcher{Registry: url}}}
	fetchDependencies(t, f.db)
	pass, err := w.RunOnce(ctx)
	if err != nil || pass.Fetched != 1 {
		t.Fatalf("worker: %+v %v", pass, err)
	}
	_, d, err := f.graphs.Node(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}, "app/main.py::fetch", 50)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, u := range d.ExternalUses {
		k := ""
		if u.Resolved != nil {
			k = u.Resolved.Key
		}
		got[u.Target] = k
		if u.Dependency != "pypi:tinyhttp@1.4.0" {
			t.Errorf("use %+v: dependency %s", u, u.Dependency)
		}
	}
	for target, key := range map[string]string{
		"tinyhttp.Session":              "tinyhttp/sessions.py::Session",
		"tinyhttp.get":                  "tinyhttp/api.py::get",
		"tinyhttp.adapters.HTTPAdapter": "tinyhttp/adapters.py::HTTPAdapter",
		"tinyhttp.missing":              "",
	} {
		if got[target] != key {
			t.Errorf("%s resolved to %q, want %q (all %v)", target, got[target], key, got)
		}
	}
}
