package lookup

import (
	"slices"
	"strings"
	"testing"
)

func TestRankTiers(t *testing.T) {
	for _, c := range []struct {
		q, name, qual, key string
		want               int
	}{
		{"new", "new", "cart.new", "cart::New", RankExact},
		{"new", "newserver", "api.newserver", "api::NewServer", RankPrefix},
		{"cart", "add", "cart.cart.add", "cart::Cart.Add", RankSubstring},
		{"cart", "add", "", "x/cart.go::add", RankSubstring},
		{"crat", "cart", "cart", "cart", NoMatch},
	} {
		if got := Rank(c.q, c.name, c.qual, c.key); got != c.want {
			t.Errorf("Rank(%q, %q, %q, %q) = %d, want %d", c.q, c.name, c.qual, c.key, got, c.want)
		}
		if got := RankBytes([]byte(c.q), []byte(c.name), []byte(c.qual), []byte(c.key)); got != c.want {
			t.Errorf("RankBytes(%q, ...) = %d, want %d", c.q, got, c.want)
		}
	}
}

// TestCompareOrder: rank, then degree descending, then key in byte order
// (upper case before lower, as COLLATE "C" sorts).
func TestCompareOrder(t *testing.T) {
	type m struct {
		rank, degree int
		key          string
	}
	got := []m{{2, 9, "z"}, {0, 1, "b"}, {0, 5, "x"}, {0, 1, "B"}, {1, 0, "a"}}
	slices.SortFunc(got, func(a, b m) int { return Compare(a.rank, a.degree, a.key, b.rank, b.degree, b.key) })
	want := []m{{0, 5, "x"}, {0, 1, "B"}, {0, 1, "b"}, {1, 0, "a"}, {2, 9, "z"}}
	if !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}

func TestCleanPathPrefix(t *testing.T) {
	for in, want := range map[string]string{"": "", ".": "", " ./internal/ ": "internal/", "/api": "api", "a/b": "a/b"} {
		if got := CleanPathPrefix(in); got != want {
			t.Errorf("CleanPathPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCut(t *testing.T) {
	content := "a\nb\nc\n\n\nd\n"
	if got := Cut(content, Lines{Start: 2, End: 5}, false, 0, 100); got.Start != 2 || got.End != 3 || got.Text != "b\nc\n" {
		t.Errorf("declaration with trailing blank lines: %+v", got)
	}
	// Context lines are trimmed of trailing blanks too.
	if got := Cut(content, Lines{Start: 3}, false, 1, 100); got.Start != 2 || got.End != 3 || got.Text != "b\nc\n" {
		t.Errorf("one line with context: %+v", got)
	}
	if got := Cut(content, Lines{Start: 6}, false, 1, 100); got.Start != 5 || got.End != 6 || got.Text != "\nd\n" {
		t.Errorf("leading context: %+v", got)
	}
	if got := Cut(content, Lines{File: true, Start: 2, End: 2}, false, 0, 100); got.Start != 1 || got.End != 6 {
		t.Errorf("a file is cut whole: %+v", got)
	}
	if got := Cut(content, Lines{File: true}, false, 0, 4); !got.Truncated || got.Text != "a\nb\n" ||
		!strings.Contains(got.Note, "lines 3-6 remain") {
		t.Errorf("truncated: %+v", got)
	}
	if got := Cut("---\ntitle: x\n---\n# Doc\n", Lines{File: true}, true, 0, 100); got.Start != 4 || got.Text != "# Doc\n" {
		t.Errorf("front matter skipped: %+v", got)
	}
}
