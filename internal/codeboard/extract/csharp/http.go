package csharp

import (
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// HTTP routes, client requests and OpenAPI links in C#.
//
// Routes are route nodes keyed `<file>::route:<METHOD> <path>`, which
// extract.Link matches client requests and OpenAPI operations against:
//
//   - ASP.NET Core attribute routing: [HttpGet("{id}")] and the other
//     verbs, [Route] and [AcceptVerbs] on actions, under the controller's
//     [Route("api/[controller]")]. [controller] is the class name without
//     "Controller" and [action] the method name without "Async". A
//     template starting with / or ~/ ignores the controller's. A route is
//     a member of its controller and references its action.
//   - Minimal APIs: MapGet, MapPost, MapPut, MapDelete, MapPatch and
//     MapMethods on the app or on groups (var api = app.MapGroup("/api"),
//     nested). The route references what its handler (a lambda or a
//     method) uses, and .WithName("x") names its operation.
//
// Constraints are dropped ({id:int} and {id?} are {id}) and a catch-all
// ({**slug}, {*slug}) is {slug...}, a subtree.
//
// Requests: Refit interfaces ([Get("/x")] and the other verbs), HttpClient's
// GetAsync, PostAsync, PutAsync, DeleteAsync, PatchAsync, GetStringAsync,
// GetFromJsonAsync, PostAsJsonAsync and the like, and new
// HttpRequestMessage(HttpMethod.X, url), with literal, interpolated or
// concatenated URLs. A relative URI ("api/pets") is relative to the
// client's BaseAddress, so it is taken from the root.
//
// OpenAPI: [SwaggerOperation(OperationId = "x")] and a minimal API's
// .WithName("x") implement that operation, extracted. A class NSwag or
// NJsonSchema generated ([GeneratedCode]) references the schema of its
// name, and [DataContract(Name = "x")] the schema x, inferred.

var (
	httpVerbAttrs = map[string]string{"HttpGet": "GET", "HttpPost": "POST", "HttpPut": "PUT", "HttpDelete": "DELETE",
		"HttpPatch": "PATCH", "HttpHead": "HEAD", "HttpOptions": "OPTIONS"}
	refitVerbs = map[string]string{"Get": "GET", "Post": "POST", "Put": "PUT", "Delete": "DELETE", "Patch": "PATCH",
		"Head": "HEAD", "Options": "OPTIONS"}
	mapVerbs = map[string]string{"MapGet": "GET", "MapPost": "POST", "MapPut": "PUT", "MapDelete": "DELETE", "MapPatch": "PATCH"}
	// clientVerbs are HttpClient's request methods by name.
	clientVerbs = map[string]string{
		"GetAsync": "GET", "GetStringAsync": "GET", "GetStreamAsync": "GET", "GetByteArrayAsync": "GET", "GetFromJsonAsync": "GET",
		"PostAsync": "POST", "PostAsJsonAsync": "POST", "PutAsync": "PUT", "PutAsJsonAsync": "PUT",
		"DeleteAsync": "DELETE", "DeleteFromJsonAsync": "DELETE", "PatchAsync": "PATCH", "PatchAsJsonAsync": "PATCH"}
	constraint   = regexp.MustCompile(`\{\s*(\*{1,2})?([A-Za-z_]\w*)[^}]*\}`)
	generatedDTO = regexp.MustCompile(`NSwag|NJsonSchema|OpenAPI|openapi`)
)

// attr is a parsed attribute: its simple name, positional strings and
// named arguments.
type attr struct {
	name  string
	args  []ts.Node
	named map[string]ts.Node
	line  int
}

func attrsOf(n ts.Node) []attr {
	var out []attr
	for _, al := range n.Children() {
		if al.Kind() != "attribute_list" {
			continue
		}
		for _, a := range al.NamedChildren() {
			if a.Kind() != "attribute" {
				continue
			}
			name := a.ChildByField("name").Text()
			name = name[strings.LastIndexByte(name, '.')+1:]
			name = strings.TrimSuffix(name, "Attribute")
			at := attr{name: name, named: map[string]ts.Node{}, line: a.StartLine()}
			for _, arg := range a.ChildOfKind("attribute_argument_list").NamedChildren() {
				if arg.Kind() != "attribute_argument" {
					continue
				}
				kids := arg.NamedChildren()
				if len(kids) == 0 {
					continue
				}
				if nm := arg.ChildByField("name"); !nm.IsNull() {
					at.named[nm.Text()] = kids[len(kids)-1]
				} else {
					at.args = append(at.args, kids[len(kids)-1])
				}
			}
			out = append(out, at)
		}
	}
	return out
}

// str is an argument's string value.
func (a attr) str(i int) (string, bool) {
	if i >= len(a.args) {
		return "", false
	}
	return csString(a.args[i])
}

func (a attr) namedStr(k string) string {
	s, _ := csString(a.named[k])
	return s
}

// csString is a string literal's value (regular, verbatim or raw).
func csString(n ts.Node) (string, bool) {
	if n.IsNull() {
		return "", false
	}
	switch n.Kind() {
	case "string_literal", "verbatim_string_literal", "raw_string_literal":
		t := n.Text()
		t = strings.TrimPrefix(t, "@")
		t = strings.Trim(t, `"`)
		return t, true
	}
	return "", false
}

// controller is what a class's attributes say about its actions' routes.
type controller struct {
	name     string   // without "Controller"
	prefixes []string // [Route] templates
	refit    bool     // a Refit interface: its attributes are requests
}

func controllerOf(n ts.Node, name string) *controller {
	c := &controller{name: strings.TrimSuffix(name, "Controller")}
	for _, a := range attrsOf(n) {
		if a.name == "Route" {
			if s, ok := a.str(0); ok {
				c.prefixes = append(c.prefixes, s)
			}
		}
	}
	return c
}

// actionRoutes records the routes (or Refit requests) an action's
// attributes declare.
func (f *file) actionRoutes(n ts.Node, d *resolve.Def, c *controller) {
	var methods, templates []string
	route := false
	for _, a := range attrsOf(n) {
		switch {
		case httpVerbAttrs[a.name] != "":
			methods = append(methods, httpVerbAttrs[a.name])
			if s, ok := a.str(0); ok {
				templates = append(templates, s)
			} else if s := a.namedStr("Template"); s != "" {
				templates = append(templates, s)
			}
			if op := a.namedStr("Name"); op != "" {
				f.refs = append(f.refs, extract.Ref{Src: d.Key, Kind: "implements", Line: a.line, NodeKind: "operation", Name: op, Inferred: true})
			}
			route = true
		case a.name == "Route":
			if s, ok := a.str(0); ok {
				templates = append(templates, s)
				route = true
			}
		case a.name == "AcceptVerbs":
			for i := range a.args {
				if s, ok := a.str(i); ok {
					methods = append(methods, strings.ToUpper(s))
				}
			}
			route = true
		case refitVerbs[a.name] != "" && c != nil && c.refit:
			if s, ok := a.str(0); ok {
				if p := extract.RequestPath(routePath(s, c, d.Name)); p != "" {
					f.refs = append(f.refs, extract.Ref{Src: d.Key, Kind: "calls", Line: a.line, Route: refitVerbs[a.name] + " " + p})
				}
			}
		case a.name == "SwaggerOperation":
			if op := a.namedStr("OperationId"); op != "" {
				f.refs = append(f.refs, extract.Ref{Src: d.Key, Kind: "implements", Line: a.line, NodeKind: "operation", Name: op})
			}
		}
	}
	if !route || c == nil || c.refit {
		return
	}
	if len(templates) == 0 {
		templates = []string{""}
	}
	if len(methods) == 0 {
		methods = []string{""}
	}
	prefixes := c.prefixes
	if len(prefixes) == 0 {
		prefixes = []string{""}
	}
	for _, t := range templates {
		for _, pre := range prefixes {
			full := t
			if !strings.HasPrefix(t, "/") && !strings.HasPrefix(t, "~/") {
				full = joinPath(pre, t)
			}
			p := routePath(full, c, d.Name)
			for _, m := range methods {
				f.route(d, d.Parent, m, p, n.StartLine())
			}
		}
	}
}

// route declares a route node under parent that references the handler
// (an action), or that the caller fills (a minimal API).
func (f *file) route(handler, parent *resolve.Def, method, p string, line int) *resolve.Def {
	qual := strings.TrimSpace(method + " " + p)
	key := f.rel + "::route:" + qual
	for _, d := range f.m.Defs {
		if d.Key == key {
			return d
		}
	}
	d := &resolve.Def{Key: key, Kind: "route", Name: qual, Qualified: qual, Signature: qual, StartLine: line, EndLine: line, Parent: parent}
	if handler != nil {
		d.AddUse(resolve.Use{Path: []string{handler.Name}, Line: line})
	}
	f.m.Defs = append(f.m.Defs, d)
	return d
}

// routePath substitutes [controller] and [action], drops constraints and
// writes a leading slash and no trailing one.
func routePath(p string, c *controller, action string) string {
	p = strings.TrimPrefix(p, "~")
	if c != nil {
		p = strings.ReplaceAll(p, "[controller]", c.name)
	}
	p = strings.ReplaceAll(p, "[action]", strings.TrimSuffix(action, "Async"))
	p = strings.ReplaceAll(p, "[area]", "{area}")
	p = constraint.ReplaceAllStringFunc(p, func(m string) string {
		s := constraint.FindStringSubmatch(m)
		if s[1] != "" {
			return "{" + s[2] + "...}"
		}
		return "{" + s[2] + "}"
	})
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
	case p == "":
		return prefix
	case prefix == "":
		return p
	}
	return strings.TrimSuffix(prefix, "/") + "/" + strings.TrimPrefix(p, "/")
}

// typeLinks records a type's schema refs, and whether it is a Refit
// interface.
func (f *file) typeLinks(n ts.Node, d *resolve.Def, kind string) *controller {
	var c *controller
	if kind == "class" || kind == "interface" {
		c = controllerOf(n, d.Name)
	}
	for _, a := range attrsOf(n) {
		switch a.name {
		case "GeneratedCode":
			if s, ok := a.str(0); ok && generatedDTO.MatchString(s) && kind != "interface" {
				f.refs = append(f.refs, extract.Ref{Src: d.Key, Kind: "references", Line: a.line, NodeKind: "schema", Name: d.Name, Inferred: true})
			}
		case "DataContract":
			if name := a.namedStr("Name"); name != "" {
				f.refs = append(f.refs, extract.Ref{Src: d.Key, Kind: "references", Line: a.line, NodeKind: "schema", Name: name, Inferred: true})
			}
		}
	}
	// A Refit interface: its methods carry [Get], [Post], ...
	if kind == "interface" {
		body := n.ChildByField("body")
		for _, m := range body.NamedChildren() {
			for _, a := range attrsOf(m) {
				if refitVerbs[a.name] != "" {
					c.refit = true
				}
			}
		}
	}
	return c
}

// minimal records minimal-API routes and HttpClient requests in a body.
func (f *file) minimal(root ts.Node) {
	// Variables, fields and constants, so a URL built into a variable (var
	// uri = $"{baseUrl}items/{id}") or from a string field (baseUrl =
	// "api/catalog/") is followed.
	f.vars = map[string][]ts.Node{}
	root.Walk(func(n ts.Node) bool {
		if n.Kind() == "variable_declarator" {
			if kids := n.NamedChildren(); len(kids) >= 2 {
				name := n.ChildByField("name").Text()
				f.vars[name] = append(f.vars[name], kids[len(kids)-1])
			}
		}
		return true
	})
	groups := map[string]string{} // variable -> prefix
	// prefixOf is the route prefix of an endpoint builder: a group
	// variable's, or a MapGroup chain's (app.MapGroup("/x").RequireAuthorization()).
	var prefixOf func(x ts.Node) string
	prefixOf = func(x ts.Node) string {
		switch x.Kind() {
		case "identifier":
			return groups[x.Text()]
		case "invocation_expression":
			fn := x.ChildByField("function")
			if fn.Kind() != "member_access_expression" {
				return ""
			}
			base := prefixOf(fn.ChildByField("expression"))
			if memberName(fn) == "MapGroup" {
				if s, ok := firstArgString(x); ok {
					return joinPath(base, s)
				}
			}
			return base
		}
		return ""
	}
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "variable_declarator":
			// var api = app.MapGroup("/api");
			kids := n.NamedChildren()
			if len(kids) < 2 {
				return true
			}
			if v := kids[len(kids)-1]; containsMapGroup(v) {
				groups[n.ChildByField("name").Text()] = prefixOf(v)
			}
		case "invocation_expression":
			f.mapRoute(n, prefixOf)
			f.request(n)
		case "object_creation_expression":
			// new HttpRequestMessage(HttpMethod.Get, url)
			if strings.HasSuffix(n.ChildByField("type").Text(), "HttpRequestMessage") {
				args := args(n)
				if len(args) >= 2 {
					t := args[0].Text()
					f.addRequest(strings.ToUpper(t[strings.LastIndexByte(t, '.')+1:]), args[1], n.StartLine())
				}
			}
		}
		return true
	})
}

// containsMapGroup reports whether an expression is a MapGroup call,
// possibly with calls chained after it.
func containsMapGroup(v ts.Node) bool {
	for x := v; x.Kind() == "invocation_expression"; {
		fn := x.ChildByField("function")
		if fn.Kind() != "member_access_expression" {
			return false
		}
		if memberName(fn) == "MapGroup" {
			return true
		}
		x = fn.ChildByField("expression")
	}
	return false
}

// mapRoute records app.MapGet("/x", handler) and its kin.
func (f *file) mapRoute(n ts.Node, prefixOf func(ts.Node) string) {
	fn := n.ChildByField("function")
	if fn.Kind() != "member_access_expression" {
		return
	}
	name := memberName(fn)
	var methods []string
	as := args(n)
	handlerAt := 1
	switch {
	case mapVerbs[name] != "":
		methods = []string{mapVerbs[name]}
	case name == "MapMethods" && len(as) >= 3:
		as[1].Walk(func(x ts.Node) bool {
			if s, ok := csString(x); ok {
				methods = append(methods, strings.ToUpper(s))
			}
			return true
		})
		handlerAt = 2
	default:
		return
	}
	if len(as) <= handlerAt {
		return
	}
	tmpl, ok := csString(as[0])
	if !ok {
		return
	}
	p := routePath(joinPath(prefixOf(fn.ChildByField("expression")), tmpl), nil, "")
	owner := f.innermostDef(n.StartLine())
	for _, m := range methods {
		d := f.route(nil, owner, m, p, n.StartLine())
		f.uses(as[handlerAt], d, locals(as[handlerAt]))
		// .WithName("x") on the endpoint names its operation.
		for x := n.Parent(); x.Kind() == "member_access_expression"; x = x.Parent().Parent() {
			call := x.Parent()
			if call.Kind() != "invocation_expression" {
				break
			}
			if memberName(x) == "WithName" {
				if s, ok := firstArgString(call); ok {
					f.refs = append(f.refs, extract.Ref{Src: d.Key, Kind: "implements", Line: call.StartLine(), NodeKind: "operation", Name: s})
				}
			}
		}
	}
}

// request records an HttpClient call.
func (f *file) request(n ts.Node) {
	fn := n.ChildByField("function")
	if fn.Kind() != "member_access_expression" {
		return
	}
	method := clientVerbs[memberName(fn)]
	as := args(n)
	if method == "" || len(as) == 0 {
		return
	}
	f.addRequest(method, as[0], n.StartLine())
}

func (f *file) addRequest(method string, url ts.Node, line int) {
	if url.Kind() == "identifier" {
		url = f.valueAt(url.Text(), line)
	}
	s := f.urlText(url)
	if s == "" {
		return
	}
	if !strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "*") && !strings.Contains(s, "://") {
		s = "/" + s // relative to the client's BaseAddress
	}
	if p := extract.RequestPath(s); p != "" {
		f.refs = append(f.refs, extract.Ref{Src: f.innermost(line), Kind: "calls", Line: line, Route: method + " " + p})
	}
}

// valueAt is the initializer of the last declaration of a variable before
// line in the same member, or of a field; a null node if none.
func (f *file) valueAt(name string, line int) ts.Node {
	scope := f.innermostDef(line)
	var best ts.Node
	for _, v := range f.vars[name] {
		if v.StartLine() > line {
			continue
		}
		if scope != nil && scope.Kind == "method" && (v.StartLine() < scope.StartLine || v.StartLine() > scope.EndLine) {
			// A field or another member's local: a fallback.
			if best.IsNull() {
				best = v
			}
			continue
		}
		best = v
	}
	return best
}

// literalOf is a name's string value when the file declares it with a
// literal (a field, constant or local), else "".
func (f *file) literalOf(name string) (string, bool) {
	vs := f.vars[name]
	if len(vs) != 1 {
		return "", false
	}
	return csString(vs[0])
}

// urlText writes a URL expression with * for computed parts: a string,
// an interpolated string ($"{baseUrl}/pets/{id}", whose leading base URL
// is dropped) or a concatenation. A name the file binds to a string
// literal contributes the literal.
func (f *file) urlText(n ts.Node) string {
	switch n.Kind() {
	case "string_literal", "verbatim_string_literal", "raw_string_literal":
		s, _ := csString(n)
		return s
	case "interpolated_string_expression":
		var b strings.Builder
		base := false
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "string_content":
				t := c.Text()
				if base && !strings.HasPrefix(t, "/") {
					// {baseUrl}items/{id}: the base holds path segments
					// too (api/catalog/), so any may precede.
					b.WriteString("**/")
				}
				base = false
				b.WriteString(t)
			case "interpolation":
				expr := strings.Trim(c.Text(), "{} ")
				if v, ok := f.literalOf(expr); ok {
					b.WriteString(v)
					continue
				}
				if b.Len() == 0 && extract.IsBaseURL(expr) {
					base = true
					continue
				}
				b.WriteString("*")
			}
		}
		return b.String()
	case "binary_expression":
		if n.ChildByField("operator").Text() != "+" {
			return ""
		}
		l, r := n.ChildByField("left"), n.ChildByField("right")
		left := f.urlText(l)
		if v, ok := f.literalOf(l.Text()); ok && l.Kind() == "identifier" {
			left = v
		} else if left == "" && !extract.IsBaseURL(l.Text()) {
			left = "*"
		}
		right := f.urlText(r)
		if right == "" {
			right = "*"
		}
		return left + right
	}
	return ""
}

func memberName(fn ts.Node) string {
	name := fn.ChildByField("name")
	if name.Kind() == "generic_name" {
		return name.NamedChildren()[0].Text()
	}
	return name.Text()
}

func args(n ts.Node) []ts.Node {
	var out []ts.Node
	for _, a := range n.ChildByField("arguments").NamedChildren() {
		if a.Kind() == "argument" {
			if kids := a.NamedChildren(); len(kids) > 0 {
				out = append(out, kids[len(kids)-1])
			}
		}
	}
	return out
}

func firstArgString(call ts.Node) (string, bool) {
	as := args(call)
	if len(as) == 0 {
		return "", false
	}
	return csString(as[0])
}

// innermost is the key of the narrowest declaration spanning line, or the
// file's; innermostDef is that declaration (nil for the file).
func (f *file) innermost(line int) string {
	if d := f.innermostDef(line); d != nil {
		return d.Key
	}
	return f.rel
}

func (f *file) innermostDef(line int) *resolve.Def {
	var best *resolve.Def
	for _, d := range f.m.Defs {
		if d.Kind == "route" || d.Kind == "namespace" || d.StartLine > line || line > d.EndLine {
			continue
		}
		if best == nil || d.EndLine-d.StartLine < best.EndLine-best.StartLine {
			best = d
		}
	}
	return best
}
