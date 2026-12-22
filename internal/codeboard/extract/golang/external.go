package golang

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// External references (docs/decisions/reference-graphs.md): uses of
// symbols in third-party packages outside the corpus, which type checking
// sees only as empty stand-ins. What the syntax names exactly is recorded:
//
//   - a qualified identifier, pkg.Name: a call when it is a call's callee,
//     else a reference;
//   - a keyed field of a composite literal of a qualified type,
//     pkg.T{Field: v}: a reference to T.Field, which is how code hands
//     callbacks to a dependency (cobra.Command{RunE: run});
//   - a callback handed over: a corpus function, method value or closure
//     as such a field's value or as an argument of pkg.F(...) is a
//     "binds" use of T.Field or F#i (the i-th argument, from 0), with
//     the function bound (the enclosing declaration for a closure). The
//     dependency's callback summary says whether it runs it.
//
// Methods called on values of dependency types are not: the stand-in
// types have no methods to select. The linker resolves the package to the
// dependency providing it (extract.Ref.Symbol).

type extID struct{ src, kind, pkg, sym, bound string }

// externalRefs records n's uses, from src, of third-party packages.
func (e *emitter) externalRefs(info *types.Info, n ast.Node, src string, callees map[*ast.Ident]bool) {
	add := func(pkg, sym, kind, bound string, line int) {
		id := extID{src, kind, pkg, sym, bound}
		if e.extSeen == nil {
			e.extSeen = map[extID]int{}
		}
		if j, ok := e.extSeen[id]; ok {
			if line < e.ext[j].Line {
				e.ext[j].Line = line
			}
			return
		}
		e.extSeen[id] = len(e.ext)
		e.ext = append(e.ext, extract.Ref{Src: src, Kind: kind, Line: line, Dependency: extract.EcoGo + ":" + pkg, Symbol: sym, Bound: bound})
	}
	bindable := func(v ast.Expr) string {
		switch x := ast.Unparen(v).(type) {
		case *ast.FuncLit:
			return src
		case *ast.Ident:
			if k, ok := e.keyOf(info.Uses[x]); ok && isFunc(info.Uses[x]) {
				return k
			}
		case *ast.SelectorExpr:
			if k, ok := e.keyOf(info.Uses[x.Sel]); ok && isFunc(info.Uses[x.Sel]) {
				return k
			}
		}
		return ""
	}
	ast.Inspect(n, func(x ast.Node) bool {
		switch t := x.(type) {
		case *ast.SelectorExpr:
			if pkg := e.thirdParty(info, t.X); pkg != "" && ast.IsExported(t.Sel.Name) {
				kind := "references"
				if callees[t.Sel] {
					kind = "calls"
				}
				add(pkg, t.Sel.Name, kind, "", e.line(t.Sel.Pos()))
			}
		case *ast.CallExpr:
			sel, ok := calleeSelector(t.Fun)
			if !ok {
				return true
			}
			pkg := e.thirdParty(info, sel.X)
			if pkg == "" || !ast.IsExported(sel.Sel.Name) {
				return true
			}
			for i, a := range t.Args {
				if b := bindable(a); b != "" {
					add(pkg, sel.Sel.Name+"#"+strconv.Itoa(i), "binds", b, e.line(a.Pos()))
				}
			}
		case *ast.CompositeLit:
			pkg, typ := e.qualifiedType(info, t.Type)
			if pkg == "" {
				return true
			}
			for _, el := range t.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					break // positional: no field names
				}
				if k, ok := kv.Key.(*ast.Ident); ok && ast.IsExported(k.Name) {
					add(pkg, typ+"."+k.Name, "references", "", e.line(k.Pos()))
					if b := bindable(kv.Value); b != "" {
						add(pkg, typ+"."+k.Name, "binds", b, e.line(kv.Value.Pos()))
					}
				}
			}
		}
		return true
	})
}

// thirdParty is the import path x names when it is a package name
// imported from outside the corpus and the standard library, else "".
func (e *emitter) thirdParty(info *types.Info, x ast.Expr) string {
	id, ok := x.(*ast.Ident)
	if !ok {
		return ""
	}
	pn, ok := info.Uses[id].(*types.PkgName)
	if !ok || pn.Imported() == nil {
		return ""
	}
	ip := pn.Imported().Path()
	if _, inCorpus := e.s.pkgs[ip]; inCorpus {
		return ""
	}
	if first, _, _ := strings.Cut(ip, "/"); !strings.Contains(first, ".") {
		return ""
	}
	return ip
}

// qualifiedType is the package and name of a composite literal's type
// when it is a (possibly instantiated) third-party type, pkg.T.
func (e *emitter) qualifiedType(info *types.Info, x ast.Expr) (pkg, name string) {
	switch t := x.(type) {
	case *ast.IndexExpr:
		x = t.X
	case *ast.IndexListExpr:
		x = t.X
	}
	sel, ok := x.(*ast.SelectorExpr)
	if !ok || !ast.IsExported(sel.Sel.Name) {
		return "", ""
	}
	if pkg = e.thirdParty(info, sel.X); pkg == "" {
		return "", ""
	}
	return pkg, sel.Sel.Name
}

// isFuncField reports whether obj is a struct field of function type.
func isFuncField(obj types.Object) bool {
	v, ok := obj.(*types.Var)
	if !ok || !v.IsField() {
		return false
	}
	_, ok = v.Type().Underlying().(*types.Signature)
	return ok
}

// paramInvocations records, as attrs.invokes_params on d's node, the
// indexes of d's parameters its body calls, closures included: Connect's
// NewUnaryHandler calls its unary argument, so whatever a caller passes
// there runs (callback summaries, docs/decisions/reference-graphs.md).
func (e *emitter) paramInvocations(info *types.Info, d *ast.FuncDecl, rel, key string) {
	index := map[types.Object]int{}
	i := 0
	for _, f := range d.Type.Params.List {
		if len(f.Names) == 0 {
			i++
			continue
		}
		for _, n := range f.Names {
			if obj := info.Defs[n]; obj != nil {
				index[obj] = i
			}
			i++
		}
	}
	if len(index) == 0 {
		return
	}
	var called []int
	seen := map[int]bool{}
	ast.Inspect(d.Body, func(x ast.Node) bool {
		c, ok := x.(*ast.CallExpr)
		if !ok {
			return true
		}
		id, ok := ast.Unparen(c.Fun).(*ast.Ident)
		if !ok {
			return true
		}
		if j, ok := index[info.Uses[id]]; ok && !seen[j] {
			seen[j] = true
			called = append(called, j)
		}
		return true
	})
	if len(called) == 0 {
		return
	}
	slices.Sort(called)
	r := e.recs[rel]
	for k := range r.Nodes {
		if n := &r.Nodes[k]; n.Key == key {
			attrs := maps.Clone(n.Attrs) // file-level attrs are shared
			if attrs == nil {
				attrs = map[string]any{}
			}
			attrs["invokes_params"] = called
			n.Attrs = attrs
			return
		}
	}
}

func isFunc(obj types.Object) bool { _, ok := obj.(*types.Func); return ok }

// calleeSelector is a call's pkg.F callee, through parentheses and type
// arguments (connect.NewUnaryHandler[Req, Res]).
func calleeSelector(fun ast.Expr) (*ast.SelectorExpr, bool) {
	for {
		switch x := fun.(type) {
		case *ast.ParenExpr:
			fun = x.X
		case *ast.IndexExpr:
			fun = x.X
		case *ast.IndexListExpr:
			fun = x.X
		case *ast.SelectorExpr:
			return x, true
		default:
			return nil, false
		}
	}
}
