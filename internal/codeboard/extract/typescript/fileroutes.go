package typescript

import (
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	"github.com/hyperspike/hagane/internal/codeboard/extract/vite"
)

// File-based routing: SvelteKit's src/routes and Astro's src/pages. The
// URL is the file's directory (SvelteKit) or path (Astro) under the
// routes directory, with [id] as {id}, [...rest] as {rest...} (a
// subtree), [[lang]] as two routes (with and without the segment), and
// SvelteKit's (group) directories left out.
//
// Endpoints are server routes, keyed `<file>::route:<METHOD> <path>` like
// the Go and Python ones, so extract.Link matches requests to them:
//   - SvelteKit +server.ts: each exported GET, POST, PUT, PATCH, DELETE,
//     OPTIONS and HEAD (fallback serves any method);
//   - SvelteKit pages: GET, from +page.svelte, referencing the component
//     and the load functions of +page.ts and +page.server.ts; and POST
//     when +page.server.ts exports actions;
//   - Astro: GET for a page (.astro), and the exported GET, POST, ...,
//     ALL of an endpoint (.ts, .js).
//
// SvelteKit layouts are route nodes too, keyed `<file>::layout`, which
// reference the layout component and its loads; a page references its
// nearest layout, and a layout its parent's.

// kitMethods and astroMethods map an endpoint's exported names to their
// HTTP methods ("" for any).
var (
	kitMethods = map[string]string{"GET": "GET", "POST": "POST", "PUT": "PUT", "PATCH": "PATCH", "DELETE": "DELETE",
		"OPTIONS": "OPTIONS", "HEAD": "HEAD", "fallback": ""}
	astroMethods = map[string]string{"GET": "GET", "POST": "POST", "PUT": "PUT", "PATCH": "PATCH", "DELETE": "DELETE",
		"OPTIONS": "OPTIONS", "HEAD": "HEAD", "ALL": "",
		// Astro 1 and 2 used lower case, with del for delete.
		"get": "GET", "post": "POST", "put": "PUT", "patch": "PATCH", "del": "DELETE", "all": ""}
)

// maxRouteVariants bounds the routes one file gives through optional
// segments.
const maxRouteVariants = 8

// fileRouting is the framework and routes directory a file routes under,
// or "". A project's config decides; without one, a SvelteKit file (+x)
// under src/routes or an Astro component under src/pages still routes.
func (r *resolver) fileRouting(rel string) (framework, root string) {
	if p := r.project(rel); p != nil && p.Framework != "" {
		if p.Routes != "" && strings.HasPrefix(rel, p.Routes+"/") {
			return p.Framework, p.Routes
		}
		return "", ""
	}
	if strings.HasPrefix(path.Base(rel), "+") {
		if root := under(rel, "src/routes"); root != "" {
			return vite.SvelteKit, root
		}
	}
	if isAstro(rel) {
		if root := under(rel, "src/pages"); root != "" {
			return vite.Astro, root
		}
	}
	return "", ""
}

// project is the Vite project of a file (vite.For), cached by directory:
// a monorepo of examples or fixtures may hold hundreds of projects.
func (r *resolver) project(rel string) *vite.Project {
	if len(r.vite) < 8 {
		return vite.For(r.vite, rel)
	}
	dir := path.Dir(rel)
	if p, ok := r.projects.Load(dir); ok {
		return p.(*vite.Project)
	}
	p := vite.For(r.vite, rel)
	r.projects.Store(dir, p)
	return p
}

// under is the directory dir (a path ending in dir) that rel is under,
// or "".
func under(rel, dir string) string {
	s := "/" + rel
	if i := strings.Index(s, "/"+dir+"/"); i >= 0 {
		return s[1 : i+1+len(dir)]
	}
	return ""
}

// fileRoutes declares the file's routes (see above).
func (f *file) fileRoutes() {
	fw, root := f.r.fileRouting(f.rel)
	switch fw {
	case vite.SvelteKit:
		f.kitRoutes(root)
	case vite.Astro:
		f.astroRoutes(root)
	default:
		return
	}
	// Marked for extract.Link, which matches no request to a catch-all at
	// the root (/[...path]): any path fits it.
	for _, d := range f.mod.Defs {
		if d.Kind == "route" && strings.HasPrefix(d.Key, f.rel+"::route:") {
			d.Attrs = map[string]any{"file_route": true}
		}
	}
}

// kitRole is a SvelteKit route file's role, "+page", "+layout",
// "+server" or "+error", and whether it is a server file (+x.server.ts).
func kitRole(base string) (role string, server bool) {
	stem := strings.TrimSuffix(base, path.Ext(base))
	if i := strings.IndexByte(stem, '@'); i >= 0 {
		stem = stem[:i] // +page@(app).svelte resets its layout
	}
	if s, ok := strings.CutSuffix(stem, ".server"); ok {
		stem, server = s, true
	}
	return stem, server
}

// kitHost is the file of directory dir that carries the route of a role
// ("+page" or "+layout"): its component, else its universal, else its
// server module. "" when there is none.
func (r *resolver) kitHost(dir, role string) string {
	var best string
	rank := 99
	for _, base := range r.plusFiles[dir] {
		ro, server := kitRole(base)
		if ro != role {
			continue
		}
		k := 2
		switch {
		case isSvelte(base):
			k = 0
		case !server:
			k = 1
		}
		if k < rank || k == rank && base < path.Base(best) {
			best, rank = path.Join(dir, base), k
		}
	}
	return best
}

// kitPaths are the URL paths of a directory under the routes directory.
func kitPaths(sub string) []string {
	paths := []string{""}
	if sub != "" && sub != "." {
		for _, seg := range strings.Split(sub, "/") {
			if strings.HasPrefix(seg, "(") && strings.HasSuffix(seg, ")") {
				continue // a group: no URL segment
			}
			var next []string
			if strings.HasPrefix(seg, "[[") && strings.HasSuffix(seg, "]]") {
				for _, p := range paths {
					next = append(next, p, p+"/"+routeSegment(seg))
				}
			} else {
				for _, p := range paths {
					next = append(next, p+"/"+routeSegment(seg))
				}
			}
			if len(next) > maxRouteVariants {
				next = next[:maxRouteVariants]
			}
			paths = next
		}
	}
	for i, p := range paths {
		paths[i] = lastRest(p)
		if paths[i] == "" {
			paths[i] = "/"
		}
	}
	return paths
}

// routeSegment turns a file-routing segment into a route pattern's:
// "[id]" and "[id=integer]" are "{id}", "[...rest]" is "{rest*}" (made a
// subtree by lastRest when it ends the path), and a segment mixing text
// and parameters ("[a]-[b]") is "{a}". Literal segments are kept.
func routeSegment(seg string) string {
	i := strings.IndexByte(seg, '[')
	if i < 0 {
		return seg
	}
	j := strings.IndexByte(seg[i:], ']')
	if j < 0 {
		return seg
	}
	name := strings.Trim(seg[i:i+j], "[]")
	rest := strings.HasPrefix(name, "...")
	name = strings.TrimPrefix(name, "...")
	if k := strings.IndexByte(name, '='); k >= 0 {
		name = name[:k] // a param matcher
	}
	if name == "" {
		name = "param"
	}
	if rest && i == 0 && j == len(seg)-1 {
		return "{" + name + "*}"
	}
	return "{" + name + "}"
}

// lastRest makes a rest parameter that ends a path a subtree ({rest...},
// as extract.Link reads Go patterns) and one elsewhere a parameter.
func lastRest(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if name, ok := strings.CutSuffix(s, "*}"); ok {
			if i == len(segs)-1 {
				segs[i] = name + "...}"
			} else {
				segs[i] = name + "}"
			}
		}
	}
	return strings.Join(segs, "/")
}

// kitRoutes declares a SvelteKit route file's routes.
func (f *file) kitRoutes(root string) {
	dir := path.Dir(f.rel)
	sub := strings.TrimPrefix(strings.TrimPrefix(dir, root), "/")
	role, server := kitRole(path.Base(f.rel))
	paths := kitPaths(sub)
	switch role {
	case "+server":
		if !isComponent(f.rel) {
			f.endpoints(paths, kitMethods)
		}
	case "+page":
		if server && f.topDef("actions") != nil {
			d := f.topDef("actions")
			for _, p := range paths {
				f.routeDef("POST "+p, d.StartLine, d.EndLine, []string{"actions"})
			}
		}
		if f.r.kitHost(dir, "+page") != f.rel {
			return
		}
		for _, p := range paths {
			d := f.routeDef("GET "+p, 1, 1, f.componentUse())
			f.kitLinks(d, dir, "+page")
			if l := f.r.nearestLayout(dir, root); l != "" {
				f.refs = append(f.refs, extract.Ref{Src: d.Key, Kind: "references", Line: 1, Path: l, Fragment: "layout", Exact: true})
			}
		}
	case "+layout":
		if f.r.kitHost(dir, "+layout") != f.rel {
			return
		}
		key := f.rel + "::layout"
		d := &resolve.Def{Key: key, Kind: "route", Name: paths[0], Qualified: "layout " + paths[0], StartLine: 1, EndLine: 1,
			Signature: "layout " + paths[0]}
		if p := f.componentUse(); p != nil {
			d.AddUse(resolve.Use{Path: p, Line: 1})
		}
		f.mod.Defs = append(f.mod.Defs, d)
		f.kitLinks(d, dir, "+layout")
		if dir != root {
			if l := f.r.nearestLayout(path.Dir(dir), root); l != "" {
				f.refs = append(f.refs, extract.Ref{Src: key, Kind: "references", Line: 1, Path: l, Fragment: "layout", Exact: true})
			}
		}
	}
}

// kitLinks references a route's load functions in the directory's
// universal and server modules (+page.ts, +page.server.ts).
func (f *file) kitLinks(d *resolve.Def, dir, role string) {
	for _, base := range f.r.plusFiles[dir] {
		if ro, _ := kitRole(base); ro != role || isComponent(base) {
			continue
		}
		p := path.Join(dir, base)
		if p == f.rel {
			if f.topDef("load") != nil {
				d.AddUse(resolve.Use{Path: []string{"load"}, Line: d.StartLine})
			}
			continue
		}
		f.refs = append(f.refs, extract.Ref{Src: d.Key, Kind: "references", Line: d.StartLine, Path: p, Fragment: "load", Exact: true})
	}
}

// nearestLayout is the layout file of dir or its nearest ancestor within
// the routes directory, or "".
func (r *resolver) nearestLayout(dir, root string) string {
	for {
		if h := r.kitHost(dir, "+layout"); h != "" {
			return h
		}
		if dir == root || dir == "." || !strings.HasPrefix(dir, root) {
			return ""
		}
		dir = path.Dir(dir)
	}
}

// astroRoutes declares an Astro page's or endpoint's routes. Files and
// directories whose names start with "_" are not routes.
func (f *file) astroRoutes(root string) {
	sub := strings.TrimPrefix(f.rel, root+"/")
	for _, seg := range strings.Split(sub, "/") {
		if strings.HasPrefix(seg, "_") {
			return
		}
	}
	if isAstro(f.rel) {
		sub = strings.TrimSuffix(sub, ".astro")
	} else {
		sub = strings.TrimSuffix(sub, path.Ext(sub))
	}
	if path.Base(sub) == "index" {
		sub = path.Dir(sub)
	}
	var segs []string
	if sub != "." && sub != "" {
		for _, s := range strings.Split(sub, "/") {
			segs = append(segs, routeSegment(s))
		}
	}
	p := lastRest("/" + strings.Join(segs, "/"))
	if isAstro(f.rel) {
		f.routeDef("GET "+p, 1, 1, f.componentUse())
		return
	}
	f.endpoints([]string{p}, astroMethods)
}

// endpoints declares a route for each top-level declaration named by
// methods, referencing it.
func (f *file) endpoints(paths []string, methods map[string]string) {
	names := make([]string, 0, len(methods))
	for n := range methods {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		d := f.topDef(n)
		if d == nil {
			continue
		}
		for _, p := range paths {
			f.routeDef(strings.TrimSpace(methods[n]+" "+p), d.StartLine, d.EndLine, []string{n})
		}
	}
}

// topDef is the file's top-level declaration of that name, or nil.
func (f *file) topDef(name string) *resolve.Def {
	for _, d := range f.mod.Defs {
		if d.Parent == nil && d.Name == name && d.Kind != "route" {
			return d
		}
	}
	return nil
}

// componentUse is the path of a component file's component node, or nil.
func (f *file) componentUse() []string {
	if f.compDef == nil {
		return nil
	}
	return []string{f.compDef.Name}
}

// routeDef declares a server route node, `<file>::route:<qual>`, that
// references target. A route already declared is reused.
func (f *file) routeDef(qual string, from, to int, target []string) *resolve.Def {
	key := f.rel + "::route:" + qual
	for _, d := range f.mod.Defs {
		if d.Key == key {
			return d
		}
	}
	d := &resolve.Def{Key: key, Kind: "route", Name: qual, Qualified: qual, StartLine: from, EndLine: max(to, from), Signature: qual}
	if target != nil {
		d.AddUse(resolve.Use{Path: target, Line: from})
	}
	f.mod.Defs = append(f.mod.Defs, d)
	return d
}
