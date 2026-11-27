package typescript

import (
	"regexp"
	"slices"
	"strings"

	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/resolve"
	ts "vouchersecurity.com/codeboard/internal/extract/treesitter"
)

// HTTP requests and client-side routes.
//
// Requests: fetch(url, { method }) (also $fetch, ofetch), and calls of an
// HTTP verb method (axios.get(url), api.post(url), ky.delete(url)) whose
// URL is a literal path, become extract.Ref routes ("POST /api/users/*",
// with * for each ${} part). extract.Link matches them to Go route nodes
// and OpenAPI operations.
//
// Routes: an object with a string path and a component, components,
// children, redirect or name is a vue-router route record. Each is a
// route node keyed by its full path (`src/router.ts::/memories/:id`),
// nested under its parent, that references its components, including
// lazy ones (() => import('./X.vue')). router.push, router.replace and
// <RouterLink to> with a literal path or { name } reference the route
// they open: by name, extracted; by path, inferred.

// baseURL matches the expressions that usually hold a base URL rather
// than path segments: appSubUrl, baseURL, API_BASE, origin.
var baseURL = regexp.MustCompile(`(?i)(?:^|[.\s])(?:app[_]?sub[_]?url|base[_]?(?:url|path|uri)?|api[_]?(?:url|base|root|prefix)?|origin|host|root[_]?url|url[_]?prefix|prefix)$`)

// httpVerbs are the methods of HTTP clients, in lower case (axios, ky)
// and upper case (openapi-fetch's client.GET("/pets/{id}")).
var httpVerbs = map[string]string{"get": "GET", "post": "POST", "put": "PUT", "patch": "PATCH", "delete": "DELETE", "head": "HEAD",
	"GET": "GET", "POST": "POST", "PUT": "PUT", "PATCH": "PATCH", "DELETE": "DELETE", "HEAD": "HEAD"}

var fetchers = map[string]bool{"fetch": true, "window.fetch": true, "globalThis.fetch": true, "$fetch": true, "ofetch": true}

var routeKeys = []string{"component", "components", "children", "redirect", "name"}

// routeInfo is a route a file declares.
type routeInfo struct {
	file, path, name string
}

// nav is a navigation waiting for every file's routes.
type nav struct {
	src        string
	line       int
	path, name string
}

// requests records the HTTP requests in a file.
func (f *file) requests(root ts.Node) {
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "call_expression" {
			return true
		}
		fn := n.ChildByField("function")
		args := n.ChildByField("arguments").NamedChildren()
		if len(args) == 0 {
			return true
		}
		var method, url string
		switch {
		case fetchers[fn.Text()]:
			method, url = "GET", requestURL(args[0])
			if len(args) > 1 && args[1].Kind() == "object" {
				if m := stringProp(args[1], "method"); m != "" {
					method = strings.ToUpper(m)
				}
			}
		case fn.Kind() == "member_expression" && httpVerbs[fn.ChildByField("property").Text()] != "":
			method, url = httpVerbs[fn.ChildByField("property").Text()], requestURL(args[0])
		default:
			return true
		}
		if url != "" {
			f.refs = append(f.refs, extract.Ref{Src: f.innermost(n.StartLine()), Kind: "calls", Line: n.StartLine(), Route: method + " " + url})
		}
		return true
	})
}

// requestURL is a literal request path, with * for computed segments, or
// "". A leading computed base (`${API}/users`) and a scheme and host are
// dropped; the query and fragment too.
func requestURL(n ts.Node) string {
	var s string
	switch n.Kind() {
	case "string":
		s = unquote(n)
	case "template_string":
		var b strings.Builder
		for i, c := range n.NamedChildren() {
			switch c.Kind() {
			case "string_fragment":
				b.WriteString(c.Text())
			case "template_substitution":
				// A leading base URL (`${appSubUrl}/x`, `${API}/x`) is
				// dropped; any other computed start may be path segments.
				if i == 0 && baseURL.MatchString(strings.Trim(c.Text(), "${} ")) {
					continue
				}
				b.WriteString("*")
			}
		}
		s = b.String()
	default:
		return ""
	}
	if i := strings.Index(s, "://"); i >= 0 {
		rest := s[i+3:]
		j := strings.IndexByte(rest, '/')
		if j < 0 {
			return ""
		}
		s = rest[j:]
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	// A computed start (`${base}/x`, `${repoLink}/issues`) may be a base
	// URL or leading path segments: "**" matches any number of them.
	if strings.HasPrefix(s, "*") {
		rest := strings.TrimLeft(s, "*")
		if !strings.HasPrefix(rest, "/") || rest == "/" {
			return ""
		}
		s = "**" + rest
	}
	if !strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "**/") || s == "/" && n.Kind() != "string" {
		return ""
	}
	// A segment partly computed ("v*.json") is computed. A request with no
	// literal segment at all could be anything.
	segs := strings.Split(s, "/")
	literal := false
	for i, seg := range segs {
		switch {
		case i == 0 && seg == "**", seg == "":
		case strings.Contains(seg, "*"), strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}"):
			// Computed, or an OpenAPI path parameter (openapi-fetch).
			segs[i] = "*"
		default:
			literal = true
		}
	}
	if !literal && s != "/" {
		return ""
	}
	return strings.Join(segs, "/")
}

// stringProp is an object's string property, or "".
func stringProp(obj ts.Node, key string) string {
	for _, p := range obj.NamedChildren() {
		if p.Kind() == "pair" && memberName(p.ChildByField("key")) == key {
			return unquote(p.ChildByField("value"))
		}
	}
	return ""
}

// isRoute reports whether an object is a route record.
func isRoute(obj ts.Node) bool {
	if obj.Kind() != "object" || stringProp(obj, "path") == "" && !hasProp(obj, "path") {
		return false
	}
	if v := propValue(obj, "path"); v.Kind() != "string" {
		return false
	}
	for _, k := range routeKeys {
		if hasProp(obj, k) {
			return true
		}
	}
	return false
}

func hasProp(obj ts.Node, key string) bool { return !propValue(obj, key).IsNull() }

func propValue(obj ts.Node, key string) ts.Node {
	for _, p := range obj.NamedChildren() {
		switch p.Kind() {
		case "pair":
			if memberName(p.ChildByField("key")) == key {
				return p.ChildByField("value")
			}
		case "shorthand_property_identifier":
			if p.Text() == key {
				return p
			}
		}
	}
	return ts.Node{}
}

// routes records the route records in a file.
func (f *file) routes(root ts.Node) {
	done := map[int]bool{}
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "array" || done[n.StartByte()] {
			return true
		}
		for _, el := range n.NamedChildren() {
			if isRoute(el) {
				f.route(el, "", nil, done)
			}
		}
		return true
	})
}

func (f *file) route(obj ts.Node, parent string, parentDef *resolve.Def, done map[int]bool) {
	p := unquote(propValue(obj, "path"))
	full := p
	if !strings.HasPrefix(p, "/") {
		full = strings.TrimSuffix(parent, "/") + "/" + p
		if p == "" {
			full = parent
		}
	}
	if full == "" {
		return
	}
	name := stringProp(obj, "name")
	sig := "route " + full
	if name != "" {
		sig += " (" + name + ")"
	}
	d := &resolve.Def{Key: f.rel + "::" + full, Kind: "route", Name: full, Qualified: full, Signature: sig,
		StartLine: obj.StartLine(), EndLine: obj.EndLine(), Parent: parentDef, SpanStart: obj.StartByte(), SpanEnd: obj.EndByte()}
	if parentDef != nil && parentDef.Key == d.Key {
		d = parentDef // path "" in children: the parent itself
	} else {
		f.mod.Defs = append(f.mod.Defs, d)
		f.declared = append(f.declared, routeInfo{file: f.rel, path: full, name: name})
	}
	for _, pr := range obj.NamedChildren() {
		if pr.Kind() != "pair" {
			continue
		}
		v := pr.ChildByField("value")
		switch memberName(pr.ChildByField("key")) {
		case "path", "name":
		case "children":
			if v.Kind() == "array" {
				done[v.StartByte()] = true
				for _, c := range v.NamedChildren() {
					if isRoute(c) {
						f.route(c, full, d, done)
					}
				}
			}
		case "component", "components":
			f.routeComponents(v, d)
		default:
			f.uses(v, d)
		}
	}
}

// routeComponents links a route to the components it renders: an
// identifier, a lazy import, or a components object of either.
func (f *file) routeComponents(v ts.Node, d *resolve.Def) {
	switch v.Kind() {
	case "identifier", "member_expression":
		f.uses(v, d)
	case "object":
		for _, p := range v.NamedChildren() {
			switch p.Kind() {
			case "pair":
				f.routeComponents(p.ChildByField("value"), d)
			case "shorthand_property_identifier":
				d.AddUse(resolve.Use{Path: []string{p.Text()}, Line: p.StartLine()})
			}
		}
	default:
		// () => import('./X.vue'): the module's default export.
		v.Walk(func(n ts.Node) bool {
			if n.Kind() == "call_expression" && n.ChildByField("function").Kind() == "import" {
				if args := n.ChildByField("arguments").NamedChildren(); len(args) == 1 {
					if t := f.r.resolve(f.rel, unquote(args[0])); t != "" {
						f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: n.StartLine(), File: t})
						d.AddUse(resolve.Use{From: t, Path: []string{"default"}, Line: n.StartLine()})
					}
				}
				return false
			}
			return true
		})
		f.uses(v, d)
	}
}

// routerNavs records router.push / replace calls with literal targets.
func (f *file) routerNavs(root ts.Node) {
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "call_expression" {
			return true
		}
		fn := n.ChildByField("function")
		if fn.Kind() != "member_expression" {
			return true
		}
		switch fn.ChildByField("property").Text() {
		case "push", "replace":
		default:
			return true
		}
		obj := strings.ToLower(fn.ChildByField("object").Text())
		if !strings.HasSuffix(obj, "router") && obj != "userouter()" {
			return true
		}
		args := n.ChildByField("arguments").NamedChildren()
		if len(args) == 0 {
			return true
		}
		a := args[0]
		switch a.Kind() {
		case "string", "template_string":
			if p := requestURL(a); p != "" {
				f.navs = append(f.navs, nav{src: f.innermost(n.StartLine()), line: n.StartLine(), path: p})
			}
		case "object":
			if name := stringProp(a, "name"); name != "" {
				f.navs = append(f.navs, nav{src: f.innermost(n.StartLine()), line: n.StartLine(), name: name})
			} else if p := stringProp(a, "path"); strings.HasPrefix(p, "/") {
				f.navs = append(f.navs, nav{src: f.innermost(n.StartLine()), line: n.StartLine(), path: p})
			}
		}
		return true
	})
}

var (
	routerLink = regexp.MustCompile(`(?s)<(?:RouterLink|router-link)\b(.*?)>`)
	staticTo   = regexp.MustCompile(`(?:^|\s)to\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	boundTo    = regexp.MustCompile(`(?:^|\s)(?::|v-bind:)to\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	toName     = regexp.MustCompile(`name\s*:\s*['"]([^'"]+)['"]`)
	toPath     = regexp.MustCompile(`^\s*(?:'([^']*)'|` + "`([^`$]*)`" + `)\s*$`)
)

// templateNavs records <RouterLink to> targets in a component template.
func (c sfcFile) templateNavs(src []byte, src0 string) []nav {
	t := c.template
	if t == nil {
		return nil
	}
	body := string(src[t.Start:t.End])
	first := 1 + strings.Count(string(src[:t.Start]), "\n")
	var out []nav
	for _, m := range routerLink.FindAllStringSubmatchIndex(body, -1) {
		attrs := body[m[2]:m[3]]
		line := first + strings.Count(body[:m[0]], "\n")
		if s := staticTo.FindStringSubmatch(attrs); s != nil && strings.HasPrefix(s[1]+s[2], "/") {
			out = append(out, nav{src: src0, line: line, path: s[1] + s[2]})
			continue
		}
		if b := boundTo.FindStringSubmatch(attrs); b != nil {
			expr := b[1] + b[2]
			if n := toName.FindStringSubmatch(expr); n != nil {
				out = append(out, nav{src: src0, line: line, name: n[1]})
			} else if p := toPath.FindStringSubmatch(expr); p != nil && strings.HasPrefix(p[1]+p[2], "/") {
				out = append(out, nav{src: src0, line: line, path: p[1] + p[2]})
			}
		}
	}
	return out
}

// resolveNavs turns navigations into refs to the routes they open.
func resolveNavs(navs []nav, routes []routeInfo) []extract.Ref {
	var refs []extract.Ref
	for _, n := range navs {
		if n.name != "" {
			var hits []routeInfo
			for _, r := range routes {
				if r.name == n.name {
					hits = append(hits, r)
				}
			}
			for _, r := range hits {
				refs = append(refs, extract.Ref{Src: n.src, Kind: "references", Line: n.line, Path: r.file, Fragment: r.path,
					Inferred: len(hits) > 1, Exact: true})
			}
			continue
		}
		want := strings.Split(strings.Trim(n.path, "/"), "/")
		var best []routeInfo
		score := -1
		for _, r := range routes {
			s, ok := matchClientRoute(r.path, want)
			switch {
			case !ok || s < score:
			case s > score:
				best, score = []routeInfo{r}, s
			default:
				best = append(best, r)
			}
		}
		if len(best) == 1 {
			refs = append(refs, extract.Ref{Src: n.src, Kind: "references", Line: n.line, Path: best[0].file, Fragment: best[0].path,
				Inferred: true, Exact: true})
		}
	}
	return refs
}

// matchClientRoute matches a path against a vue-router pattern: :param
// segments match one segment, and a catch-all (:pathMatch(.*)*) matches
// anything but scores lowest.
func matchClientRoute(pattern string, want []string) (int, bool) {
	segs := strings.Split(strings.Trim(pattern, "/"), "/")
	score := 0
	for i, s := range segs {
		if strings.HasPrefix(s, ":") && (strings.HasSuffix(s, "*") || strings.HasSuffix(s, "+")) {
			return score - 100, true // catch-all
		}
		if i >= len(want) {
			return 0, strings.HasPrefix(s, ":") && strings.HasSuffix(s, "?") && i == len(segs)-1
		}
		switch {
		case strings.HasPrefix(s, ":") || want[i] == "*":
		case s == want[i]:
			score++
		default:
			return 0, false
		}
	}
	return score, len(want) == len(segs)
}

// sortRoutes orders routes for deterministic resolution.
func sortRoutes(routes []routeInfo) {
	slices.SortFunc(routes, func(a, b routeInfo) int {
		return strings.Compare(a.file+"\x00"+a.path, b.file+"\x00"+b.path)
	})
}

// Request helpers. A function whose first parameter flows into fetch (or
// into another helper) is a request helper, like Gitea's
//
//	export function request(url, {method = 'GET', ...}) { return fetch(url, {method, ...}) }
//	export const GET = (url, opts) => request(url, {method: 'GET', ...opts})
//
// Its method is fixed when the call it makes states one ({method:
// 'GET'}), else it is its caller's (a {method} option, GET by default).
// Helpers are found across the corpus after parsing (resolveHelpers),
// and calls of them with a literal path are requests.

// helperCall is a call inside a function that passes the function's first
// parameter on as a URL.
type helperCall struct {
	callee [2]string // file and name; {"", "fetch"} for fetch itself
	method string    // stated in the call's options, else ""
}

// helperCand is a function that may be a request helper.
type helperCand struct {
	fn    [2]string
	calls []helperCall
}

// reqCall is a call with a literal URL to a function that may be a helper.
type reqCall struct {
	src    string
	line   int
	callee [2]string
	url    string
	method string // stated in the call's options, else ""
}

// helpers records the file's functions that pass their first parameter on
// as a URL, and its calls with literal URLs to functions.
func (f *file) helpers(root ts.Node) {
	for _, st := range root.NamedChildren() {
		if st.Kind() == "export_statement" {
			if d := st.ChildByField("declaration"); !d.IsNull() {
				st = d
			}
		}
		switch st.Kind() {
		case "function_declaration":
			f.helperCand(st.ChildByField("name").Text(), st)
		case "lexical_declaration", "variable_declaration":
			for _, d := range st.NamedChildren() {
				if v := d.ChildByField("value"); d.Kind() == "variable_declarator" && isFunction(v) {
					f.helperCand(d.ChildByField("name").Text(), v)
				}
			}
		}
	}
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "call_expression" {
			return true
		}
		fn := n.ChildByField("function")
		if fn.Kind() != "identifier" || fetchers[fn.Text()] {
			return true
		}
		args := n.ChildByField("arguments").NamedChildren()
		if len(args) == 0 {
			return true
		}
		url := requestURL(args[0])
		if url == "" {
			return true
		}
		callee, ok := f.binding(fn.Text())
		if !ok {
			return true
		}
		method := ""
		if len(args) > 1 && args[1].Kind() == "object" {
			method = strings.ToUpper(stringProp(args[1], "method"))
		}
		f.reqCalls = append(f.reqCalls, reqCall{src: f.innermost(n.StartLine()), line: n.StartLine(), callee: callee, url: url, method: method})
		return true
	})
}

// helperCand records the calls of fn that pass its first parameter on.
func (f *file) helperCand(name string, fn ts.Node) {
	param := firstParam(fn)
	body := fn.ChildByField("body")
	if name == "" || param == "" || body.IsNull() {
		return
	}
	c := helperCand{fn: [2]string{f.rel, name}}
	body.Walk(func(n ts.Node) bool {
		if n.Kind() != "call_expression" {
			return true
		}
		args := n.ChildByField("arguments").NamedChildren()
		if len(args) == 0 || args[0].Kind() != "identifier" || args[0].Text() != param {
			return true
		}
		callee := n.ChildByField("function").Text()
		var to [2]string
		if fetchers[callee] {
			to = [2]string{"", "fetch"}
		} else if t, ok := f.binding(callee); ok {
			to = t
		} else {
			return true
		}
		hc := helperCall{callee: to}
		if len(args) > 1 && args[1].Kind() == "object" {
			hc.method = strings.ToUpper(stringProp(args[1], "method"))
		}
		c.calls = append(c.calls, hc)
		return true
	})
	if len(c.calls) > 0 {
		f.helperCands = append(f.helperCands, c)
	}
}

// firstParam is the name of a function's first parameter, if it is a
// plain identifier.
func firstParam(fn ts.Node) string {
	ps := fn.ChildByField("parameters")
	if ps.IsNull() {
		if p := fn.ChildByField("parameter"); p.Kind() == "identifier" {
			return p.Text() // x => ...
		}
		return ""
	}
	kids := ps.NamedChildren()
	if len(kids) == 0 {
		return ""
	}
	p := kids[0]
	if p.Kind() == "required_parameter" || p.Kind() == "optional_parameter" {
		p = p.ChildByField("pattern")
	}
	if p.Kind() == "identifier" {
		return p.Text()
	}
	return ""
}

// binding is the declaration a name in this file stands for: a named or
// default import, or a top-level declaration of its own.
func (f *file) binding(name string) ([2]string, bool) {
	for _, imp := range f.mod.Imports {
		if imp.Local == name && imp.File != "" && len(imp.Names) == 1 {
			return [2]string{imp.File, imp.Names[0]}, true
		}
	}
	if f.declares(name) {
		return [2]string{f.rel, name}, true
	}
	return [2]string{}, false
}

// resolveHelpers finds the request helpers among cands, to a fixed point,
// and turns calls of them into route refs.
func resolveHelpers(cands []helperCand, calls []reqCall) []extract.Ref {
	// method per helper: a fixed method, or "" to take the caller's.
	helpers := map[[2]string]string{{"", "fetch"}: ""}
	for changed := true; changed; {
		changed = false
		for _, c := range cands {
			if _, done := helpers[c.fn]; done {
				continue
			}
			for _, hc := range c.calls {
				m, ok := helpers[hc.callee]
				if !ok {
					continue
				}
				if hc.method != "" {
					m = hc.method
				}
				helpers[c.fn] = m
				changed = true
				break
			}
		}
	}
	var refs []extract.Ref
	for _, rc := range calls {
		m, ok := helpers[rc.callee]
		if !ok {
			continue
		}
		if m == "" {
			m = rc.method
		}
		if m == "" {
			m = "GET"
		}
		refs = append(refs, extract.Ref{Src: rc.src, Kind: "calls", Line: rc.line, Route: m + " " + rc.url})
	}
	return refs
}
