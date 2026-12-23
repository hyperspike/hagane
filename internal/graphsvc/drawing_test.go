package graphsvc

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// The graph names a link's communities by id; the API by their index in
// the list it sends.
func TestCommunityLinksByIndex(t *testing.T) {
	cg := codegraph.CommunityGraph{
		Communities: []codegraph.Community{{ID: 9}, {ID: 11}, {ID: 3}},
		Links:       []codegraph.CommunityLink{{Src: 11, Dst: 9, Edges: 103}, {Src: 3, Dst: 11, Edges: 4}, {Src: 3, Dst: 40, Edges: 2}},
	}
	got := linksByIndex(cg)
	want := []api.GraphCommunityLink{{Src: 1, Dst: 0, Edges: 103}, {Src: 2, Dst: 1, Edges: 4}}
	if !slices.Equal(got, want) {
		t.Fatalf("links %+v, want %+v", got, want)
	}
}
