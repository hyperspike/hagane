package protobuf

import (
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// corpus is every parsed file, with the names they define.
type corpus struct {
	files  []*file // sorted by path
	byPath map[string]*file
	roots  []string // buf include roots
	// types maps a message's or enum's full name to the files defining it.
	types map[string][]*file
	// spaces maps each package and its parent namespaces ("a.b.c" gives
	// "a", "a.b" and "a.b.c") to the files declaring them.
	spaces map[string][]*file
}

func newCorpus() *corpus {
	return &corpus{byPath: map[string]*file{}, types: map[string][]*file{}, spaces: map[string][]*file{}}
}

func (c *corpus) add(f *file) {
	c.files = append(c.files, f)
	c.byPath[f.rel] = f
	for full := range f.types {
		c.types[full] = append(c.types[full], f)
	}
	if f.pkg != "" {
		for s := f.pkg; ; {
			c.spaces[s] = append(c.spaces[s], f)
			i := strings.LastIndexByte(s, '.')
			if i < 0 {
				break
			}
			s = s[:i]
		}
	}
}

func (c *corpus) resolve() {
	for _, f := range c.files {
		c.imports(f)
	}
	for _, f := range c.files {
		c.visibility(f)
	}
	c.packages()
	for _, f := range c.files {
		for _, u := range f.uses {
			full, defs, t := c.lookup(f, u.name, u.scope)
			for _, d := range defs {
				f.edge(u.src, d.types[full], "references", t, u.line)
			}
		}
	}
}

// imports resolves f's imports to corpus files: by the buf include roots
// (extracted), else by unique path suffix (inferred), else to two or three
// suffix matches (ambiguous).
func (c *corpus) imports(f *file) {
	for _, im := range f.imports {
		var hits []string
		for _, r := range c.roots {
			p := path.Join(r, im.path)
			if _, ok := c.byPath[p]; ok && p != f.rel {
				hits = append(hits, p)
			}
		}
		t := certain
		if len(hits) == 0 {
			for _, g := range c.files {
				if g.rel != f.rel && (g.rel == im.path || strings.HasSuffix(g.rel, "/"+im.path)) {
					hits = append(hits, g.rel)
				}
			}
			t = unique
		}
		switch {
		case len(hits) == 0 || len(hits) > maxAmbiguous:
			continue
		case len(hits) > 1:
			t = ambiguous
		}
		for _, h := range hits {
			f.edge(f.rel, h, "imports", t, im.line)
			if prev, ok := f.importTiers[h]; !ok || prev.conf < t.conf {
				f.importTiers[h] = t
			}
			if im.public && !slices.Contains(f.publics, h) {
				f.publics = append(f.publics, h)
			}
		}
	}
}

// visibility is what f sees: itself, its imports, and their public imports
// transitively, each as surely as the weakest import on the way.
func (c *corpus) visibility(f *file) {
	f.visible = map[string]tier{f.rel: certain}
	type step struct {
		rel string
		t   tier
	}
	var queue []step
	for _, h := range sortedKeys(f.importTiers) {
		queue = append(queue, step{h, f.importTiers[h]})
	}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		if prev, ok := f.visible[s.rel]; ok && prev.conf >= s.t.conf {
			continue
		}
		f.visible[s.rel] = s.t
		g := c.byPath[s.rel]
		for _, p := range g.publics {
			queue = append(queue, step{p, weaker(s.t, g.importTiers[p])})
		}
	}
}

// lookup resolves a type name used in f within scope (a full name) by
// protobuf scoping: the first component is looked up in scope, then each
// enclosing scope, and the rest of the name within what it finds. Names
// are looked up among the files f sees, then the whole corpus.
func (c *corpus) lookup(f *file, name, scope string) (string, []*file, tier) {
	if full, ok := c.resolveName(name, scope, func(g *file) bool { _, ok := f.visible[g.rel]; return ok }); ok {
		var defs []*file
		for _, g := range c.types[full] {
			if _, ok := f.visible[g.rel]; ok {
				defs = append(defs, g)
			}
		}
		switch {
		case len(defs) == 1:
			return full, defs, f.visible[defs[0].rel]
		case len(defs) > 1 && len(defs) <= maxAmbiguous:
			return full, defs, ambiguous
		}
		return "", nil, tier{}
	}
	full, ok := c.resolveName(name, scope, func(*file) bool { return true })
	if !ok {
		return "", nil, tier{}
	}
	defs := c.types[full]
	switch {
	case len(defs) == 1:
		return full, defs, unique
	case len(defs) > 1 && len(defs) <= maxAmbiguous:
		return full, defs, ambiguous
	}
	return "", nil, tier{}
}

// resolveName finds the full type name name denotes in scope, among the
// files in sees.
func (c *corpus) resolveName(name, scope string, sees func(*file) bool) (string, bool) {
	if full, ok := strings.CutPrefix(name, "."); ok {
		return full, c.defined(c.types[full], sees)
	}
	first, _, _ := strings.Cut(name, ".")
	for s := scope; ; {
		cand := join(s, first)
		if c.defined(c.types[cand], sees) || c.defined(c.spaces[cand], sees) {
			full := join(s, name)
			// As protoc does, a found first component ends the search.
			return full, c.defined(c.types[full], sees)
		}
		if s == "" {
			return "", false
		}
		if i := strings.LastIndexByte(s, '.'); i >= 0 {
			s = s[:i]
		} else {
			s = ""
		}
	}
}

func (c *corpus) defined(fs []*file, sees func(*file) bool) bool {
	return slices.ContainsFunc(fs, sees)
}

// packages adds a package node per proto package, in the first file (by
// path) that declares it, containing every file that does. Its key is that
// file's directory and the package name ("proto/a/v1::a.v1").
func (c *corpus) packages() {
	byPkg := map[string][]*file{}
	for _, f := range c.files {
		if f.pkg != "" {
			byPkg[f.pkg] = append(byPkg[f.pkg], f)
		}
	}
	for _, pkg := range sortedKeys(byPkg) {
		fs := byPkg[pkg]
		home := fs[0]
		key := path.Dir(home.rel) + "::" + pkg
		summary := ""
		for _, f := range fs {
			if summary = f.summary(f.pkgAt); summary != "" {
				break
			}
		}
		name := pkg
		if i := strings.LastIndexByte(pkg, '.'); i >= 0 {
			name = pkg[i+1:]
		}
		if !home.node(codegraph.Node{Key: key, Kind: "package", Name: name, QualifiedName: pkg,
			Signature: "package " + pkg, Summary: summary}) {
			continue
		}
		for _, f := range fs {
			home.edge(key, f.rel, "contains", certain, 0)
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
