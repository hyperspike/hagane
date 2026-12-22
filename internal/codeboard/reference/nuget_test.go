package reference

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// nugetStandIn serves a v3 service index, registration leaves, catalog
// entries and packages, and GitHub tarballs. nuspecs maps id@version to
// the package's nuspec; tarballs maps owner/repo/commit to files.
func nugetStandIn(t *testing.T, nuspecs map[string]string, badHash map[string]bool, tarballs map[string]map[string]string) (*httptest.Server, *httptest.Server) {
	t.Helper()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.Replace(strings.TrimPrefix(r.URL.Path, "/"), "/tar.gz/", "/", 1)
		files, ok := tarballs[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(zw)
		top := "repo-" + key[strings.LastIndexByte(key, '/')+1:] + "/"
		_ = tw.WriteHeader(&tar.Header{Name: "pax_global_header", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": commit}})
		_ = tw.WriteHeader(&tar.Header{Name: top, Typeflag: tar.TypeDir, Mode: 0o755})
		_ = tw.WriteHeader(&tar.Header{Name: top + "link.cs", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
		for p, body := range files {
			_ = tw.WriteHeader(&tar.Header{Name: top + p, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
			_, _ = tw.Write([]byte(body))
		}
		_ = tw.Close()
		_ = zw.Close()
		_, _ = w.Write(buf.Bytes())
	}))
	t.Cleanup(gh.Close)
	built := map[string][]byte{} // zips are built once: map order varies their bytes
	pkg := func(id, v string) []byte {
		if b, ok := built[id+"@"+v]; ok {
			return b
		}
		built[id+"@"+v] = nupkg(t, id, nuspecs[id+"@"+v])
		return built[id+"@"+v]
	}
	var reg *httptest.Server
	reg = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/v3/index.json":
			_, _ = w.Write([]byte(`{"resources":[{"@id":"` + reg.URL + `/flat/","@type":"PackageBaseAddress/3.0.0"},
				{"@id":"` + reg.URL + `/reg/","@type":"RegistrationsBaseUrl/3.6.0"}]}`))
			return
		case strings.HasPrefix(p, "/reg/"):
			idv := strings.TrimSuffix(strings.TrimPrefix(p, "/reg/"), ".json")
			_, _ = w.Write([]byte(`{"catalogEntry":"` + reg.URL + `/catalog/` + idv + `.json"}`))
			return
		case strings.HasPrefix(p, "/catalog/"):
			idv := strings.TrimSuffix(strings.TrimPrefix(p, "/catalog/"), ".json")
			id, v, _ := strings.Cut(idv, "/")
			sum := sha512.Sum512(pkg(id, v))
			if badHash[id+"@"+v] {
				sum[0] ^= 1
			}
			_, _ = w.Write([]byte(`{"packageHash":"` + base64.StdEncoding.EncodeToString(sum[:]) + `","packageHashAlgorithm":"SHA512"}`))
			return
		case strings.HasPrefix(p, "/flat/"):
			parts := strings.Split(strings.TrimPrefix(p, "/flat/"), "/")
			if len(parts) == 3 {
				if _, ok := nuspecs[parts[0]+"@"+parts[1]]; ok {
					_, _ = w.Write(pkg(parts[0], parts[1]))
					return
				}
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(reg.Close)
	return reg, gh
}

func nupkg(t *testing.T, id, nuspec string) []byte {
	return wheel(t, map[string]string{id + ".nuspec": nuspec, "lib/net8.0/" + id + ".dll": "MZ"})
}

const commit = "0123456789abcdef0123456789abcdef01234567"

// TestNuGetFetcher: a package verified by its catalog hash names its
// GitHub repository and commit; the tree's C# library sources are
// extracted (no tests, no symlink), and resolve by qualified name. A hash
// mismatch, a package with no SourceLink and one off GitHub are refused.
func TestNuGetFetcher(t *testing.T) {
	spec := func(repo string) string {
		return `<?xml version="1.0"?><package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd"><metadata>
<id>Tiny.Json</id><version>1.2.0</version><repository type="git" url="` + repo + `" commit="` + commit + `" />
<dependencies><group targetFramework="net8.0"><dependency id="Tiny.Text" version="[2.1.0, )" /></group></dependencies></metadata></package>`
	}
	reg, gh := nugetStandIn(t, map[string]string{
		"tiny.json@1.2.0": spec("https://github.com/tiny/Tiny.Json.git"),
		"tiny.json@1.3.0": spec("https://github.com/tiny/Tiny.Json.git"),
		"tiny.json@1.4.0": `<package><metadata><id>Tiny.Json</id></metadata></package>`,
		"tiny.json@1.5.0": spec("https://gitlab.com/tiny/Tiny.Json"),
	}, map[string]bool{"tiny.json@1.3.0": true}, map[string]map[string]string{
		"tiny/Tiny.Json/" + commit: {
			"src/Tiny.Json/JsonConvert.cs":            "using Tiny.Text;\n\nnamespace Tiny.Json;\n\npublic static class JsonConvert\n{\n    public static string SerializeObject(object o) => Escaper.Escape(\"\");\n}\n",
			"src/Tiny.Json.Tests/JsonConvertTests.cs": "namespace Tiny.Json.Tests;\n\npublic class JsonConvertTests {}\n",
			"README.md": "# tiny\n",
			// Another package's project in the same repository is left out.
			"src/Tiny.Yaml/Tiny.Yaml.csproj": "<Project />",
			"src/Tiny.Yaml/Yaml.cs":          "namespace Tiny.Yaml;\n\npublic class Yaml {}\n",
			"src/Tiny.Json/Tiny.Json.csproj": "<Project />",
		},
	})
	f := &NuGetFetcher{Index: reg.URL + "/v3/index.json", GitHub: gh.URL}
	ctx := context.Background()
	m, err := f.Fetch(ctx, "Tiny.Json", "1.2.0")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	var rows []db.ReferenceGraphIndexRow
	for _, file := range m.Files {
		if strings.HasSuffix(file.Path, ".cs") {
			paths = append(paths, file.Path)
		}
		for _, n := range file.Nodes {
			rows = append(rows, db.ReferenceGraphIndexRow{Key: n.Key, Kind: n.Kind, QualifiedName: n.QualifiedName})
		}
	}
	// The nuspec's dependencies are read, so the package's uses of them
	// are kept.
	if got := usesOf(m, "Tiny.Text"); !slices.ContainsFunc(got, func(x codegraph.ExternalRef) bool { return x.Kind == "calls" }) {
		t.Errorf("uses of Tiny.Text: %+v", got)
	}
	if !slices.Equal(paths, []string{"src/Tiny.Json/JsonConvert.cs"}) {
		t.Errorf("extracted %v", paths)
	}
	if m.Verified != VerifiedSourceLink || m.CheckedBy != "github.com/tiny/Tiny.Json@"+commit || !slices.Equal(m.Packages, []string{"Tiny.Json"}) {
		t.Errorf("module %+v", m)
	}
	var pe pathEcosystem
	for _, e := range pathEcosystems {
		if e.Eco == EcosystemNuGet {
			pe = e
		}
	}
	ix := newPathIndex(pe, rows)
	for _, target := range []string{"Tiny.Json.JsonConvert", "Tiny.Json.JsonConvert.SerializeObject"} {
		if _, ok := ix.Resolve(target); !ok {
			t.Errorf("%s did not resolve", target)
		}
	}
	if _, err := f.Fetch(ctx, "Tiny.Json", "1.3.0"); !errors.Is(err, ErrHashMismatch) {
		t.Errorf("hash mismatch: %v", err)
	}
	for _, v := range []string{"1.4.0", "1.5.0"} {
		if _, err := f.Fetch(ctx, "Tiny.Json", v); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", v, err)
		}
	}
	if _, err := f.Fetch(ctx, "../x", "1.0"); err == nil {
		t.Error("a bad id accepted")
	}
}
