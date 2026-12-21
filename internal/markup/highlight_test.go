package markup_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/markup"
)

func TestHighlight(t *testing.T) {
	src := "package main\n\n// Say hi.\nfunc main() { fmt.Println(\"hi\", 42) }\n"
	lines, ok := markup.Highlight("cmd/x/main.go", "", src)
	if !ok {
		t.Fatal("no lexer for Go")
	}
	// One line per line of text, and the text survives as it was.
	if want := strings.Count(src, "\n"); len(lines) != want {
		t.Fatalf("%d lines, want %d: %v", len(lines), want, lines)
	}
	var b strings.Builder
	classes := map[string]string{}
	for i, l := range lines {
		if i > 0 {
			b.WriteString("\n")
		}
		for _, run := range l {
			b.WriteString(run[1])
			if strings.TrimSpace(run[1]) != "" {
				classes[strings.TrimSpace(run[1])] = run[0]
			}
		}
	}
	if b.String()+"\n" != src {
		t.Fatalf("text changed: %q", b.String())
	}
	for text, want := range map[string]string{"package": markup.Keyword, "// Say hi.": markup.Comment, `"hi"`: markup.String,
		"42": markup.Number, "func": markup.Keyword, "main": markup.Function} {
		if classes[text] != want {
			t.Errorf("%s: class %q, want %q (all: %v)", text, classes[text], want, classes)
		}
	}
	// By language when the name says nothing; nothing when neither does.
	if _, ok := markup.Highlight("Buildfile", "Python", "x = 1\n"); !ok {
		t.Error("by language")
	}
	if _, ok := markup.Highlight("notes.unknownext", "", "x"); ok {
		t.Error("unknown file highlighted")
	}
	if _, ok := markup.Highlight("big.go", "", strings.Repeat("x", markup.MaxHighlight+1)); ok {
		t.Error("over the limit highlighted")
	}
}

func TestHighlightPatch(t *testing.T) {
	patch := "@@ -1,3 +1,3 @@\n package main\n-// old\n+var x = \"new\"\n \n\\ No newline at end of file\n"
	hl, ok := markup.HighlightPatch("main.go", patch)
	if !ok || len(hl) != 6 {
		t.Fatalf("%v %d", ok, len(hl))
	}
	text := func(l [][2]string) (s string) {
		for _, r := range l {
			s += r[1]
		}
		return
	}
	if len(hl[0]) != 0 || len(hl[5]) != 0 || text(hl[1]) != "package main" || text(hl[2]) != "// old" || text(hl[3]) != `var x = "new"` {
		t.Fatalf("%q", hl)
	}
	if hl[2][0][0] != markup.Comment || hl[1][0][0] != markup.Keyword {
		t.Errorf("classes: %q", hl)
	}
	if _, ok := markup.HighlightPatch("notes.unknownext", patch); ok {
		t.Error("unknown file highlighted")
	}
}
