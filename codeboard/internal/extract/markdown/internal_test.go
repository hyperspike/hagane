package markdown

import (
	"strings"
	"testing"
)

func TestAnchor(t *testing.T) {
	seen := map[string]int{}
	for _, c := range []struct{ title, want string }{
		{"Decision: client identity — principals, agents and sessions", "decision-client-identity--principals-agents-and-sessions"},
		{"Python, TypeScript and Rust", "python-typescript-and-rust"},
		{"`extract.Extractor` API", "extractextractor-api"},
		{"Usage", "usage"},
		{"Usage", "usage-1"},
		{"usage-2", "usage-2"},
		{"Usage", "usage-3"}, // skips the explicit usage-2
		{"Ünïcode café", "ünïcode-café"},
		{"!!!", ""},
	} {
		if got := anchor(c.title, seen); got != c.want {
			t.Errorf("anchor(%q) = %q, want %q", c.title, got, c.want)
		}
	}
}

func TestBlankFrontMatter(t *testing.T) {
	src := "---\ntitle: x\n---\n# H\n"
	got := string(blankFrontMatter([]byte(src)))
	if len(got) != len(src) || strings.Count(got, "\n") != 4 || !strings.HasSuffix(got, "\n# H\n") || strings.Contains(got, "title") {
		t.Errorf("blankFrontMatter = %q", got)
	}
	for _, s := range []string{"# no front matter\n", "---\nunterminated\n", "text\n---\n"} {
		if got := string(blankFrontMatter([]byte(s))); got != s {
			t.Errorf("blankFrontMatter(%q) changed it to %q", s, got)
		}
	}
}
