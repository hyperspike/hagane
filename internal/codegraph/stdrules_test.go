package codegraph

import (
	"strings"
	"testing"
)

func TestStdImportEdges(t *testing.T) {
	got := StdImportEdges("go", "pkg", "a.go", true, []any{"os/exec:5", "bad", "x:-1", ":3", 7, "fmt:2"})
	if len(got) != 2 || got[0].To != "std:go:os/exec" || got[0].Line != 5 || !got[0].Test || got[0].From != "pkg" || got[1].To != "std:go:fmt" {
		t.Fatalf("%+v", got)
	}
	if got := StdImportEdges("go", "p", "a.go", false, []string{"os:1"}); len(got) != 1 || got[0].To != "std:go:os" {
		t.Fatalf("%+v", got)
	}
}

// Standard library imports are modules for rules only, and a std: pattern
// that matches nothing does not make a rule invalid.
func TestStdRules(t *testing.T) {
	files := []File{
		{Path: "internal/mirror/m.go", Language: "go", Nodes: []Node{
			{Key: "internal/mirror", Kind: "package"},
			{Key: "internal/mirror/m.go", Kind: "file", Attrs: map[string]any{AttrStdImports: []string{"os/exec:3", "strings:4"}}},
		}, Edges: []Edge{{Src: "internal/mirror", Dst: "internal/mirror/m.go", Kind: "contains"}}},
		{Path: "internal/mirror/m_test.go", Language: "go", Nodes: []Node{
			{Key: "internal/mirror/m_test.go", Kind: "file", Attrs: map[string]any{"test": true, AttrStdImports: []any{"net/http/httptest:3"}}},
		}, Edges: []Edge{{Src: "internal/mirror", Dst: "internal/mirror/m_test.go", Kind: "contains"}}},
		{Path: "internal/shim/s.go", Language: "go", Nodes: []Node{
			{Key: "internal/shim", Kind: "package"},
			{Key: "internal/shim/s.go", Kind: "file", Attrs: map[string]any{AttrStdImports: []string{"os/exec:2"}}},
		}, Edges: []Edge{{Src: "internal/shim", Dst: "internal/shim/s.go", Kind: "contains"}}},
	}
	g := ModuleGraphFromFiles(files)
	if len(g.Std) != 4 || len(g.Edges) != 0 {
		t.Fatalf("std %+v edges %+v", g.Std, g.Edges)
	}
	check := func(text string) []RuleResult { t.Helper(); return CheckRules(ParseRules(text), g, nil, 0) }
	res := check("allow std:go:os/exec <- internal/shim\nforbid internal/** -> std:go:net/**\nforbid internal/** -> std:go:net/** with tests\nforbid internal/** -> std:go:unsafe\n")
	if res[0].Status != RuleViolated || res[0].Total != 1 || res[0].Violations[0].From != "internal/mirror" ||
		res[0].Violations[0].Path[0].File != "internal/mirror/m.go" || res[0].Violations[0].Path[0].Line != 3 {
		t.Errorf("allow os/exec: %+v", res[0])
	}
	if res[1].Status != RuleHolds {
		t.Errorf("tests are left out: %+v", res[1])
	}
	if res[2].Status != RuleViolated {
		t.Errorf("with tests: %+v", res[2])
	}
	if res[3].Status != RuleHolds {
		t.Errorf("unused std package: %+v", res[3])
	}
	if !strings.Contains(check("forbid nothing/** -> std:go:os")[0].Error, "nothing/**") {
		t.Error("a path pattern matching nothing is still invalid")
	}
	// Components ignore the standard library: it is not an unmapped module.
	if u := Unmapped(ParseRules("component m internal/mirror\n"), g); len(u) != 0 {
		t.Errorf("unmapped %v", u)
	}
	// Module diffs and diagrams see no standard library.
	for _, m := range g.moduleKeys() {
		if strings.HasPrefix(m, StdPrefix) {
			t.Errorf("module %s outside rules", m)
		}
	}
}
