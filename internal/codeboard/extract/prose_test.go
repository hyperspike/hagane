package extract

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// TestLinkProseNames covers bare file names and code-shaped identifiers in
// prose spans: they resolve only to what they can mean.
func TestLinkProseNames(t *testing.T) {
	file := func(p string, nodes ...codegraph.Node) codegraph.File {
		return codegraph.File{Path: p, Nodes: append([]codegraph.Node{{Key: p, Kind: "file", Name: p[strings.LastIndex(p, "/")+1:]}}, nodes...)}
	}
	decl := func(key, kind, name string, attrs map[string]any) codegraph.Node {
		return codegraph.Node{Key: key, Kind: kind, Name: name, QualifiedName: key, Attrs: attrs}
	}
	files := []codegraph.File{
		file("docs/guide.md"),
		file("graph/path.go", decl("graph::ShortestPath", "function", "ShortestPath", nil)),
		file("graph/mixedpath.go", decl("graph::Run", "function", "Run", nil)),
		// A sqlc query and the method generated from it.
		file("queries/graph.sql", decl("queries/graph.sql::CodePathEdgesFrom", "query", "CodePathEdgesFrom", nil)),
		file("db/graph.sql.go", decl("db::Queries.CodePathEdgesFrom", "method", "CodePathEdgesFrom", map[string]any{"generated": true})),
		// Two of a name, two of a file.
		file("a/scan.go", decl("a::NewScanner", "function", "NewScanner", nil)),
		file("inspect/scan.go", decl("inspect::NewScanner", "function", "NewScanner", nil)),
		file("rust/src/scan.rs"),
		// Fields repeat; they are never a bare name's target.
		file("model/model.go", decl("model::T.UpdatedAt", "field", "UpdatedAt", nil)),
		// A fixture of a file name, and a test naming it.
		file("zig/testdata/src/item.zig"),
		file("zig/zig.go"),
		file("zig/zig_test.go"),
	}
	refs := []Ref{
		{Src: "docs/guide.md", Kind: "references", Line: 1, Span: "ShortestPath", Prose: true},
		{Src: "docs/guide.md", Kind: "references", Line: 2, Span: "mixedpath.go", Prose: true},
		{Src: "docs/guide.md", Kind: "references", Line: 3, Span: "CodePathEdgesFrom", Prose: true},
		{Src: "docs/guide.md", Kind: "references", Line: 4, Span: "NewScanner", Prose: true}, // two: ambiguous
		{Src: "docs/guide.md", Kind: "references", Line: 5, Span: "UpdatedAt", Prose: true},  // a field
		{Src: "docs/guide.md", Kind: "references", Line: 6, Span: "Run", Prose: true},        // a word, not code-shaped
		{Src: "docs/guide.md", Kind: "references", Line: 7, Span: "scan.go", Prose: true},    // two, no hint: none
		{Src: "rust/src/scan.rs", Kind: "references", Line: 1, Span: "scan.go", Prose: true,
			Hint: "Body scanning: the Go `inspect` package's scan.go"},
		{Src: "zig/zig.go", Kind: "references", Line: 1, Span: "item.zig", Prose: true},      // example code: not the fixture
		{Src: "zig/zig_test.go", Kind: "references", Line: 1, Span: "item.zig", Prose: true}, // a test: its fixture
		// Not prose: a span code builds keeps needing a qualified name.
		{Src: "docs/guide.md", Kind: "references", Line: 8, Span: "ShortestPath", Prose: false},
	}
	out := Link(Options{}, files, refs)
	got := map[string]string{}
	for _, f := range out {
		for _, e := range f.Edges {
			got[e.Src+" -> "+e.Dst] = e.Provenance
		}
	}
	want := map[string]string{
		"docs/guide.md -> graph::ShortestPath":                  codegraph.ProvenanceInferred,
		"docs/guide.md -> graph/mixedpath.go":                   codegraph.ProvenanceInferred,
		"docs/guide.md -> queries/graph.sql::CodePathEdgesFrom": codegraph.ProvenanceInferred,
		"docs/guide.md -> a::NewScanner":                        codegraph.ProvenanceAmbiguous,
		"docs/guide.md -> inspect::NewScanner":                  codegraph.ProvenanceAmbiguous,
		"rust/src/scan.rs -> inspect/scan.go":                   codegraph.ProvenanceInferred,
		"zig/zig_test.go -> zig/testdata/src/item.zig":          codegraph.ProvenanceInferred,
	}
	for k, p := range want {
		if got[k] != p {
			t.Errorf("%s: got %q, want %q", k, got[k], p)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected edge %s (%s)", k, got[k])
		}
	}
}

// TestCommentLinesAfterOpenQuote: a quote left open on its line (a Rust
// '"' char literal, an apostrophe) must not shift later comments' lines.
func TestCommentLinesAfterOpenQuote(t *testing.T) {
	src := "let q = '\"';\nlet s = \"a\\\nb\";\n// one\nfn f() {}\n// two\n"
	var got []int
	for _, c := range comments(src, slashStyle) {
		if !c.str {
			got = append(got, c.start)
		}
	}
	if len(got) != 2 || got[0] != 4 || got[1] != 6 {
		t.Fatalf("comment lines %v, want [4 6]", got)
	}
}

// TestCodeFileRefs: bare code file names in a comment become prose spans
// with the comment's line as the hint, unless the file is beside.
func TestCodeFileRefs(t *testing.T) {
	f := &codegraph.File{Path: "rust/src/scan.rs", Nodes: []codegraph.Node{{Key: "rust/src/scan.rs", Kind: "file"}}}
	c := commentText{text: "! Body scanning: the Go `inspect` package's scan.go and clamd.go.\n! Like lib.rs.", start: 1, end: 2}
	exist := func(p string) bool { return p == "rust/src/lib.rs" }
	refs := codeFileRefs(f, c, exist)
	if len(refs) != 3 {
		t.Fatalf("refs %+v", refs)
	}
	if r := refs[0]; r.Span != "scan.go" || !r.Prose || !strings.Contains(r.Hint, "`inspect` package") || r.Line != 1 {
		t.Errorf("scan.go ref %+v", r)
	}
	if r := refs[1]; r.Span != "clamd.go" || r.Line != 1 {
		t.Errorf("clamd.go ref %+v", r)
	}
	if r := refs[2]; r.Path != "rust/src/lib.rs" || r.Span != "" || r.Line != 2 {
		t.Errorf("lib.rs, beside the file, is a path: %+v", r)
	}
}
