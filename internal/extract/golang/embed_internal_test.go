package golang

import (
	"slices"
	"testing"
)

func TestEmbedPatterns(t *testing.T) {
	got := embedPatterns("a/*.html  \"b c.txt\" `d` all:e")
	if want := []string{"a/*.html", "b c.txt", "d", "all:e"}; !slices.Equal(got, want) {
		t.Errorf("embedPatterns = %q, want %q", got, want)
	}
	for pat, want := range map[string]string{"web/dist/*.js": "web/dist", "web/dist": "web/dist", "*.go": "", "a/[bc]/d": "a"} {
		if got := staticPrefix(pat); got != want {
			t.Errorf("staticPrefix(%q) = %q, want %q", pat, got, want)
		}
	}
}
