package golang

import (
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// fixtureRefs records the testdata fixtures a test function names, so
// graph_affected on a fixture finds the tests that read it
// (extract.Ref.Fixture). go test runs in the package's directory, so the
// paths are relative to dir:
//
//   - a string literal "testdata" or "testdata/...";
//   - filepath.Join or path.Join with literal arguments starting with
//     "testdata" (filepath.Join("testdata", "golden.json")). With a
//     computed argument, the literal prefix is the fixture: the test reads
//     something under it.
func (e *emitter) fixtureRefs(info *types.Info, body *ast.BlockStmt, src, dir string) {
	ref := func(rel string, at token.Pos) {
		p := path.Join(dir, rel)
		if strings.HasPrefix(p, "../") || !strings.HasPrefix(path.Clean(rel), "testdata") {
			return
		}
		e.fixtures = append(e.fixtures, extract.Ref{Src: src, Kind: "references", Line: e.line(at), Fixture: p})
	}
	joined := map[*ast.BasicLit]bool{}
	ast.Inspect(body, func(x ast.Node) bool {
		c, ok := x.(*ast.CallExpr)
		if !ok || !isPathJoin(info, c) || len(c.Args) == 0 {
			return true
		}
		var parts []string
		for _, a := range c.Args {
			s, lit := stringLit(a)
			if !lit {
				break
			}
			joined[a.(*ast.BasicLit)] = true
			parts = append(parts, s)
		}
		if len(parts) > 0 && (parts[0] == "testdata" || strings.HasPrefix(parts[0], "testdata/")) {
			ref(path.Join(parts...), c.Pos())
		}
		return true
	})
	ast.Inspect(body, func(x ast.Node) bool {
		lit, ok := x.(*ast.BasicLit)
		if !ok || joined[lit] {
			return true
		}
		if s, ok := stringLit(lit); ok && (s == "testdata" || strings.HasPrefix(s, "testdata/")) {
			ref(s, lit.Pos())
		}
		return true
	})
}

// isPathJoin reports a call of filepath.Join or path.Join. The standard
// library is outside the corpus, so Join itself has no type information:
// the package is known by its import.
func isPathJoin(info *types.Info, c *ast.CallExpr) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Join" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	pn, ok := info.Uses[id].(*types.PkgName)
	if !ok {
		return false
	}
	p := pn.Imported().Path()
	return p == "path/filepath" || p == "path"
}
