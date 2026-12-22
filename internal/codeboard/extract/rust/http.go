package rust

import (
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// HTTP routes, client requests and OpenAPI links in Rust.
//
// Routes are route nodes keyed `<file>::route:<METHOD> <path>`, which
// extract.Link matches client requests and OpenAPI operations against,
// each referencing its handler:
//
//   - actix-web: #[get("/x")] and the other verb macros, #[route("/x",
//     method = "GET", ...)], mounted by .service(handler) under
//     web::scope("/p"); and web::resource("/x").route(web::get().to(h)) and
//     .route("/x", web::get().to(h)).
//   - Rocket: #[get("/pets/<id>")] and the other verbs; <id> is {id} and
//     <path..> a subtree.
//   - axum: .route("/x", get(h).post(h2)) (also routing::get), with
//     prefixes from .nest("/p", ...) around it: a router expression, a
//     variable holding one, or a function returning one (nest("/api",
//     api_routes()) in any file).
//   - poem-openapi: #[oai(path = "/x", method = "get")].
//
// Requests: reqwest's client.get(url) and the other verbs, reqwest::get,
// and client.request(Method::X, url); test requests built with
// .uri("/x") (http::Request::builder() with .method(...), actix's
// TestRequest::get()). URLs may be literals or format! strings, whose
// leading base URL is dropped.
//
// OpenAPI: utoipa's #[utoipa::path(get, path = "/x", operation_id = "y")]
// implements operation y (its default operation_id is the function's name,
// inferred), and so does poem-openapi's operation_id. Structs deriving
// utoipa's ToSchema or poem-openapi's Object, and those of files progenitor
// or openapi-generator wrote, reference the schema of their name, inferred.

var (
	routeMacros = map[string]string{"get": "GET", "post": "POST", "put": "PUT", "delete": "DELETE", "patch": "PATCH",
		"head": "HEAD", "options": "OPTIONS", "trace": "TRACE"}
	rocketParam = regexp.MustCompile(`<([A-Za-z_]\w*)(\.\.)?>`)
	colonParam  = regexp.MustCompile(`/:([A-Za-z_]\w*)`)
	starParam   = regexp.MustCompile(`/\*([A-Za-z_]\w*)$`)
	genModels   = regexp.MustCompile(`(?i)progenitor|openapi-generator|openapi generator`)
)

// pendingRoute is a route waiting for prefixes that may come from other
// files: an attribute route's handler mounted by .service under a scope,
// or an axum route inside a function another file nests.
type pendingRoute struct {
	file    string
	methods []string
	path    string
	handler []string
	line    int
	fn      string // the function the route is registered in (axum)
	attrFn  string // the handler of an attribute route (actix .service)
	prefix  string // prefixes known locally
}

// mount is a prefix a function's routes get: nest("/p", f()) (key f),
// or .service(h) under web::scope("/p") (key #h), inside function in.
type mount struct{ prefix, in string }

// webInfo is a file's routes and mounts.
type webInfo struct {
	routes []pendingRoute
	nests  map[string][]mount
}

// token is one token of an attribute's arguments.
type token struct{ kind, text string }

func tokens(tt ts.Node) []token {
	var out []token
	for _, c := range tt.Children() {
		switch c.Kind() {
		case "string_literal":
			out = append(out, token{"string", strings.Trim(c.Text(), `"`)})
		case "(", ")":
		default:
			out = append(out, token{c.Kind(), c.Text()})
		}
	}
	return out
}

// attrArgs splits attribute tokens into positional values and key =
// value pairs (keys may repeat: method = "GET", method = "POST").
func attrArgs(ts []token) (pos []token, kv map[string][]string) {
	kv = map[string][]string{}
	for i := 0; i < len(ts); i++ {
		if ts[i].kind == "," {
			continue
		}
		if i+2 < len(ts) && ts[i+1].text == "=" {
			kv[ts[i].text] = append(kv[ts[i].text], ts[i+2].text)
			i += 2
			continue
		}
		pos = append(pos, ts[i])
	}
	return pos, kv
}

// attrRoutes records the routes and operation and schema links an item's
// attributes declare.
func (f *file) attrRoutes(d *resolve.Def, attrs []ts.Node) {
	for _, ai := range attrs {
		a := ai.NamedChildren()
		if len(a) == 0 || a[0].Kind() != "attribute" {
			continue
		}
		at := a[0]
		name := at.NamedChildren()[0].Text()
		args := at.ChildByField("arguments")
		pos, kv := attrArgs(tokens(args))
		short := name[strings.LastIndex(name, ":")+1:]
		line := ai.StartLine()
		switch {
		case d.Kind == "function" && routeMacros[short] != "" && len(pos) > 0 && pos[0].kind == "string":
			// actix-web or Rocket.
			f.web.routes = append(f.web.routes, pendingRoute{file: f.rel, methods: []string{routeMacros[short]},
				path: pos[0].text, handler: []string{d.Name}, line: line, attrFn: d.Name})
		case d.Kind == "function" && short == "route" && len(pos) > 0 && pos[0].kind == "string":
			var methods []string
			for _, m := range kv["method"] {
				methods = append(methods, strings.ToUpper(strings.Trim(m, `"`)))
			}
			if len(methods) == 0 {
				methods = []string{""}
			}
			f.web.routes = append(f.web.routes, pendingRoute{file: f.rel, methods: methods, path: pos[0].text,
				handler: []string{d.Name}, line: line, attrFn: d.Name})
		case name == "utoipa::path":
			op, inferred := strings.Trim(first(kv["operation_id"]), `"`), false
			if op == "" {
				op, inferred = d.Name, true
			}
			f.r.refs = append(f.r.refs, extract.Ref{Src: d.Key, Kind: "implements", Line: line, NodeKind: "operation", Name: op, Inferred: inferred})
		case short == "oai" && d.Kind == "function":
			p, m := strings.Trim(first(kv["path"]), `"`), strings.ToUpper(strings.Trim(first(kv["method"]), `"`))
			if p != "" && m != "" {
				f.web.routes = append(f.web.routes, pendingRoute{file: f.rel, methods: []string{m}, path: p,
					handler: []string{d.Name}, line: line})
			}
			if op := strings.Trim(first(kv["operation_id"]), `"`); op != "" {
				f.r.refs = append(f.r.refs, extract.Ref{Src: d.Key, Kind: "implements", Line: line, NodeKind: "operation", Name: op})
			}
		case short == "derive" && (d.Kind == "struct" || d.Kind == "enum"):
			for _, t := range pos {
				if t.text == "ToSchema" || t.text == "Object" {
					f.r.refs = append(f.r.refs, extract.Ref{Src: d.Key, Kind: "references", Line: line, NodeKind: "schema", Name: d.Name, Inferred: true})
					break
				}
			}
		}
	}
	if (d.Kind == "struct" || d.Kind == "enum") && d.Parent == nil && f.generatedModels {
		f.r.refs = append(f.r.refs, extract.Ref{Src: d.Key, Kind: "references", Line: d.StartLine, NodeKind: "schema", Name: d.Name, Inferred: true})
	}
}

func first(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// calls records axum and actix route builders, mounts and client requests
// in the file's functions.
func (f *file) calls(root ts.Node) {
	f.web.nests = map[string][]mount{}
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "function_item" {
			return true
		}
		fn := n.ChildByField("name").Text()
		vars := map[string]string{} // let x = <router>, nested as nest("/p", x)
		body := n.ChildByField("body")
		// A variable nested later: let api = Router::new()...;
		// ....nest("/api", api).
		body.Walk(func(c ts.Node) bool {
			if c.Kind() == "call_expression" && method(c) == "nest" {
				as := args(c)
				if len(as) == 2 && as[1].Kind() == "identifier" {
					if p, ok := rustString(as[0]); ok {
						vars[as[1].Text()] = p
					}
				}
			}
			return true
		})
		body.Walk(func(c ts.Node) bool {
			if c.Kind() != "call_expression" {
				return true
			}
			switch method(c) {
			case "route":
				f.axumRoute(c, fn, vars)
			case "nest":
				// nest("/p", f()): f's routes are mounted under the prefix.
				as := args(c)
				if len(as) == 2 && as[1].Kind() == "call_expression" {
					if p, ok := rustString(as[0]); ok {
						callee := exprPath(as[1].ChildByField("function"))
						if len(callee) > 0 {
							name := callee[len(callee)-1]
							f.web.nests[name] = append(f.web.nests[name], mount{joinPath(f.enclosingPrefix(c, vars), p), fn})
						}
					}
				}
			case "service":
				// .service(handler) under web::scope("/p").
				as := args(c)
				if len(as) == 1 && (as[0].Kind() == "identifier" || as[0].Kind() == "scoped_identifier") {
					p := exprPath(as[0])
					name := p[len(p)-1]
					if prefix := scopePrefix(c); prefix != "" {
						f.web.nests["#"+name] = append(f.web.nests["#"+name], mount{joinPath(f.enclosingPrefix(c, vars), prefix), fn})
					}
				}
			}
			f.request(c)
			return true
		})
		return false
	})
}

// method is the method name of a call like x.route(...), or "".
func method(c ts.Node) string {
	fn := c.ChildByField("function")
	if fn.Kind() != "field_expression" {
		return ""
	}
	return fn.ChildByField("field").Text()
}

func args(c ts.Node) []ts.Node {
	var out []ts.Node
	for _, a := range c.ChildByField("arguments").NamedChildren() {
		if a.Kind() != "line_comment" && a.Kind() != "block_comment" {
			out = append(out, a)
		}
	}
	return out
}

// rustString is a string literal's value, through & and .to_string().
func rustString(n ts.Node) (string, bool) {
	switch n.Kind() {
	case "string_literal":
		return strings.Trim(n.Text(), `"`), true
	case "raw_string_literal":
		return strings.Trim(strings.TrimLeft(n.Text(), "r#"), `"#`), true
	case "reference_expression":
		return rustString(n.ChildByField("value"))
	}
	return "", false
}

// scopePrefix is the web::scope("/p") prefix a .service call's receiver
// chain starts from.
func scopePrefix(c ts.Node) string {
	for x := c; x.Kind() == "call_expression"; {
		fn := x.ChildByField("function")
		switch fn.Kind() {
		case "field_expression":
			x = fn.ChildByField("value")
		case "scoped_identifier", "identifier":
			p := exprPath(fn)
			if len(p) > 0 && p[len(p)-1] == "scope" {
				if as := args(x); len(as) > 0 {
					s, _ := rustString(as[0])
					return s
				}
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}

// enclosingPrefix is the prefix of the nest(...) and web::scope(...)
// calls whose arguments contain c, and of the variable c's chain is
// bound to, innermost last.
func (f *file) enclosingPrefix(c ts.Node, vars map[string]string) string {
	var parts []string
	for x := c.Parent(); !x.IsNull(); x = x.Parent() {
		switch x.Kind() {
		case "arguments":
			call := x.Parent()
			if call.Kind() != "call_expression" {
				continue
			}
			as := args(call)
			switch {
			case method(call) == "nest" && len(as) == 2 && containsNode(as[1], c):
				if p, ok := rustString(as[0]); ok {
					parts = append(parts, p)
				}
			case method(call) == "service" && len(as) == 1 && containsNode(as[0], c) && !inChain(as[0], c):
				if p := scopePrefix(as[0]); p != "" {
					parts = append(parts, p)
				}
			}
		case "let_declaration":
			if p, ok := vars[x.ChildByField("pattern").Text()]; ok {
				parts = append(parts, p)
			}
		case "function_item":
			x = ts.Node{}
		}
		if x.IsNull() {
			break
		}
	}
	slices.Reverse(parts)
	out := ""
	for _, p := range parts {
		out = joinPath(out, p)
	}
	return out
}

// inChain reports whether c is a call of x's method chain
// (scope.service(a).service(b) holds scope.service(a)): its scope is c's
// own, not an enclosing one.
func inChain(x, c ts.Node) bool {
	for x.Kind() == "call_expression" {
		if x.StartByte() == c.StartByte() && x.EndByte() == c.EndByte() {
			return true
		}
		fn := x.ChildByField("function")
		if fn.Kind() != "field_expression" {
			return false
		}
		x = fn.ChildByField("value")
	}
	return false
}

func containsNode(outer, inner ts.Node) bool {
	return inner.StartByte() >= outer.StartByte() && inner.EndByte() <= outer.EndByte()
}

// axumRoute records .route("/x", get(h).post(h2)), and actix's
// .route("/x", web::get().to(h)).
func (f *file) axumRoute(c ts.Node, fn string, vars map[string]string) {
	as := args(c)
	if len(as) != 2 {
		return
	}
	p, ok := rustString(as[0])
	if !ok {
		return
	}
	prefix := f.enclosingPrefix(c, vars)
	// The path's line, not c's: a .route( call in a builder chain starts
	// where the chain does (Router::new()).
	line := as[0].StartLine()
	// get(h).post(h2): each verb in the chain with its handler.
	for x := as[1]; x.Kind() == "call_expression"; {
		fnx := x.ChildByField("function")
		var verb string
		var handler []string
		xa := args(x)
		switch fnx.Kind() {
		case "field_expression":
			verb = fnx.ChildByField("field").Text()
			x = fnx.ChildByField("value")
		default:
			p := exprPath(fnx)
			if len(p) > 0 {
				verb = p[len(p)-1]
			}
			x = ts.Node{}
		}
		if verb == "to" && len(xa) == 1 {
			// actix: web::get().to(h)
			handler = exprPath(xa[0])
			if inner := x; inner.Kind() == "call_expression" {
				ip := exprPath(inner.ChildByField("function"))
				if len(ip) > 0 {
					verb = ip[len(ip)-1]
				}
				x = ts.Node{}
			}
		} else if len(xa) == 1 {
			handler = exprPath(xa[0])
		}
		m, known := routeMacros[verb]
		if verb == "any" {
			m, known = "", true
		}
		if !known {
			continue
		}
		f.web.routes = append(f.web.routes, pendingRoute{file: f.rel, methods: []string{m}, path: p, handler: handler,
			line: line, fn: fn, prefix: prefix})
		if x.IsNull() {
			break
		}
	}
}

// request records reqwest and test client requests.
func (f *file) request(c ts.Node) {
	m := method(c)
	as := args(c)
	var verb string
	var url ts.Node
	switch {
	case routeMacros[m] != "" && len(as) == 1:
		verb, url = routeMacros[m], as[0]
	case m == "request" && len(as) == 2:
		t := as[0].Text()
		verb, url = strings.ToUpper(t[strings.LastIndex(t, ":")+1:]), as[1]
	case m == "uri" && len(as) == 1:
		// Request::builder().method(Method::POST).uri("/x"), or
		// TestRequest::post().uri("/x").
		verb, url = "GET", as[0]
		for x := c.ChildByField("function").ChildByField("value"); x.Kind() == "call_expression"; {
			fnx := x.ChildByField("function")
			name := ""
			if fnx.Kind() == "field_expression" {
				name = fnx.ChildByField("field").Text()
			} else if p := exprPath(fnx); len(p) > 0 {
				name = p[len(p)-1]
			}
			if name == "method" {
				if xa := args(x); len(xa) == 1 {
					t := strings.Trim(xa[0].Text(), `"`)
					verb = strings.ToUpper(t[strings.LastIndex(t, ":")+1:])
				}
			} else if v := routeMacros[name]; v != "" {
				verb = v
			}
			if fnx.Kind() != "field_expression" {
				break
			}
			x = fnx.ChildByField("value")
		}
	default:
		// reqwest::get(url)
		if fn := c.ChildByField("function"); fn.Kind() == "scoped_identifier" && strings.HasSuffix(fn.Text(), "reqwest::get") && len(as) == 1 {
			verb, url = "GET", as[0]
		} else {
			return
		}
	}
	s := urlText(url)
	if s == "" {
		return
	}
	if p := extract.RequestPath(s); p != "" {
		line := url.StartLine() // not c's: a chained call starts with its receiver
		f.r.refs = append(f.r.refs, extract.Ref{Src: f.innermost(line), Kind: "calls", Line: line, Route: verb + " " + p})
	}
}

var formatHole = regexp.MustCompile(`\{([^{}]*)\}`)

// urlText writes a URL expression with * for computed parts: a string or
// a format! (format!("{}/pets/{}", base, id), format!("{base}/pets")),
// whose leading base URL is dropped.
func urlText(n ts.Node) string {
	switch n.Kind() {
	case "string_literal", "raw_string_literal", "reference_expression":
		s, _ := rustString(n)
		return s
	case "macro_invocation":
		if n.ChildByField("macro").Text() != "format" {
			return ""
		}
		tt := n.NamedChildren()
		if len(tt) < 2 {
			return ""
		}
		parts := tt[1].NamedChildren()
		if len(parts) == 0 || parts[0].Kind() != "string_literal" {
			return ""
		}
		tmpl, _ := rustString(parts[0])
		positional := parts[1:]
		i := 0
		return formatHole.ReplaceAllStringFunc(tmpl, func(h string) string {
			name := strings.TrimSpace(strings.Split(strings.Trim(h, "{}"), ":")[0])
			arg := name
			if name == "" {
				if i < len(positional) {
					arg = positional[i].Text()
				}
				i++
			}
			if strings.Index(tmpl, h) == 0 && extract.IsBaseURL(arg) {
				return ""
			}
			return "*"
		})
	case "call_expression":
		// "x".to_string(), url.as_str()
		if fn := n.ChildByField("function"); fn.Kind() == "field_expression" {
			return urlText(fn.ChildByField("value"))
		}
	}
	return ""
}

// innermost is the key of the narrowest declaration spanning line, or the
// file's.
func (f *file) innermost(line int) string {
	key, span := f.rel, -1
	for _, d := range f.r.mod.Defs {
		if d.Kind != "route" && d.Kind != "rpc" && d.StartLine <= line && line <= d.EndLine && (span < 0 || d.EndLine-d.StartLine < span) {
			key, span = d.Key, d.EndLine-d.StartLine
		}
	}
	return key
}

// routePath writes {name} parameters (Rocket's <id> and <p..>, axum 0.7's
// :id and *rest), a leading slash and no trailing one.
func routePath(p string) string {
	p = rocketParam.ReplaceAllStringFunc(p, func(m string) string {
		s := rocketParam.FindStringSubmatch(m)
		if s[2] != "" {
			return "{" + s[1] + "...}"
		}
		return "{" + s[1] + "}"
	})
	p = colonParam.ReplaceAllString(p, "/{$1}")
	p = starParam.ReplaceAllString(p, "/{$1...}")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

func joinPath(prefix, p string) string {
	switch {
	case p == "" || p == "/":
		if prefix == "" {
			return p
		}
		return prefix
	case prefix == "":
		return p
	}
	return strings.TrimSuffix(prefix, "/") + "/" + strings.TrimPrefix(p, "/")
}

// maxPrefixes bounds the prefixes one function is mounted at.
const maxPrefixes = 4

// resolveRoutes adds every file's routes to its module once all files are
// parsed: axum routes get the prefixes their function is nested at, and
// attribute routes those their handler is mounted at by .service, through
// any depth of mounts (functions are matched by name).
func resolveRoutes(files []*raw) {
	nests := map[string][]mount{}
	for _, r := range files {
		for k, ms := range r.web.nests {
			for _, m := range ms {
				if !slices.Contains(nests[k], m) {
					nests[k] = append(nests[k], m)
				}
			}
		}
	}
	var prefixesOf func(key string, depth int) []string
	prefixesOf = func(key string, depth int) []string {
		ms := nests[key]
		if len(ms) == 0 || depth > 6 {
			return []string{""}
		}
		var out []string
		for _, m := range ms {
			for _, outer := range prefixesOf(m.in, depth+1) {
				if q := joinPath(outer, m.prefix); !slices.Contains(out, q) && len(out) < maxPrefixes {
					out = append(out, q)
				}
			}
		}
		return out
	}
	for _, r := range files {
		for _, rt := range r.web.routes {
			prefixes := []string{""}
			switch {
			case rt.attrFn != "":
				prefixes = prefixesOf("#"+rt.attrFn, 0)
			case rt.fn != "":
				prefixes = prefixesOf(rt.fn, 0)
			}
			for _, pre := range prefixes {
				full := routePath(joinPath(joinPath(pre, rt.prefix), rt.path))
				for _, m := range rt.methods {
					qual := strings.TrimSpace(m + " " + full)
					key := rt.file + "::route:" + qual
					if slices.ContainsFunc(r.mod.Defs, func(d *resolve.Def) bool { return d.Key == key }) {
						continue
					}
					d := &resolve.Def{Key: key, Kind: "route", Name: qual, Qualified: qual, Signature: qual,
						StartLine: rt.line, EndLine: rt.line}
					if rt.handler != nil {
						d.AddUse(resolve.Use{Path: rt.handler, Line: rt.line})
					}
					r.mod.Defs = append(r.mod.Defs, d)
				}
			}
		}
	}
}
