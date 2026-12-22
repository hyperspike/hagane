package codegraph

import (
	"math"
	"testing"
)

func TestPageRank(t *testing.T) {
	// 0 and 1 call 2; 2 calls 3; 4 calls nothing and is called by nothing.
	src := []int32{0, 1, 2}
	dst := []int32{2, 2, 3}
	w := []float64{1, 1, 1}
	r := pageRank(5, src, dst, w)
	sum := 0.0
	for _, x := range r {
		sum += x
	}
	if math.Abs(sum-1) > 1e-6 {
		t.Fatalf("ranks sum to %v, want 1", sum)
	}
	// What everything flows into ranks first: 3 (reached through 2), then
	// 2, then the callers and the isolated node alike.
	if !(r[3] > r[2] && r[2] > r[0] && math.Abs(r[0]-r[1]) < 1e-9 && math.Abs(r[0]-r[4]) < 1e-9) {
		t.Fatalf("ranks %v", r)
	}
	// A weak (heuristic) edge passes on less than a certain one.
	r = pageRank(3, []int32{0, 0}, []int32{1, 2}, []float64{1, 0.25})
	if !(r[1] > r[2]) {
		t.Fatalf("weighted ranks %v", r)
	}
	if r := pageRank(1, nil, nil, nil); math.Abs(r[0]-1) > 1e-9 {
		t.Fatalf("one node: %v", r)
	}
}
