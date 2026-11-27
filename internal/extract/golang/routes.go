package golang

import (
	"go/ast"
	"go/token"
	"strconv"
	"strings"

	"vouchersecurity.com/codeboard/internal/codegraph"
)

// HTTP routes registered in Go. A call with a literal pattern registers a
// route node, keyed by package and pattern (`internal/api::route:GET
// /users/{id}`), whose qualified name is the method and pattern that
// extract.Link matches client requests (fetch, axios) against:
//
//   - net/http's ServeMux: Handle and HandleFunc("[METHOD ]/path", h),
//     with Go 1.22 patterns;
//   - chi, echo, gin and fiber verb methods: Get("/path", h), GET(...),
//     Post, Put, Patch, Delete, Head, Options, and Any;
//   - chi's Method and MethodFunc("GET", "/path", h).
//
// The registering function references the route, and the route
// references its handler expression. Prefixes from groups and mounts
// (r.Group("/api"), r.Route, r.Mount, http.StripPrefix) are not followed.

var routeVerbs = map[string]string{
	"Get": "GET", "Post": "POST", "Put": "PUT", "Patch": "PATCH", "Delete": "DELETE", "Head": "HEAD", "Options": "OPTIONS",
	"GET": "GET", "POST": "POST", "PUT": "PUT", "PATCH": "PATCH", "DELETE": "DELETE", "HEAD": "HEAD", "OPTIONS": "OPTIONS",
	"Any": "", "Handle": "", "HandleFunc": "",
}

var httpMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true, "OPTIONS": true, "CONNECT": true, "TRACE": true}

func (e *emitter) emitRoutes(u *unit, rel string, body *ast.BlockStmt, owner string, attrs map[string]any) {
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		name := sel.Sel.Name
		var method, pattern string
		var handler []ast.Expr
		switch name {
		case "Method", "MethodFunc":
			m, ok1 := stringLit(call.Args[0])
			p, ok2 := stringLit(call.Args[1])
			if !ok1 || !ok2 || len(call.Args) < 3 {
				return true
			}
			method, pattern, handler = strings.ToUpper(m), p, call.Args[2:]
		default:
			verb, known := routeVerbs[name]
			p, ok := stringLit(call.Args[0])
			if !known || !ok {
				return true
			}
			method, pattern, handler = verb, p, call.Args[1:]
			if name == "Handle" || name == "HandleFunc" {
				// A Go 1.22 pattern: "[METHOD ][HOST]/[PATH]".
				if m, rest, ok := strings.Cut(pattern, " "); ok && httpMethods[m] {
					method, pattern = m, strings.TrimSpace(rest)
				}
				if i := strings.IndexByte(pattern, '/'); i > 0 {
					pattern = pattern[i:]
				}
			}
		}
		if !strings.HasPrefix(pattern, "/") || (method != "" && !httpMethods[method]) {
			return true
		}
		qual := strings.TrimSpace(method + " " + pattern)
		key := u.id + "::route:" + qual
		line := e.line(call.Pos())
		var args []string
		for _, a := range call.Args[:len(call.Args)-len(handler)] {
			args = append(args, render(e.s.fset, a))
		}
		sig := render(e.s.fset, call.Fun) + "(" + strings.Join(args, ", ") + ", …)"
		// A pattern registered again (another mux, a test) is the same
		// route: the first registration declares it.
		if _, seen := e.keyFile[key]; !seen && e.node(rel, codegraph.Node{Key: key, Kind: "route", Name: qual, QualifiedName: qual, Signature: sig,
			StartLine: line, EndLine: e.line(call.End()), Attrs: attrs}) {
			e.extracted(rel, key, "contains", line)
		}
		e.extracted(owner, key, "references", line)
		for _, h := range handler {
			e.refs(u.info, h, key)
		}
		return true
	})
}

func stringLit(x ast.Expr) (string, bool) {
	lit, ok := x.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}
