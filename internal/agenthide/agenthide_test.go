package agenthide

import (
	"strings"
	"testing"
)

func TestHidden(t *testing.T) {
	t.Parallel()
	m := New([]string{"secrets/", "*.pem", "# a comment", "", "!keep.pem"}, []string{"deploy/prod/**", "!secrets/ok.txt", "config/db.yaml"})
	for path, want := range map[string]bool{
		"":                     false,
		"README.md":            false,
		"secrets":              false, // a file named so; "secrets/" matches directories
		"secrets/a.txt":        true,
		"secrets/ok.txt":       true, // the repo's "!" can't bring back the org's
		"x/secrets/b":          true,
		"key.pem":              true,
		"keep.pem":             false,
		"deep/dir/key.pem":     true,
		"deploy/prod/app.yaml": true,
		"deploy/dev/app.yaml":  false,
		"config/db.yaml":       true,
		"config/db.yaml.bak":   false,
		"other/config/db.yaml": false, // a pattern with a slash is anchored
	} {
		if got := m.Hidden(path); got != want {
			t.Errorf("Hidden(%q) = %v, want %v", path, got, want)
		}
	}
	if !m.HiddenDir("secrets") || m.HiddenDir("deploy") {
		t.Error("HiddenDir")
	}
	if !m.Any("a", "secrets/x") || m.Any("a", "b") {
		t.Error("Any")
	}
}

func TestNil(t *testing.T) {
	t.Parallel()
	if New(nil, []string{"", "# only a comment"}) != nil {
		t.Error("New of no patterns isn't nil")
	}
	var m *Matcher
	if m.Hidden("x") || m.Key() != "" {
		t.Error("a nil Matcher hides")
	}
}

func TestKey(t *testing.T) {
	t.Parallel()
	a, b := New([]string{"a"}, nil), New(nil, []string{"a"})
	if a.Key() == b.Key() || a.Key() != New([]string{"a"}, nil).Key() {
		t.Errorf("keys %q %q", a.Key(), b.Key())
	}
}

func TestClean(t *testing.T) {
	t.Parallel()
	got, err := Clean([]string{"a\n", "", "  ", "# note", "b"})
	if err != nil || strings.Join(got, ",") != "a,b" {
		t.Errorf("Clean = %v, %v", got, err)
	}
	if _, err := Clean([]string{strings.Repeat("x", MaxPatternLn+1)}); err == nil {
		t.Error("a long pattern")
	}
	if _, err := Clean([]string{"a\x00b"}); err == nil {
		t.Error("a NUL")
	}
	if _, err := Clean(make([]string, MaxPatterns+1)); err == nil {
		t.Error("too many")
	}
}
