package manifest

import (
	"strings"
	"testing"
)

func TestParseTOML(t *testing.T) {
	src := `# comment
title = "a # not a comment" # comment
[a."b.c"]
list = [
  "x", # one
  'y',
  { n = 1, m = ["z"] },
  [1, 2],
]
inline = { k = "v", deep = { e = 'f' } }
num = 42
desc = """
multi
line"""
after = "z"

[[arr]]
k = "1"
[[arr]]
k = "2"
`
	got := map[string]string{}
	lines := map[string]int{}
	for _, e := range parseTOML([]byte(src)) {
		k := strings.Join(e.path, "|")
		switch {
		case e.isArr:
			got[k] = "[" + strings.Join(e.arr, ",") + "]"
		case e.table:
			got[k] = "{}"
		default:
			got[k] = e.str
		}
		lines[k] = e.line
	}
	want := map[string]string{
		"title":               "a # not a comment",
		"a|b.c":               "{}",
		"a|b.c|list":          "[x,y]",
		"a|b.c|inline|k":      "v",
		"a|b.c|inline|deep|e": "f",
		"a|b.c|num":           "42",
		"a|b.c|desc":          "multi\nline",
		"a|b.c|after":         "z",
		"arr|#0|k":            "1",
		"arr|#1|k":            "2",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(want)+2 { // the two [[arr]] headers
		t.Errorf("entries %v", got)
	}
	if lines["a|b.c|after"] != 15 || lines["a|b.c|inline|k"] != 10 || lines["arr|#1|k"] != 20 {
		t.Errorf("lines %v", lines)
	}
}

func TestParseTOMLMalformed(t *testing.T) {
	for _, src := range []string{"[a", "a = ", "a = \"x", "a = [1, ", "= 1", "a = {b = }", "\x00\x01", `a = """x`} {
		_ = parseTOML([]byte(src)) // must not hang or panic
	}
}
