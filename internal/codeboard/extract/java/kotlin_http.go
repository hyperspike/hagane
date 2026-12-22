package java

// HTTP routes and client requests in Kotlin.
//
//   - Annotations are Java's (http.go): Spring, JAX-RS and Micronaut
//     routes, Feign, Spring HTTP interface, Micronaut and Retrofit
//     clients, and OpenAPI operation and schema links.
//   - Ktor's routing DSL: get, post, put, patch, delete, head and options
//     with a path (or none, for the enclosing route's) and a trailing
//     lambda, under the route("/p") { } blocks around them, are routes.
//     A route belongs to the function that declares it, and the calls in
//     its lambda are its own.
//   - Ktor's client: client.get("url"), post, put, patch, delete, head and
//     options with a URL first are requests, as is
//     client.request("url") { method = HttpMethod.Post }. A string
//     template's computed parts are *, and a leading base URL is dropped.

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// ktVerbs are Ktor's route and request builders.
var ktVerbs = map[string]string{"get": "GET", "post": "POST", "put": "PUT", "patch": "PATCH", "delete": "DELETE",
	"head": "HEAD", "options": "OPTIONS"}

// ktAnnotationsOf parses n's annotations.
func ktAnnotationsOf(n ts.Node) []annotation {
	var out []annotation
	for _, a := range n.ChildOfKind("modifiers").NamedChildren() {
		if a.Kind() != "annotation" {
			continue
		}
		an := annotation{pairs: map[string][]ts.Node{}, line: a.StartLine(), str: ktString}
		var args ts.Node
		for _, c := range a.NamedChildren() {
			switch c.Kind() {
			case "user_type":
				an.qual = strings.Join(ktTypePath(c), ".")
			case "constructor_invocation":
				an.qual = strings.Join(ktTypePath(c.ChildOfKind("user_type")), ".")
				args = c.ChildOfKind("value_arguments")
			}
		}
		an.name = an.qual[strings.LastIndexByte(an.qual, '.')+1:]
		if an.name == "" {
			continue
		}
		for _, arg := range args.NamedChildren() {
			kids := arg.NamedChildren()
			named := false
			for _, c := range arg.Children() {
				if c.Kind() == "=" {
					named = true
				}
			}
			switch {
			case named && len(kids) >= 2:
				an.pairs[ktName(kids[0])] = ktValues(kids[len(kids)-1])
			case len(kids) > 0:
				an.value = append(an.value, ktValues(kids[len(kids)-1])...)
			}
		}
		out = append(out, an)
	}
	return out
}

func lastSeg(p []string) string {
	if len(p) == 0 {
		return ""
	}
	return p[len(p)-1]
}

// ktValues are an annotation argument's values: an array literal's
// elements (["/a", "/b"], arrayOf("/a")) or the value itself.
func ktValues(v ts.Node) []ts.Node {
	switch v.Kind() {
	case "collection_literal":
		return v.NamedChildren()
	case "call_expression":
		if kids := v.NamedChildren(); len(kids) == 2 && kids[0].Kind() == "simple_identifier" && strings.HasSuffix(kids[0].Text(), "rrayOf") {
			var out []ts.Node
			for _, a := range kids[1].ChildOfKind("value_arguments").NamedChildren() {
				if x := a.NamedChildren(); len(x) > 0 {
					out = append(out, x[len(x)-1])
				}
			}
			return out
		}
	}
	return []ts.Node{v}
}

// ktString is a string literal's value when it has no interpolation, or a
// constant concatenation of such literals.
func ktString(n ts.Node) (string, bool) {
	switch n.Kind() {
	case "string_literal":
		var b strings.Builder
		for _, c := range n.NamedChildren() {
			if c.Kind() != "string_content" {
				return "", false
			}
			b.WriteString(c.Text())
		}
		if strings.HasPrefix(n.Text(), `"""`) {
			return "", false
		}
		return b.String(), true
	case "additive_expression":
		kids := n.NamedChildren()
		if len(kids) != 2 {
			return "", false
		}
		l, ok1 := ktString(kids[0])
		r, ok2 := ktString(kids[1])
		return l + r, ok1 && ok2
	}
	return "", false
}

// ktURLText writes a URL expression with * for computed parts: a string
// template ("$base/pets/${id}"), whose leading base URL is dropped, or a
// concatenation.
func ktURLText(n ts.Node) string {
	switch n.Kind() {
	case "string_literal":
		if strings.HasPrefix(n.Text(), `"""`) {
			return ""
		}
		var b strings.Builder
		for i, c := range n.NamedChildren() {
			switch c.Kind() {
			case "string_content":
				b.WriteString(c.Text())
			case "interpolated_identifier", "interpolated_expression":
				if i == 0 && extract.IsBaseURL(c.Text()) {
					continue
				}
				b.WriteString("*")
			}
		}
		return b.String()
	case "additive_expression":
		kids := n.NamedChildren()
		if len(kids) != 2 {
			return ""
		}
		left := ktURLText(kids[0])
		if left == "" && kids[0].Kind() != "string_literal" && kids[0].Kind() != "additive_expression" && !extract.IsBaseURL(kids[0].Text()) {
			left = "*"
		}
		right := ktURLText(kids[1])
		if right == "" && kids[1].Kind() != "string_literal" {
			right = "*"
		}
		return left + right
	}
	return ""
}

// callParts splits a call into its callee, its arguments' expressions
// and its trailing lambda.
func callParts(n ts.Node) (callee ts.Node, args []ts.Node, lambda ts.Node) {
	kids := n.NamedChildren()
	if len(kids) == 0 {
		return
	}
	callee = kids[0]
	for _, s := range kids[1:] {
		if s.Kind() != "call_suffix" {
			continue
		}
		for _, c := range s.NamedChildren() {
			switch c.Kind() {
			case "value_arguments":
				for _, a := range c.NamedChildren() {
					if x := a.NamedChildren(); len(x) > 0 {
						args = append(args, x[len(x)-1])
					}
				}
			case "annotated_lambda":
				lambda = c
			}
		}
	}
	return
}

// ktorRoutes records the routes a function's body declares through Ktor's
// routing DSL.
func (f *kfile) ktorRoutes(body ts.Node, d *resolve.Def) {
	var walk func(n ts.Node, prefix string, inRoute bool)
	walk = func(n ts.Node, prefix string, inRoute bool) {
		if n.Kind() == "call_expression" {
			callee, args, lambda := callParts(n)
			if callee.Kind() == "simple_identifier" && !lambda.IsNull() {
				name := ktName(callee)
				p, hasPath := "", false
				if len(args) > 0 {
					p, hasPath = ktString(args[0])
				}
				switch {
				case name == "routing" || name == "authenticate" || name == "rateLimit":
					walk(lambda, prefix, true)
					return
				case name == "route" && hasPath:
					walk(lambda, joinPath(prefix, p), true)
					return
				case ktVerbs[name] != "" && (hasPath || (len(args) == 0 && inRoute)):
					if !inRoute && !f.routeReceiver(d) {
						break
					}
					f.ktorRoute(d, ktVerbs[name], routePath(joinPath(prefix, p)), n, lambda)
					return
				}
			}
		}
		for _, c := range n.NamedChildren() {
			walk(c, prefix, inRoute)
		}
	}
	walk(body, "", f.routeReceiver(d))
}

// routeReceiver reports whether d is an extension of Ktor's Route,
// Routing or Application, whose bare get("/x") { } calls declare routes.
func (f *kfile) routeReceiver(d *resolve.Def) bool {
	if d == nil || d.ImplOf == nil {
		return false
	}
	switch lastSeg(d.ImplOf.Path) {
	case "Route", "Routing", "Application":
		return true
	}
	return false
}

// ktorRoute declares a route node under d whose uses are its lambda's.
func (f *kfile) ktorRoute(d *resolve.Def, method, p string, n, lambda ts.Node) {
	qual := method + " " + p
	key := f.rel + "::route:" + qual
	for _, x := range f.r.mod.Defs {
		if x.Key == key {
			return
		}
	}
	rd := &resolve.Def{Key: key, Kind: "route", Name: qual, Qualified: qual, Signature: qual,
		StartLine: n.StartLine(), EndLine: n.EndLine(), Parent: d}
	f.r.mod.Defs = append(f.r.mod.Defs, rd)
	f.uses(lambda, rd, f.ktLocals(lambda), nil)
}

// ktRequests records Ktor client calls in a file.
func (f *kfile) ktRequests(root ts.Node) {
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "call_expression" {
			return true
		}
		callee, args, lambda := callParts(n)
		if callee.Kind() != "navigation_expression" || len(args) == 0 {
			return true
		}
		nk := callee.NamedChildren()
		name := suffixName(nk[len(nk)-1])
		method := ktVerbs[name]
		if name == "request" || name == "prepareRequest" {
			method = "GET"
			lambda.Walk(func(x ts.Node) bool {
				if x.Kind() == "assignment" {
					if t := x.Text(); strings.HasPrefix(strings.TrimSpace(t), "method") {
						if i := strings.LastIndexByte(t, '.'); i >= 0 {
							method = strings.ToUpper(strings.TrimSpace(t[i+1:]))
						}
					}
				}
				return true
			})
		}
		if method == "" {
			return true
		}
		s := ktURLText(args[0])
		if s == "" {
			return true
		}
		if p := extract.RequestPath(s); p != "" {
			line := n.StartLine()
			f.r.refs = append(f.r.refs, extract.Ref{Src: f.innermost(line), Kind: "calls", Line: line, Route: method + " " + p})
		}
		return true
	})
}

// innermost is the key of the narrowest declaration spanning line, or the
// file's.
func (f *kfile) innermost(line int) string {
	key, span := f.rel, -1
	for _, d := range f.r.mod.Defs {
		if d.StartLine <= line && line <= d.EndLine && (span < 0 || d.EndLine-d.StartLine < span) {
			key, span = d.Key, d.EndLine-d.StartLine
		}
	}
	return key
}
