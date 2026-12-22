package golang

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// HTTP routes registered in Go. A call with a literal pattern registers a
// route node, keyed by package and pattern (`internal/api::route:GET
// /users/{id}`), whose qualified name is the method and pattern that
// extract.Link matches client requests (fetch, axios) against:
//
//   - net/http's ServeMux: Handle and HandleFunc("[METHOD ]/path", h),
//     with Go 1.22 patterns;
//   - chi, echo, gin, fiber and Gitea-style routers: verb methods
//     (Get("/path", h), GET, Post, ..., Any), Method and MethodFunc("GET",
//     "/path", h), Methods("GET,POST", "/path", h), and Combo("/path")
//     chains (.Get(h).Post(h)).
//
// Prefixes follow groups within a function:
//
//   - lexical groups, whose function literal registers under the prefix:
//     chi's Route("/api", func(r chi.Router) {...}), and Group and
//     PathGroup("/api", func() {...}) in Gitea's router;
//   - router variables: g := r.Group("/api") (gin, echo, fiber), whose
//     registrations, and groups made from it, get its prefix;
//   - local route closures (addRoutes := func() {...}), registered where
//     they are called, with the caller's prefix, as Gitea's are;
//   - local registration helpers (h := func(pattern string, fn
//     http.HandlerFunc) { mux.Handle(pattern, wrap(fn)) }), whose
//     calls register their arguments: h("GET "+base+"/login", login).
//
// A pattern that starts with a computed part (base+"/login",
// options.BaseURL+"/pets") keeps its literal path and is marked
// computed_base, so a request with leading segments the route does not
// name (/portal/login) may still reach it.
//
// A router built by a function and mounted elsewhere,
// r.Mount("/api/v1", apiv1.Routes()) as Gitea does, gives that function's
// registrations the mount prefix (findMounts).
//
// The registering function references each route, and the route references
// its handlers. Other prefixes passed between functions (a router given to
// another function, a mount of a variable, http.StripPrefix) are not
// followed.
//
// Each route also references the middleware it is served through
// (middleware.go): a function given a router that returns what serves
// it, or a router's Use.

var routeVerbs = map[string]string{
	"Get": "GET", "Post": "POST", "Put": "PUT", "Patch": "PATCH", "Delete": "DELETE", "Head": "HEAD", "Options": "OPTIONS",
	"GET": "GET", "POST": "POST", "PUT": "PUT", "PATCH": "PATCH", "DELETE": "DELETE", "HEAD": "HEAD", "OPTIONS": "OPTIONS",
	"Any": "", "Handle": "", "HandleFunc": "",
}

var httpMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true, "OPTIONS": true, "CONNECT": true, "TRACE": true}

// routeWalk is one function body's registrations.
type routeWalk struct {
	e      *emitter
	u      *unit
	rel    string
	owner  string
	attrs  map[string]any
	vars   map[types.Object]string       // router variables and their prefixes
	lits   map[types.Object]*ast.FuncLit // local route closures
	litPfx map[types.Object]string       // the prefix where each closure is defined
	called map[types.Object]bool
	active map[*ast.FuncLit]bool
	done   map[*ast.CallExpr]bool // registrations a chain already handled
	// binds maps a local closure's parameters to the arguments of the call
	// being walked; params are the owner's parameters, by position.
	binds  map[types.Object]ast.Expr
	params map[types.Object]int
}

func (e *emitter) emitRoutes(u *unit, rel string, fn *ast.FuncDecl, owner string, attrs map[string]any) {
	w := &routeWalk{e: e, u: u, rel: rel, owner: owner, attrs: attrs, vars: map[types.Object]string{},
		lits: map[types.Object]*ast.FuncLit{}, litPfx: map[types.Object]string{}, called: map[types.Object]bool{}, active: map[*ast.FuncLit]bool{}, done: map[*ast.CallExpr]bool{},
		params: map[types.Object]int{}}
	i := 0
	for _, f := range fn.Type.Params.List {
		if len(f.Names) == 0 {
			i++
		}
		for _, n := range f.Names {
			if obj := u.info.Defs[n]; obj != nil {
				w.params[obj] = i
			}
			i++
		}
	}
	w.walk(fn.Body, e.mounts[owner])
	// Closures never called here register where they are defined.
	for obj, lit := range w.lits {
		if !w.called[obj] {
			w.walk(lit.Body, w.litPfx[obj])
		}
	}
	w.flows(fn.Body)
}

// bind binds a closure's parameters to a call's arguments, returning the
// bindings to restore after.
func (w *routeWalk) bind(lit *ast.FuncLit, args []ast.Expr) map[types.Object]ast.Expr {
	saved := w.binds
	w.binds = map[types.Object]ast.Expr{}
	for k, v := range saved {
		w.binds[k] = v
	}
	i := 0
	for _, f := range lit.Type.Params.List {
		if _, variadic := f.Type.(*ast.Ellipsis); variadic {
			break
		}
		for _, n := range f.Names {
			if obj := w.u.info.Defs[n]; obj != nil && i < len(args) {
				w.binds[obj] = args[i]
			}
			i++
		}
		if len(f.Names) == 0 {
			i++
		}
	}
	return saved
}

// bound is the argument a closure parameter is bound to, else x.
func (w *routeWalk) bound(x ast.Expr) ast.Expr {
	if id, ok := x.(*ast.Ident); ok {
		if b, ok := w.binds[w.object(id)]; ok {
			return b
		}
	}
	return x
}

// expand adds to handler expressions the arguments their closure
// parameters are bound to.
func (w *routeWalk) expand(hs []ast.Expr) []ast.Expr {
	if len(w.binds) == 0 {
		return hs
	}
	out := slices.Clone(hs)
	for _, h := range hs {
		ast.Inspect(h, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				if b, ok := w.binds[w.object(id)]; ok {
					out = append(out, b)
				}
			}
			return true
		})
	}
	return out
}

func (w *routeWalk) walk(n ast.Node, prefix string) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			return w.assign(x, prefix)
		case *ast.CallExpr:
			return w.call(x, prefix)
		}
		return true
	})
}

// assign records router variables and local closures; a closure's body
// is walked where it is called.
func (w *routeWalk) assign(a *ast.AssignStmt, prefix string) bool {
	if len(a.Lhs) != len(a.Rhs) {
		return true
	}
	skip := true
	for i, rhs := range a.Rhs {
		id, ok := a.Lhs[i].(*ast.Ident)
		obj := w.object(id)
		if !ok || obj == nil {
			skip = false
			continue
		}
		switch r := rhs.(type) {
		case *ast.FuncLit:
			w.lits[obj], w.litPfx[obj] = r, prefix
			continue
		case *ast.CallExpr:
			// g := r.Group("/api"): a router variable.
			if sel, ok := r.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Group" && len(r.Args) > 0 && !hasFuncLit(r.Args) {
				if p, ok := stringLit(r.Args[0]); ok {
					w.vars[obj] = joinPattern(w.prefixOf(sel.X, prefix), p)
				}
			}
		}
		skip = false
	}
	return !skip
}

func (w *routeWalk) object(id *ast.Ident) types.Object {
	if id == nil {
		return nil
	}
	if o := w.u.info.Defs[id]; o != nil {
		return o
	}
	return w.u.info.Uses[id]
}

// prefixOf is the prefix of the router an expression names: a router
// variable's own, else the lexical prefix.
func (w *routeWalk) prefixOf(x ast.Expr, prefix string) string {
	if id, ok := x.(*ast.Ident); ok {
		if p, ok := w.vars[w.object(id)]; ok {
			return p
		}
	}
	return prefix
}

// groupFunc is the function a group argument runs: a function literal, or
// a local route closure (with its variable).
func (w *routeWalk) groupFunc(a ast.Expr) (*ast.FuncLit, types.Object) {
	switch x := a.(type) {
	case *ast.FuncLit:
		return x, nil
	case *ast.Ident:
		if obj := w.object(x); obj != nil && w.lits[obj] != nil {
			return w.lits[obj], obj
		}
	}
	return nil, nil
}

func (w *routeWalk) hasGroupFunc(args []ast.Expr) bool {
	for _, a := range args {
		if lit, _ := w.groupFunc(a); lit != nil {
			return true
		}
	}
	return false
}

func hasFuncLit(args []ast.Expr) bool {
	for _, a := range args {
		if _, ok := a.(*ast.FuncLit); ok {
			return true
		}
	}
	return false
}

func (w *routeWalk) call(c *ast.CallExpr, prefix string) bool {
	if w.done[c] {
		return true
	}
	// A call of a local route closure registers its routes here.
	if id, ok := c.Fun.(*ast.Ident); ok {
		if obj := w.object(id); obj != nil {
			if lit := w.lits[obj]; lit != nil && !w.active[lit] {
				w.called[obj], w.active[lit] = true, true
				saved := w.bind(lit, c.Args)
				w.walk(lit.Body, prefix)
				w.binds = saved
				delete(w.active, lit)
			}
		}
		return true
	}
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return true
	}
	name := sel.Sel.Name
	base := w.prefixOf(sel.X, prefix)
	// A lexical group: its function, a literal or a local route closure
	// (m.Group("/x", addRoutes)), registers under the prefix.
	if (name == "Group" || name == "Route" || name == "PathGroup") && w.hasGroupFunc(c.Args) {
		inner := base
		if len(c.Args) > 0 {
			if p, ok := stringLit(c.Args[0]); ok {
				inner = joinPattern(base, p)
			}
		}
		for _, a := range c.Args {
			if lit, obj := w.groupFunc(a); lit != nil {
				if obj != nil {
					if w.active[lit] {
						continue
					}
					w.called[obj], w.active[lit] = true, true
					w.walk(lit.Body, inner)
					delete(w.active, lit)
				} else {
					w.walk(lit.Body, inner)
				}
			} else {
				w.walk(a, prefix)
			}
		}
		return false
	}
	// gorilla/mux: r.HandleFunc("/x", h).Methods(http.MethodGet, "POST").
	if inner, ok := sel.X.(*ast.CallExpr); ok && name == "Methods" {
		if isel, ok := inner.Fun.(*ast.SelectorExpr); ok && (isel.Sel.Name == "HandleFunc" || isel.Sel.Name == "Handle") && len(inner.Args) >= 2 {
			var methods []string
			for _, a := range c.Args {
				if m := methodLit(a); m != "" {
					methods = append(methods, m)
				}
			}
			if _, p, based, ok := patternLit(w.bound(inner.Args[0])); ok && len(methods) > 0 {
				w.done[inner] = true
				w.register(inner, methods, joinPattern(w.prefixOf(isel.X, prefix), p), based, inner.Args[1:])
			}
			return true
		}
	}
	// A Combo("/x") chain: each verb call registers the pattern.
	if verb, ok := routeVerbs[name]; ok && verb != "" {
		if p, ok := comboPattern(sel.X); ok {
			w.register(c, []string{verb}, joinPattern(w.comboBase(sel.X, prefix), p), false, c.Args)
			return true
		}
	}
	var methods []string
	var pattern string
	var based bool
	var handler []ast.Expr
	switch name {
	case "Method", "MethodFunc", "Methods":
		if len(c.Args) < 3 {
			return true
		}
		m, ok1 := stringLit(w.bound(c.Args[0]))
		_, p, b, ok2 := patternLit(w.bound(c.Args[1]))
		if !ok1 || !ok2 {
			return true
		}
		based = b
		for _, x := range strings.Split(m, ",") {
			methods = append(methods, strings.ToUpper(strings.TrimSpace(x)))
		}
		pattern, handler = p, c.Args[2:]
	default:
		verb, known := routeVerbs[name]
		if !known || len(c.Args) < 2 {
			return true
		}
		m, p, b, ok := patternLit(w.bound(c.Args[0]))
		if !ok {
			return true
		}
		methods, pattern, based, handler = []string{verb}, p, b, c.Args[1:]
		if m != "" && verb == "" {
			methods = []string{m}
		}
		if name == "Handle" || name == "HandleFunc" {
			// A Go 1.22 pattern: "[METHOD ][HOST]/[PATH]".
			if m, rest, ok := strings.Cut(pattern, " "); ok && httpMethods[m] {
				methods, pattern = []string{m}, strings.TrimSpace(rest)
			}
			if i := strings.IndexByte(pattern, '/'); i > 0 {
				pattern = pattern[i:]
			}
		}
	}
	w.register(c, methods, joinPattern(base, pattern), based, handler)
	return true
}

// comboPattern finds the Combo("/x") call at the bottom of a chain of
// verb calls: m.Combo("/x").Get(h).Post(h).
func comboPattern(x ast.Expr) (string, bool) {
	for {
		c, ok := x.(*ast.CallExpr)
		if !ok {
			return "", false
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		if sel.Sel.Name == "Combo" && len(c.Args) > 0 {
			return stringLit(c.Args[0])
		}
		if _, verb := routeVerbs[sel.Sel.Name]; !verb {
			return "", false
		}
		x = sel.X
	}
}

// comboBase is the prefix of the router a Combo chain starts from.
func (w *routeWalk) comboBase(x ast.Expr, prefix string) string {
	for {
		c, ok := x.(*ast.CallExpr)
		if !ok {
			return prefix
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return prefix
		}
		if sel.Sel.Name == "Combo" {
			return w.prefixOf(sel.X, prefix)
		}
		x = sel.X
	}
}

func (w *routeWalk) register(c *ast.CallExpr, methods []string, pattern string, based bool, handler []ast.Expr) {
	if !strings.HasPrefix(pattern, "/") {
		return
	}
	e := w.e
	line := e.line(c.Pos())
	attrs := w.attrs
	if based {
		attrs = maps.Clone(attrs)
		if attrs == nil {
			attrs = map[string]any{}
		}
		attrs["computed_base"] = true
	}
	var mux string
	if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
		mux = w.muxID(sel.X)
	}
	fixed := c.Args[:len(c.Args)-len(handler)] // the arguments before the handlers
	handler = w.expand(handler)
	for _, method := range methods {
		if method != "" && !httpMethods[method] {
			continue
		}
		qual := strings.TrimSpace(method + " " + pattern)
		key := w.u.id + "::route:" + qual
		var args []string
		for _, a := range fixed {
			args = append(args, render(e.s.fset, a))
		}
		sig := render(e.s.fset, c.Fun) + "(" + strings.Join(append(args, "…"), ", ") + ")"
		// A pattern registered again (another mux, a test) is the same
		// route: the first registration declares it.
		if _, seen := e.keyFile[key]; !seen && e.node(w.rel, codegraph.Node{Key: key, Kind: "route", Name: qual, QualifiedName: qual,
			Signature: sig, StartLine: line, EndLine: e.line(c.End()), Attrs: attrs}) {
			e.extracted(w.rel, key, "contains", line)
		}
		e.extracted(w.owner, key, "references", line)
		if mux != "" {
			e.muxes().served(mux, key, line)
		}
		for _, h := range handler {
			e.refs(w.u.info, h, key)
		}
	}
}

// joinPattern appends a group-relative pattern to a prefix: "/user" and
// "" is "/user", "/api" and "/v1" is "/api/v1".
func joinPattern(prefix, p string) string {
	switch {
	case p == "":
		return prefix
	case prefix == "":
		return p
	case strings.HasPrefix(p, "/"):
		return strings.TrimSuffix(prefix, "/") + p
	}
	return strings.TrimSuffix(prefix, "/") + "/" + p
}

// patternLit reads a route pattern: a string literal, or a
// concatenation, as oapi-codegen writes them. options.BaseURL+"/pets"
// is "/pets", and http.MethodGet+" "+options.BaseURL+"/pets" is method
// GET and "/pets". The literal path is the route as the document writes
// it; the base is left to the servers' URL, and based reports that one
// was dropped.
func patternLit(x ast.Expr) (method, pattern string, based, ok bool) {
	parts := flattenAdd(x)
	if len(parts) == 1 {
		p, ok := stringLit(x)
		return "", p, false, ok
	}
	last, ok := stringLit(parts[len(parts)-1])
	if !ok {
		return "", "", false, false
	}
	head := len(parts) - 1 // the parts before the path
	if m := strings.TrimSpace(methodLit(parts[0])); httpMethods[m] {
		method = m
		head--
	}
	if i := strings.IndexByte(last, '/'); i >= 0 {
		based = i > 0 // a literal before the path, "GET "+base+"api/x"
		last = last[i:]
	}
	if !strings.HasPrefix(last, "/") {
		return "", "", false, false
	}
	return method, last, based || head > 0, true
}

// flattenAdd lists the operands of a chain of + in order.
func flattenAdd(x ast.Expr) []ast.Expr {
	if b, ok := x.(*ast.BinaryExpr); ok && b.Op == token.ADD {
		return append(flattenAdd(b.X), flattenAdd(b.Y)...)
	}
	return []ast.Expr{x}
}

// methodLit is an HTTP method written as a literal ("GET", "GET ") or as
// net/http's constant (http.MethodGet), else "".
func methodLit(x ast.Expr) string {
	if s, ok := stringLit(x); ok {
		if m := strings.ToUpper(strings.TrimSpace(s)); httpMethods[m] {
			return m
		}
		return ""
	}
	if sel, ok := x.(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "Method") {
		if m := strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method")); httpMethods[m] {
			return m
		}
	}
	return ""
}

func stringLit(x ast.Expr) (string, bool) {
	lit, ok := x.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// findMounts records r.Mount("/prefix", F()) and r.Mount("/prefix",
// pkg.F()) calls in every parsed file, before any route is emitted: F's
// routes are registered under the prefix. A function mounted at two
// prefixes keeps the first, in path order.
func (e *emitter) findMounts() {
	e.mounts = map[string]string{}
	rels := make([]string, 0, len(e.s.parsed))
	for rel := range e.s.parsed {
		rels = append(rels, rel)
	}
	slices.Sort(rels)
	for _, rel := range rels {
		f := e.s.parsed[rel]
		imports := map[string]string{} // local name -> key prefix
		for _, is := range f.Imports {
			p, err := strconv.Unquote(is.Path.Value)
			if err != nil {
				continue
			}
			id, ok := e.ids[p]
			if !ok {
				continue
			}
			name := path.Base(p)
			if is.Name != nil {
				name = is.Name.Name
			}
			imports[name] = id
		}
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) != 2 {
				return true
			}
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Mount" {
				return true
			}
			prefix, ok := stringLit(c.Args[0])
			inner, ok2 := c.Args[1].(*ast.CallExpr)
			if !ok || !ok2 || prefix == "/" || prefix == "" {
				return true
			}
			var key string
			switch fn := inner.Fun.(type) {
			case *ast.Ident:
				key = dirID(path.Dir(rel)) + "::" + fn.Name
			case *ast.SelectorExpr:
				if pkg, ok := fn.X.(*ast.Ident); ok && imports[pkg.Name] != "" {
					key = imports[pkg.Name] + "::" + fn.Sel.Name
				}
			}
			if _, seen := e.mounts[key]; key != "" && !seen {
				e.mounts[key] = strings.TrimSuffix(prefix, "/")
			}
			return true
		})
	}
}
