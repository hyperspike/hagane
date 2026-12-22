package codegraph

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// synthetic builds communities of the given sizes, each a ring with
// chords, plus a few edges between consecutive communities.
func synthetic(sizes []int, seed uint64) (comm []int32, src, dst []int32, w []float64) {
	r := rand.New(rand.NewPCG(seed, seed))
	start := 0
	var starts []int
	for c, n := range sizes {
		starts = append(starts, start)
		for i := range n {
			comm = append(comm, int32(c))
			a := int32(start + i)
			src, dst, w = append(src, a), append(dst, int32(start+(i+1)%n)), append(w, 1)
			if n > 4 {
				src, dst, w = append(src, a), append(dst, int32(start+r.IntN(n))), append(w, 0.5)
			}
		}
		start += n
	}
	for c := 1; c < len(sizes); c++ {
		src, dst, w = append(src, int32(starts[c-1])), append(dst, int32(starts[c])), append(w, 1)
	}
	return comm, src, dst, w
}

func TestComputeLayoutPositionsCommunityMembersOnly(t *testing.T) {
	comm, src, dst, w := synthetic([]int{5, 3}, 1)
	comm = append(comm, -1) // an isolated node
	pos := computeLayout(comm, src, dst, w)
	for i, p := range pos {
		if want := comm[i] >= 0; p.ok != want {
			t.Fatalf("node %d (community %d): positioned %v", i, comm[i], p.ok)
		}
		if p.ok && (math.IsNaN(p.x) || math.IsNaN(p.y) || math.IsInf(p.x, 0) || math.IsInf(p.y, 0)) {
			t.Fatalf("node %d at (%v, %v)", i, p.x, p.y)
		}
	}
	if got := computeLayout(nil, nil, nil, nil); len(got) != 0 {
		t.Fatalf("empty graph: %v", got)
	}
}

func TestComputeLayoutIsDeterministic(t *testing.T) {
	comm, src, dst, w := synthetic([]int{40, 25, 25, 10, 3, 2}, 7)
	a := computeLayout(comm, src, dst, w)
	b := computeLayout(comm, src, dst, w)
	if !slices.Equal(a, b) {
		t.Fatal("two layouts of the same graph differ")
	}
}

// Communities are drawn as separate discs: every member is nearer its own
// community's centre than any other community's disc reaches.
func TestComputeLayoutSeparatesCommunities(t *testing.T) {
	sizes := []int{120, 60, 60, 30, 30, 30, 8, 8, 8, 8, 2, 2}
	comm, src, dst, w := synthetic(sizes, 3)
	pos := computeLayout(comm, src, dst, w)
	type disc struct{ x, y, r float64 }
	discs := make([]disc, len(sizes))
	counts := make([]int, len(sizes))
	for i, p := range pos {
		c := comm[i]
		discs[c].x += p.x
		discs[c].y += p.y
		counts[c]++
	}
	for c := range discs {
		discs[c].x /= float64(counts[c])
		discs[c].y /= float64(counts[c])
	}
	for i, p := range pos {
		c := comm[i]
		discs[c].r = max(discs[c].r, math.Hypot(p.x-discs[c].x, p.y-discs[c].y))
	}
	for i, p := range pos {
		for c, d := range discs {
			if int32(c) == comm[i] {
				continue
			}
			if math.Hypot(p.x-d.x, p.y-d.y) < d.r {
				t.Fatalf("node %d of community %d lies inside community %d's disc", i, comm[i], c)
			}
		}
	}
}

// Linked nodes end up nearer each other than unlinked ones, on average.
func TestForceLayoutPullsNeighboursTogether(t *testing.T) {
	const n = 200
	var edges []layoutEdge
	for i := range n {
		edges = append(edges, layoutEdge{int32(i), int32((i + 1) % n), 1})
	}
	pts := forceLayout(n, edges)
	var linked, all float64
	for _, e := range edges {
		linked += math.Hypot(pts[e.a].x-pts[e.b].x, pts[e.a].y-pts[e.b].y)
	}
	linked /= float64(len(edges))
	pairs := 0
	for i := 0; i < n; i += 7 {
		for j := i + 50; j < n; j += 11 {
			all += math.Hypot(pts[i].x-pts[j].x, pts[i].y-pts[j].y)
			pairs++
		}
	}
	all /= float64(pairs)
	if linked*3 > all {
		t.Fatalf("linked nodes average %.2f apart, distant pairs %.2f", linked, all)
	}
	for i := range pts {
		for j := i + 1; j < n; j++ {
			if pts[i] == pts[j] {
				t.Fatalf("nodes %d and %d coincide", i, j)
			}
		}
	}
}

// A graph of 200,000 nodes lays out in about 4 s, after community
// detection's 2 s for the same size; the bound leaves room for slow CI.
func TestComputeLayoutLargeGraph(t *testing.T) {
	if testing.Short() {
		t.Skip("large layout")
	}
	r := rand.New(rand.NewPCG(9, 9))
	target := 200_000
	if raceEnabled {
		target = 20_000 // the race detector slows the layout tens of times
	}
	var sizes []int
	for total := 0; total < target; {
		n := 2 + int(math.Exp(r.Float64()*8)) // 2 .. ~3,000, skewed small
		sizes = append(sizes, n)
		total += n
	}
	comm, src, dst, w := synthetic(sizes, 11)
	start := time.Now()
	pos := computeLayout(comm, src, dst, w)
	took := time.Since(start)
	t.Logf("%d nodes, %d communities, %d edges laid out in %s", len(comm), len(sizes), len(src), took)
	if took > 20*time.Second {
		t.Fatalf("layout took %s", took)
	}
	for i, p := range pos {
		if !p.ok || math.Abs(p.x) > 1e7 || math.Abs(p.y) > 1e7 {
			t.Fatalf("node %d at %+v", i, p)
		}
	}
}
