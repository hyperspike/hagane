package codegraph

import (
	"testing"

	"github.com/google/uuid"
)

func TestNearestPairs(t *testing.T) {
	id := func(n byte) uuid.UUID { return uuid.UUID{n} }
	cands := []simCandidate{
		{id: id(1), key: "a.go::Parse", file: "a.go", vec: []float32{1, 0, 0}},
		{id: id(2), key: "b.go::Parse", file: "b.go", vec: []float32{0.99, 0.14, 0}}, // close to 1
		{id: id(3), key: "a.go::Other", file: "a.go", vec: []float32{1, 0.01, 0}},    // close to 1, same file
		{id: id(4), key: "c.go::Linked", file: "c.go", vec: []float32{0.98, 0.2, 0}}, // close, but already linked to 1
		{id: id(5), key: "d.go::Far", file: "d.go", vec: []float32{0, 0, 1}},         // far from all
		{id: id(6), key: "e.go::Scaled", file: "e.go", vec: []float32{5, 0.5, 0}},    // close to 1 once normalised
		{id: id(7), key: "f.go::Short", file: "f.go", vec: []float32{1, 0}},          // other dimensions: ignored
	}
	linked := map[[2]uuid.UUID]bool{{id(1), id(4)}: true, {id(4), id(1)}: true}
	got := nearestPairs(cands, linked, 0.9, 1)
	// 1's best other-file, unlinked neighbour is 6 (0.995), 2's is 6 or
	// 1, and so on; check the properties rather than every pair.
	for p, e := range got {
		if p == [2]uuid.UUID{id(1), id(3)} || p == [2]uuid.UUID{id(3), id(1)} {
			t.Errorf("same-file pair %v", p)
		}
		if p == [2]uuid.UUID{id(1), id(4)} || p == [2]uuid.UUID{id(4), id(1)} {
			t.Errorf("already linked pair %v", p)
		}
		if p[0] == id(5) || p[1] == id(5) || p[0] == id(7) || p[1] == id(7) {
			t.Errorf("unrelated node paired: %v", p)
		}
		if e.confidence > 95 || e.confidence < 90 {
			t.Errorf("confidence %d", e.confidence)
		}
	}
	// Stored from the smaller key: a.go::Parse < e.go::Scaled.
	if e, ok := got[[2]uuid.UUID{id(1), id(6)}]; !ok || e.origin != "a.go" {
		t.Fatalf("a.go::Parse ~ e.go::Scaled missing or misdirected: %v", got)
	}
	// K=1: Far chose nothing, so each pair was some node's single best.
	if len(got) > 5 {
		t.Errorf("more pairs than choosers: %v", got)
	}
	if again := nearestPairs(cands, linked, 0.9, 1); len(again) != len(got) {
		t.Fatalf("not deterministic: %v vs %v", got, again)
	}
	if none := nearestPairs(cands, linked, 0.9999, 3); len(none) != 0 {
		t.Fatalf("threshold ignored: %v", none)
	}
}
