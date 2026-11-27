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

var httpVerbs = map[string]string{"get": "GET", "post": "POST", "put": "PUT", "patch": "PATCH", "delete": "DELETE", "head": "HEAD"}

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
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "string_fragment":
				b.WriteString(c.Text())
			case "template_substitution":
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
	s = strings.TrimLeft(s, "*")
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if !strings.HasPrefix(s, "/") || s == "/" && n.Kind() != "string" {
		return ""
	}
	// A segment partly computed ("v*.json") is computed.
	segs := strings.Split(s, "/")
	for i, seg := range segs {
		if strings.Contains(seg, "*") {
			segs[i] = "*"
		}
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
