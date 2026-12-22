package codegraph

import (
	"cmp"
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Hotspots between branches (docs/roadmap/archify-gaps.md, section 4): a
// baseline for hotspots, so a check can fail only on code a change made
// riskier. A hotspot needs its file's churn, which moves with history
// rather than with the code, so the comparison is by complexity: the
// head's hotspots against the base's complexity of the same declarations.

// HotspotChange is a hotspot a change made, made worse or removed.
// Before is the declaration's complexity on the base (0 when it was not
// there or straight-line); Complexity, in the Hotspot, is the head's (for
// a fixed one, 0 when the declaration is gone).
type HotspotChange struct {
	Hotspot
	Before int `json:"complexity_before"`
}

// HotspotDiff is the hotspots a branch adds, worsens and fixes against its
// base, riskiest first, each at most MaxHotspotChanges with totals.
type HotspotDiff struct {
	New        []HotspotChange `json:"new"`
	Worse      []HotspotChange `json:"worse"`
	Fixed      []HotspotChange `json:"fixed"`
	NewTotal   int             `json:"new_total"`
	WorseTotal int             `json:"worse_total"`
	FixedTotal int             `json:"fixed_total"`
	// Truncated means a branch had more hotspots than a diff reads.
	Truncated bool `json:"truncated,omitempty"`
}

// MaxHotspotChanges bounds each list of a HotspotDiff.
const MaxHotspotChanges = 50

// hotspotDiffRows bounds the hotspots a diff reads per branch.
const hotspotDiffRows = 5000

// hotspotDiff compares the hotspots of base and head; nil when neither
// has any (no history, or no complex code).
func hotspotDiff(ctx context.Context, q *db.Queries, base, head uuid.UUID) (*HotspotDiff, error) {
	read := func(g uuid.UUID) ([]Hotspot, bool, error) {
		rows, err := q.CodeHotspots(ctx, db.CodeHotspotsParams{GraphID: g, MinComplexity: hotspotMinComplexity, MaxRows: hotspotDiffRows})
		out := make([]Hotspot, len(rows))
		for i, h := range rows {
			out[i] = hotspotOf(h)
		}
		return out, len(rows) == hotspotDiffRows, err
	}
	complexity := func(g uuid.UUID, hs []Hotspot) (map[string]int, error) {
		keys := make([]string, len(hs))
		for i, h := range hs {
			keys[i] = h.Key
		}
		rows, err := q.CodeComplexities(ctx, db.CodeComplexitiesParams{GraphID: g, Keys: keys})
		m := make(map[string]int, len(rows))
		for _, r := range rows {
			m[r.Key] = int(r.Complexity)
		}
		return m, err
	}
	headHot, ht, err := read(head)
	if err != nil {
		return nil, err
	}
	baseHot, bt, err := read(base)
	if err != nil {
		return nil, err
	}
	if len(headHot)+len(baseHot) == 0 {
		return nil, nil
	}
	before, err := complexity(base, headHot)
	if err != nil {
		return nil, err
	}
	after, err := complexity(head, baseHot)
	if err != nil {
		return nil, err
	}
	d := CompareHotspots(headHot, baseHot, before, after)
	d.Truncated = ht || bt
	return d, nil
}

// CompareHotspots classifies hotspots: a head hotspot whose base
// complexity (before) was under the hotspot threshold is new, one whose
// complexity rose is worse; a base hotspot whose head complexity (after)
// is under the threshold, or that is gone, is fixed.
func CompareHotspots(head, base []Hotspot, before, after map[string]int) *HotspotDiff {
	d := &HotspotDiff{New: []HotspotChange{}, Worse: []HotspotChange{}, Fixed: []HotspotChange{}}
	for _, h := range head {
		b := before[h.Key]
		switch {
		case b < hotspotMinComplexity:
			d.New = append(d.New, HotspotChange{Hotspot: h, Before: b})
		case h.Complexity > b:
			d.Worse = append(d.Worse, HotspotChange{Hotspot: h, Before: b})
		}
	}
	for _, h := range base {
		if a := after[h.Key]; a < hotspotMinComplexity {
			c := HotspotChange{Hotspot: h, Before: h.Complexity}
			c.Complexity, c.Score = a, a*h.Commits
			d.Fixed = append(d.Fixed, c)
		}
	}
	d.NewTotal, d.WorseTotal, d.FixedTotal = len(d.New), len(d.Worse), len(d.Fixed)
	for _, l := range []*[]HotspotChange{&d.New, &d.Worse, &d.Fixed} {
		slices.SortFunc(*l, func(a, b HotspotChange) int {
			return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(b.Complexity-b.Before, a.Complexity-a.Before), cmp.Compare(a.Key, b.Key))
		})
		*l = (*l)[:min(len(*l), MaxHotspotChanges)]
	}
	return d
}
