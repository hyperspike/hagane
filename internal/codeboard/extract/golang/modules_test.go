package golang

import (
	"context"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// fakeModCache writes example.org/Dep@v1.0.0 (escaped as !dep) into a
// module cache directory, with the ziphash the cache records.
func fakeModCache(t *testing.T, hash string) string {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "example.org", "!dep@v1.0.0")
	write := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "go.mod"), "module example.org/Dep\n")
	write(filepath.Join(root, "dep.go"), "package dep\n\nimport \"io\"\n\ntype Err struct{ R io.Reader }\n\n"+
		"func (*Err) Error() string { panic(\"bodies are not read\") }\n\nconst Name = \"x\"\n")
	write(filepath.Join(root, "dep_windows.go"), "package dep\n\nconst OnlyWindows = 1\n")
	write(filepath.Join(root, "sub", "sub.go"), "package sub\n\nimport \"example.org/Dep\"\n\nfunc New() *dep.Err { return nil }\n")
	write(filepath.Join(dir, "cache", "download", "example.org", "!dep", "@v", "v1.0.0.ziphash"), hash+"\n")
	return dir
}

func corpusWithDep() fstest.MapFS {
	return fstest.MapFS{
		"go.mod": {Data: []byte("module example.com/m\n\nrequire example.org/Dep v1.0.0\n")},
		"go.sum": {Data: []byte("example.org/Dep v1.0.0 h1:abc=\nexample.org/Dep v1.0.0/go.mod h1:def=\n")},
		"m.go": {Data: []byte("package m\n\nimport (\n\t\"example.org/Dep\"\n\t\"example.org/Dep/sub\"\n)\n\n" +
			"var E = sub.New()\n\nvar N = dep.Name\n")},
	}
}

func typeOf(t *testing.T, pkgs []Package, name string) string {
	t.Helper()
	for _, p := range pkgs {
		if obj := p.Pkg.Scope().Lookup(name); obj != nil {
			return types.TypeString(obj.Type(), nil)
		}
	}
	t.Fatalf("%s not found", name)
	return ""
}

// A required module is read from the cache when its hash is go.sum's: its
// packages and their imports type-check, without bodies or other
// platforms' files.
func TestTypeCheckedDeps(t *testing.T) {
	pkgs, warnings, err := TypeChecked(context.Background(), extract.Options{FS: corpusWithDep()},
		Deps{ModCache: fakeModCache(t, "h1:abc=")})
	if err != nil {
		t.Fatal(err)
	}
	if got := typeOf(t, pkgs, "E"); got != "*example.org/Dep.Err" {
		t.Errorf("E is %s; warnings %v", got, warnings)
	}
	if got := typeOf(t, pkgs, "N"); got != "untyped string" && got != "string" {
		t.Errorf("N is %s", got)
	}
	if !strings.Contains(strings.Join(warnings, "\n"), "2 dependency packages type-checked, 0 modules unavailable") {
		t.Errorf("warnings %v", warnings)
	}
	for _, p := range pkgs {
		for _, imp := range p.Pkg.Imports() {
			if imp.Path() == "example.org/Dep" && imp.Scope().Lookup("OnlyWindows") != nil {
				t.Error("a windows file was read")
			}
		}
	}
}

// A hash that is not go.sum's, or no cache, leaves the module's packages
// empty, as without Deps.
func TestTypeCheckedDepsUnverified(t *testing.T) {
	for name, d := range map[string]Deps{
		"mismatch": {ModCache: fakeModCache(t, "h1:other=")},
		"none":     {},
	} {
		pkgs, warnings, err := TypeChecked(context.Background(), extract.Options{FS: corpusWithDep()}, d)
		if err != nil {
			t.Fatal(err)
		}
		if got := typeOf(t, pkgs, "E"); got != "invalid type" {
			t.Errorf("%s: E is %s", name, got)
		}
		if name == "mismatch" && !strings.Contains(strings.Join(warnings, "\n"), "the module cache's hash is not go.sum's") {
			t.Errorf("warnings %v", warnings)
		}
	}
}
