package codegraph

import "testing"

func TestExtractorNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"codeboard/85", "codeboard/84", true},
		{"codeboard/100", "codeboard/99", true}, // numeric, not lexical
		{"codeboard/84", "codeboard/85", false},
		{"codeboard/85", "codeboard/85", false},
		{"codeboard/85", "", false},
		{"", "codeboard/85", false},
		{"other/9", "codeboard/1", false},
		{"codeboard/x", "codeboard/1", false},
		{"codeboard/-1", "codeboard/-2", false},
	} {
		if got := ExtractorNewer(c.a, c.b); got != c.want {
			t.Errorf("ExtractorNewer(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}
