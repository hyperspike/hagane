package codegraph

import (
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

func fusionNode(key string, degree int32) db.CodeNode {
	return db.CodeNode{ID: uuid.NewSHA1(uuid.Nil, []byte(key)), Key: key, Degree: degree}
}

func row(n db.CodeNode, matchRank int32) db.FindCodeNodesRow {
	return db.FindCodeNodesRow{CodeNode: n, MatchRank: matchRank}
}

func keysOf(xs []fused) []string {
	var ks []string
	for _, x := range xs {
		ks = append(ks, x.node.Key)
	}
	return ks
}

func TestMergeNamesOneListAcrossTerms(t *testing.T) {
	run, clean, runner, hub := fusionNode("Run", 2), fusionNode("Clean", 2), fusionNode("Runner", 1), fusionNode("RunClean", 9)
	ms := mergeNames([][]db.FindCodeNodesRow{
		{row(run, 0), row(hub, 1), row(runner, 1)}, // "run"
		{row(clean, 0), row(hub, 2)},               // "clean"
	}, []string{"run", "clean"})
	var keys []string
	for _, m := range ms {
		keys = append(keys, m.node.Key)
	}
	// RunClean matches both terms, so it leads; then exact matches (tied,
	// so the key decides at equal degree), then the prefix match.
	want := []string{"RunClean", "Clean", "Run", "Runner"}
	if len(keys) != len(want) {
		t.Fatalf("merged %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("merged %v, want %v", keys, want)
		}
	}
	if ms[0].terms != 2 || ms[0].best != 1 || ms[0].term != "run" {
		t.Fatalf("RunClean: %+v", ms[0])
	}
	if got := nameRanks(ms); got[0] != 1 || got[1] != 2 || got[2] != 2 || got[3] != 4 {
		t.Fatalf("ranks %v, want [1 2 2 4]", got)
	}
}

func TestFusionWeightsNamesBelowVectors(t *testing.T) {
	a, b, c, onlyName := fusionNode("a", 1), fusionNode("b", 1), fusionNode("c", 1), fusionNode("name", 50)
	f := newFusion()
	f.addSemantic([]semanticMatch{{node: a, similarity: 0.8}, {node: b, similarity: 0.7}, {node: c, similarity: 0.6}})
	f.addNames([]nameMatch{{node: onlyName, terms: 1}, {node: c, terms: 1, term: "c"}})
	xs := f.results(nil)
	// c: vector rank 3 plus a name match lifts it to the top; a name-only
	// match ranks below every vector match at half weight.
	want := []string{"c", "a", "b", "name"}
	got := keysOf(xs)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order %v, want %v", got, want)
		}
	}
	if xs[0].match != "c" || xs[0].similarity == nil || *xs[0].similarity != 0.6 {
		t.Fatalf("c: match %q, similarity %v", xs[0].match, xs[0].similarity)
	}
	if xs[3].similarity != nil || xs[3].match != "" {
		t.Fatalf("name-only: %+v", xs[3])
	}
}

func TestFusionBreaksTiesStably(t *testing.T) {
	f := newFusion()
	f.addNames([]nameMatch{{node: fusionNode("b", 1)}, {node: fusionNode("a", 1)}, {node: fusionNode("c", 2)}})
	if got := keysOf(f.results(nil)); got[0] != "c" || got[1] != "a" || got[2] != "b" {
		t.Fatalf("tie-break: %v, want degree then key", got)
	}
	g := newFusion()
	g.addSemantic([]semanticMatch{{node: fusionNode("doc", 1), similarity: 0.9}, {node: fusionNode("code", 1), similarity: 0.89}})
	zs := g.results(func(n db.CodeNode) float64 {
		if n.Key == "doc" {
			return 0.9
		}
		return 1
	})
	if zs[0].node.Key != "code" {
		t.Fatalf("weighted: %s first", zs[0].node.Key)
	}
}
