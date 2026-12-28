package server

import "testing"

// TestPypiVersions: PEP 440's normal forms and order.
func TestPypiVersions(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"1.0": "1.0", "v1.0": "1.0", "1.0-RC1": "1.0rc1", "1.0alpha": "1.0a0", "1.0.c2": "1.0rc2",
		"1.0-1": "1.0.post1", "1.0.rev": "1.0.post0", "1.0-dev": "1.0.dev0", "1!2.0b3.post4.dev5": "1!2.0b3.post4.dev5", "01.002": "1.2",
		"1.0+abc": "", "one": "", "1.0.": "", "": ""} {
		if got := normalizePyVersion(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	order := []string{"1.0.dev0", "1.0a1", "1.0a2.dev1", "1.0a2", "1.0b1", "1.0rc1", "1.0", "1.0.post1.dev0", "1.0.post1", "1.1", "2.0", "1!0.1"}
	for i := range order {
		for j := range order {
			got := comparePyVersions(order[i], order[j])
			if want := map[bool]int{true: -1, false: 1}[i < j]; i != j && got != want || i == j && got != 0 {
				t.Errorf("%s vs %s: %d", order[i], order[j], got)
			}
		}
	}
	if comparePyVersions("1.0", "1.0.0") != 0 {
		t.Error("1.0 and 1.0.0 are equal")
	}
}
