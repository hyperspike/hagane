package codegraph

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

func p32(v int32) *int32 { return &v }

func TestStableCommunitiesKeepNumbers(t *testing.T) {
	strength := []float64{1, 1, 1, 1, 1, 1, 0}
	// Old: {0,1,2} were 7 and {3,4,5} were 3. The new partition swaps the
	// internal numbering and moves node 2 across.
	part := []int32{1, 1, 0, 0, 0, 0, 2}
	prev := []*int32{p32(7), p32(7), p32(7), p32(3), p32(3), p32(3), p32(5)}
	got := stableCommunities(part, prev, strength)
	// Community 0 (nodes 2-5) overlaps 3 by three nodes; community 1 (nodes
	// 0-1) overlaps 7 by two. Community 2 holds only an isolated node.
	if want := []int32{3, 7, -1}; !slices.Equal(got, want) {
		t.Fatalf("numbers %v, want %v", got, want)
	}
}

func TestStableCommunitiesFreshNumbersFillGaps(t *testing.T) {
	strength := []float64{1, 1, 1, 1}
	part := []int32{0, 1, 2, 3}
	prev := []*int32{p32(1), nil, nil, p32(1)}
	// Community 0 keeps 1 (tie with community 3 broken by lower id); the
	// rest take 0, 2, 3.
	if got, want := stableCommunities(part, prev, strength), []int32{1, 0, 2, 3}; !slices.Equal(got, want) {
		t.Fatalf("numbers %v, want %v", got, want)
	}
}

func TestDetectCommunities(t *testing.T) {
	ids := make([]uuid.UUID, 9)
	nodes := make([]db.CodeNodesForCommunitiesRow, 9)
	for i := range ids {
		ids[i] = uuid.New()
		nodes[i] = db.CodeNodesForCommunitiesRow{ID: ids[i]}
	}
	var edges []db.CodeEdgesForCommunitiesRow
	link := func(a, b int, conf int16) {
		edges = append(edges, db.CodeEdgesForCommunitiesRow{Src: ids[a], Dst: ids[b], Confidence: conf})
	}
	for _, grp := range [][]int{{0, 1, 2, 3}, {4, 5, 6, 7}} {
		for i, a := range grp {
			for _, b := range grp[i+1:] {
				link(a, b, 100)
			}
		}
	}
	// An ambiguous edge between the groups, a self-loop (which does not make
	// a node part of a community) and an edge to an unknown node.
	link(3, 4, 25)
	link(8, 8, 100)
	edges = append(edges, db.CodeEdgesForCommunitiesRow{Src: ids[0], Dst: uuid.New(), Confidence: 100})
	gotIDs, comms := detectCommunities(nodes, edges)
	if !slices.Equal(gotIDs, ids[:8]) {
		t.Fatalf("ids: got %d, want the 8 connected nodes", len(gotIDs))
	}
	if want := []int32{0, 0, 0, 0, 1, 1, 1, 1}; !slices.Equal(comms, want) {
		t.Fatalf("communities %v, want %v", comms, want)
	}

	// Recomputing with the numbers swapped keeps the stored ones.
	for i := range 8 {
		nodes[i].Community = p32(1 - comms[i])
	}
	if _, again := detectCommunities(nodes, edges); !slices.Equal(again, []int32{1, 1, 1, 1, 0, 0, 0, 0}) {
		t.Fatalf("recomputed communities %v did not keep the stored numbers", again)
	}
}
