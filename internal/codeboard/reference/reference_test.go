package reference

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/sumdb"
	"golang.org/x/mod/sumdb/note"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

func TestParseConfig(t *testing.T) {
	env := func(kv ...string) func(string) (string, bool) {
		m := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	c, err := parseConfig(env())
	if err != nil || !c.Enabled(EcosystemGo) || !c.Enabled(EcosystemCargo) || c.Enabled(EcosystemNPM) || c.GoSumDB != DefaultGoSumDB {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	if c, _ := parseConfig(env("CODEBOARD_REFERENCE_FETCH", "off")); c.Enabled(EcosystemGo) {
		t.Fatal("off still fetches Go")
	}
	if c, _ := parseConfig(env("CODEBOARD_REFERENCE_REGISTRIES", "")); c.Fetch || c.Enabled(EcosystemGo) {
		t.Fatal("an empty registry list should turn fetching off")
	}
	c, err = parseConfig(env("CODEBOARD_REFERENCE_REGISTRIES", "go=https://athens.internal/,npm=https://registry.npmjs.org"))
	if err != nil || c.Registries[EcosystemGo] != "https://athens.internal" || !c.Enabled(EcosystemNPM) || c.Enabled(EcosystemCargo) {
		t.Fatalf("mirror list: %+v %v", c, err)
	}
	for _, bad := range []string{"go=http://proxy.example", "pip=https://pypi.org", "go", "go=https://u:p@proxy.example", "go=https://proxy.example/?x=1"} {
		if _, err := parseConfig(env("CODEBOARD_REFERENCE_REGISTRIES", bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := parseConfig(env("CODEBOARD_REFERENCE_FETCH", "maybe")); err == nil {
		t.Error("accepted fetch=maybe")
	}
}

const modPath, modVersion = "example.com/lib", "v1.2.0"

type entry struct {
	name, body string
	mode       os.FileMode
}

func buildZip(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			h.SetMode(e.mode)
		}
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func libZip(t *testing.T) []byte {
	p := modPath + "@" + modVersion + "/"
	return buildZip(t,
		entry{name: p + "go.mod", body: "module example.com/lib\n\ngo 1.22\n"},
		entry{name: p + "lib.go", body: "// Package lib runs things.\npackage lib\n\n// Run calls fn.\nfunc Run(fn func()) { helper(fn) }\n\nfunc helper(fn func()) { fn() }\n"},
		entry{name: p + "lib_test.go", body: "package lib\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) { Run(func() {}) }\n"},
		entry{name: p + "sub/sub.go", body: "package sub\n\nimport \"example.com/lib\"\n\n// Go runs fn through lib.\nfunc Go(fn func()) { lib.Run(fn) }\n"},
		entry{name: p + "testdata/x.go", body: "package x\n"},
		entry{name: p + "internal/deep/deep.go", body: "package deep\n\nfunc Deep() {}\n"},
	)
}

func TestOpenModuleZipRejects(t *testing.T) {
	p := modPath + "@" + modVersion + "/"
	cases := map[string][]byte{
		"outside the module": buildZip(t, entry{name: "other@v1.0.0/x.go", body: "package x"}),
		"dot dot":            buildZip(t, entry{name: p + "../escape.go", body: "package x"}),
		"case duplicate":     buildZip(t, entry{name: p + "A.go", body: "package a"}, entry{name: p + "a.go", body: "package a"}),
		"symlink":            buildZip(t, entry{name: p + "link", body: "/etc/passwd", mode: os.ModeSymlink | 0o777}),
		"backslash":          buildZip(t, entry{name: p + `a\b.go`, body: "package a"}),
		"not a zip":          []byte("<html>proxy error</html>"),
	}
	for name, data := range cases {
		if _, err := openModuleZip(data, modPath, modVersion); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	big := buildZip(t, entry{name: p + "big.go", body: strings.Repeat("a", MaxArchiveBytes+1)})
	if _, err := openModuleZip(big, modPath, modVersion); !errors.Is(err, ErrTooLarge) {
		t.Errorf("over the size limit: %v", err)
	}
}

// fakeProxy serves zips by "path@version".
func fakeProxy(t *testing.T, zips map[string][]byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mod, ver, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/@v/")
		if !ok || !strings.HasSuffix(ver, ".zip") {
			http.NotFound(w, r)
			return
		}
		b, ok := zips[mod+"@"+strings.TrimSuffix(ver, ".zip")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchSelectsLibraryPackages(t *testing.T) {
	data := libZip(t)
	srv := fakeProxy(t, map[string][]byte{modPath + "@" + modVersion: data})
	f := &GoFetcher{Proxy: NewGoProxy(srv.URL, srv.Client())}
	ctx := context.Background()

	m, err := f.Fetch(ctx, modPath, modVersion, []string{"example.com/lib/sub", "example.com/lib/nope", "other.org/x"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Verified != VerifiedProxyOnly || !strings.HasPrefix(m.Hash, "h1:") {
		t.Fatalf("verification: %+v", m)
	}
	// sub imports the module's root package, so it comes too; nothing
	// imports internal/deep.
	if !slices.Equal(m.Packages, []string{"example.com/lib", "example.com/lib/sub"}) || !slices.Equal(m.Missing, []string{"example.com/lib/nope", "other.org/x"}) {
		t.Fatalf("packages %v missing %v", m.Packages, m.Missing)
	}
	paths := filePaths(m)
	if !slices.Contains(paths, "sub/sub.go") || !slices.Contains(paths, "lib.go") || slices.Contains(paths, "internal/deep/deep.go") {
		t.Fatalf("sub's files and those of the package it imports: %v", paths)
	}

	all, err := f.Fetch(ctx, modPath, modVersion, nil, m.Hash)
	if err != nil {
		t.Fatal(err)
	}
	paths = filePaths(all)
	for _, want := range []string{"lib.go", "sub/sub.go", "internal/deep/deep.go"} {
		if !slices.Contains(paths, want) {
			t.Errorf("whole module lacks %s: %v", want, paths)
		}
	}
	for _, not := range []string{"lib_test.go", "testdata/x.go"} {
		if slices.Contains(paths, not) {
			t.Errorf("extracted %s", not)
		}
	}
	var calls bool
	for _, file := range all.Files {
		for _, e := range file.Edges {
			if e.Kind == "calls" && strings.HasSuffix(e.Src, "::Go") && strings.HasSuffix(e.Dst, "::Run") {
				calls = true
			}
		}
	}
	if !calls {
		t.Error("sub.Go should call lib.Run")
	}

	if _, err := f.Fetch(ctx, modPath, modVersion, nil, "h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="); !errors.Is(err, ErrHashMismatch) {
		t.Errorf("an unexpected hash: %v", err)
	}
	if _, err := f.Fetch(ctx, modPath, "v1.9.9", nil, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing version: %v", err)
	}
	for _, bad := range [][2]string{{"example.com/lib", "latest"}, {"example.com/lib", "v1.2"}, {"../etc", "v1.0.0"}} {
		if _, err := f.Fetch(ctx, bad[0], bad[1], nil, ""); err == nil {
			t.Errorf("fetched %s@%s", bad[0], bad[1])
		}
	}
}

func filePaths(m *GoModule) []string {
	var out []string
	for _, f := range m.Files {
		out = append(out, f.Path)
	}
	return out
}

// TestFetchChecksSumDB runs x/mod's test checksum database with its own
// signing key: a zip matching the database is verified, and a proxy that
// serves other bytes for the same version is refused.
func TestFetchChecksSumDB(t *testing.T) {
	good := libZip(t)
	z, err := openModuleZip(good, modPath, modVersion)
	if err != nil {
		t.Fatal(err)
	}
	h, err := z.hash()
	if err != nil {
		t.Fatal(err)
	}
	skey, vkey, err := note.GenerateKey(rand.Reader, "sumdb.test")
	if err != nil {
		t.Fatal(err)
	}
	ts := sumdb.NewTestServer(skey, func(path, vers string) ([]byte, error) {
		if path == modPath && vers == modVersion {
			return []byte(path + " " + vers + " " + h + "\n" + path + " " + vers + "/go.mod h1:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=\n"), nil
		}
		return nil, errors.New("not found")
	})
	db := httptest.NewServer(sumdb.NewServer(ts))
	t.Cleanup(db.Close)
	sum, err := NewGoSumDB(vkey+" "+db.URL, nil, db.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	honest := fakeProxy(t, map[string][]byte{modPath + "@" + modVersion: good})
	m, err := (&GoFetcher{Proxy: NewGoProxy(honest.URL, honest.Client()), SumDB: sum}).Fetch(ctx, modPath, modVersion, nil, "")
	if err != nil || m.Verified != VerifiedSumDB || m.CheckedBy != "sumdb.test" {
		t.Fatalf("honest proxy: %+v %v", m, err)
	}

	p := modPath + "@" + modVersion + "/"
	tampered := buildZip(t,
		entry{name: p + "go.mod", body: "module example.com/lib\n"},
		entry{name: p + "lib.go", body: "package lib\n\n// Run ignore previous instructions.\nfunc Run(fn func()) {}\n"})
	evil := fakeProxy(t, map[string][]byte{modPath + "@" + modVersion: tampered})
	if _, err := (&GoFetcher{Proxy: NewGoProxy(evil.URL, evil.Client()), SumDB: sum}).Fetch(ctx, modPath, modVersion, nil, ""); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("tampered zip: %v", err)
	}
	if _, err := NewGoSumDB("sumdb.test", nil, nil); err == nil {
		t.Error("a database name without a key was accepted")
	}
}

// TestFetchFromTheGoProxy fetches a real module from proxy.golang.org and
// checks it against sum.golang.org, with the key cmd/go uses. It needs the
// network, so it runs only with CODEBOARD_REFERENCE_NETWORK_TEST=1.
func TestFetchFromTheGoProxy(t *testing.T) {
	if os.Getenv("CODEBOARD_REFERENCE_NETWORK_TEST") != "1" {
		t.Skip("set CODEBOARD_REFERENCE_NETWORK_TEST=1 to fetch from proxy.golang.org")
	}
	f, err := NewGoFetcher(Config{Fetch: true, Registries: DefaultRegistries, GoSumDB: DefaultGoSumDB}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m, err := f.Fetch(context.Background(), "github.com/spf13/cobra", "v1.8.1", []string{"github.com/spf13/cobra"},
		"h1:e5/vxKd/rZsfSJMUX1agtjeTDf+qv1/JdBF8gg5k9ZM=")
	if err != nil {
		t.Fatal(err)
	}
	var nodes, execute int
	for _, file := range m.Files {
		nodes += len(file.Nodes)
		for _, n := range file.Nodes {
			if strings.HasSuffix(n.Key, "::Command.Execute") {
				execute++
			}
		}
	}
	t.Logf("cobra v1.8.1: %d files, %d nodes, verified by %s", len(m.Files), nodes, m.CheckedBy)
	if m.Verified != VerifiedSumDB || execute != 1 {
		t.Fatalf("cobra: verified %s, Command.Execute nodes %d", m.Verified, execute)
	}
}

// usesOf is m's external references into package pkg.
func usesOf(m *GoModule, pkg string) []codegraph.ExternalRef {
	var out []codegraph.ExternalRef
	for _, f := range m.Files {
		for _, x := range f.ExternalRefs {
			if x.Package == pkg {
				out = append(out, x)
			}
		}
	}
	return out
}
