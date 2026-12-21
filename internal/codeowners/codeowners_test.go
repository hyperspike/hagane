package codeowners

import (
	"slices"
	"testing"
)

func TestOwners(t *testing.T) {
	f := Parse(`# Owners
*           @alice
*.md        @acme/docs   # docs team
/cmd/       @bob
pkg/**/w.go @Carol @dave
docs/       @acme/docs bob@example.com
vendor/
[Section] @nobody
`)
	for path, want := range map[string][]string{
		"main.go":              {"alice"},
		"README.md":            {"acme/docs"},
		"sub/dir/NOTES.md":     {"acme/docs"},
		"cmd/widgets/main.go":  {"bob"},
		"x/cmd/main.go":        {"alice"}, // /cmd/ is anchored
		"pkg/w.go":             {"carol", "dave"},
		"pkg/a/b/w.go":         {"carol", "dave"},
		"pkg/a/b/x.go":         {"alice"},
		"docs/guide.txt":       {"acme/docs"},
		"vendor/lib/x.go":      nil, // a pattern with no owners unowns
		"/cmd/widgets/main.go": {"bob"},
	} {
		if got := f.Owners(path); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{
		{"*.go", "a/b/c.go", true},
		{"docs/*", "docs/a.md", true},
		{"docs/*", "docs/a/b.md", true}, // the directory docs/a is matched
		{"/docs/*.md", "x/docs/a.md", false},
		{"build/", "build", false},
		{"build/", "build/out.o", true},
		{"build/", "src/build/out.o", true},
		{"**/logs", "a/b/logs/x", true},
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/y/b", true},
		{"?.txt", "a.txt", true},
		{"?.txt", "ab.txt", false},
	} {
		if got := Match(c.pattern, c.path); got != c.want {
			t.Errorf("Match(%q, %q) = %v", c.pattern, c.path, got)
		}
	}
}
