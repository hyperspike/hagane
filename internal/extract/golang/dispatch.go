package golang

import (
	"go/ast"
	"go/types"

	"vouchersecurity.com/codeboard/internal/codegraph"
)

// conversions records where src turns a concrete value into an interface:
// passing it as an argument of interface type, assigning or declaring it
// as one, or returning it as one. From there on, calls through the
// interface can run the value's methods, so src gets an inferred
// indirect_call to each of the concrete type's methods the interface
// declares.
//
// This is the precise half of calls through interfaces. The interface
// method's own indirect_calls (emitDispatch) reach every implementation
// from every caller of the interface; a conversion names the one type a
// function actually hands over. A test that passes yaml.Extractor{} to
// extracttest.Run thereby depends on yaml.Extractor.Extract, and no other
// extractor's test does.
func (e *emitter) conversions(info *types.Info, n ast.Node, src string) {
	// The result types of the function each return belongs to.
	var results []*types.Tuple
	var walk func(x ast.Node) bool
	walk = func(x ast.Node) bool {
		switch v := x.(type) {
		case *ast.FuncDecl:
			if obj, ok := info.Defs[v.Name].(*types.Func); ok {
				results = append(results, obj.Signature().Results())
				if v.Body != nil {
					ast.Inspect(v.Body, walk)
				}
				results = results[:len(results)-1]
			}
			return false
		case *ast.FuncLit:
			if sig, ok := info.TypeOf(v).(*types.Signature); ok {
				results = append(results, sig.Results())
				ast.Inspect(v.Body, walk)
				results = results[:len(results)-1]
			}
			return false
		case *ast.CallExpr:
			e.callConversions(info, v, src)
		case *ast.AssignStmt:
			if len(v.Lhs) == len(v.Rhs) {
				for i, lhs := range v.Lhs {
					e.convert(info, info.TypeOf(lhs), v.Rhs[i], src)
				}
			}
		case *ast.ValueSpec:
			if v.Type != nil && len(v.Values) == len(v.Names) {
				t := info.TypeOf(v.Type)
				for _, val := range v.Values {
					e.convert(info, t, val, src)
				}
			}
		case *ast.ReturnStmt:
			if len(results) > 0 {
				if r := results[len(results)-1]; r != nil && r.Len() == len(v.Results) {
					for i, val := range v.Results {
						e.convert(info, r.At(i).Type(), val, src)
					}
				}
			}
		}
		return true
	}
	ast.Inspect(n, walk)
}

// callConversions handles c's arguments, including variadic ones.
func (e *emitter) callConversions(info *types.Info, c *ast.CallExpr, src string) {
	if tv, ok := info.Types[c.Fun]; !ok || tv.IsType() || tv.IsBuiltin() {
		return // a conversion or a builtin, not a call
	}
	sig, ok := info.TypeOf(c.Fun).Underlying().(*types.Signature)
	if !ok {
		return
	}
	params := sig.Params()
	for i, arg := range c.Args {
		var t types.Type
		switch {
		case i < params.Len()-1 || (i < params.Len() && !sig.Variadic()):
			t = params.At(i).Type()
		case sig.Variadic() && params.Len() > 0 && !c.Ellipsis.IsValid():
			if s, ok := params.At(params.Len() - 1).Type().(*types.Slice); ok {
				t = s.Elem()
			}
		}
		e.convert(info, t, arg, src)
	}
}

// convert records an indirect_call from src to each method of x's
// concrete type that the interface to declares, when x is concrete and to
// is a corpus interface with methods.
func (e *emitter) convert(info *types.Info, to types.Type, x ast.Expr, src string) {
	if to == nil {
		return
	}
	it, ok := to.Underlying().(*types.Interface)
	if !ok || it.NumMethods() == 0 {
		return
	}
	from := info.TypeOf(x)
	if from == nil || types.IsInterface(from) || !validType(from.Underlying()) {
		return
	}
	mset := types.NewMethodSet(from)
	for m := range it.Methods() {
		sel := mset.Lookup(m.Pkg(), m.Name())
		if sel == nil {
			continue
		}
		if dst, ok := e.keyOf(sel.Obj()); ok {
			e.edge(src, dst, "indirect_call", e.line(x.Pos()), codegraph.ProvenanceInferred, implementsOK)
		}
	}
}
