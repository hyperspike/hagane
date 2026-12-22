package codegraph

import (
	"testing"
)

func TestCompareHotspots(t *testing.T) {
	hs := func(key string, complexity, commits int) Hotspot {
		return Hotspot{Key: key, Complexity: complexity, Commits: commits, Score: complexity * commits}
	}
	head := []Hotspot{hs("new", 12, 4), hs("crossed", 11, 8), hs("worse", 20, 2), hs("same", 15, 2), hs("better", 12, 2)}
	base := []Hotspot{hs("worse", 14, 2), hs("same", 15, 2), hs("better", 16, 2), hs("simplified", 18, 4), hs("deleted", 10, 1)}
	before := map[string]int{"crossed": 9, "worse": 14, "same": 15, "better": 16} // "new" did not exist
	after := map[string]int{"worse": 20, "same": 15, "better": 12, "simplified": 6}
	d := CompareHotspots(head, base, before, after)
	keys := func(cs []HotspotChange) []string {
		var out []string
		for _, c := range cs {
			out = append(out, c.Key)
		}
		return out
	}
	// Riskiest first: crossed scores 88, new 48.
	if got := keys(d.New); len(got) != 2 || got[0] != "crossed" || got[1] != "new" || d.New[0].Before != 9 {
		t.Errorf("new %v (%+v)", got, d.New)
	}
	if got := keys(d.Worse); len(got) != 1 || got[0] != "worse" || d.Worse[0].Before != 14 {
		t.Errorf("worse %v", got)
	}
	// better is still a hotspot, just a smaller one: neither worse nor fixed.
	if got := keys(d.Fixed); len(got) != 2 || got[0] != "simplified" || got[1] != "deleted" || d.Fixed[0].Complexity != 6 ||
		d.Fixed[1].Complexity != 0 || d.Fixed[0].Before != 18 {
		t.Errorf("fixed %v (%+v)", got, d.Fixed)
	}
	if d.NewTotal != 2 || d.WorseTotal != 1 || d.FixedTotal != 2 {
		t.Errorf("totals %d %d %d", d.NewTotal, d.WorseTotal, d.FixedTotal)
	}
}
