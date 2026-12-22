package markup

import (
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// plain parses for Excerpt: GFM, so tables and strikethrough parse as
// they render, with no HTML out.
var plain = goldmark.New(goldmark.WithExtensions(extension.GFM))

// Excerpt is Markdown as plain text, for a feed: its words with the syntax
// gone (no #, *, links' URLs or HTML), blocks joined by a space and runs of
// space collapsed, cut to at most n characters with an ellipsis. Code keeps
// its text; images keep their alt text.
func Excerpt(src string, n int) string {
	source := []byte(src)
	var b strings.Builder
	space := func() {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
	}
	_ = ast.Walk(plain.Parser().Parse(text.NewReader(source)), func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if node.Type() == ast.TypeBlock {
			space()
		}
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := node.(type) {
		case *ast.HTMLBlock, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			b.Write(v.Segment.Value(source))
			if v.SoftLineBreak() || v.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(v.Value)
		case *ast.AutoLink:
			b.Write(v.Label(source))
		case *ast.CodeBlock, *ast.FencedCodeBlock:
			lines := v.Lines()
			for i := 0; i < lines.Len(); i++ {
				seg := lines.At(i)
				b.Write(seg.Value(source))
				b.WriteByte(' ')
			}
			return ast.WalkSkipChildren, nil
		case *east.TaskCheckBox:
			if v.IsChecked {
				b.WriteString("[x] ")
			} else {
				b.WriteString("[ ] ")
			}
		}
		return ast.WalkContinue, nil
	})
	out := strings.Join(strings.Fields(b.String()), " ")
	if utf8.RuneCountInString(out) <= n {
		return out
	}
	r := []rune(out)
	return strings.TrimRight(string(r[:n-1]), " ") + "…"
}
