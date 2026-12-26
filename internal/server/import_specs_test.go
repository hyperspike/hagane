package server

import (
	"path"
	"strconv"
	"strings"
	"testing"
)

// TestImportPullSpecs: every number is in one refspec, and no fetch brings
// more than it may.
func TestImportPullSpecs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		last int64
		most int
	}{{0, 10}, {10, 10}, {11, 10}, {99, 10}, {12345, 700}, {31000, 15000}} {
		seen := map[int64]int{}
		for _, specs := range importPullSpecs(c.last, c.most) {
			n := 0
			if len(specs) > 32 {
				t.Errorf("%d refspecs at once", len(specs))
			}
			for _, s := range specs {
				from, to, _ := strings.Cut(strings.TrimPrefix(s, "+"), ":")
				if from != to {
					t.Errorf("%s moves refs", s)
				}
				for i := int64(1); i <= c.last; i++ {
					if ok, _ := path.Match(from, "refs/pull/"+strconv.FormatInt(i, 10)+"/head"); ok {
						seen[i]++
						n++
					}
				}
			}
			if n > max(c.most, 32) {
				t.Errorf("last %d: a fetch of %d, at most %d", c.last, n, c.most)
			}
		}
		for i := int64(1); i <= c.last; i++ {
			if seen[i] != 1 {
				t.Fatalf("last %d: %d is in %d refspecs", c.last, i, seen[i])
			}
		}
	}
}
