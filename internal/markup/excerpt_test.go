package markup

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestExcerpt(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Plain words.", "Plain words."},
		{"# Title\n\nSome **bold** and _em_ text.", "Title Some bold and em text."},
		{"See [the docs](https://example.com/x) or <https://a.example>.", "See the docs or https://a.example."},
		{"![a cat](cat.png) here", "a cat here"},
		{"Run `make test`:\n\n```sh\ngo test ./...\n```\n\ndone", "Run make test: go test ./... done"},
		{"- [x] one\n- [ ] two", "[x] one [ ] two"},
		{"<div>hidden</div>\n\nshown <b>inline</b> html", "shown inline html"},
		{"| a | b |\n|---|---|\n| 1 | 2 |", "a b 1 2"},
		{"line one\nline two", "line one line two"},
		{"", ""},
	} {
		if got := Excerpt(c.in, 280); got != c.want {
			t.Errorf("Excerpt(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	long := strings.Repeat("ünïcode ", 100)
	got := Excerpt(long, 280)
	if n := utf8.RuneCountInString(got); n > 280 || !strings.HasSuffix(got, "…") {
		t.Errorf("long excerpt: %d runes, %q", n, got[len(got)-10:])
	}
}
