package golang

import (
	"go/ast"
	"go/types"
	"slices"
	"strconv"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Middleware: a middleware edge runs from each route to the functions its
// requests pass through on the way to its handler, so a route reaches what
// the middleware records (request metrics, and through them alerts), and a
// change to a middleware affects every route it serves. It is its own kind,
// not references, so a client's request is not taken for a call of the
// middleware as it is of the route's handler (extract.LinkRemote).
//
// Routers are recognised by use, not type (imports outside the corpus
// are not type-checked): a receiver of a registration (Handle, Get, Use,
// Mount, Group, ...), what a registration is given as its handler (a
// router mounted on another), and a variable assigned from an expression
// holding one of those. A router is identified by the field or package
// variable holding it, by its function's parameter, or by its local
// variable.
//
// Within a function:
//
//   - a router mounted on another (mux.Handle(prefix, pm)), or wrapped
//     and assigned (h := wrap(mux)), serves its routes through it;
//   - a router passed to a function of the corpus (pt.Register(pm))
//     serves the routes that function registers on that parameter;
//   - a function of the corpus given a router and returning one value
//     other than an error (withLogging(mux), m.HTTPMiddleware(base, h))
//     is middleware for the router's routes;
//   - r.Use(mw, ...) makes each function of the corpus named middleware
//     for r's routes.
//
// The links are inferred: whether a wrapper is middleware, and whether
// a router really reaches a route, are read from names and data flow,
// not run.

// middlewareConfidence is the confidence of a route's link to its
// middleware.
const middlewareConfidence = 80

// maxMiddlewareRoutes bounds the routes one middleware is linked to.
const maxMiddlewareRoutes = 2000

// registrationNames are the method names that mark their receiver as a
// router, beyond the route verbs.
var registrationNames = map[string]bool{"Mount": true, "Use": true, "Group": true, "Route": true, "PathGroup": true,
	"Combo": true, "Method": true, "MethodFunc": true, "Methods": true, "Handler": true, "HandlerFunc": true}

type muxRoute struct {
	key  string
	line int
}

type muxWrap struct{ fn, mux string }

// muxState collects routers across the corpus, resolved by
// emitMiddleware once every function is walked.
type muxState struct {
	routes   map[string][]muxRoute // router -> the routes registered on it
	includes map[string][]string   // router -> the routers whose routes it serves
	wraps    []muxWrap
}

func (e *emitter) muxes() *muxState {
	if e.mux == nil {
		e.mux = &muxState{routes: map[string][]muxRoute{}, includes: map[string][]string{}}
	}
	return e.mux
}

func (m *muxState) served(mux, route string, line int) {
	m.routes[mux] = append(m.routes[mux], muxRoute{route, line})
}

func (m *muxState) include(outer, inner string) {
	if outer != "" && inner != "" && outer != inner && !slices.Contains(m.includes[outer], inner) {
		m.includes[outer] = append(m.includes[outer], inner)
	}
}

// muxID identifies the router an expression names, or is "".
func (w *routeWalk) muxID(x ast.Expr) string {
	switch t := ast.Unparen(x).(type) {
	case *ast.StarExpr:
		return w.muxID(t.X)
	case *ast.UnaryExpr:
		return w.muxID(t.X)
	case *ast.Ident:
		v, ok := w.object(t).(*types.Var)
		if !ok {
			return ""
		}
		if b, ok := w.binds[v]; ok && b != x {
			return w.muxID(b)
		}
		if i, ok := w.params[v]; ok {
			return w.owner + "#" + strconv.Itoa(i)
		}
		if k, ok := w.e.keyOf(v); ok {
			return k
		}
		return w.owner + "#" + t.Name + "@" + strconv.Itoa(int(v.Pos()))
	case *ast.SelectorExpr:
		if v, ok := w.u.info.Uses[t.Sel].(*types.Var); ok && v.IsField() {
			k, _ := w.e.keyOf(v)
			return k
		}
	}
	return ""
}

// routersIn lists the routers an expression may hold: the variables and
// fields it names, and the receivers of route groups (r.Group("/x")),
// not looking into called functions, selectors' bases or function
// literals. With known set, only those known.
func (w *routeWalk) routersIn(x ast.Expr, known map[string]bool) []string {
	var out []string
	add := func(id string) {
		if id != "" && (known == nil || known[id]) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	ast.Inspect(x, func(n ast.Node) bool {
		switch t := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.Ident:
			add(w.muxID(t))
		case *ast.SelectorExpr:
			add(w.muxID(t))
			return false
		case *ast.CallExpr:
			if sel, ok := t.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Group" || sel.Sel.Name == "Route") {
				add(w.muxID(sel.X))
			}
			for _, a := range t.Args {
				for _, id := range w.routersIn(a, known) {
					add(id)
				}
			}
			return false
		}
		return true
	})
	return out
}

// registration reports a call that registers on its receiver, with the
// receiver and the arguments that may be handlers.
func registration(c *ast.CallExpr) (recv ast.Expr, handlers []ast.Expr, ok bool) {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, nil, false
	}
	name := sel.Sel.Name
	if _, verb := routeVerbs[name]; !verb && !registrationNames[name] {
		return nil, nil, false
	}
	if len(c.Args) > 1 {
		handlers = c.Args[1:]
	}
	return sel.X, handlers, true
}

// flows records how routers reach each other and their middleware in one
// function body (see the package comment above).
func (w *routeWalk) flows(body *ast.BlockStmt) {
	// The routers this function handles, grown through assignments.
	known := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if recv, hs, ok := registration(c); ok {
				if id := w.muxID(recv); id != "" {
					known[id] = true
				}
				for _, h := range hs {
					for _, id := range w.routersIn(h, nil) {
						known[id] = true
					}
				}
			}
		}
		return true
	})
	if len(known) == 0 {
		return
	}
	for grew := true; grew; {
		grew = false
		ast.Inspect(body, func(n ast.Node) bool {
			a, ok := n.(*ast.AssignStmt)
			if !ok || len(a.Lhs) != len(a.Rhs) {
				return true
			}
			for i, l := range a.Lhs {
				if id := w.muxID(l); id != "" && !known[id] && len(w.routersIn(a.Rhs[i], known)) > 0 {
					known[id], grew = true, true
				}
			}
			return true
		})
	}
	m := w.e.muxes()
	info := w.u.info
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				for i, l := range x.Lhs {
					for _, inner := range w.routersIn(x.Rhs[i], known) {
						m.include(w.muxID(l), inner)
					}
				}
			}
		case *ast.CallExpr:
			if recv, hs, ok := registration(x); ok {
				outer := w.muxID(recv)
				if sel := x.Fun.(*ast.SelectorExpr); sel.Sel.Name == "Use" {
					for _, a := range x.Args {
						if k := w.funcKey(a); k != "" {
							m.wraps = append(m.wraps, muxWrap{k, outer})
						}
					}
					return true
				}
				for _, h := range hs {
					for _, inner := range w.routersIn(h, known) {
						m.include(outer, inner)
					}
					// A lexical group's function registers on its parameter.
					if lit, ok := h.(*ast.FuncLit); ok && len(lit.Type.Params.List) > 0 && len(lit.Type.Params.List[0].Names) > 0 {
						m.include(outer, w.muxID(lit.Type.Params.List[0].Names[0]))
					}
				}
				return true
			}
			fn, ok := info.Uses[calleeIdent(x.Fun)].(*types.Func)
			if !ok {
				return true
			}
			k, ok := w.e.keyOf(fn)
			if !ok {
				return true
			}
			res := fn.Signature().Results()
			wraps := res.Len() == 1 && !isError(res.At(0).Type())
			for i, a := range x.Args {
				for _, inner := range w.routersIn(a, known) {
					m.include(inner, k+"#"+strconv.Itoa(i))
					if wraps {
						m.wraps = append(m.wraps, muxWrap{k, inner})
					}
				}
			}
		}
		return true
	})
}

// funcKey is the key of the corpus function an expression names, or that
// a call returns middleware from (r.Use(auth.Middleware(cfg))).
func (w *routeWalk) funcKey(x ast.Expr) string {
	if c, ok := ast.Unparen(x).(*ast.CallExpr); ok {
		x = c.Fun
	}
	fn, ok := w.u.info.Uses[calleeIdent(x)].(*types.Func)
	if !ok {
		return ""
	}
	k, _ := w.e.keyOf(fn)
	return k
}

func isError(t types.Type) bool {
	return types.Identical(t, types.Universe.Lookup("error").Type())
}

// emitMiddleware links each route to the middleware of every router that
// serves it.
func (e *emitter) emitMiddleware() {
	m := e.mux
	if m == nil {
		return
	}
	for _, wr := range m.wraps {
		seen := map[string]bool{wr.mux: true}
		queue := []string{wr.mux}
		n := 0
		for len(queue) > 0 && n < maxMiddlewareRoutes {
			id := queue[0]
			queue = queue[1:]
			for _, r := range m.routes[id] {
				e.edge(r.key, wr.fn, "middleware", r.line, codegraph.ProvenanceInferred, middlewareConfidence)
				n++
			}
			for _, inner := range m.includes[id] {
				if !seen[inner] {
					seen[inner] = true
					queue = append(queue, inner)
				}
			}
		}
	}
}
