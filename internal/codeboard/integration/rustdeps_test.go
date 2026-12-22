package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
)

// registryServer serves a crates.io stand-in: the sparse index and .crate
// archives, built from crates' files.
func registryServer(t *testing.T, crates map[string]map[string]string) string {
	t.Helper()
	index := map[string]string{}
	archives := map[string][]byte{}
	names := make([]string, 0, len(crates))
	for k := range crates {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, nv := range names {
		name, version := nv[:bytes.IndexByte([]byte(nv), '@')], nv[bytes.IndexByte([]byte(nv), '@')+1:]
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for p, body := range crates[nv] {
			_ = tw.WriteHeader(&tar.Header{Name: name + "-" + version + "/" + p, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte(body))
		}
		_ = tw.Close()
		_ = gz.Close()
		sum := sha256.Sum256(buf.Bytes())
		path := "/" + name[:2] + "/" + name[2:4] + "/" + name
		index[path] += `{"name":"` + name + `","vers":"` + version + `","cksum":"` + hex.EncodeToString(sum[:]) + `"}` + "\n"
		archives["/crates/"+name+"/"+name+"-"+version+".crate"] = buf.Bytes()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := index[r.URL.Path]; ok {
			_, _ = w.Write([]byte(b))
			return
		}
		if b, ok := archives[r.URL.Path]; ok {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestRustDependencies: a crate's uses of a declared crate resolve, once
// the reference worker has fetched the version Cargo.lock pins, to the
// crate's declarations, through its re-exports.
func TestRustDependencies(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	url := registryServer(t, map[string]map[string]string{
		"tinyjson@1.0.3": {
			"Cargo.toml":       "[package]\nname = \"tinyjson\"\nversion = \"1.0.3\"\n",
			"src/lib.rs":       "pub mod value;\nmod ser;\n\npub use crate::value::Value;\npub use self::ser::*;\n",
			"src/value/mod.rs": "/// A JSON value.\npub enum Value { Null }\n\nimpl Value {\n    pub fn from(n: i64) -> Value { Value::Null }\n}\n",
			"src/ser.rs":       "/// Serializes v.\npub fn to_string<T>(v: &T) -> String { String::new() }\n",
		},
	})
	app := writeModule(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"app\"\nversion = \"0.1.0\"\n\n[dependencies]\ntinyjson = \"1\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"tinyjson\"]\n\n" +
			"[[package]]\nname = \"tinyjson\"\nversion = \"1.0.3\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\nchecksum = \"aa\"\n",
		"src/main.rs": "use tinyjson::Value;\n\nfn main() {\n    let v = Value::from(1);\n    let _ = tinyjson::to_string(&v);\n    let _ = tinyjson::missing();\n}\n",
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	r := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version,
		Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemCargo: &reference.CargoFetcher{Static: url, Index: url}}}
	fetchDependencies(t, f.db)
	pass, err := w.RunOnce(ctx)
	if err != nil || pass.Fetched != 1 || pass.Resolved != 3 || pass.Missed != 1 {
		t.Fatalf("worker: %+v %v (want 3 resolved: the import of Value, Value::from, to_string; missing() missed)", pass, err)
	}
	_, d, err := f.graphs.Node(ctx, f.writer, codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "app"}, "src/main.rs::main", 50)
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
		if u.Dependency != "cargo:tinyjson@1.0.3" {
			t.Errorf("use %+v: dependency %s", u, u.Dependency)
		}
	}
	for target, key := range map[string]string{
		"Value::from": "src/value/mod.rs::Value.from", "to_string": "src/ser.rs::to_string", "missing": "",
	} {
		if got[target] != key {
			t.Errorf("%s resolved to %q, want %q (all %v)", target, got[target], key, got)
		}
	}
	graphs := codegraph.NewService(f.pool, f.svc)
	dep, err := sourcepolicy.ParseDeployment("full", "full")
	if err != nil {
		t.Fatal(err)
	}
	graphs.Policy = sourcepolicy.New(f.pool, dep)
	_, src, err := graphs.Source(ctx, f.writer, codegraph.GraphRef{Dependency: "cargo:tinyjson@1.0.3"},
		codegraph.SourceInput{Node: "src/ser.rs::to_string"})
	if err != nil || src.Text == "" {
		t.Errorf("the crate's source: %+v %v", src, err)
	}
	_ = r
}
