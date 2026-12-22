package golang

import (
	"go/ast"
	"go/types"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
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

// anonCall is a call from src through method name of an interface type
// with no name, as in x.(interface{ flowEntries() int }).flowEntries().
// The method has no node, so the call links straight to each corpus
// type's method that can run: every type whose methods include all of the
// interface's (emitAnonymous).
type anonCall struct {
	src, name string
	line      int
	methods   []methodSig
	targets   []string
}

// methodSig names a method by name, package (for unexported names) and
// signature, so that types from separate type-checking passes compare.
type methodSig struct{ name, pkg, sig string }

func sigOf(f *types.Func) methodSig {
	ms := methodSig{name: f.Name(), sig: typesOf(f.Signature().Params(), f.Signature().Variadic()) + typesOf(f.Signature().Results(), false)}
	if !f.Exported() && f.Pkg() != nil {
		ms.pkg = strings.TrimSuffix(f.Pkg().Path(), "_test")
	}
	return ms
}

// typesOf spells a tuple's types without their names: (n int) and (int)
// are the same signature.
func typesOf(t *types.Tuple, variadic bool) string {
	q := func(p *types.Package) string { return p.Path() }
	var b strings.Builder
	b.WriteByte('(')
	for i := range t.Len() {
		if i > 0 {
			b.WriteByte(',')
		}
		if variadic && i == t.Len()-1 {
			b.WriteString("...")
		}
		b.WriteString(types.TypeString(t.At(i).Type(), q))
	}
	b.WriteByte(')')
	return b.String()
}

// anonymousCall records a call through obj when it is a method of an
// interface with no name.
func (e *emitter) anonymousCall(obj types.Object, src string, line int) {
	f, ok := obj.(*types.Func)
	if !ok {
		return
	}
	recv := f.Signature().Recv()
	if recv == nil {
		return
	}
	if _, named := recv.Type().(*types.Named); named {
		return
	}
	it, ok := recv.Type().Underlying().(*types.Interface)
	if !ok || it.NumMethods() == 0 {
		return
	}
	c := anonCall{src: src, name: f.Name(), line: line}
	for m := range it.Methods() {
		c.methods = append(c.methods, sigOf(m))
	}
	e.anon = append(e.anon, c)
}

// anonFanOut: an interface with no name that more corpus types satisfy
// is a general protocol (interface{ String() string }), and a call
// through it says nothing about which of them runs.
const anonFanOut = 8

// matchAnonymous records, for each anonymous-interface call, the method of
// mset it can run, when mset has every method of that interface.
// emitAnonymousCalls then links the calls with few enough targets.
func (e *emitter) matchAnonymous(mset *types.MethodSet) {
	if len(e.anon) == 0 {
		return
	}
	have := map[methodSig]*types.Func{}
	for sel := range mset.Methods() {
		if f, ok := sel.Obj().(*types.Func); ok {
			have[sigOf(f)] = f
		}
	}
	for i, c := range e.anon {
		var target *types.Func
		for _, m := range c.methods {
			f := have[m]
			if f == nil {
				target = nil
				break
			}
			if m.name == c.name {
				target = f
			}
		}
		if target == nil {
			continue
		}
		if dst, ok := e.keyOf(target); ok {
			e.anon[i].targets = append(e.anon[i].targets, dst)
		}
	}
}

func (e *emitter) emitAnonymousCalls() {
	for _, c := range e.anon {
		if len(c.targets) > anonFanOut {
			continue
		}
		for _, dst := range c.targets {
			e.edge(c.src, dst, "indirect_call", c.line, codegraph.ProvenanceInferred, implementsOK)
		}
	}
}
