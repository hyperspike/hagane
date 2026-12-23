package gitlab

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/refs"
)

var at = Place{Web: "https://gitlab.example", Project: "acme/api"}

// here has issue 12 as #31 and merge request 87 as #40, and another
// project's issue 5.
func here(t Target) string {
	switch t {
	case Target{"acme/api", Key{false, 12}}:
		return "#31"
	case Target{"acme/api", Key{true, 87}}:
		return "#40"
	case Target{"acme/tools", Key{false, 5}}:
		return "acme/tools#9"
	}
	return ""
}

func TestRewrite(t *testing.T) {
	up := "/uploads/" + strings.Repeat("a", 32) + "/x.png"
	for in, want := range map[string]string{
		"see #12 and !87":     "see #31 and #40",
		"#12+ and #12+s.":     "#31 and #31.",
		"GL-12":               "#31",
		"[issue:12]":          "#31",
		"[work_item:12]":      "#31",
		"[issue:acme/api/12]": "#31",
		"acme/api#12":         "#31",
		"api!87":              "#40",
		"tools#5":             "acme/tools#9",
		"acme/tools#5":        "acme/tools#9",
		"(#12), \"!87\"":      "(#31), \"#40\"",
		// Not here: a link there, never another's number.
		"#99":             "[#99](https://gitlab.example/acme/api/-/issues/99)",
		"!12":             "[!12](https://gitlab.example/acme/api/-/merge_requests/12)",
		"[issue:99]":      "[issue:99](https://gitlab.example/acme/api/-/issues/99)",
		"else/where#12":   "[else/where#12](https://gitlab.example/else/where/-/issues/12)",
		"a/b/c!3":         "[a/b/c!3](https://gitlab.example/a/b/c/-/merge_requests/3)",
		"C#12 and F#5":    "C#12 and F#5",
		"x#12y a#b &#12;": "x#12y a#b &#12;",
		// Addresses.
		"https://gitlab.example/acme/api/-/issues/12":               "#31",
		"https://gitlab.example/acme/api/-/work_items/12":           "#31",
		"https://gitlab.example/acme/api/merge_requests/87":         "#40",
		"https://gitlab.example/acme/api/-/issues/12#note_4":        "https://gitlab.example/acme/api/-/issues/12#note_4",
		"https://gitlab.example/acme/api/-/merge_requests/87/diffs": "https://gitlab.example/acme/api/-/merge_requests/87/diffs",
		"https://gitlab.example/acme/api/-/issues/99":               "https://gitlab.example/acme/api/-/issues/99",
		// People.
		"@alice, @bob_b": "[@alice](https://gitlab.example/alice), [@bob_b](https://gitlab.example/bob_b)",
		"@all":           `\@all`,
		"@babel/core":    `\@babel/core`,
		"a@example.com":  "a@example.com",
		// Code and links are left alone.
		"`#12` #12":                "`#12` #31",
		"```\n#12\n```\n":          "```\n#12\n```\n",
		"[#12](https://x.example)": "[#12](https://x.example)",
		// Uploads.
		"![x](" + up + ")":       "![x](https://gitlab.example/acme/api" + up + ")",
		"`![x](" + up + ")` #12": "`![x](" + up + ")` #31",
	} {
		if got := Rewrite(in, at, here); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

// TestRewriteLeavesNoStranger: whatever Hagane would read as a reference
// or a mention afterwards is one that here gave.
func TestRewriteLeavesNoStranger(t *testing.T) {
	for _, in := range []string{"#99 !12 a/b#1 a/b!2", "Closes #99, #12", "@bob @a/b @all", "**#99**", "- #99\n- !5", "_!7_ [issue:4]", "GL-3 a#4", "(a/b#3)[#4]", "x #012", "#0"} {
		out := Rewrite(in, at, here)
		f := refs.MarkdownAll(out, "https://hagane.example")
		for _, r := range f.Refs {
			if s := out[r.Start:r.End]; s != "#31" && s != "#40" && s != "acme/tools#9" {
				t.Errorf("%q became %q, which names %q", in, out, s)
			}
		}
		if len(f.Mentions) > 0 {
			t.Errorf("%q became %q, which mentions %+v", in, out, f.Mentions)
		}
	}
}

func TestCloses(t *testing.T) {
	for in, want := range map[string]string{
		"Closes #4, #6, Related to #5":                      "4 6",
		"Fix #20, Fixes #21 and Closes group/other#22":      "20 21 22",
		"fixes #18, #19 and #7":                             "18 19 7",
		"Implements #3":                                     "3",
		"Resolving: #8":                                     "8",
		"Closes GL-9":                                       "9",
		"Closes https://gitlab.example/acme/api/-/issues/2": "2",
		"Closes !5, #6":                                     "",
		"encloses #4 or prefix #5":                          "",
		"See merge request acme/api!87":                     "",
	} {
		var got []string
		for _, n := range MessageNames(in, at) {
			if n.Closes {
				got = append(got, fmt.Sprint(n.IID))
			}
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%q closes %q, want %q", in, s, want)
		}
	}
}

func TestNumber(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 1, d, 0, 0, 0, 0, time.UTC) }
	i, m := func(n int64, d int) Item { return Item{Key{false, n}, day(d)} }, func(n int64, d int) Item { return Item{Key{true, n}, day(d)} }
	first, last := Number(nil, 0, []Item{m(1, 2), i(2, 3), i(1, 1), m(2, 3), i(1, 1)})
	if want := "map[{false 1}:1 {false 2}:3 {true 1}:2 {true 2}:4]"; fmt.Sprint(first) != want || last != 4 {
		t.Fatalf("%v, %d", first, last)
	}
	// A sync: one more, dated before the rest, as an import there can be.
	more, last := Number(first, 4, []Item{i(1, 1), i(3, 1), m(1, 2)})
	if fmt.Sprint(more) != "map[{false 3}:5]" || last != 5 {
		t.Fatalf("%v, %d", more, last)
	}
}

func TestLong(t *testing.T) {
	for _, s := range []string{"a.", "a/", "((a", "@a/", "[issue:", "Closes ", "#1, ", "https://gitlab.example/a/"} {
		start := time.Now()
		Rewrite(strings.Repeat(s, 1<<20/len(s)), at, here)
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("%q took %s", s, d)
		}
	}
}
