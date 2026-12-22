package server

import "testing"

func TestTestPath(t *testing.T) {
	for p, want := range map[string]bool{"lib/util_test.go": true, "tests/test_cart.py": true, "src/a.test.ts": true,
		"src/a.spec.js": true, "src/FooTest.java": true, "spec/models/user_spec.rb": true, "lib/util.go": false,
		"docs/testing.md": false, "src/latest.go": false} {
		if testPath(p) != want {
			t.Errorf("%s: want %v", p, want)
		}
	}
}
