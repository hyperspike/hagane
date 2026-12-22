package analyze

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

// goSink is a security diagnostic's position, the value a flow may reach.
type goSink struct {
	rule string
	line int
	pos  token.Pos
}

// goFlows summarises the functions of one package's files (FileFlow).
// skip leaves out a file (generated, a test); sinks are each file's
// security diagnostics.
func goFlows(p Package, skip func(path string) bool, sinks map[string][]goSink) []FileFlow {
	var out []FileFlow
	for i, f := range p.Files {
		path := p.Paths[i]
		if skip(path) {
			continue
		}
		ff := FileFlow{Path: path}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			if fn, ok := goFunc(p, fd, sinks[path]); ok {
				ff.Funcs = append(ff.Funcs, fn)
			}
		}
		if len(ff.Funcs) > 0 {
			out = append(out, ff)
		}
	}
	return out
}

// goFunc summarises fd; ok is false when it has neither parameters nor
// sinks.
func goFunc(p Package, fd *ast.FuncDecl, sinks []goSink) (FuncFlow, bool) {
	info := p.Info
	fn := FuncFlow{StartLine: p.Fset.Position(fd.Pos()).Line, EndLine: p.Fset.Position(fd.End()).Line}
	derived := map[types.Object]paramSet{}
	for _, field := range fd.Type.Params.List {
		if len(field.Names) == 0 {
			fn.Params = append(fn.Params, "_")
			continue
		}
		for _, id := range field.Names {
			if obj := info.Defs[id]; obj != nil {
				derived[obj] |= param(len(fn.Params))
			}
			fn.Params = append(fn.Params, id.Name)
		}
	}
	fn.Arity = len(fn.Params)
	var mine []goSink
	for _, s := range sinks {
		if fd.Pos() <= s.pos && s.pos < fd.End() {
			mine = append(mine, s)
		}
	}
	if len(fn.Params) == 0 && len(mine) == 0 {
		return fn, false
	}

	// from is what expressions derive from, as far as known.
	from := func(e ast.Expr) paramSet {
		var s paramSet
		ast.Inspect(e, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				s |= derived[info.Uses[id]] | derived[info.Defs[id]]
			}
			return true
		})
		return s
	}
	// root is the variable an assignment's target writes: x in x, x.f,
	// x[i], *x.
	var root func(e ast.Expr) types.Object
	root = func(e ast.Expr) types.Object {
		switch e := ast.Unparen(e).(type) {
		case *ast.Ident:
			if obj := info.Defs[e]; obj != nil {
				return obj
			}
			if v, ok := info.Uses[e].(*types.Var); ok {
				return v
			}
		case *ast.SelectorExpr:
			return root(e.X)
		case *ast.IndexExpr:
			return root(e.X)
		case *ast.StarExpr:
			return root(e.X)
		case *ast.UnaryExpr:
			if e.Op == token.AND {
				return root(e.X)
			}
		}
		return nil
	}
	// assigns are (target, values) pairs, solved together below.
	type assign struct {
		to     types.Object
		values []ast.Expr
	}
	var assigns []assign
	add := func(to ast.Expr, values ...ast.Expr) {
		if obj := root(to); obj != nil {
			assigns = append(assigns, assign{obj, values})
		}
	}
	// fill is add for a variable the call's arguments fill, only when it
	// is declared in the body: a receiver's or parameter's other fields
	// would all seem to derive from them.
	fill := func(to ast.Expr, values ...ast.Expr) {
		if obj := root(to); obj != nil && fd.Body.Pos() <= obj.Pos() && obj.Pos() < fd.Body.End() {
			assigns = append(assigns, assign{obj, values})
		}
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) {
				for i := range n.Lhs {
					add(n.Lhs[i], n.Rhs[i])
				}
			} else {
				for _, l := range n.Lhs {
					add(l, n.Rhs...)
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				if len(n.Values) == len(n.Names) {
					add(id, n.Values[i])
				} else {
					add(id, n.Values...)
				}
			}
		case *ast.RangeStmt:
			if n.Key != nil {
				add(n.Key, n.X)
			}
			if n.Value != nil {
				add(n.Value, n.X)
			}
		case *ast.CallExpr:
			// A method called with such a value (b.WriteString(name)), or a
			// pointer passed with one (fmt.Fprintf(&b, ..., name), json's
			// Decode(&v) on a request's body), fills its object.
			sel, isMethod := n.Fun.(*ast.SelectorExpr)
			isMethod = isMethod && pkgOf2(info, sel.X) == ""
			if isMethod && len(n.Args) > 0 && goFills[sel.Sel.Name] {
				fill(sel.X, n.Args...)
			}
			for i, a := range n.Args {
				if u, ok := ast.Unparen(a).(*ast.UnaryExpr); ok && u.Op == token.AND {
					others := slices.Concat(n.Args[:i], n.Args[i+1:])
					// A decoder's receiver is what it reads (a request's
					// body); a session or a query's rows only hold what the
					// database returns, which no entry's input is.
					if isMethod && goDecodes[sel.Sel.Name] {
						others = append(others, sel.X)
					}
					fill(u, others...)
				}
			}
		}
		return true
	})
	for changed := true; changed; {
		changed = false
		for _, a := range assigns {
			s := derived[a.to]
			for _, v := range a.values {
				s |= from(v)
			}
			if s != derived[a.to] {
				derived[a.to], changed = s, true
			}
		}
	}

	ast.Inspect(fd.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch f := ast.Unparen(call.Fun).(type) {
		case *ast.Ident:
			name = f.Name
		case *ast.SelectorExpr:
			name = f.Sel.Name
		case *ast.IndexExpr: // a generic function's instance
			if id, ok := f.X.(*ast.Ident); ok {
				name = id.Name
			} else if sel, ok := f.X.(*ast.SelectorExpr); ok {
				name = sel.Sel.Name
			}
		}
		if name == "" {
			return true
		}
		c := CallFlow{Callee: name}
		var any paramSet
		for _, a := range call.Args {
			s := from(a)
			c.Args = append(c.Args, s)
			any |= s
		}
		if any != 0 {
			fn.Calls = append(fn.Calls, c)
		}
		return true
	})
	for _, s := range mine {
		// The rules report the argument of the query or command call.
		var at ast.Expr
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && at == nil {
				for _, a := range call.Args {
					if a.Pos() == s.pos {
						at = a
					}
				}
			}
			return at == nil
		})
		if at != nil {
			fn.Sinks = append(fn.Sinks, SinkFlow{Line: s.line, Rule: s.rule, From: from(at)})
		}
	}
	return fn, true
}

// pkgOf2 is pkgOf for code outside an analysis pass: the import path of
// the package e names, or "".
func pkgOf2(info *types.Info, e ast.Expr) string {
	id, ok := e.(*ast.Ident)
	if !ok {
		return ""
	}
	if pn, ok := info.Uses[id].(*types.PkgName); ok {
		return pn.Imported().Path()
	}
	return ""
}

// goFills are the methods whose arguments become part of their object: a
// builder's or buffer's writes.
var goFills = map[string]bool{"Write": true, "WriteString": true, "WriteByte": true, "WriteRune": true}

// goDecodes are the methods that fill a pointer argument from what their
// receiver reads: json's and similar decoders, and web frameworks'
// binders.
var goDecodes = map[string]bool{"Decode": true, "Unmarshal": true, "Bind": true, "BindJSON": true, "BindQuery": true,
	"ShouldBind": true, "ShouldBindJSON": true, "ShouldBindQuery": true, "ShouldBindUri": true, "BodyParser": true,
	"QueryParser": true, "ParamsParser": true, "ReadJSON": true, "ParseForm": true}
