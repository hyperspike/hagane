package golang

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	sqlx "github.com/hyperspike/hagane/internal/codeboard/extract/sql"
)

// sqlRefs links n to the tables and views its SQL names: every string
// constant in n (a literal, or a concatenation the type checker folds,
// "SELECT ... " + "FROM t") that reads as a SQL statement
// (docs/decisions/extraction-coverage.md, "SQL in code").
func (e *emitter) sqlRefs(info *types.Info, n ast.Node, src string) {
	ast.Inspect(n, func(x ast.Node) bool {
		expr, ok := x.(ast.Expr)
		if !ok {
			return true
		}
		switch expr.(type) {
		case *ast.BasicLit, *ast.BinaryExpr:
		default:
			return true
		}
		tv, ok := info.Types[expr]
		if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
			return true
		}
		if lit, isLit := expr.(*ast.BasicLit); isLit && lit.Kind != token.STRING {
			return true
		}
		e.sql = append(e.sql, sqlx.TableRefs(src, constant.StringVal(tv.Value), e.line(expr.Pos()))...)
		return false // the whole constant, not its parts again
	})
}
