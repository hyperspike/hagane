package codegraph

import (
	"strings"
	"testing"
)

func TestTreeDistance(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want float64
	}{
		{"a/b/x.go", "a/b/y.go", 0},
		{"x.go", "y.go", 0},
		{"a/b/x.go", "a/c/y.go", 0.5},
		{"a/x.go", "b/y.go", 1},
		{"x.go", "b/y.go", 1},
	} {
		if got := treeDistance(c.a, c.b); got != c.want {
			t.Errorf("treeDistance(%s, %s) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestSurpriseScore(t *testing.T) {
	far := surpriseScore(20, 1, 100, "billing/a.go", "ledger/b.go")
	near := surpriseScore(20, 1, 100, "billing/a.go", "billing/b.go")
	common := surpriseScore(20, 3, 100, "billing/a.go", "ledger/b.go")
	guessed := surpriseScore(20, 1, 25, "billing/a.go", "ledger/b.go")
	if far <= near || far <= common || far <= guessed {
		t.Errorf("far %.2f should beat near %.2f, a 3-edge pair %.2f and an ambiguous edge %.2f", far, near, common, guessed)
	}
	if surpriseScore(20, 0, 100, "a", "b") != 0 {
		t.Error("no edges, no score")
	}
}

func TestReportMarkdownEscapesSourceText(t *testing.T) {
	r := Report{
		Stats:       Stats{Files: 2, Nodes: map[string]int64{"function": 3, "file": 2}, Edges: []EdgeCount{{Kind: "calls", Edges: 4}}},
		Hubs:        []NodeView{{Key: "a.go::Run`|evil", Kind: "function", Degree: 7}},
		Communities: []Community{{ID: 1, Label: "pkg: A|B", Size: 3, Files: 1}},
		Surprises: []Surprise{{Src: ReportNode{Key: "a.go::Run"}, Dst: ReportNode{Key: "b.go::Clean"}, Kind: "calls",
			Provenance: "extracted", Confidence: 100, Why: "joined by 1 edge"}},
	}
	r.Questions = questions(r)
	md := r.Markdown(Graph{Repo: "shop", Ref: "main", HeadCommit: "0123456789abcdef", Extractor: "codeboard/3"})
	for _, want := range []string{
		"# Graph report: shop@main", "Commit `0123456789ab`", "2 files, 5 nodes, 4 edges.",
		"| function | 3 |", "`a.go::Run'\\|evil`", "pkg: A\\|B", "`a.go::Run` calls `b.go::Clean`",
		"## Questions to ask", "`graph_affected {\"node\":\"a.go::Run'|evil\"}`",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	if len(r.Questions) != 3 || r.Questions[0].Tool != "graph_affected" || r.Questions[1].Tool != "graph_community" ||
		r.Questions[2].Tool != "graph_node" {
		t.Errorf("questions: %+v", r.Questions)
	}
}
