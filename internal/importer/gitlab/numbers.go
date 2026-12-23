package gitlab

import (
	"cmp"
	"slices"
	"time"
)

// Key names an issue or a merge request in its project: GitLab counts each
// kind from 1.
type Key struct {
	Merge bool
	IID   int64
}

// Item is one to be numbered.
type Item struct {
	Key
	Created time.Time
}

// Number gives each item that has none a number after last, by when it was
// made, as if the project had always had one sequence (docs/design/
// importers.md §4). have keeps its numbers: one is given once, whatever a
// later sync finds. It returns the new ones and the highest.
func Number(have map[Key]int64, last int64, items []Item) (map[Key]int64, int64) {
	for _, n := range have {
		last = max(last, n)
	}
	items = slices.Clone(items)
	slices.SortFunc(items, func(a, b Item) int {
		kind := func(k Key) int {
			if k.Merge {
				return 1
			}
			return 0
		}
		return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(kind(a.Key), kind(b.Key)), cmp.Compare(a.IID, b.IID))
	})
	out := map[Key]int64{}
	for _, i := range items {
		if have[i.Key] != 0 || out[i.Key] != 0 { // a listing may give one twice
			continue
		}
		last++
		out[i.Key] = last
	}
	return out, last
}
