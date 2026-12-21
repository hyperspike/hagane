package analyze

import (
	"go/ast"
	"go/token"
	"go/types"
	"sort"

	"golang.org/x/tools/go/ast/astutil"
)

// Types from outside the repository and the standard library are unknown:
// the extractor gives those imports empty packages. go/types records no
// type for an expression it could not check, and analysers that read
// TypesInfo.Types[e].Type then dereference nil; one that does not may
// report a mistake that is only the missing type. So before the vet
// analysers run, fill records every expression with an invalid type where
// go/types recorded none, and unknownSpans marks the expressions whose type
// is or contains an invalid type: a vet diagnostic whose expression
// (widen) covers one of them is dropped (touchesUnknown).

// fill records a type for every expression go/types left unrecorded: a
// variable's, constant's or function's type for an identifier that uses
// one, and the invalid type otherwise. Identifiers that are not
// expressions (declared names, selected names, labels, package names,
// struct literal keys) are left alone.
func fill(p Package) {
	info := p.Info
	notExpr := map[*ast.Ident]bool{}
	for _, f := range p.Files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				notExpr[x.Sel] = true
			case *ast.LabeledStmt:
				notExpr[x.Label] = true
			case *ast.BranchStmt:
				if x.Label != nil {
					notExpr[x.Label] = true
				}
			case *ast.KeyValueExpr:
				if id, ok := x.Key.(*ast.Ident); ok {
					if _, field := info.Uses[id].(*types.Var); field {
						if _, recorded := info.Types[id]; !recorded {
							notExpr[id] = true
						}
					}
				}
			case *ast.ImportSpec:
				if x.Name != nil {
					notExpr[x.Name] = true
				}
			case *ast.File:
				notExpr[x.Name] = true
			}
			return true
		})
	}
	// Type expressions are left alone: analysers read the types of values.
	typeExpr := map[ast.Expr]bool{}
	for _, f := range p.Files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncDecl:
				typeExpr[x.Type] = true
			case *ast.FuncLit:
				typeExpr[x.Type] = true
			case *ast.Field:
				typeExpr[x.Type] = true
			case *ast.TypeSpec:
				typeExpr[x.Type] = true
			case *ast.ValueSpec:
				if x.Type != nil {
					typeExpr[x.Type] = true
				}
			case *ast.CompositeLit:
				if x.Type != nil {
					typeExpr[x.Type] = true
				}
			case *ast.TypeAssertExpr:
				if x.Type != nil {
					typeExpr[x.Type] = true
				}
			}
			return true
		})
	}
	for _, f := range p.Files {
		ast.Inspect(f, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			if typeExpr[e] {
				return false
			}
			switch e.(type) {
			case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.StructType, *ast.InterfaceType, *ast.Ellipsis:
				return false
			}
			if _, ok := info.Types[e]; ok {
				return true
			}
			switch x := e.(type) {
			case *ast.KeyValueExpr, *ast.BadExpr:
				return true
			case *ast.Ident:
				if notExpr[x] || info.Defs[x] != nil || x.Name == "_" {
					return true
				}
				switch obj := info.Uses[x].(type) {
				case *types.PkgName, *types.Label:
					return true
				case *types.Var, *types.Const, *types.Func:
					info.Types[e] = types.TypeAndValue{Type: obj.Type()}
					return true
				}
			}
			info.Types[e] = types.TypeAndValue{Type: types.Typ[types.Invalid]}
			return true
		})
	}
}

// span is a source range.
type span struct{ pos, end token.Pos }

// unknownSpans lists, sorted by start, the expressions whose type is or
// contains an invalid type, and selections of names an import does not
// declare (its package is empty).
func unknownSpans(p Package) []span {
	var out []span
	memo := map[types.Type]bool{}
	for _, f := range p.Files {
		ast.Inspect(f, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			unknown := false
			if tv, ok := p.Info.Types[e]; ok && invalidIn(tv.Type, memo) {
				unknown = true
			}
			if sel, ok := e.(*ast.SelectorExpr); ok && p.Info.Uses[sel.Sel] == nil && p.Info.Selections[sel] == nil {
				unknown = true
			}
			if unknown {
				out = append(out, span{e.Pos(), e.End()})
			}
			return true
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].pos < out[j].pos })
	return out
}

// widen extends a diagnostic's range to the outermost expression around
// it: many analysers report a single position (a call's parenthesis, say)
// for a mistake in the arguments.
func widen(p Package, pos, end token.Pos) (token.Pos, token.Pos) {
	if end < pos {
		end = pos
	}
	for _, f := range p.Files {
		if pos < f.FileStart || pos > f.FileEnd {
			continue
		}
		path, _ := astutil.PathEnclosingInterval(f, pos, end)
		var outer ast.Node
		for _, n := range path {
			if _, ok := n.(ast.Expr); !ok {
				break
			}
			outer = n
		}
		if outer != nil {
			pos, end = min(pos, outer.Pos()), max(end, outer.End())
		}
		break
	}
	return pos, end
}

// touchesUnknown reports whether [pos, end) overlaps an unknown span.
func touchesUnknown(spans []span, pos, end token.Pos) bool {
	if end < pos {
		end = pos
	}
	// Spans starting before end; any of them ending after pos overlaps.
	i := sort.Search(len(spans), func(i int) bool { return spans[i].pos > end })
	for _, s := range spans[:i] {
		if s.end >= pos {
			return true
		}
	}
	return false
}

// invalidIn reports whether t is or contains the invalid type (or is nil).
func invalidIn(t types.Type, memo map[types.Type]bool) bool {
	if t == nil {
		return true
	}
	if v, ok := memo[t]; ok {
		return v
	}
	memo[t] = false // cycles through named types
	var v bool
	switch x := t.(type) {
	case *types.Basic:
		v = x.Kind() == types.Invalid
	case *types.Pointer:
		v = invalidIn(x.Elem(), memo)
	case *types.Slice:
		v = invalidIn(x.Elem(), memo)
	case *types.Array:
		v = invalidIn(x.Elem(), memo)
	case *types.Chan:
		v = invalidIn(x.Elem(), memo)
	case *types.Map:
		v = invalidIn(x.Key(), memo) || invalidIn(x.Elem(), memo)
	case *types.Named:
		// A named struct or interface is known even when a field or method
		// is not: using that field or method is itself unknown. Following
		// them would make every type that holds a third-party value
		// unknown, and with it most of a package.
		switch x.Underlying().(type) {
		case *types.Struct, *types.Interface:
		default:
			v = invalidIn(x.Underlying(), memo)
		}
		for i := 0; !v && i < x.TypeArgs().Len(); i++ {
			v = invalidIn(x.TypeArgs().At(i), memo)
		}
	case *types.Alias:
		v = invalidIn(types.Unalias(x), memo)
	case *types.Struct:
		for i := 0; !v && i < x.NumFields(); i++ {
			v = invalidIn(x.Field(i).Type(), memo)
		}
	case *types.Tuple:
		for i := 0; !v && i < x.Len(); i++ {
			v = invalidIn(x.At(i).Type(), memo)
		}
	case *types.Signature:
		v = invalidIn(x.Params(), memo) || invalidIn(x.Results(), memo)
	case *types.Interface:
		for i := 0; !v && i < x.NumEmbeddeds(); i++ {
			v = invalidIn(x.EmbeddedType(i), memo)
		}
		for i := 0; !v && i < x.NumExplicitMethods(); i++ {
			v = invalidIn(x.ExplicitMethod(i).Type(), memo)
		}
	}
	memo[t] = v
	return v
}

// withoutUnknown returns p with the bodies of functions that touch an
// unknown type removed, and the initialisers of package variables that do:
// go/ssa cannot build either, and fails for the whole package when it
// meets one. The SSA analysers (nilness) then check the other functions,
// and treat those as declared elsewhere.
func withoutUnknown(p Package, spans []span) Package {
	touches := func(n ast.Node) bool { return touchesUnknown(spans, n.Pos(), n.End()) }
	files := make([]*ast.File, len(p.Files))
	for i, f := range p.Files {
		g := *f
		g.Decls = make([]ast.Decl, len(f.Decls))
		for j, d := range f.Decls {
			switch x := d.(type) {
			case *ast.FuncDecl:
				if x.Body != nil && touches(x) {
					fd := *x
					fd.Body = nil
					d = &fd
				}
			case *ast.GenDecl:
				if x.Tok == token.VAR && touches(x) {
					gd := *x
					gd.Specs = make([]ast.Spec, len(x.Specs))
					for k, s := range x.Specs {
						if vs, ok := s.(*ast.ValueSpec); ok && len(vs.Values) > 0 && touches(vs) {
							v := *vs
							v.Values = nil
							s = &v
						}
						gd.Specs[k] = s
					}
					d = &gd
				}
			}
			g.Decls[j] = d
		}
		files[i] = &g
	}
	p.Files = files
	return p
}
