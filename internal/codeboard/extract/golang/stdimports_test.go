package golang

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// TestStdImports: a file node lists its standard library imports with
// their lines; corpus packages, dependencies and cgo's "C" are not listed.
func TestStdImports(t *testing.T) {
	root := t.TempDir()
	write := func(rel, text string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/m\n\ngo 1.22\n\nrequire github.com/x/y v1.0.0\n")
	write("a/a.go", "package a\n\nfunc A() {}\n")
	write("b/b.go", `package b

import (
	"fmt"
	run "os/exec"

	"example.com/m/a"
	"github.com/x/y"
)

func B() { a.A(); _ = run.Command; fmt.Println(y.Z) }
`)
	write("b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n")
	g := extracttest.Run(t, Extractor{}, root)
	if got := g.Nodes["b/b.go"].Attrs[codegraph.AttrStdImports]; !slices.Equal(asStrings(got), []string{"fmt:4", "os/exec:5"}) {
		t.Errorf("b/b.go std_imports = %v", got)
	}
	if got := g.Nodes["b/b_test.go"].Attrs[codegraph.AttrStdImports]; !slices.Equal(asStrings(got), []string{"testing:3"}) {
		t.Errorf("b/b_test.go std_imports = %v", got)
	}
	if got, ok := g.Nodes["a/a.go"].Attrs[codegraph.AttrStdImports]; ok {
		t.Errorf("a/a.go std_imports = %v, want none", got)
	}
	// Declarations share the file's other attributes (test), not these.
	for k, n := range g.Nodes {
		if _, ok := n.Attrs[codegraph.AttrStdImports]; ok && n.Kind != "file" {
			t.Errorf("%s (%s) has std_imports", k, n.Kind)
		}
	}
	if g.Nodes["b::TestB"].Attrs["test"] != true {
		t.Error("TestB lost its test attribute")
	}
}

func asStrings(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		var out []string
		for _, i := range x {
			s, _ := i.(string)
			out = append(out, s)
		}
		return out
	}
	return nil
}

// A file cannot make its attributes too large for the server, whatever
// it imports.
func TestStdImportsBounded(t *testing.T) {
	root := t.TempDir()
	var b strings.Builder
	b.WriteString("package a\n\nimport (\n\tx \"fmt\"\n\ty \"fmt\"\n\t\"" + strings.Repeat("z", 200) + "\"\n")
	for i := range 1000 {
		fmt.Fprintf(&b, "\t_ \"fake%d/p\"\n", i)
	}
	b.WriteString(")\n")
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/m\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	g := extracttest.Run(t, Extractor{}, root)
	got := asStrings(g.Nodes["a.go"].Attrs[codegraph.AttrStdImports])
	if len(got) != extract.MaxStdImports || got[0] != "fmt:4" || slices.ContainsFunc(got[1:], func(s string) bool { return strings.HasPrefix(s, "fmt:") }) {
		t.Fatalf("%d entries, first %v", len(got), got[:2])
	}
	if n, _ := json.Marshal(g.Nodes["a.go"].Attrs); len(n) > 12000 {
		t.Errorf("attrs are %d bytes", len(n))
	}
}
