package extract

import (
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

func TestLink(t *testing.T) {
	fsys := fstest.MapFS{
		"a.go":                {Data: []byte("x")},
		"notes.txt":           {Data: []byte("x")},
		"node_modules/x/x.js": {Data: []byte("x")},
		".hidden/h.txt":       {Data: []byte("x")},
	}
	files := []codegraph.File{
		{Path: "a.go", Nodes: []codegraph.Node{
			{Key: "a.go", Kind: "file", Name: "a.go", StartLine: 1, EndLine: 30},
			{Key: "p::T", Kind: "struct", Name: "T", QualifiedName: "p.T", StartLine: 3, EndLine: 20},
			{Key: "p::T.M", Kind: "method", Name: "M", QualifiedName: "p.T.M", StartLine: 10, EndLine: 12},
		}},
		{Path: "doc.md", Nodes: []codegraph.Node{{Key: "doc.md", Kind: "file", Name: "doc.md"}},
			Edges: []codegraph.Edge{{Src: "doc.md", Dst: "a.go", Kind: "references", Provenance: "inferred", Confidence: 1}}},
	}
	refs := []Ref{
		{Src: "doc.md", Kind: "references", Path: "a.go", Line: 1},                   // already an edge: kept as is
		{Src: "doc.md", Kind: "references", Path: "a.go", Fragment: "L11", Line: 2},  // innermost: the method
		{Src: "doc.md", Kind: "references", Path: "a.go", Fragment: "L25", Line: 3},  // no declaration: the file
		{Src: "doc.md", Kind: "references", Path: "a.go", Fragment: "nope", Line: 4}, // unknown fragment: the file
		{Src: "doc.md", Kind: "references", Path: "notes.txt", Line: 5},              // bare file node
		{Src: "doc.md", Kind: "references", Path: "notes.txt", Line: 6},              // once
		{Src: "doc.md", Kind: "references", Path: "node_modules/x/x.js", Line: 7},    // skipped directory
		{Src: "doc.md", Kind: "references", Path: ".hidden/h.txt", Line: 8},          // hidden directory
		{Src: "doc.md", Kind: "references", Path: "missing.txt", Line: 9},            // not in the corpus
		{Src: "doc.md", Kind: "references", Span: "T.M()", Line: 10},                 // inferred, but M is already extracted
		{Src: "doc.md", Kind: "references", Span: "p.T", Line: 11},                   // unique suffix
		{Src: "doc.md", Kind: "references", Span: "T", Line: 12},                     // one segment: nothing
		{Src: "doc.md", Kind: "references", Span: "a.go", Line: 13},                  // no slash: not a path
		{Src: "nobody", Kind: "references", Path: "a.go", Line: 14},                  // unknown source
		{Src: "doc.md", Kind: "references", Path: "doc.md", Line: 15},                // self
	}
	out := Link(Options{FS: fsys}, files, refs)
	if len(out) != 3 || out[2].Path != "notes.txt" || out[2].Nodes[0].Kind != "file" {
		t.Fatalf("files: %+v", out)
	}
	got := map[string]codegraph.Edge{}
	for _, e := range out[1].Edges {
		got[e.Dst] = e
	}
	want := map[string]struct {
		prov       string
		conf, line int
	}{
		"a.go":      {"inferred", 1, 0},
		"p::T.M":    {"extracted", 100, 2},
		"notes.txt": {"extracted", 100, 5},
		"p::T":      {"inferred", 60, 11},
	}
	if len(got) != len(want) {
		t.Errorf("edges: %+v", out[1].Edges)
	}
	for dst, w := range want {
		e, ok := got[dst]
		if !ok || e.Provenance != w.prov || e.Confidence != w.conf || e.Line != w.line {
			t.Errorf("edge to %s: %+v, want %+v", dst, e, w)
		}
	}
	for i := 1; i < len(out[1].Edges); i++ {
		if out[1].Edges[i-1].Dst > out[1].Edges[i].Dst {
			t.Errorf("edges not sorted: %+v", out[1].Edges)
		}
	}
}

func TestRouteMatching(t *testing.T) {
	for _, tc := range []struct {
		route, req string
		ok         bool
	}{
		{"GET /api/items/{id}", "/api/items/*", true},
		{"GET /api/items/{id}", "/api/items/42", true},
		{"GET /api/items/{id}", "/api/items", false},
		{"/static/", "/static/css/app.css", true},
		{"GET /files/{path...}", "/files/a/b", true},
		{"GET /{$}", "/", true},
		{"GET /{$}", "/x", false},
		{"GET /users/:id", "/users/7", true},
		{"GET example.com/x", "/x", true},
		// A computed prefix: any leading segments.
		{"GET /{username}/{reponame}/activity/recent-commits/data", "**/activity/recent-commits/data", true},
		{"GET /{username}/{reponame}/issues/suggestions", "**/*/*/issues/suggestions", true},
		{"GET /{username}/{reponame}/issues", "**/pulls", false},
	} {
		rn, ok := parseRoute(tc.route)
		if !ok {
			t.Fatalf("parseRoute(%q) failed", tc.route)
		}
		if _, got := matchRoute(rn, splitPath(tc.req)); got != tc.ok {
			t.Errorf("%q against %q: %v, want %v", tc.req, tc.route, got, tc.ok)
		}
	}
}
