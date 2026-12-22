package integration

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// importAdvisory imports one OSV record for ecosystem eco.
func importAdvisory(t *testing.T, f *graphFixture, tier reference.Tier, eco, id, record string) {
	t.Helper()
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	w, _ := zw.Create(id + ".json")
	_, _ = w.Write([]byte(record))
	_ = zw.Close()
	if _, err := reference.ImportAdvisories(context.Background(), f.db.Reference, tier, eco, bytes.NewReader(zb.Bytes()), int64(zb.Len())); err != nil {
		t.Fatal(err)
	}
}

// npmRegistryOf serves an npm registry stand-in for package versions
// ("name@version" -> files).
func npmRegistryOf(t *testing.T, pkgs map[string]map[string]string) string {
	t.Helper()
	tarballs := map[string][]byte{}
	for nv, files := range pkgs {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for p, body := range files {
			_ = tw.WriteHeader(&tar.Header{Name: "package/" + p, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte(body))
		}
		_ = tw.Close()
		_ = gz.Close()
		tarballs[nv] = buf.Bytes()
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for nv, b := range tarballs {
			name, version, _ := strings.Cut(nv, "@")
			switch r.URL.Path {
			case "/" + name + "/" + version:
				sum := sha512.Sum512(b)
				_, _ = w.Write([]byte(`{"name":"` + name + `","version":"` + version + `","dist":{"tarball":"` + srv.URL + "/" + name +
					"/-/" + name + "-" + version + `.tgz","integrity":"sha512-` + base64.StdEncoding.EncodeToString(sum[:]) + `"}}`))
				return
			case "/" + name + "/-/" + name + "-" + version + ".tgz":
				_, _ = w.Write(b)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestAdvisoriesThroughCrates: a crate the app's code never uses, locked
// only as another crate's dependency, is reachable through that crate:
// the reference worker reads the middle crate's Cargo.toml, so its call
// into the vulnerable crate is kept, fetches the vulnerable crate at the
// version Cargo.lock locks, and the RustSec function the advisory names is
// reached from the app's main through the middle crate, resolved by path.
func TestAdvisoriesThroughCrates(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	tier, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies")
	if err != nil {
		t.Fatal(err)
	}
	importAdvisory(t, f, tier, "cargo", "RUSTSEC-2026-0001", `{"id":"RUSTSEC-2026-0001","modified":"2026-11-01T00:00:00Z",
 "summary":"encode overflows","affected":[{"package":{"ecosystem":"crates.io","name":"vuln"},
 "ranges":[{"type":"SEMVER","events":[{"introduced":"0.0.0-0"},{"fixed":"1.3.0"}]}],
 "ecosystem_specific":{"affects":{"functions":["vuln::inner::encode"]}}}]}`)
	url := registryServer(t, map[string]map[string]string{
		"middle@0.4.0": {
			"Cargo.toml": "[package]\nname = \"middle\"\nversion = \"0.4.0\"\n\n[dependencies]\nvuln = \"1\"\n",
			"src/lib.rs": "/// Renders.\npub fn run() -> String { vuln::render(1) }\n\n/// Does not.\npub fn idle() {}\n",
		},
		"vuln@1.2.0": {
			"Cargo.toml":   "[package]\nname = \"vuln\"\nversion = \"1.2.0\"\n",
			"src/lib.rs":   "pub mod inner;\n\n/// Renders n.\npub fn render(n: i64) -> String { inner::encode(n) }\n",
			"src/inner.rs": "/// Encodes n.\npub fn encode(n: i64) -> String { String::new() }\n",
		},
	})
	app := writeModule(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"app\"\nversion = \"0.1.0\"\n\n[dependencies]\nmiddle = \"0.4\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"middle\"]\n\n" +
			"[[package]]\nname = \"middle\"\nversion = \"0.4.0\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\nchecksum = \"aa\"\ndependencies = [\"vuln\"]\n\n" +
			"[[package]]\nname = \"vuln\"\nversion = \"1.2.0\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\nchecksum = \"bb\"\n",
		"src/main.rs": "fn main() {\n    let _ = middle::run();\n}\n",
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemCargo: &reference.CargoFetcher{Static: url, Index: url}}}
	for i := range 3 {
		fetchDependencies(t, f.db)
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatalf("worker pass %d: %v", i, err)
		}
	}
	_, rep, err := f.graphs.Advisories(ctx, f.writer, codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "app"}, codegraph.AdvisoryInput{})
	if err != nil || len(rep.Matches) != 1 {
		t.Fatalf("matches: %+v %v", rep.Matches, err)
	}
	m := rep.Matches[0]
	if m.Level != codegraph.LevelReachable || m.Dep != "cargo:vuln" || m.Version != "1.2.0" || m.Uses != 0 {
		t.Fatalf("match: %+v", m)
	}
	if len(m.Via) != 1 || m.Via[0].Dependency != "cargo:middle@0.4.0" {
		t.Errorf("via: %+v", m.Via)
	}
	if len(m.Reach) != 1 || m.Reach[0].Node != "src/main.rs::main" || m.Reach[0].Target != "src/lib.rs::run" {
		t.Errorf("reaching uses: %+v", m.Reach)
	}
}

// TestAdvisoriesThroughPackages: an npm advisory naming no symbols cannot
// make a match reachable, but a package locked only as another's
// dependency is imported when the app's code calls code of that other
// package that uses it, and the match names the package it goes through;
// one the middle package's used code never touches stays pinned.
func TestAdvisoriesThroughPackages(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	tier, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"vuln", "unused"} {
		importAdvisory(t, f, tier, "npm", "GHSA-"+name, `{"id":"GHSA-`+name+`","modified":"2026-11-01T00:00:00Z","summary":"bad",
 "affected":[{"package":{"ecosystem":"npm","name":"`+name+`"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"9.0.0"}]}]}]}`)
	}
	url := npmRegistryOf(t, map[string]map[string]string{
		"middle@1.0.0": {
			"package.json": `{"name": "middle", "version": "1.0.0", "main": "index.js", "dependencies": {"vuln": "^2.0.0", "unused": "^1.0.0"}}`,
			"index.js": "import { render } from 'vuln';\nimport { other } from 'unused';\n\n" +
				"export function run() { return render(1); }\n\nexport function idle() { return other(); }\n",
		},
		"vuln@2.1.0": {
			"package.json": `{"name": "vuln", "version": "2.1.0", "main": "index.js"}`,
			"index.js":     "export function render(n) { return ''; }\n",
		},
		"unused@1.5.0": {
			"package.json": `{"name": "unused", "version": "1.5.0", "main": "index.js"}`,
			"index.js":     "export function other() { return 1; }\n",
		},
	})
	app := writeModule(t, map[string]string{
		"package.json": `{"name": "app", "dependencies": {"middle": "^1.0.0"}}`,
		"package-lock.json": `{"lockfileVersion": 3, "packages": {"": {"name": "app", "dependencies": {"middle": "^1.0.0"}},
  "node_modules/middle": {"version": "1.0.0", "integrity": "sha512-x", "dependencies": {"vuln": "^2.0.0", "unused": "^1.0.0"}},
  "node_modules/vuln": {"version": "2.1.0", "integrity": "sha512-y"},
  "node_modules/unused": {"version": "1.5.0", "integrity": "sha512-z"}}}`,
		"src/app.ts": "import { run } from \"middle\";\n\nexport function main() {\n  return run();\n}\n",
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemNPM: &reference.NPMFetcher{Registry: url}}}
	for i := range 3 {
		fetchDependencies(t, f.db)
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatalf("worker pass %d: %v", i, err)
		}
	}
	_, rep, err := f.graphs.Advisories(ctx, f.writer, codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "app"}, codegraph.AdvisoryInput{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]codegraph.AdvisoryMatch{}
	for _, m := range rep.Matches {
		got[m.Dep] = m
	}
	v := got["npm:vuln"]
	if v.Level != codegraph.LevelImported || v.Version != "2.1.0" || v.Why != "the advisory names no vulnerable symbols" {
		t.Fatalf("npm:vuln: %+v", v)
	}
	if len(v.Via) != 1 || v.Via[0].Dependency != "npm:middle@1.0.0" ||
		!slices.ContainsFunc(v.Reach, func(r codegraph.AdvisoryReach) bool {
			return r.Node == "src/app.ts::main" && r.Target == "index.js::run"
		}) {
		t.Errorf("npm:vuln path: via %+v, uses %+v", v.Via, v.Reach)
	}
	if u := got["npm:unused"]; u.Level != codegraph.LevelPinned || len(u.Via) != 0 || !strings.Contains(u.Why, "no use by this graph's code reaches it") {
		t.Errorf("npm:unused: %+v", u)
	}
}

// fileServer serves files by URL path.
func fileServer(t *testing.T, files map[string][]byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := files[r.URL.Path]; ok {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func zipOf(files map[string]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for p, body := range files {
		w, _ := zw.Create(p)
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	return buf.Bytes()
}

// TestAdvisoriesThroughDistributions: as TestAdvisoriesThroughPackages,
// for PyPI, whose names normalize (Vuln_Pkg in the middle distribution's
// METADATA is vuln-pkg) and whose wheels state their requirements only in
// METADATA.
func TestAdvisoriesThroughDistributions(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	tier, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies")
	if err != nil {
		t.Fatal(err)
	}
	importAdvisory(t, f, tier, "pypi", "PYSEC-2026-1", `{"id":"PYSEC-2026-1","modified":"2026-11-01T00:00:00Z","summary":"bad",
 "affected":[{"package":{"ecosystem":"PyPI","name":"vuln-pkg"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"3.0"}]}]}]}`)
	files := map[string][]byte{}
	var srv *httptest.Server
	wheel := func(name, version string, body map[string]string) {
		whl := strings.ReplaceAll(name, "-", "_") + "-" + version + "-py3-none-any.whl"
		data := zipOf(body)
		sum := sha256Hex(data)
		files["/files/"+whl] = data
		files["/pypi/"+name+"/"+version+"/json"] = []byte(`{"info":{"version":"` + version + `"},"urls":[{"filename":"` + whl +
			`","url":"SRV/files/` + whl + `","packagetype":"bdist_wheel","digests":{"sha256":"` + sum + `"}}]}`)
	}
	wheel("middle-lib", "1.0.0", map[string]string{
		"middle_lib/__init__.py":              "from .core import run\n",
		"middle_lib/core.py":                  "import vuln_pkg\n\ndef run():\n    return vuln_pkg.render(1)\n",
		"middle_lib-1.0.0.dist-info/METADATA": "Name: middle-lib\nRequires-Dist: Vuln_Pkg (>=2)\n",
	})
	wheel("vuln-pkg", "2.0.0", map[string]string{
		"vuln_pkg/__init__.py":              "def render(n):\n    return ''\n",
		"vuln_pkg-2.0.0.dist-info/METADATA": "Name: vuln-pkg\n",
	})
	srv = fileServer(t, files)
	for k, b := range files {
		files[k] = bytes.ReplaceAll(b, []byte("SRV"), []byte(srv.URL))
	}
	app := writeModule(t, map[string]string{
		"requirements.txt": "middle-lib==1.0.0\nvuln-pkg==2.0.0\n",
		"app/__init__.py":  "",
		"app/main.py":      "import middle_lib\n\ndef main():\n    return middle_lib.run()\n",
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemPyPI: &reference.PyPIFetcher{Registry: srv.URL}}}
	for i := range 3 {
		fetchDependencies(t, f.db)
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatalf("worker pass %d: %v", i, err)
		}
	}
	_, rep, err := f.graphs.Advisories(ctx, f.writer, codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "app"}, codegraph.AdvisoryInput{})
	if err != nil || len(rep.Matches) != 1 {
		t.Fatalf("matches: %+v %v", rep.Matches, err)
	}
	m := rep.Matches[0]
	if m.Level != codegraph.LevelImported || len(m.Via) != 1 || m.Via[0].Dependency != "pypi:middle-lib@1.0.0" ||
		!slices.ContainsFunc(m.Reach, func(r codegraph.AdvisoryReach) bool { return r.Node == "app/main.py::main" }) {
		t.Errorf("match: %+v", m)
	}
}

// TestAdvisoriesThroughArtifacts: as TestAdvisoriesThroughPackages, for
// Maven: the middle artifact's POM, published beside its sources jar, is
// read, so its Java's use of the vulnerable artifact is kept.
func TestAdvisoriesThroughArtifacts(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	tier, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies")
	if err != nil {
		t.Fatal(err)
	}
	importAdvisory(t, f, tier, "maven", "GHSA-mvn", `{"id":"GHSA-mvn","modified":"2026-11-01T00:00:00Z","summary":"bad",
 "affected":[{"package":{"ecosystem":"Maven","name":"org.vuln:vuln"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"3.0"}]}]}]}`)
	files := map[string][]byte{}
	artifact := func(group, name, version, pom string, src map[string]string) {
		dir := "/" + strings.ReplaceAll(group, ".", "/") + "/" + name + "/" + version + "/" + name + "-" + version
		jar := zipOf(src)
		files[dir+"-sources.jar"], files[dir+"-sources.jar.sha512"] = jar, []byte(sha512Hex(jar))
		files[dir+".pom"], files[dir+".pom.sha512"] = []byte(pom), []byte(sha512Hex([]byte(pom)))
	}
	artifact("com.mid", "mid", "1.0", `<project><groupId>com.mid</groupId><artifactId>mid</artifactId><version>1.0</version>
<dependencies><dependency><groupId>org.vuln</groupId><artifactId>vuln</artifactId><version>2.0</version></dependency></dependencies></project>`,
		map[string]string{"com/mid/Mid.java": "package com.mid;\n\nimport org.vuln.Render;\n\npublic final class Mid {\n    public static String run() { return Render.render(1); }\n}\n"})
	artifact("org.vuln", "vuln", "2.0", `<project><groupId>org.vuln</groupId><artifactId>vuln</artifactId><version>2.0</version></project>`,
		map[string]string{"org/vuln/Render.java": "package org.vuln;\n\npublic final class Render {\n    public static String render(int n) { return \"\"; }\n}\n"})
	srv := fileServer(t, files)
	app := writeModule(t, map[string]string{
		"pom.xml": `<project><groupId>com.shop</groupId><artifactId>app</artifactId><version>1</version><dependencies>
  <dependency><groupId>com.mid</groupId><artifactId>mid</artifactId><version>1.0</version></dependency>
  <dependency><groupId>org.vuln</groupId><artifactId>vuln</artifactId><version>2.0</version></dependency>
</dependencies></project>
`,
		"src/main/java/com/shop/App.java": "package com.shop;\n\nimport com.mid.Mid;\n\npublic class App {\n    public String main() { return Mid.run(); }\n}\n",
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemMaven: &reference.MavenFetcher{Repository: srv.URL}}}
	for i := range 3 {
		fetchDependencies(t, f.db)
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatalf("worker pass %d: %v", i, err)
		}
	}
	_, rep, err := f.graphs.Advisories(ctx, f.writer, codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "app"}, codegraph.AdvisoryInput{})
	if err != nil || len(rep.Matches) != 1 {
		t.Fatalf("matches: %+v %v", rep.Matches, err)
	}
	m := rep.Matches[0]
	if m.Level != codegraph.LevelImported || len(m.Via) != 1 || m.Via[0].Dependency != "maven:com.mid:mid@1.0" ||
		!slices.ContainsFunc(m.Reach, func(r codegraph.AdvisoryReach) bool { return r.Node == "com.shop.App.main" }) {
		t.Errorf("match: %+v", m)
	}
}

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func sha512Hex(b []byte) string { s := sha512.Sum512(b); return hex.EncodeToString(s[:]) }

// TestAdvisoriesThroughNuGet: as TestAdvisoriesThroughPackages, for
// NuGet: the middle package's nuspec dependencies are read, and C# names
// imported with a whole namespace (using Vuln.Lib; Render.Do) are uses in
// it, so the app's call through the middle package is found.
func TestAdvisoriesThroughNuGet(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	tier, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies")
	if err != nil {
		t.Fatal(err)
	}
	importAdvisory(t, f, tier, "nuget", "GHSA-nuget", `{"id":"GHSA-nuget","modified":"2026-11-01T00:00:00Z","summary":"bad",
 "affected":[{"package":{"ecosystem":"NuGet","name":"Vuln.Lib"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"3.0.0"}]}]}]}`)
	const commit = "89abcdef0123456789abcdef0123456789abcdef"
	ghFiles, regFiles := map[string][]byte{}, map[string][]byte{}
	var reg *httptest.Server
	pkg := func(id, version, deps, src string) {
		lid := strings.ToLower(id)
		nupkg := zipOf(map[string]string{lid + ".nuspec": `<package><metadata><id>` + id + `</id><version>` + version + `</version>` +
			`<repository type="git" url="https://github.com/tiny/` + id + `" commit="` + commit + `" />` + deps + `</metadata></package>`})
		sum := sha512.Sum512(nupkg)
		var tb bytes.Buffer
		gz := gzip.NewWriter(&tb)
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{Name: id + "-x/src/" + id + ".cs", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(src))})
		_, _ = tw.Write([]byte(src))
		_ = tw.Close()
		_ = gz.Close()
		ghFiles["/tiny/"+id+"/tar.gz/"+commit] = tb.Bytes()
		regFiles["/reg/"+lid+"/"+version+".json"] = []byte(`{"catalogEntry":"REG/catalog/` + lid + `.` + version + `.json"}`)
		regFiles["/catalog/"+lid+"."+version+".json"] = []byte(`{"packageHash":"` + base64.StdEncoding.EncodeToString(sum[:]) + `","packageHashAlgorithm":"SHA512"}`)
		regFiles["/flat/"+lid+"/"+version+"/"+lid+"."+version+".nupkg"] = nupkg
	}
	pkg("Mid.Lib", "1.0.0", `<dependencies><group targetFramework="net8.0"><dependency id="Vuln.Lib" version="[2.0.0, )" /></group></dependencies>`,
		"using Vuln.Lib;\n\nnamespace Mid.Lib;\n\npublic static class MidApi\n{\n    public static string Run() => Render.Do(1);\n}\n")
	pkg("Vuln.Lib", "2.0.0", "", "namespace Vuln.Lib;\n\npublic static class Render\n{\n    public static string Do(int n) => \"\";\n}\n")
	gh := fileServer(t, ghFiles)
	reg = fileServer(t, regFiles)
	regFiles["/v3/index.json"] = []byte(`{"resources":[{"@id":"REG/flat/","@type":"PackageBaseAddress/3.0.0"},{"@id":"REG/reg/","@type":"RegistrationsBaseUrl/3.6.0"}]}`)
	for k, b := range regFiles {
		regFiles[k] = bytes.ReplaceAll(b, []byte("REG"), []byte(reg.URL))
	}
	app := writeModule(t, map[string]string{
		"App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="Mid.Lib" Version="1.0.0" />` +
			`<PackageReference Include="Vuln.Lib" Version="2.0.0" /></ItemGroup></Project>` + "\n",
		"App/Orders.cs": "using Mid.Lib;\n\nnamespace Shop;\n\npublic class Orders\n{\n    public string Save() => MidApi.Run();\n}\n",
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemNuGet: &reference.NuGetFetcher{Index: reg.URL + "/v3/index.json", GitHub: gh.URL}}}
	for i := range 3 {
		fetchDependencies(t, f.db)
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatalf("worker pass %d: %v", i, err)
		}
	}
	_, rep, err := f.graphs.Advisories(ctx, f.writer, codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "app"}, codegraph.AdvisoryInput{})
	if err != nil || len(rep.Matches) != 1 {
		t.Fatalf("matches: %+v %v", rep.Matches, err)
	}
	m := rep.Matches[0]
	if m.Level != codegraph.LevelImported || len(m.Via) != 1 || m.Via[0].Dependency != "nuget:Mid.Lib@1.0.0" ||
		!slices.ContainsFunc(m.Reach, func(r codegraph.AdvisoryReach) bool { return r.Node == "App/Orders.cs::Shop.Orders.Save" }) {
		t.Errorf("match: %+v", m)
	}
}
