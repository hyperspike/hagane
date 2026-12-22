package python

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract/sql"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// sqlRefs links declarations to the tables and views their SQL string
// literals name (docs/decisions/extraction-coverage.md, "SQL in code").
// Implicitly concatenated literals ("SELECT ..." "FROM t") count as one;
// an f-string's interpolations are left out, so a table chosen at run
// time is not guessed.
func (f *file) sqlRefs(root ts.Node) {
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "concatenated_string":
			var b strings.Builder
			for _, s := range n.NamedChildren() {
				if s.Kind() == "string" {
					b.WriteString(stringText(s))
				}
			}
			f.addSQL(n, b.String())
			return false
		case "string":
			f.addSQL(n, stringText(n))
			return false
		}
		return true
	})
}

func (f *file) addSQL(n ts.Node, text string) {
	line := n.StartLine()
	f.refs = append(f.refs, sql.TableRefs(f.innermost(line), text, line)...)
}

// stringText is a string literal's content without quotes, prefixes or
// interpolations.
func stringText(s ts.Node) string {
	var b strings.Builder
	for _, c := range s.NamedChildren() {
		if c.Kind() == "string_content" {
			b.WriteString(c.Text())
		}
	}
	return b.String()
}
