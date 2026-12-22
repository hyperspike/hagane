package golang

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// envInferred is the confidence of a variable named by a string constant
// in a function that reads the environment with a computed name.
const envInferred = 60

// envAccess classifies a call to a standard library environment function:
// the edge kind and the argument holding the variable name. Packages
// outside the corpus are empty to the type checker (importPkg), so the
// call is recognised by its package name: os.Getenv resolves os to the
// "os" import even though Getenv itself is unknown. Setenv as a method
// (testing's t.Setenv) is recognised by name and arity.
func envAccess(info *types.Info, c *ast.CallExpr) (kind string, arg int, ok bool) {
	sel, isSel := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !isSel {
		return "", 0, false
	}
	if x, isIdent := sel.X.(*ast.Ident); isIdent {
		if pn, isPkg := info.Uses[x].(*types.PkgName); isPkg {
			if p := pn.Imported().Path(); p != "os" && p != "syscall" {
				return "", 0, false
			}
			switch sel.Sel.Name {
			case "Getenv", "LookupEnv":
				return extract.EnvReads, 0, true
			case "Setenv", "Unsetenv":
				return extract.EnvSets, 0, true
			}
			return "", 0, false
		}
	}
	if sel.Sel.Name == "Setenv" && len(c.Args) == 2 {
		return extract.EnvSets, 0, true
	}
	return "", 0, false
}

// envRefs links n's environment reads and writes to their variables:
//   - os.Getenv, os.LookupEnv, os.Setenv, os.Unsetenv, syscall's and
//     testing's Setenv with a constant name are extracted;
//   - so are calls with a constant name to a corpus function that passes
//     one of its parameters straight to os.Getenv (func env(key, def
//     string) string);
//   - a computed name (a loop over a map of names) links the upper-case
//     string constants in n, inferred.
func (e *emitter) envRefs(info *types.Info, n ast.Node, src string) {
	computed := false
	ast.Inspect(n, func(x ast.Node) bool {
		c, ok := x.(*ast.CallExpr)
		if !ok {
			return true
		}
		kind, arg, direct := envAccess(info, c)
		if !direct {
			id := calleeIdent(c.Fun)
			if id == nil {
				return true
			}
			kind = extract.EnvReads
			if arg, ok = e.envWrapper(info.Uses[id]); !ok {
				return true
			}
		}
		if arg >= len(c.Args) {
			return true
		}
		if name, ok := constString(info, c.Args[arg]); ok {
			if extract.EnvName(name) {
				e.extracted(src, extract.EnvKey(name), kind, e.line(c.Pos()))
			}
		} else if kind == extract.EnvReads && !e.isParam(info, c.Args[arg]) {
			computed = true
		}
		return true
	})
	if !computed {
		return
	}
	ast.Inspect(n, func(x ast.Node) bool {
		if lit, ok := x.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if s, err := strconv.Unquote(lit.Value); err == nil {
				name, ok := extract.EnvMention(s)
				id := edgeID{src, extract.EnvKey(name), extract.EnvReads}
				if _, linked := e.edges[id]; ok && name == s && !linked {
					e.edge(src, id.dst, id.kind, e.line(lit.Pos()), codegraph.ProvenanceInferred, envInferred)
				}
			}
		}
		return true
	})
}

func constString(info *types.Info, x ast.Expr) (string, bool) {
	tv, ok := info.Types[x]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

// isParam reports whether x is a function parameter: the name a wrapper
// passes on, which its callers' constants resolve.
func (e *emitter) isParam(info *types.Info, x ast.Expr) bool {
	id, ok := ast.Unparen(x).(*ast.Ident)
	if !ok {
		return false
	}
	v, ok := info.Uses[id].(*types.Var)
	return ok && !v.IsField() && e.paramObj(v)
}

// paramObj reports whether v is declared in a function's parameter list.
func (e *emitter) paramObj(v *types.Var) bool {
	fd := e.declAt(v.Pos())
	if fd == nil {
		return false
	}
	for _, f := range fd.Type.Params.List {
		for _, n := range f.Names {
			if n.Pos() == v.Pos() {
				return true
			}
		}
	}
	return false
}

// declAt is the corpus function declaration whose extent holds pos.
func (e *emitter) declAt(pos token.Pos) *ast.FuncDecl {
	if !pos.IsValid() {
		return nil
	}
	f := e.fileAt(pos)
	if f == nil {
		return nil
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Pos() <= pos && pos < fd.End() {
			return fd
		}
	}
	return nil
}

func (e *emitter) fileAt(pos token.Pos) *ast.File {
	tf := e.s.fset.File(pos)
	if tf == nil {
		return nil
	}
	if e.byFile == nil {
		e.byFile = map[*token.File]*ast.File{}
		for _, f := range e.s.parsed {
			e.byFile[e.s.fset.File(f.Pos())] = f
		}
	}
	return e.byFile[tf]
}

// envWrapper reports whether obj is a corpus function that passes its
// parameter number arg, unchanged, as the name to os.Getenv or
// os.LookupEnv. The check is syntactic, because the function's package may
// not be type-checked with full information yet.
func (e *emitter) envWrapper(obj types.Object) (arg int, ok bool) {
	f, isFunc := obj.(*types.Func)
	if !isFunc || f.Pkg() == nil {
		return 0, false
	}
	pos := f.Origin().Pos()
	if a, seen := e.wrappers[pos]; seen {
		return a, a >= 0
	}
	e.wrappers[pos] = -1
	fd := e.declAt(pos)
	if fd == nil || fd.Name.Pos() != pos || fd.Body == nil {
		return 0, false
	}
	params := map[string]int{}
	i := 0
	for _, fl := range fd.Type.Params.List {
		if len(fl.Names) == 0 {
			i++
		}
		for _, n := range fl.Names {
			params[n.Name] = i
			i++
		}
	}
	osName := importName(e.fileAt(pos), "os")
	found := -1
	ast.Inspect(fd.Body, func(x ast.Node) bool {
		c, ok := x.(*ast.CallExpr)
		if !ok || found >= 0 || len(c.Args) == 0 {
			return found < 0
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Getenv" && sel.Sel.Name != "LookupEnv") {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != osName {
			return true
		}
		if id, ok := ast.Unparen(c.Args[0]).(*ast.Ident); ok {
			if a, isParam := params[id.Name]; isParam {
				found = a
			}
		}
		return true
	})
	e.wrappers[pos] = found
	return found, found >= 0
}

// importName is the name file f uses for the package at path, or "" when f
// does not import it.
func importName(f *ast.File, path string) string {
	if f == nil {
		return ""
	}
	for _, im := range f.Imports {
		if p, err := strconv.Unquote(im.Path.Value); err == nil && p == path {
			if im.Name != nil {
				return im.Name.Name
			}
			return path
		}
	}
	return ""
}
