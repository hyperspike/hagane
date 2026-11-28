package golang

import (
	"go/ast"
	"go/types"
	"strings"

	"vouchersecurity.com/codeboard/internal/extract"
)

// External references (docs/decisions/reference-graphs.md): uses of
// symbols in third-party packages outside the corpus, which type checking
// sees only as empty stand-ins. What the syntax names exactly is recorded:
//
//   - a qualified identifier, pkg.Name: a call when it is a call's callee,
//     else a reference;
//   - a keyed field of a composite literal of a qualified type,
//     pkg.T{Field: v}: a reference to T.Field, which is how code hands
//     callbacks to a dependency (cobra.Command{RunE: run}).
//
// Methods called on values of dependency types are not: the stand-in
// types have no methods to select. The linker resolves the package to the
// dependency providing it (extract.Ref.Symbol).

type extID struct{ src, kind, pkg, sym string }

// externalRefs records n's uses, from src, of third-party packages.
func (e *emitter) externalRefs(info *types.Info, n ast.Node, src string, callees map[*ast.Ident]bool) {
	add := func(pkg, sym, kind string, line int) {
		id := extID{src, kind, pkg, sym}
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
		e.ext = append(e.ext, extract.Ref{Src: src, Kind: kind, Line: line, Dependency: extract.EcoGo + ":" + pkg, Symbol: sym})
	}
	ast.Inspect(n, func(x ast.Node) bool {
		switch t := x.(type) {
		case *ast.SelectorExpr:
			if pkg := e.thirdParty(info, t.X); pkg != "" && ast.IsExported(t.Sel.Name) {
				kind := "references"
				if callees[t.Sel] {
					kind = "calls"
				}
				add(pkg, t.Sel.Name, kind, e.line(t.Sel.Pos()))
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
					add(pkg, typ+"."+k.Name, "references", e.line(k.Pos()))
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
