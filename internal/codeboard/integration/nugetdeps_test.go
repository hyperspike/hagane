package integration

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestNuGetDependencies: a C# app's use of a type its project's package
// provides resolves, once the reference worker has fetched the package,
// verified it by the catalog's hash, and extracted the GitHub tree at the
// commit its nuspec records.
func TestNuGetDependencies(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	if _, _, err := reference.InitTier(ctx, f.db.Operator); err != nil {
		t.Fatal(err)
	}
	const commit = "89abcdef0123456789abcdef0123456789abcdef"
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	w1, _ := zw.Create("tiny.json.nuspec")
	_, _ = w1.Write([]byte(`<package><metadata><id>Tiny.Json</id><version>1.2.0</version>` +
		`<repository type="git" url="https://github.com/tiny/Tiny.Json" commit="` + commit + `" /></metadata></package>`))
	_ = zw.Close()
	pkg := zb.Bytes()
	sum := sha512.Sum512(pkg)
	var tb bytes.Buffer
	gz := gzip.NewWriter(&tb)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "pax_global_header", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": commit}})
	src := "namespace Tiny.Json;\n\npublic static class JsonConvert\n{\n    public static string SerializeObject(object o) => \"\";\n}\n"
	_ = tw.WriteHeader(&tar.Header{Name: "Tiny.Json-x/src/JsonConvert.cs", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(src))})
	_, _ = tw.Write([]byte(src))
	_ = tw.Close()
	_ = gz.Close()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tiny/Tiny.Json/tar.gz/"+commit {
			_, _ = w.Write(tb.Bytes())
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(gh.Close)
	var reg *httptest.Server
	reg = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/index.json":
			_, _ = w.Write([]byte(`{"resources":[{"@id":"` + reg.URL + `/flat/","@type":"PackageBaseAddress/3.0.0"},{"@id":"` + reg.URL + `/reg/","@type":"RegistrationsBaseUrl/3.6.0"}]}`))
		case "/reg/tiny.json/1.2.0.json":
			_, _ = w.Write([]byte(`{"catalogEntry":"` + reg.URL + `/catalog/tiny.json.1.2.0.json"}`))
		case "/catalog/tiny.json.1.2.0.json":
			_, _ = w.Write([]byte(`{"packageHash":"` + base64.StdEncoding.EncodeToString(sum[:]) + `","packageHashAlgorithm":"SHA512"}`))
		case "/flat/tiny.json/1.2.0/tiny.json.1.2.0.nupkg":
			_, _ = w.Write(pkg)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(reg.Close)

	app := writeModule(t, map[string]string{
		"App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="Tiny.Json" Version="1.2.0" /></ItemGroup></Project>` + "\n",
		"App/Orders.cs":  "using J = Tiny.Json.JsonConvert;\n\nnamespace Shop;\n\npublic class Orders\n{\n    public string Save(object o) => J.SerializeObject(o);\n}\n",
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemNuGet: &reference.NuGetFetcher{Index: reg.URL + "/v3/index.json", GitHub: gh.URL}}}
	fetchDependencies(t, f.db)
	pass, err := w.RunOnce(ctx)
	if err != nil || pass.Fetched != 1 {
		t.Fatalf("worker: %+v %v", pass, err)
	}
	_, d, err := f.graphs.Node(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}, "App/Orders.cs::Shop.Orders.Save", 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range d.ExternalUses {
		if u.Target == "Tiny.Json.JsonConvert.SerializeObject" {
			found = u.Dependency == "nuget:Tiny.Json@1.2.0" && u.Resolved != nil && strings.HasSuffix(u.Resolved.Key, "::Tiny.Json.JsonConvert.SerializeObject")
		}
	}
	if !found {
		t.Errorf("SerializeObject not resolved: %+v", d.ExternalUses)
	}
}
