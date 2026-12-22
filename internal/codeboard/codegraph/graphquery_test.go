package codegraph

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

func TestQueryTerms(t *testing.T) {
	for q, want := range map[string][]string{
		"How does ingest validate edges?":              {"ingest", "validate", "edges"},
		"where is graph_ingest called from rpc.Ingest": {"graph_ingest", "called", "rpc.ingest"},
		"internal/codegraph/validate.go":               {"internal/codegraph/validate.go"},
		"the a of to in it":                            nil,
		"Ingest ingest INGEST":                         {"ingest"},
	} {
		if got := queryTerms(q); !slices.Equal(got, want) {
			t.Errorf("queryTerms(%q) = %q, want %q", q, got, want)
		}
	}
	if n := len(queryTerms("alpha bravo charlie delta echo foxtrot golf hotel india juliet")); n != maxQueryTerms {
		t.Errorf("%d terms, want at most %d", n, maxQueryTerms)
	}
}

func TestStem(t *testing.T) {
	for in, want := range map[string]string{"labelled": "label", "enforced": "enforc", "communities": "communiti",
		"running": "run", "edges": "edge", "class": "class", "rate": "rate", "graph_ingest": "graph_ingest", "address": "address"} {
		if got := stem(in); got != want {
			t.Errorf("stem(%q) = %q, want %q", in, got, want)
		}
	}
}

func node(key, kind, file, sig string, line int32) queryNode {
	return queryNode{n: db.CodeNode{ID: uuid.New(), Key: key, Kind: kind, FilePath: file, Signature: &sig, StartLine: &line}}
}

func TestRenderQueryFitsBudget(t *testing.T) {
	a := node("a.go::Run", "function", "a.go", "func Run()", 3)
	b := node("b.go::Clean", "function", "b.go", "func Clean(s string) string", 7)
	f := node("a.go", "file", "a.go", "", 1)
	edges := []db.CodeEdgesAmongRow{
		{Src: a.n.ID, Dst: b.n.ID, Kind: "calls", Provenance: ProvenanceExtracted, Confidence: 100},
		{Src: f.n.ID, Dst: a.n.ID, Kind: "contains", Provenance: ProvenanceExtracted, Confidence: 100},
		{Src: b.n.ID, Dst: a.n.ID, Kind: "references", Provenance: ProvenanceInferred, Confidence: 50},
	}
	r := renderQuery([]queryNode{a, b, f}, nil, edges, 1000, QueryBest)
	for _, want := range []string{
		"a.go::Run [function] a.go:3  func Run()\n", "b.go::Clean [function] b.go:7",
		"edges:\na.go::Run -calls-> b.go::Clean\n", "b.go::Clean -references-> a.go::Run (inferred 50)\n",
	} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, r.Text)
		}
	}
	if strings.Contains(r.Text, "-contains->") || r.Edges != 2 || r.Nodes != 3 || r.Capped {
		t.Errorf("result: %+v", r)
	}
	if r.Tokens != (len(r.Text)+3)/4 {
		t.Errorf("tokens %d for %d bytes", r.Tokens, len(r.Text))
	}
	// A budget too small for the edges drops them and says so.
	small := renderQuery([]queryNode{a, b}, nil, edges, (len("nodes (best first):\n")+len(nodeLine(a.n))+len(nodeLine(b.n)))/4, QueryBest)
	if small.Edges != 0 || !small.Capped || strings.Contains(small.Text, "edges:") {
		t.Errorf("small budget: %+v", small)
	}
}

func TestNodeLineClipsSignature(t *testing.T) {
	n := node("a.go::Long", "function", "a.go", "func Long("+strings.Repeat("x int, ", 40)+")", 1)
	if l := nodeLine(n.n); len(l) > 200 || !strings.HasSuffix(l, "\n") {
		t.Errorf("line %d bytes: %q", len(l), l)
	}
	summary := "Does a thing.\n\nIn detail."
	n.n.Signature, n.n.Summary = nil, &summary
	if l := nodeLine(n.n); !strings.Contains(l, "Does a thing. In detail.") {
		t.Errorf("summary fallback: %q", l)
	}
}

func TestQuerySnippets(t *testing.T) {
	long := "func Long() {\n" + strings.Repeat("\tstep()\n", 200) + "}\n"
	files := map[string]string{
		"a.go": "package a\n\ntype Cart struct{}\n\nfunc (c *Cart) Add() int {\n\treturn 1\n}\n\n" + long,
	}
	load := func(path string) (string, error) {
		if c, ok := files[path]; ok {
			return c, nil
		}
		return "", &ErrSourceUnavailable{Msg: "not uploaded"}
	}
	span := func(x queryNode, end int32) queryNode { x.n.EndLine = &end; return x }
	add := span(node("a.go::Cart.Add", "method", "a.go", "func (c *Cart) Add() int", 5), 7)
	cart := span(node("a.go::Cart", "struct", "a.go", "type Cart struct{}", 3), 7) // overlaps Add
	lng := span(node("a.go::Long", "function", "a.go", "func Long()", 9), 210)
	gone := span(node("b.go::Gone", "function", "b.go", "func Gone()", 1), 2)
	file := node("a.go", "file", "a.go", "", 1)

	snips, note, err := querySnippets([]queryNode{file, add, cart, gone, lng}, 1200, load)
	if err != nil {
		t.Fatal(err)
	}
	if len(snips) != 2 || snips[0].key != "a.go::Cart.Add" || snips[1].key != "a.go::Long" {
		t.Fatalf("snippets: %+v", snips)
	}
	if want := "--- a.go::Cart.Add  a.go:5-7\nfunc (c *Cart) Add() int {\n\treturn 1\n}\n"; snips[0].text != want {
		t.Errorf("Add: %q", snips[0].text)
	}
	// Half the room at most, cut with a pointer to the rest.
	if l := snips[1].text; len(l) > 600 || !strings.Contains(l, "left out: graph_source a.go::Long]\n") || !strings.HasPrefix(l, "--- a.go::Long  a.go:9-") {
		t.Errorf("Long (%d bytes): %q", len(l), l)
	}
	if note != "no source for 1 node(s): not uploaded" {
		t.Errorf("note %q", note)
	}

	r := renderQuery([]queryNode{add, lng}, snips, nil, 2000, QueryBest)
	if r.Snippets != 2 || !strings.Contains(r.Text, "\nsource:\n--- a.go::Cart.Add") {
		t.Errorf("rendered: %+v", r)
	}
	// No room, no snippets.
	if snips, _, _ := querySnippets([]queryNode{add}, minSnippetBytes-1, load); len(snips) != 0 {
		t.Errorf("snippets without room: %+v", snips)
	}
}
