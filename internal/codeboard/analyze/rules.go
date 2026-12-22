package analyze

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
)

// Codeboard's own Go rules: security patterns found from the syntax and the
// file's imports, so they hold although the standard library's types are
// unknown here. Each is precise rather than complete. Test files are
// skipped (Analyze), as gosec skips them.

// TLSInsecure reports TLS certificate verification turned off.
var TLSInsecure = &analysis.Analyzer{
	Name:     "tls-insecure-skip-verify",
	Doc:      "reports InsecureSkipVerify set to true, which turns off TLS certificate verification",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		ins := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
		report := func(n ast.Node) {
			pass.Reportf(n.Pos(), "InsecureSkipVerify is true: TLS certificates are not verified, so anyone on the path can impersonate the server")
		}
		ins.Preorder([]ast.Node{(*ast.KeyValueExpr)(nil), (*ast.AssignStmt)(nil)}, func(n ast.Node) {
			switch n := n.(type) {
			case *ast.KeyValueExpr:
				if k, ok := n.Key.(*ast.Ident); ok && k.Name == "InsecureSkipVerify" && isTrue(pass, n.Value) {
					report(n)
				}
			case *ast.AssignStmt:
				for i, lhs := range n.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "InsecureSkipVerify" && i < len(n.Rhs) &&
						isTrue(pass, n.Rhs[i]) {
						report(n)
					}
				}
			}
		})
		return nil, nil
	},
}

// sqlMethods take a query string: database/sql, pgx and sqlx share these.
// The query is the first argument, after the context for *Context.
var sqlMethods = map[string]bool{
	"Query": true, "QueryContext": true, "QueryRow": true, "QueryRowContext": true,
	"Exec": true, "ExecContext": true, "Prepare": true, "PrepareContext": true,
}

// SQLBuilt reports SQL built from non-constant strings and passed to a
// query method: with a parameter instead, the value cannot change the
// statement.
var SQLBuilt = &analysis.Analyzer{
	Name:     "sql-string-built",
	Doc:      "reports SQL statements built with + or fmt.Sprintf from non-constant values and passed to Query, Exec or Prepare",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		ins := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
		ins.Preorder([]ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node) {
			call := n.(*ast.CallExpr)
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !sqlMethods[sel.Sel.Name] || pkgOf(pass, sel.X) != "" {
				return
			}
			i := 0
			if strings.HasSuffix(sel.Sel.Name, "Context") {
				i = 1
			}
			if i >= len(call.Args) {
				return
			}
			if q := call.Args[i]; builtSQL(pass, q) {
				pass.Reportf(q.Pos(), "SQL passed to %s is built from non-constant values: pass them as query parameters instead",
					sel.Sel.Name)
			}
		})
		return nil, nil
	},
}

// builtSQL reports whether e builds SQL text (a literal that reads as SQL)
// from a value that is not constant.
func builtSQL(pass *analysis.Pass, e ast.Expr) bool {
	e = ast.Unparen(e)
	if constant_(pass, e) {
		return false
	}
	switch e := e.(type) {
	case *ast.BinaryExpr:
		return e.Op == token.ADD && readsAsSQL(e)
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok || pkgOf(pass, sel.X) != "fmt" || sel.Sel.Name != "Sprintf" || len(e.Args) < 2 {
			return false
		}
		if !readsAsSQL(e.Args[0]) {
			return false
		}
		for _, a := range e.Args[1:] {
			if !constant_(pass, a) {
				return true
			}
		}
	}
	return false
}

// readsAsSQL reports whether a string literal within e reads as a SQL
// statement.
func readsAsSQL(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return !found
		}
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		s = " " + strings.ToLower(strings.Join(strings.Fields(s), " ")) + " "
		for _, kw := range []string{" select ", " insert into ", " update ", " delete from ", " where ", " from ", " order by ",
			" values "} {
			if strings.Contains(s, kw) {
				found = true
			}
		}
		return !found
	})
	return found
}

// shells run their -c argument as a script.
var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "/bin/sh": true, "/bin/bash": true,
	"/usr/bin/sh": true, "/usr/bin/bash": true, "/bin/zsh": true, "cmd": true, "cmd.exe": true, "powershell": true, "pwsh": true}

// ShellBuilt reports a shell started with a script that is not constant.
var ShellBuilt = &analysis.Analyzer{
	Name:     "shell-command-built",
	Doc:      "reports exec.Command running a shell with -c and a script built from non-constant values",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		ins := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
		ins.Preorder([]ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node) {
			call := n.(*ast.CallExpr)
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || pkgOf(pass, sel.X) != "os/exec" || (sel.Sel.Name != "Command" && sel.Sel.Name != "CommandContext") {
				return
			}
			args := call.Args
			if sel.Sel.Name == "CommandContext" && len(args) > 0 {
				args = args[1:]
			}
			if len(args) < 3 || call.Ellipsis.IsValid() {
				return
			}
			name, ok := constString(pass, args[0])
			if !ok || !shells[strings.ToLower(name)] {
				return
			}
			for i := 1; i+1 < len(args); i++ {
				flag, ok := constString(pass, args[i])
				if ok && (flag == "-c" || strings.EqualFold(flag, "/c") || strings.EqualFold(flag, "-Command")) && !constant_(pass, args[i+1]) {
					pass.Reportf(args[i+1].Pos(), "the script %s runs is built from non-constant values: a value with shell syntax "+
						"in it runs as a command; run the program directly with its arguments", name)
					return
				}
			}
		})
		return nil, nil
	},
}

// pkgOf is the import path of the package e names (fmt in fmt.Sprintf), or
// "".
func pkgOf(pass *analysis.Pass, e ast.Expr) string {
	id, ok := e.(*ast.Ident)
	if !ok {
		return ""
	}
	if pn, ok := pass.TypesInfo.Uses[id].(*types.PkgName); ok {
		return pn.Imported().Path()
	}
	return ""
}

// constant_ reports whether e is a constant expression.
func constant_(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	return ok && tv.Value != nil
}

func constString(pass *analysis.Pass, e ast.Expr) (string, bool) {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

func isTrue(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[ast.Unparen(e)]
	return ok && tv.Value != nil && tv.Value.Kind() == constant.Bool && constant.BoolVal(tv.Value)
}
