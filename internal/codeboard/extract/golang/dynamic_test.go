package golang

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// TestDynamicCalls: calls through a function value (a parameter, a local
// variable) have no target the type checker knows, and are counted on
// the calling file; calls of declared functions and methods are not.
func TestDynamicCalls(t *testing.T) {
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
	write("go.mod", "module example.com/m\n\ngo 1.22\n")
	write("a/a.go", `package a

func Plain() int { return 1 }

func Apply(f func() int) int { return f() }

func Run() int {
	g := Plain
	return g() + Apply(Plain) + Plain()
}
`)
	write("b/b.go", "package b\n\nimport \"example.com/m/a\"\n\nfunc Use() int { return a.Plain() }\n")
	g := extracttest.Run(t, Extractor{}, root)
	if got := g.Nodes["a/a.go"].Attrs[codegraph.AttrUnresolvedCalls]; got != 2 {
		t.Errorf("a/a.go unresolved_calls = %v, want 2 (f() and g())", got)
	}
	if got, ok := g.Nodes["b/b.go"].Attrs[codegraph.AttrUnresolvedCalls]; ok {
		t.Errorf("b/b.go unresolved_calls = %v, want none", got)
	}
}
