package server

import "testing"

func TestTestPath(t *testing.T) {
	t.Parallel()
	for p, want := range map[string]bool{"lib/util_test.go": true, "tests/test_cart.py": true, "src/a.test.ts": true,
		"src/a.spec.js": true, "src/FooTest.java": true, "spec/models/user_spec.rb": true, "lib/util.go": false,
		"docs/testing.md": false, "src/latest.go": false} {
		if testPath(p) != want {
			t.Errorf("%s: want %v", p, want)
		}
	}
}

func TestTierWording(t *testing.T) {
	t.Parallel()
	if got := count(1, "test file") + " " + verb(1, "match"); got != "1 test file matches" {
		t.Error(got)
	}
	if got := count(3, "declaration") + " " + verb(3, "depend"); got != "3 declarations depend" {
		t.Error(got)
	}
}
