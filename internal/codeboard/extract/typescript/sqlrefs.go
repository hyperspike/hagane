package typescript

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract/sql"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// sqlRefs links declarations to the tables and views their SQL string
// literals name (docs/decisions/extraction-coverage.md, "SQL in code"):
// quoted strings, and template literals, tagged (sql`...` in postgres.js
// and slonik) or not. Substitutions are left out, so a table chosen at
// run time is not guessed.
func (f *file) sqlRefs(root ts.Node) {
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "string", "template_string":
			var b strings.Builder
			for _, c := range n.NamedChildren() {
				if c.Kind() == "string_fragment" {
					b.WriteString(c.Text())
				} else if c.Kind() == "template_substitution" {
					b.WriteString(" ")
				}
			}
			line := n.StartLine()
			f.refs = append(f.refs, sql.TableRefs(f.innermost(line), b.String(), line)...)
			return false
		}
		return true
	})
}
