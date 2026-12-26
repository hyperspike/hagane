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
	Epic  bool // a group's epic, by its iid in the group
	IID   int64
}

// Item is one to be numbered.
type Item struct {
	Key
	Created time.Time
}

// Order puts items as they are to be numbered: by when each was made, as if
// the project had always had one sequence (docs/design/importers.md §4).
func Order(items []Item) {
	kind := func(k Key) int {
		if k.Merge {
			return 1
		}
		return 0
	}
	slices.SortFunc(items, func(a, b Item) int {
		return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(kind(a.Key), kind(b.Key)), cmp.Compare(a.IID, b.IID))
	})
}
