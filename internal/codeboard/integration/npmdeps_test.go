package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// npmRegistry serves an npm registry stand-in for one package version.
func npmRegistry(t *testing.T, name, version string, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for p, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: "package/" + p, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	sum := sha512.Sum512(buf.Bytes())
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + name + "/" + version:
			_, _ = w.Write([]byte(`{"name":"` + name + `","version":"` + version + `","dist":{"tarball":"` + srv.URL + "/" + name +
				"/-/" + name + "-" + version + `.tgz","integrity":"sha512-` + base64.StdEncoding.EncodeToString(sum[:]) + `"}}`))
		case "/" + name + "/-/" + name + "-" + version + ".tgz":
			_, _ = w.Write(buf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestNPMDependencies: a TypeScript app's uses of a package its lockfile
// pins resolve, once the reference worker has fetched it, through the
// package's entry point and re-exports to its declarations.
func TestNPMDependencies(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	if _, _, err := reference.InitTier(ctx, f.db.Operator); err != nil {
		t.Fatal(err)
	}
	url := npmRegistry(t, "tinyui", "1.2.0", map[string]string{
		"package.json":     `{"name": "tinyui", "version": "1.2.0", "types": "index.d.ts"}`,
		"index.d.ts":       "export * from './button';\nexport { Panel as Box } from './panel';\n",
		"button.d.ts":      "/** A button. */\nexport declare class Button {\n  click(): void;\n}\n",
		"panel.d.ts":       "export declare function Panel(): void;\n",
		"button.js":        "export class Button { click() {} }\n",
		"internal/util.ts": "export const x = 1;\n",
	})
	app := writeModule(t, map[string]string{
		"package.json": `{"name": "app", "dependencies": {"tinyui": "^1.0.0"}}`,
		"package-lock.json": `{"lockfileVersion": 3, "packages": {"": {"name": "app"},
  "node_modules/tinyui": {"version": "1.2.0", "resolved": "https://registry.npmjs.org/tinyui/-/tinyui-1.2.0.tgz", "integrity": "sha512-x"}}}`,
		"src/app.ts": "import { Button, Box, Missing } from \"tinyui\";\n\nexport function run() {\n  new Button().click();\n  Box();\n  Missing();\n}\n",
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemNPM: &reference.NPMFetcher{Registry: url}}}
	fetchDependencies(t, f.db)
	pass, err := w.RunOnce(ctx)
	if err != nil || pass.Fetched != 1 {
		t.Fatalf("worker: %+v %v", pass, err)
	}
	_, d, err := f.graphs.Node(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}, "src/app.ts::run", 50)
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
	}
	for target, key := range map[string]string{
		".::Button": "button.d.ts::Button", ".::Box": "panel.d.ts::Panel", ".::Missing": "",
	} {
		if got[target] != key {
			t.Errorf("%s resolved to %q, want %q (all %v)", target, got[target], key, got)
		}
	}
	if pass.Missed == 0 {
		t.Errorf("Missing should be looked up and not found: %+v", pass)
	}
}
