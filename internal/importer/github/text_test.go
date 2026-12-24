package github

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/importer"
)

func TestLocalize(t *testing.T) {
	h := Host{web: "https://github.com", api: "https://api.github.com"}
	here := func(n int64) bool { return n == 3 }
	sibling := func(repo string) string {
		if strings.EqualFold(repo, "old/lib") || repo == "acme/library" {
			return "acme/library"
		}
		return ""
	}
	for _, x := range []struct{ in, once, linked string }{
		{"see #3 and #9", "see #3 and #9", "see #3 and [#9](https://github.com/old/kit/issues/9)"},
		{"by @alice, cc @old/core", `by [@alice](https://github.com/alice), cc \@old/core`, ""},
		{"@a.b is no login", `\@a.b is no login`, ""},
		{"other/repo#5", "[other/repo#5](https://github.com/other/repo/issues/5)", ""},
		{"Old/Kit#3", "#3", ""},
		{"https://github.com/old/kit/issues/3", "#3", ""},
		{"https://github.com/old/kit/pull/3", "#3", ""},
		{"https://github.com/old/kit/issues/3#issuecomment-1", "https://github.com/old/kit/issues/3#issuecomment-1", ""},
		{"https://github.com/other/kit/issues/3", "https://github.com/other/kit/issues/3", ""},
		{"old/Lib#5, and old/kit#3", "acme/library#5, and #3", ""},
		{"https://github.com/old/lib/pull/5", "acme/library#5", ""},
		{"https://github.com/old/lib/pull/5/files", "https://github.com/old/lib/pull/5/files", ""},
		{"wow !3", `wow \!3`, ""},
		{"`@alice #9` and [x](#9)", "`@alice #9` and [x](#9)", ""},
		{"```\n@alice\n```\n", "```\n@alice\n```\n", ""},
		{"a@alice.test", "a@alice.test", ""},
		{"nul\x00 @bob", "nul [@bob](https://github.com/bob)", ""},
	} {
		once := Localize(x.in, h, "old/kit", sibling)
		if once != x.once {
			t.Errorf("Localize(%q) = %q, want %q", x.in, once, x.once)
		}
		if again := Localize(once, h, "old/kit", sibling); again != once {
			t.Errorf("twice: %q", again)
		}
		want := x.linked
		if want == "" {
			want = once
		}
		url := func(n int64) string { return fmt.Sprintf("https://github.com/old/kit/issues/%d", n) }
		linked := importer.Link(once, url, here)
		if linked != want || importer.Link(linked, url, here) != linked {
			t.Errorf("Link(%q) = %q, want %q", once, linked, want)
		}
	}
	// Past the limits on what a person writes, everyone is still a stranger.
	if got := Localize(strings.Repeat("@alice #1 ", 500), h, "old/kit", sibling); strings.Count(got, "(https://github.com/alice)") != 500 {
		t.Error("some mentions were left")
	}
	long := importer.Fit(strings.Repeat("é", importer.MaxBody+1), "GitHub", "https://github.com/old/kit/issues/3")
	if utf8.RuneCountInString(long) != importer.MaxBody || !strings.HasSuffix(long, "/issues/3)") {
		t.Errorf("fitted to %d: …%s", utf8.RuneCountInString(long), long[len(long)-60:])
	}
}
