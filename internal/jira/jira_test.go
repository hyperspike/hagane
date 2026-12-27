package jira

import (
	"slices"
	"testing"
)

func TestKeys(t *testing.T) {
	t.Parallel()
	got := Keys("PROJ-12: fix it, see ABC-3 and PROJ-12", "feature/OPS-7-thing", "not-A-1 nor proj-4, nor X1-0")
	if want := []string{"PROJ-12", "ABC-3", "OPS-7"}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}
