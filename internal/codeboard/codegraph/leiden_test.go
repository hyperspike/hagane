package codegraph

import (
	"math/rand/v2"
	"slices"
	"testing"
)

type edgeList struct {
	src, dst []int32
	w        []float64
}

func (e *edgeList) add(a, b int, w float64) {
	e.src, e.dst, e.w = append(e.src, int32(a)), append(e.dst, int32(b)), append(e.w, w)
}

func (e *edgeList) graph(n int) *weightedGraph { return newWeightedGraph(n, e.src, e.dst, e.w) }

// clique adds a complete graph on nodes [from, from+size).
func (e *edgeList) clique(from, size int) {
	for i := from; i < from+size; i++ {
		for j := i + 1; j < from+size; j++ {
			e.add(i, j, 1)
		}
	}
}

func TestWeightedGraphMergesParallelEdges(t *testing.T) {
	var e edgeList
	e.add(0, 1, 1)
	e.add(1, 0, 2) // the reverse direction is the same undirected edge
	e.add(1, 2, 1)
	e.add(2, 2, 3) // self-loop
	g := e.graph(4)
	if got := g.adj[g.start[0]:g.start[1]]; !slices.Equal(got, []int32{1}) || g.weight[g.start[0]] != 3 {
		t.Errorf("node 0: adj %v weights %v", got, g.weight[g.start[0]:g.start[1]])
	}
	if want := []float64{3, 4, 7, 0}; !slices.Equal(g.k, want) {
		t.Errorf("strengths %v, want %v", g.k, want)
	}
	if g.total != 14 {
		t.Errorf("total %v", g.total)
	}
}

func TestLeidenSeparatesCliques(t *testing.T) {
	var e edgeList
	e.clique(0, 5)
	e.clique(5, 5)
	e.clique(10, 5)
	e.add(4, 5, 1)
	e.add(9, 10, 1)
	e.add(14, 0, 1)
	got := leiden(e.graph(16), leidenOptions{})
	want := []int32{0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 2, 2, 2, 2, 2, 3}
	if !slices.Equal(got, want) {
		t.Fatalf("communities %v, want %v (node 15 is isolated)", got, want)
	}
}

// A ring of cliques joined by single edges is the textbook case where
// modularity merges neighbouring cliques at γ = 1 when there are many of
// them; a higher resolution keeps every clique apart.
func TestLeidenResolution(t *testing.T) {
	const cliques, size = 30, 5
	var e edgeList
	for c := range cliques {
		e.clique(c*size, size)
		e.add(c*size, ((c+1)%cliques)*size+1, 1)
	}
	g := e.graph(cliques * size)
	count := func(p []int32) int { return int(slices.Max(p)) + 1 }
	if n := count(leiden(g, leidenOptions{Resolution: 4})); n != cliques {
		t.Errorf("γ=4: %d communities, want %d", n, cliques)
	}
	coarse := leiden(g, leidenOptions{Resolution: 0.05})
	if n := count(coarse); n >= cliques {
		t.Errorf("γ=0.05: %d communities, want fewer than %d", n, cliques)
	}
	// Cliques are never split.
	for c := range cliques {
		for i := 1; i < size; i++ {
			if coarse[c*size+i] != coarse[c*size] {
				t.Fatalf("clique %d split: %v", c, coarse[c*size:c*size+size])
			}
		}
	}
}

// plantedPartition is a stochastic block model: groups of size nodes,
// dense inside, sparse between.
func plantedPartition(groups, size int, pIn, pOut float64, seed uint64) (*weightedGraph, []int32) {
	rng := rand.New(rand.NewPCG(seed, 1))
	var e edgeList
	truth := make([]int32, groups*size)
	for i := range truth {
		truth[i] = int32(i / size)
	}
	for i := range truth {
		for j := i + 1; j < len(truth); j++ {
			p := pOut
			if truth[i] == truth[j] {
				p = pIn
			}
			if rng.Float64() < p {
				e.add(i, j, 1)
			}
		}
	}
	return e.graph(len(truth)), truth
}

func TestLeidenRecoversPlantedPartition(t *testing.T) {
	g, truth := plantedPartition(12, 40, 0.3, 0.005, 7)
	got := leiden(g, leidenOptions{})
	// Each planted group lands (almost) entirely in one community, and no
	// two groups share one.
	owner := map[int32]int32{}
	wrong := 0
	for grp := range int32(12) {
		votes := map[int32]int{}
		for i, tr := range truth {
			if tr == grp {
				votes[got[i]]++
			}
		}
		best, bestN := int32(-1), 0
		for c, n := range votes {
			if n > bestN {
				best, bestN = c, n
			}
		}
		if prev, ok := owner[best]; ok {
			t.Fatalf("groups %d and %d share community %d", prev, grp, best)
		}
		owner[best] = grp
		wrong += 40 - bestN
	}
	if wrong > 5 {
		t.Errorf("%d of 480 nodes outside their group's community", wrong)
	}
	if q, qt := modularity(g, got, 1), modularity(g, truth, 1); q < qt-1e-9 {
		t.Errorf("modularity %.4f below the planted partition's %.4f", q, qt)
	}
}

// Leiden's guarantee over Louvain: every community is connected.
func TestLeidenCommunitiesAreConnected(t *testing.T) {
	for seed := range uint64(5) {
		g, _ := plantedPartition(8, 30, 0.08, 0.02, seed)
		p := leiden(g, leidenOptions{Seed: seed})
		for c := range slices.Max(p) + 1 {
			var members []int
			for i, x := range p {
				if x == c {
					members = append(members, i)
				}
			}
			seen := map[int]bool{members[0]: true}
			stack := []int{members[0]}
			for len(stack) > 0 {
				v := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				for j := g.start[v]; j < g.start[v+1]; j++ {
					u := int(g.adj[j])
					if p[u] == c && !seen[u] {
						seen[u] = true
						stack = append(stack, u)
					}
				}
			}
			if len(seen) != len(members) {
				t.Fatalf("seed %d: community %d has %d members but only %d connected", seed, c, len(members), len(seen))
			}
		}
	}
}

func TestLeidenDeterministic(t *testing.T) {
	g, _ := plantedPartition(6, 30, 0.2, 0.02, 3)
	a := leiden(g, leidenOptions{Seed: 1})
	for range 3 {
		if b := leiden(g, leidenOptions{Seed: 1}); !slices.Equal(a, b) {
			t.Fatal("same graph and seed gave different partitions")
		}
	}
}

func TestLeidenEmptyAndEdgeless(t *testing.T) {
	if got := leiden(newWeightedGraph(0, nil, nil, nil), leidenOptions{}); len(got) != 0 {
		t.Errorf("empty graph: %v", got)
	}
	if got := leiden(newWeightedGraph(3, nil, nil, nil), leidenOptions{}); !slices.Equal(got, []int32{0, 1, 2}) {
		t.Errorf("edgeless graph: %v", got)
	}
}

func BenchmarkLeiden(b *testing.B) {
	g, _ := plantedPartition(100, 100, 0.05, 0.0005, 1)
	b.ResetTimer()
	for b.Loop() {
		leiden(g, leidenOptions{})
	}
}
