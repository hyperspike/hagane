// Package rust extracts Rust code graphs with tree-sitter.
//
// Keys are file-based: `src/cart.rs::Cart`, `src/cart.rs::inner.helper` for
// an inline module's item, `src/cart.rs::Cart.new` for an inherent method
// and `src/cart.rs::<Cart as Display>.fmt` for a trait implementation's.
//
// Paths resolve through each crate's module tree, built from Cargo.toml
// targets and `mod` declarations (with #[path]): crate::, self::, super::,
// workspace crates by name, and use declarations including lists, renames
// and globs. Other crates (std and dependencies) are outside the corpus;
// paths into the dependencies a package declares link to their
// dependency nodes (deps.go).
// Macro bodies are token trees; calls inside them are recovered from
// `name(` and `path::name(` token patterns.
package rust

import (
	"bytes"
	"context"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/complexity"
	cargo "github.com/hyperspike/hagane/internal/codeboard/extract/manifest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Extractor is the Rust language extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "rust" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, warnings, err := x.ExtractRefs(ctx, opts)
	return files, warnings, err
}

// ExtractRefs implements extract.Linker: client requests link to routes
// and OpenAPI operations, and annotated handlers and models to operations
// and schemas (http.go).
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths, manifests []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool {
		return strings.HasSuffix(name, ".rs") || name == "Cargo.toml"
	}, func(rel string) error {
		if strings.HasSuffix(rel, ".rs") {
			paths = append(paths, rel)
		} else {
			manifests = append(manifests, rel)
		}
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	// Cargo's build output (generated sources included) sits in target/
	// beside a manifest.
	var targets []string
	for _, m := range manifests {
		targets = append(targets, path.Join(path.Dir(m), "target")+"/")
	}
	paths = slices.DeleteFunc(paths, func(p string) bool {
		return slices.ContainsFunc(targets, func(t string) bool { return strings.HasPrefix(p, strings.TrimPrefix(t, "./")) })
	})
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	raws, ok, warnings, err := ts.ParseFiles(ctx, fsys, paths, func(string) *ts.Language { return ts.Rust },
		func(rel string, tree *ts.Tree) *raw {
			r := parseFile(rel, tree)
			complexity.Measure(tree, complexity.Rust, r.mod.Defs)
			return r
		})
	if err != nil {
		return nil, nil, nil, err
	}
	files := map[string]*raw{}
	var order []*raw
	for i, r := range raws {
		if ok[i] {
			files[r.mod.Path] = r
			order = append(order, r)
		}
	}
	resolveRoutes(order)
	t := buildTree(fsys, manifests, files)
	mods := make([]*resolve.Module, 0, len(order))
	var refs []extract.Ref
	for _, r := range order {
		mods = append(mods, t.finish(r))
		refs = append(refs, r.refs...)
	}
	out, w := resolve.Resolve(mods)
	refs = append(refs, t.depRefs(out)...)
	t.markReexports(out)
	return out, refs, append(warnings, w...), nil
}

// raw is a parsed file before module paths are known.
type raw struct {
	mod *resolve.Module
	// web are its routes and mounts, and refs its requests and OpenAPI
	// links (http.go).
	web     webInfo
	refs    []extract.Ref
	uses    []rawUse
	modDecl []modDecl // `mod x;` declarations
	names   map[string]bool
	inline  map[*resolve.Def][]string // inline modules enclosing each declaration
}

type rawUse struct {
	line   int
	local  string
	segs   []string
	star   bool
	inline []string // enclosing inline modules
	pub    bool     // a re-export
}

type modDecl struct {
	name, pathAttr string
	inline         []string
	line           int
	// unsure is set when an attribute other than a literal #[path] may
	// choose the file (cfg_attr(..., path = ...)): a missing file is then
	// not counted as an unresolved import.
	unsure bool
}

// node is a module file's place in its crate's module tree.
type node struct {
	root     string // crate root file
	modPath  []string
	parent   string            // parent module's file
	children map[string]string // child module name -> file
	crate    string            // crate name for qualified names
}

type tree struct {
	nodes  map[string]*node
	crates map[string]string // crate name -> library root
	// rootDir maps a crate root file to its manifest's directory, and
	// deps a manifest directory to the crates it declares (code name to
	// registry name); depUses collects paths into them (deps.go).
	rootDir map[string]string
	deps    map[string]map[string]string
	depUses []depUse
	files   map[string]*raw
	// reexports maps a module file to its `pub use` aliases, as qualified
	// paths (reexports.go).
	reexports map[string][][2]string
}

// buildTree finds crate roots from Cargo manifests (or lib.rs and main.rs
// without one) and follows `mod` declarations.
func buildTree(fsys fs.FS, manifests []string, files map[string]*raw) *tree {
	t := &tree{nodes: map[string]*node{}, crates: map[string]string{}, files: files, rootDir: map[string]string{},
		deps: cargo.CargoCrates(fsys, manifests)}
	type root struct{ file, crate, dir string }
	var roots []root
	dir := ""
	add := func(file, crate string) {
		if files[file] != nil && !slices.ContainsFunc(roots, func(r root) bool { return r.file == file }) {
			roots = append(roots, root{file, crate, dir})
		}
	}
	slices.Sort(manifests)
	for _, m := range manifests {
		b, err := fs.ReadFile(fsys, m)
		if err != nil {
			continue
		}
		man := parseManifest(b)
		if man.name == "" {
			continue
		}
		dir = path.Dir(m)
		crate := strings.ReplaceAll(man.name, "-", "_")
		libName := crate
		if man.libName != "" {
			libName = strings.ReplaceAll(man.libName, "-", "_")
		}
		lib := path.Join(dir, "src/lib.rs")
		if man.libPath != "" {
			lib = path.Join(dir, man.libPath)
		}
		if files[lib] != nil {
			add(lib, libName)
			if _, dup := t.crates[libName]; !dup {
				t.crates[libName] = lib
			}
		}
		add(path.Join(dir, "src/main.rs"), crate)
		add(path.Join(dir, "build.rs"), "build_script")
		for _, b := range man.binPaths {
			add(path.Join(dir, b), crate)
		}
		for rel := range files {
			d, base := path.Dir(rel), path.Base(rel)
			switch {
			case d == path.Join(dir, "src/bin"), d == path.Join(dir, "tests"), d == path.Join(dir, "examples"),
				d == path.Join(dir, "benches"):
				add(rel, strings.TrimSuffix(base, ".rs"))
			case base == "main.rs" && path.Dir(d) == path.Join(dir, "src/bin"):
				add(rel, path.Base(d))
			}
		}
	}
	dir = ""
	// Without a manifest, lib.rs and main.rs are roots.
	var rest []string
	for rel := range files {
		if b := path.Base(rel); b == "lib.rs" || b == "main.rs" {
			rest = append(rest, rel)
		}
	}
	slices.Sort(rest)
	for _, rel := range rest {
		crate := path.Base(path.Dir(rel))
		if crate == "src" {
			crate = path.Base(path.Dir(path.Dir(rel)))
		}
		add(rel, strings.ReplaceAll(crate, "-", "_"))
	}
	slices.SortStableFunc(roots, func(a, b root) int { return strings.Compare(a.file, b.file) })
	for _, r := range roots {
		t.rootDir[r.file] = r.dir
		t.walk(r.file, r.file, r.crate, nil, "")
	}
	// Files outside every module tree are their own roots.
	for rel := range files {
		if t.nodes[rel] == nil {
			t.nodes[rel] = &node{root: rel, children: map[string]string{}}
		}
	}
	return t
}

func (t *tree) walk(file, root, crate string, modPath []string, parent string) {
	if t.nodes[file] != nil {
		return
	}
	n := &node{root: root, modPath: modPath, parent: parent, children: map[string]string{}, crate: crate}
	t.nodes[file] = n
	r := t.files[file]
	// Directory holding this module's child files.
	dir := path.Dir(file)
	if file != root && path.Base(file) != "mod.rs" {
		dir = path.Join(dir, strings.TrimSuffix(path.Base(file), ".rs"))
	}
	for _, md := range r.modDecl {
		var child string
		inlineDir := path.Join(append([]string{dir}, md.inline...)...)
		switch {
		case md.pathAttr != "":
			base := path.Dir(file)
			if len(md.inline) > 0 {
				base = inlineDir
			}
			child = path.Join(base, md.pathAttr)
		case t.files[path.Join(inlineDir, md.name+".rs")] != nil:
			child = path.Join(inlineDir, md.name+".rs")
		default:
			child = path.Join(inlineDir, md.name, "mod.rs")
		}
		if t.files[child] == nil {
			// `mod x;` with no file: rustc would refuse it, so the graph
			// misses a module (codegraph.AttrUnresolvedImports).
			if !md.unsure {
				r.mod.MissingImports = append(r.mod.MissingImports, md.line)
			}
			continue
		}
		if len(md.inline) == 0 {
			n.children[md.name] = child
		}
		t.walk(child, root, crate, append(slices.Clone(modPath), append(slices.Clone(md.inline), md.name)...), file)
	}
}

// head maps a path's leading segments to the module file lookup starts in;
// inline is the path of the inline modules the path appears in. ok is false
// when the head is a name in scope in the file itself.
func (t *tree) head(file string, r *raw, segs []string, inline []string) (from string, rest []string, ok bool) {
	n := t.nodes[file]
	switch segs[0] {
	case "crate", "$crate":
		return n.root, segs[1:], true
	case "self":
		return file, append(slices.Clone(inline), segs[1:]...), true
	case "super":
		k := 0
		for k < len(segs) && segs[k] == "super" {
			k++
		}
		if k <= len(inline) {
			// Up through inline modules, staying in this file.
			return file, append(slices.Clone(inline[:len(inline)-k]), segs[k:]...), true
		}
		cur := file
		for range k - len(inline) {
			if cur = t.nodes[cur].parent; cur == "" {
				return resolve.Extern, nil, true
			}
		}
		return cur, segs[k:], true
	}
	if r.names[segs[0]] {
		return "", segs, false
	}
	if lib, isCrate := t.crates[segs[0]]; isCrate {
		return lib, segs[1:], true
	}
	return resolve.Extern, nil, true
}

// descend follows child modules from a module file.
func (t *tree) descend(from string, rest []string) (string, []string) {
	for len(rest) > 0 && t.nodes[from] != nil {
		child, ok := t.nodes[from].children[rest[0]]
		if !ok {
			break
		}
		from, rest = child, rest[1:]
	}
	return from, rest
}

// finish rewrites a file's paths now that the module tree is known.
// stdCrates are the crates of Rust's standard library.
var stdCrates = map[string]bool{"std": true, "core": true, "alloc": true}

func (t *tree) finish(r *raw) *resolve.Module {
	m := r.mod
	n := t.nodes[m.Path]
	m.Test = m.Test || n.crate != "" && isTestTarget(n.root)
	prefix := n.crate
	for _, s := range n.modPath {
		prefix += "::" + s
	}
	for _, d := range m.Defs {
		// A route's qualified name is its method and path.
		if prefix != "" && d.Kind != "route" && d.Kind != "rpc" {
			d.Qualified = prefix + "::" + d.Qualified
		}
	}
	for name, child := range n.children {
		m.Imports = append(m.Imports, &resolve.Import{Local: name, File: child})
	}
	// Names a `use` binds to a path in a declared crate, for paths in code
	// that start with them (use serde_json::Value; ... Value::from).
	external := map[string][]string{}
	var std extract.StdImports
	defer func() { m.StdImports = std.List() }()
	for _, u := range r.uses {
		if len(u.segs) == 0 {
			continue
		}
		local := u.local
		from, rest, ok := t.head(m.Path, r, u.segs, u.inline)
		if ok && from == resolve.Extern && stdCrates[u.segs[0]] {
			// std::process::Command is std:rust:std/process: the crate
			// and its top module (codegraph.AttrStdImports).
			p := u.segs[0]
			if len(u.segs) > 1 && u.segs[1] != "self" {
				p += "/" + u.segs[1]
			}
			std.Add(p, u.line)
		}
		if ok && from == resolve.Extern {
			t.useDep(m.Path, n, u.segs, u.line, true, false)
			if local != "" && !u.star {
				external[local] = u.segs
			}
		}
		if !ok {
			if child, isMod := n.children[u.segs[0]]; isMod {
				from, rest = child, u.segs[1:]
			} else {
				from, rest = m.Path, u.segs
			}
		}
		if from != resolve.Extern {
			from, rest = t.descend(from, rest)
		} else {
			from = ""
		}
		if u.pub && from != "" {
			t.reexport(m.Path, from, rest, local, u.star)
		}
		switch {
		case u.star:
			if len(rest) == 0 && from != "" {
				m.Imports = append(m.Imports, &resolve.Import{Line: u.line, File: from, Star: true})
			}
		case local != "":
			if from == m.Path && len(rest) == 1 && rest[0] == local {
				continue // `use self::x;` binds x to itself
			}
			m.Imports = append(m.Imports, &resolve.Import{Line: u.line, Local: local, File: from, Names: rest})
		}
	}
	fix := func(from *string, p *[]string, inline []string, line int, call bool) {
		if len(*p) == 0 || *from != "" || (*p)[0] == resolve.Self || (*p)[0] == resolve.Super || (*p)[0] == "" {
			return
		}
		if segs, imported := external[(*p)[0]]; imported {
			// A name a `use` binds to a declared crate's path.
			t.useDep(m.Path, n, append(slices.Clone(segs), (*p)[1:]...), line, false, call)
		}
		if len(*p) == 1 && !r.names[(*p)[0]] {
			return // a local, a prelude name or a generic parameter
		}
		f, rest, ok := t.head(m.Path, r, *p, inline)
		if !ok {
			return
		}
		if f == resolve.Extern {
			if _, imported := external[(*p)[0]]; !imported {
				t.useDep(m.Path, n, *p, line, false, call)
			}
			*from, *p = resolve.Extern, rest
			if len(rest) == 0 {
				*p = []string{"_"}
			}
			return
		}
		f, rest = t.descend(f, rest)
		*from, *p = f, rest
	}
	// fixUse is fix for a use. A method call on a typed local whose type
	// is outside the corpus (key: &dyn rcgen::SigningKey), or named in a
	// way the module tree cannot follow, is a call on an unknown receiver
	// again, matched by the method's name.
	fixUse := func(u *resolve.Use, inline []string) {
		last := ""
		if u.Method && len(u.Path) > 0 {
			last = u.Path[len(u.Path)-1]
		}
		fix(&u.From, &u.Path, inline, u.Line, u.Call)
		if last != "" && u.From == resolve.Extern {
			u.From, u.Path = "", []string{"", last}
		}
	}
	for _, d := range m.Defs {
		inline := r.inline[d]
		for i := range d.Uses {
			fixUse(&d.Uses[i], inline)
		}
		for i := range d.Bases {
			fix(&d.Bases[i].From, &d.Bases[i].Path, inline, d.Bases[i].Line, false)
		}
		if d.ImplOf != nil {
			fix(&d.ImplOf.From, &d.ImplOf.Path, inline, d.ImplOf.Line, false)
		}
		if d.ImplTrait != nil {
			fix(&d.ImplTrait.From, &d.ImplTrait.Path, inline, d.ImplTrait.Line, false)
		}
	}
	for i := range m.Uses {
		fixUse(&m.Uses[i], nil)
	}
	return m
}

// stripTOMLComment drops a # comment outside quoted strings.
func stripTOMLComment(ln string) string {
	var quote byte
	for i := 0; i < len(ln); i++ {
		switch c := ln[i]; {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#':
			return ln[:i]
		}
	}
	return ln
}

func isTestTarget(root string) bool {
	return path.Base(path.Dir(root)) == "tests" || path.Base(path.Dir(root)) == "benches"
}

type manifest struct {
	name, libName, libPath string
	binPaths               []string
}

// parseManifest reads the few Cargo.toml keys module trees need.
func parseManifest(b []byte) manifest {
	var m manifest
	section := ""
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(stripTOMLComment(ln))
		if strings.HasPrefix(ln, "[") {
			section = strings.Trim(ln, "[] ")
			continue
		}
		k, v, ok := strings.Cut(ln, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`)
		switch {
		case section == "package" && k == "name":
			m.name = v
		case section == "lib" && k == "name":
			m.libName = v
		case section == "lib" && k == "path":
			m.libPath = v
		case section == "bin" && k == "path":
			m.binPaths = append(m.binPaths, v)
		}
	}
	return m
}

// parser state for one file.
type file struct {
	rel  string
	r    *raw
	tree *ts.Tree
	web  *webInfo
	// generatedModels: progenitor or openapi-generator wrote the file.
	generatedModels bool
	// typed are the stated types of the locals of the function being read
	// (typedLocals).
	typed map[string][]string
	// pubUse is set while reading a `pub use` declaration.
	pubUse bool
}

func parseFile(rel string, tree *ts.Tree) *raw {
	src := tree.Source()
	r := &raw{mod: &resolve.Module{Path: rel, Language: "rust", Lines: lineCount(src), Generated: extract.IsGenerated(src)}, names: map[string]bool{},
		inline: map[*resolve.Def][]string{}}
	f := &file{rel: rel, r: r, tree: tree, web: &r.web, generatedModels: genModels.Match(src[:min(len(src), 512)])}
	root := tree.Root()
	r.mod.Summary = innerDoc(root)
	r.mod.Test = slices.Contains(strings.Split(path.Dir(rel), "/"), "tests")
	f.items(root, nil, nil)
	f.calls(root)
	f.grpc(root, src)
	root.Walk(func(n ts.Node) bool {
		if k := n.Kind(); k == "line_comment" || k == "block_comment" {
			if !isDoc(n.Text()) {
				r.mod.Comments = append(r.mod.Comments, resolve.Comment{Line: n.StartLine(), Pos: n.StartByte(), Text: n.Text()})
			}
			return false
		}
		if k := n.Kind(); k == "call_expression" || k == "macro_invocation" {
			envAccess(r.mod, n)
		}
		return true
	})
	for _, d := range r.mod.Defs {
		r.names[d.Name] = true
	}
	for _, u := range r.uses {
		if u.local != "" {
			r.names[u.local] = true
		}
	}
	for _, md := range r.modDecl {
		r.names[md.name] = true
	}
	r.mod.Compact()
	return r
}

// items handles a source file, inline module or block of items. scope is
// the enclosing inline module; inline its path.
func (f *file) items(n ts.Node, scope *resolve.Def, inline []string) {
	var attrs []ts.Node
	for _, it := range n.NamedChildren() {
		if it.Kind() == "attribute_item" {
			attrs = append(attrs, it)
			continue
		}
		before := len(f.r.mod.Defs)
		f.item(it, scope, inline, attrs)
		for _, d := range f.r.mod.Defs[before:] {
			if _, set := f.r.inline[d]; !set {
				f.r.inline[d] = inline
			}
		}
		attrs = nil
	}
}

func (f *file) item(it ts.Node, scope *resolve.Def, inline []string, attrs []ts.Node) {
	switch it.Kind() {
	case "function_item", "function_signature_item":
		d := f.def(it, scope, "function", it.ChildByField("name").Text(), ts.Node{})
		if d != nil {
			f.function(it, d)
			f.attrRoutes(d, attrs)
			testFn(d, attrs)
		}
	case "struct_item", "union_item":
		if d := f.def(it, scope, "struct", it.ChildByField("name").Text(), it.ChildByField("body")); d != nil {
			f.attrRoutes(d, attrs)
			f.uses(it.ChildByField("type_parameters"), d)
			f.uses(it.ChildByField("body"), d)
			f.fields(it.ChildByField("body"), d)
		}
	case "enum_item":
		if d := f.def(it, scope, "enum", it.ChildByField("name").Text(), it.ChildByField("body")); d != nil {
			f.attrRoutes(d, attrs)
			f.uses(it.ChildByField("type_parameters"), d)
			f.uses(it.ChildByField("body"), d)
			for _, v := range it.ChildByField("body").NamedChildren() {
				if v.Kind() != "enum_variant" {
					continue
				}
				if vd := f.def(v, d, resolve.EnumMemberKind, v.ChildByField("name").Text(), ts.Node{}); vd != nil {
					f.uses(v.ChildByField("body"), vd)
					f.uses(v.ChildByField("value"), vd)
				}
			}
		}
	case "trait_item":
		d := f.def(it, scope, "trait", it.ChildByField("name").Text(), it.ChildByField("body"))
		if d == nil {
			return
		}
		if b := it.ChildByField("bounds"); !b.IsNull() {
			for _, x := range b.NamedChildren() {
				if p := typePath(x); p != nil {
					d.Bases = append(d.Bases, resolve.Ref{Path: p, Line: x.StartLine(), Kind: "inherits"})
				}
			}
		}
		iface, proxy := dbusInterface(attrs)
		if proxy && iface != "" {
			f.dbusProxies(it, scope, d)
		}
		var mattrs []ts.Node
		for _, m := range it.ChildByField("body").NamedChildren() {
			switch m.Kind() {
			case "attribute_item":
				mattrs = append(mattrs, m)
				continue
			case "function_item", "function_signature_item":
				if md := f.def(m, d, "method", m.ChildByField("name").Text(), ts.Node{}); md != nil {
					f.function(m, md)
					if proxy && iface != "" {
						f.dbusCall(iface, md, mattrs)
					}
				}
			default:
				f.uses(m, d)
			}
			mattrs = nil
		}
	case "impl_item":
		f.impl(it, scope, attrs)
	case "mod_item":
		name := it.ChildByField("name").Text()
		body := it.ChildByField("body")
		if body.IsNull() {
			pa := pathAttr(attrs)
			unsure := pa == "" && slices.ContainsFunc(attrs, func(a ts.Node) bool { return strings.Contains(a.Text(), "path") })
			f.r.modDecl = append(f.r.modDecl, modDecl{name: name, pathAttr: pa, inline: inline, line: it.StartLine(), unsure: unsure})
			return
		}
		d := f.def(it, scope, "module", name, body)
		if d == nil {
			return
		}
		d.Scope = true
		d.Signature = "mod " + name
		f.items(body, d, append(slices.Clone(inline), name))
	case "use_declaration":
		// `pub use` re-exports: a dependency's public paths go through
		// them (serde_json::Value is value::Value), reexports.go.
		f.pubUse = it.ChildOfKind("visibility_modifier").Text() == "pub"
		f.use(it.ChildByField("argument"), nil, it.StartLine(), inline)
		f.pubUse = false
	case "const_item", "static_item":
		kind := "constant"
		if it.Kind() == "static_item" {
			kind = "variable"
		}
		if d := f.def(it, scope, kind, it.ChildByField("name").Text(), it.ChildByField("value")); d != nil {
			f.uses(it.ChildByField("type"), d)
			f.uses(it.ChildByField("value"), d)
		}
	case "type_item":
		if d := f.def(it, scope, "type_alias", it.ChildByField("name").Text(), ts.Node{}); d != nil {
			f.uses(it.ChildByField("type"), d)
		}
	case "macro_definition":
		if d := f.def(it, scope, "macro", it.ChildByField("name").Text(), ts.Node{}); d != nil {
			d.Signature = "macro_rules! " + d.Name
		}
	case "foreign_mod_item":
		if b := it.ChildByField("body"); !b.IsNull() {
			f.items(b, scope, inline)
		}
	case "line_comment", "block_comment", "extern_crate_declaration":
	default:
		f.uses(it, scope)
	}
}

// def records an item; body bounds its signature (the text before it).
func (f *file) def(n ts.Node, parent *resolve.Def, kind, name string, body ts.Node) *resolve.Def {
	if name == "" {
		return nil
	}
	member := name
	qualified := name
	if parent != nil {
		member = strings.TrimPrefix(parent.Key, f.rel+"::") + "." + name
		qualified = parent.Qualified + "::" + name
	}
	d := &resolve.Def{Key: f.rel + "::" + member, Kind: kind, Name: name, Qualified: qualified,
		StartLine: n.StartLine(), EndLine: n.EndLine(), Signature: signature(n, body), Parent: parent,
		SpanStart: n.StartByte(), SpanEnd: n.EndByte()}
	if doc, start := outerDoc(n); doc != "" {
		d.Summary, d.SpanStart = doc, start
	}
	f.r.mod.Defs = append(f.r.mod.Defs, d)
	return d
}

// fields records a struct's named fields. Their types also count as uses
// of the struct, which is what depends on them.
func (f *file) fields(body ts.Node, d *resolve.Def) {
	if body.Kind() != "field_declaration_list" {
		return // tuple and unit structs have no named fields
	}
	for _, fd := range body.NamedChildren() {
		if fd.Kind() != "field_declaration" {
			continue
		}
		if x := f.def(fd, d, resolve.FieldKind, fd.ChildByField("name").Text(), ts.Node{}); x != nil {
			t := fd.ChildByField("type")
			f.uses(t, x)
			// The type paths through the field continue in: d.flags.resolve().
			if p := typePath(derefType(t)); p != nil && p[0] != resolve.Self {
				x.Type = &resolve.Ref{Path: p, Line: t.StartLine()}
			}
		}
	}
}

func (f *file) function(n ts.Node, d *resolve.Def) {
	d.Signature = signature(n, n.ChildByField("body"))
	outer := f.typed
	f.typed = typedLocals(n)
	defer func() { f.typed = outer }()
	for _, field := range []string{"type_parameters", "parameters", "return_type", "body"} {
		f.uses(n.ChildByField(field), d)
	}
	for _, c := range n.Children() {
		if c.Kind() == "where_clause" {
			f.uses(c, d)
		}
	}
}

// impl records an impl block's methods against their type and trait.
func (f *file) impl(it ts.Node, scope *resolve.Def, attrs []ts.Node) {
	iface, proxy := dbusInterface(attrs)
	if proxy {
		iface = ""
	}
	// impl Trait for Arc<App>: the methods are App's, as calls through
	// an Arc reach them.
	typ := typePath(derefType(it.ChildByField("type")))
	if typ == nil {
		return
	}
	self := typ[len(typ)-1]
	of := &resolve.Ref{Path: typ, Line: it.ChildByField("type").StartLine()}
	var trait *resolve.Ref
	owner := self
	if tr := it.ChildByField("trait"); !tr.IsNull() {
		if p := typePath(tr); p != nil {
			trait = &resolve.Ref{Path: p, Line: tr.StartLine()}
		}
		owner = "<" + self + " as " + resolve.Flatten(tr.Text()) + ">"
	}
	prefix := ""
	qprefix := ""
	if scope != nil {
		prefix = strings.TrimPrefix(scope.Key, f.rel+"::") + "."
		qprefix = scope.Qualified + "::"
	}
	var mattrs []ts.Node
	for _, m := range it.ChildByField("body").NamedChildren() {
		if m.Kind() == "attribute_item" {
			mattrs = append(mattrs, m)
			continue
		}
		attrs := mattrs
		mattrs = nil
		switch m.Kind() {
		case "function_item":
			name := m.ChildByField("name").Text()
			if name == "" {
				continue
			}
			// No Parent: an impl's methods are members of the type (attached
			// by the resolver through ImplOf), not of an enclosing module.
			d := &resolve.Def{Key: f.rel + "::" + prefix + owner + "." + name, Kind: "method", Name: name,
				Qualified: qprefix + owner + "::" + name, StartLine: m.StartLine(), EndLine: m.EndLine(),
				SpanStart: m.StartByte(), SpanEnd: m.EndByte(), ImplOf: of, ImplTrait: trait}
			if doc, start := outerDoc(m); doc != "" {
				d.Summary, d.SpanStart = doc, start
			}
			f.r.mod.Defs = append(f.r.mod.Defs, d)
			f.function(m, d)
			if iface != "" {
				f.dbusServe(iface, d, attrs)
			}
		default:
			if scope != nil {
				f.uses(m, scope)
			}
		}
	}
}

// use flattens a use tree into raw imports.
func (f *file) use(n ts.Node, prefix []string, line int, inline []string) {
	add := func(local string, segs []string, star bool) {
		f.r.uses = append(f.r.uses, rawUse{line: line, local: local, segs: segs, star: star, inline: inline, pub: f.pubUse})
	}
	switch n.Kind() {
	case "identifier", "crate", "self", "super", "metavariable":
		segs := append(slices.Clone(prefix), n.Text())
		if n.Kind() == "self" && len(prefix) > 0 {
			// use a::b::{self}: binds b to the module.
			add(prefix[len(prefix)-1], slices.Clone(prefix), false)
			return
		}
		add(n.Text(), segs, false)
	case "scoped_identifier":
		segs := append(slices.Clone(prefix), pathSegs(n)...)
		last := segs[len(segs)-1]
		if last == "self" && len(segs) > 1 {
			segs = segs[:len(segs)-1]
			last = segs[len(segs)-1]
		}
		add(last, segs, false)
	case "use_as_clause":
		segs := append(slices.Clone(prefix), pathSegs(n.ChildByField("path"))...)
		if alias := n.ChildByField("alias").Text(); alias != "_" {
			if len(segs) > 1 && segs[len(segs)-1] == "self" {
				segs = segs[:len(segs)-1]
			}
			add(alias, segs, false)
		}
	case "use_wildcard":
		var segs []string
		for _, c := range n.NamedChildren() {
			segs = append(segs, pathSegs(c)...)
		}
		add("", append(slices.Clone(prefix), segs...), true)
	case "scoped_use_list":
		p := prefix
		if pp := n.ChildByField("path"); !pp.IsNull() {
			p = append(slices.Clone(prefix), pathSegs(pp)...)
		}
		f.use(n.ChildByField("list"), p, line, inline)
	case "use_list":
		for _, c := range n.NamedChildren() {
			f.use(c, prefix, line, inline)
		}
	}
}

// commonMethods are standard-library method names. Calls to them on
// receivers of unknown type are not matched to corpus methods by name:
// nearly every such call is the standard one.
var commonMethods = map[string]bool{}

func init() {
	for _, m := range strings.Fields(`as_bytes as_mut as_ref as_slice as_str borrow borrow_mut chars clear clone
		cloned collect contains contains_key copied count default drain entry eq extend filter filter_map find
		first flat_map flatten fmt fold from get get_mut hash insert into into_iter is_empty is_none is_some
		iter iter_mut join keys last len lock map map_err next ok ok_or or_insert parse partial_cmp pop push
		push_str read remove replace retain rev send skip sort sort_by split starts_with take to_lowercase
		to_owned to_string to_uppercase to_vec trim try_from try_into unwrap unwrap_or unwrap_or_default
		unwrap_or_else values with_capacity write zip expect and_then cmp ends_with min max any all position
		sum enumerate chain step_by windows chunks as_ptr as_mut_ptr split_at split_at_mut try_clone set_len
		wait notify_one notify_all spawn load store swap fetch_add fetch_sub compare_exchange capacity reserve
		truncate extend_from_slice copy_from_slice clone_from_slice fill resize lines bytes checked_add
		checked_sub checked_mul saturating_add saturating_sub wrapping_add wrapping_sub as_raw_fd into_raw_fd
		read_exact write_all flush seek recv try_recv try_send poll block_on await_holding is_ok is_err err
		map_or map_or_else unwrap_err as_deref as_deref_mut get_or_insert_with or_else or filter_map skip_while
		take_while peekable peek last_mut first_mut split_off append dedup binary_search contains_key
		get_or_default upgrade downgrade strong_count`) {
		commonMethods[m] = true
	}
}

// uses records calls and references in n for d (the file when d is nil).
func (f *file) uses(n ts.Node, d *resolve.Def) {
	if n.IsNull() {
		return
	}
	add := func(u resolve.Use) {
		if d == nil {
			f.r.mod.AddUse(u)
		} else {
			d.AddUse(u)
		}
	}
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "call_expression":
			fn := x.ChildByField("function")
			if fn.Kind() == "generic_function" {
				f.uses(fn.ChildByField("type_arguments"), d)
				fn = fn.ChildByField("function")
			}
			switch fn.Kind() {
			case "identifier", "scoped_identifier", "self":
				if p := exprPath(fn); p != nil {
					add(resolve.Use{Path: p, Line: fn.StartLine(), Call: true})
				}
				if fn.Kind() == "scoped_identifier" {
					f.uses(fn.ChildByField("path").ChildByField("type_arguments"), d)
				}
			case "field_expression":
				f.method(fn, add, d)
			default:
				f.uses(fn, d)
			}
			f.uses(x.ChildByField("arguments"), d)
			return false
		case "macro_invocation":
			if p := exprPath(x.ChildByField("macro")); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine(), Call: true})
			}
			for _, tt := range x.Children() {
				if tt.Kind() == "token_tree" {
					f.tokenCalls(tt, add)
				}
			}
			return false
		case "field_expression":
			// A field read or write: of self, a field of the enclosing type;
			// otherwise only the receiver can name anything.
			if v := x.ChildByField("value"); v.Kind() == "self" {
				if name := x.ChildByField("field"); name.Kind() == "field_identifier" {
					add(resolve.Use{Path: []string{resolve.Self, name.Text()}, Line: x.StartLine()})
				}
				return false
			}
			f.uses(x.ChildByField("value"), d)
			return false
		case "scoped_identifier":
			if p := exprPath(x); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			return false
		case "identifier":
			add(resolve.Use{Path: []string{x.Text()}, Line: x.StartLine()})
			return false
		case "type_identifier":
			add(resolve.Use{Path: []string{x.Text()}, Line: x.StartLine()})
			return false
		case "scoped_type_identifier":
			if p := typePath(x); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			f.uses(x.ChildByField("path").ChildByField("type_arguments"), d)
			return false
		case "struct_expression":
			p := typePath(x.ChildByField("name"))
			if p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			for _, fi := range x.ChildByField("body").NamedChildren() {
				var name ts.Node
				switch fi.Kind() {
				case "field_initializer":
					name = fi.ChildByField("field")
				case "shorthand_field_initializer":
					name = fi.NamedChildren()[0]
				}
				if p != nil && !name.IsNull() && (name.Kind() == "field_identifier" || name.Kind() == "identifier") {
					add(resolve.Use{Path: append(slices.Clone(p), name.Text()), Line: fi.StartLine(), Field: true})
				}
			}
			f.uses(x.ChildByField("body"), d)
			return false
		case "let_declaration", "parameter", "match_arm", "for_expression", "let_condition":
			// Bindings are locals: only the types and paths in the pattern
			// count.
			for _, c := range x.Children() {
				if c.Field() == "pattern" {
					f.pattern(c, add, d)
				} else {
					f.uses(c, d)
				}
			}
			return false
		case "closure_parameters":
			f.pattern(x, add, d)
			return false
		case "self_parameter":
			return false
		case "field_identifier", "shorthand_field_identifier", "lifetime", "primitive_type", "string_literal",
			"raw_string_literal", "char_literal", "line_comment", "block_comment", "attribute_item",
			"inner_attribute_item", "label":
			return false
		}
		return true
	})
}

// pattern records only the types and paths a pattern names; its bindings
// are locals.
func (f *file) pattern(n ts.Node, add func(resolve.Use), d *resolve.Def) {
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "scoped_identifier":
			if p := exprPath(x); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			return false
		case "type_identifier", "scoped_type_identifier":
			if p := typePath(x); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			return false
		case "tuple_struct_pattern", "struct_pattern":
			if p := typePath(x.ChildByField("type")); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			for _, c := range x.NamedChildren() {
				if c.Field() != "type" {
					f.pattern(c, add, d)
				}
			}
			return false
		case "type_annotation", "closure_expression":
			f.uses(x, d)
			return false
		}
		if t := x.Field(); t == "type" || t == "value" || t == "body" || t == "condition" {
			f.uses(x, d)
			return false
		}
		return true
	})
}

// method records a method call through a field expression.
func (f *file) method(fn ts.Node, add func(resolve.Use), d *resolve.Def) {
	name := fn.ChildByField("field").Text()
	recv := fn.ChildByField("value")
	if recv.Kind() == "self" {
		add(resolve.Use{Path: []string{resolve.Self, name}, Line: fn.StartLine(), Call: true})
		return
	}
	f.uses(recv, d)
	if commonMethods[name] {
		return
	}
	// A receiver rooted at a local of a stated type, through fields:
	// backend.status() with backend: &dyn Backend, cli.flags.resolve().
	// Method keeps the name match should the type not have it.
	var fields []string
	for recv.Kind() == "field_expression" && recv.ChildByField("field").Kind() == "field_identifier" {
		fields = append([]string{recv.ChildByField("field").Text()}, fields...)
		recv = recv.ChildByField("value")
	}
	if recv.Kind() == "identifier" {
		if t := f.typed[recv.Text()]; t != nil {
			p := append(append(slices.Clone(t), fields...), name)
			add(resolve.Use{Path: p, Line: fn.StartLine(), Call: true, Method: true})
			return
		}
	}
	add(resolve.Use{Path: []string{"", name}, Line: fn.StartLine(), Call: true})
}

// derefs are the smart pointers whose methods are their contents': a call
// on an Arc<App> reaches App's methods.
var derefs = map[string]bool{"Arc": true, "Rc": true, "Box": true}

// derefType strips references and smart pointers from a type.
func derefType(t ts.Node) ts.Node {
	for {
		switch t.Kind() {
		case "reference_type", "pointer_type":
			t = t.ChildByField("type")
			continue
		case "generic_type":
			if p := typePath(t.ChildByField("type")); len(p) > 0 && derefs[p[len(p)-1]] {
				if args := t.ChildByField("type_arguments").NamedChildren(); len(args) == 1 {
					t = args[0]
					continue
				}
			}
		}
		return t
	}
}

// typedLocals are the locals of function n whose type is stated, by name:
// a parameter's type (through references and smart pointers; dyn Trait
// and impl Trait as the trait; a type parameter as its first bound), a
// let's type annotation, or a let initialised by T::f(...) or T { ... }
// (through ?, .await, .unwrap() and .expect()). Scoping is not modelled:
// a name bound elsewhere in n without that type has none.
func typedLocals(n ts.Node) map[string][]string {
	bounds := map[string][]string{}
	for _, tp := range n.ChildByField("type_parameters").NamedChildren() {
		if tp.Kind() != "type_parameter" {
			continue
		}
		name := tp.ChildByField("name").Text()
		if bs := tp.ChildByField("bounds").NamedChildren(); len(bs) > 0 {
			if p := typePath(bs[0]); p != nil {
				bounds[name] = p
			}
		}
	}
	stated := func(t ts.Node) []string {
		t = derefType(t)
		if k := t.Kind(); k == "dynamic_type" || k == "abstract_type" {
			t = t.ChildByField("trait")
		}
		p := typePath(t)
		if len(p) == 1 && bounds[p[0]] != nil {
			return bounds[p[0]]
		}
		if len(p) == 0 || p[0] == resolve.Self {
			return nil
		}
		return p
	}
	initial := func(v ts.Node) []string {
		for {
			switch v.Kind() {
			case "try_expression", "await_expression", "parenthesized_expression":
				if kids := v.NamedChildren(); len(kids) > 0 {
					v = kids[0]
					continue
				}
			case "call_expression":
				fn := v.ChildByField("function")
				if fn.Kind() == "field_expression" {
					if m := fn.ChildByField("field").Text(); m == "unwrap" || m == "expect" {
						v = fn.ChildByField("value")
						continue
					}
					return nil
				}
				if fn.Kind() == "scoped_identifier" {
					if p := pathSegs(fn); len(p) >= 2 && isTypeName(p[len(p)-2]) {
						return p[:len(p)-1]
					}
				}
			case "struct_expression":
				if p := typePath(v.ChildByField("name")); len(p) > 0 && p[0] != resolve.Self {
					return p
				}
			}
			return nil
		}
	}
	typed := map[string][]string{}
	untyped := map[string]bool{}
	bind := func(name string, p []string) {
		if q, ok := typed[name]; p == nil || ok && !slices.Equal(p, q) {
			untyped[name] = true
			return
		}
		typed[name] = p
	}
	// names binds every identifier a pattern binds, without a type.
	names := func(x ts.Node) {
		x.Walk(func(y ts.Node) bool {
			if y.Kind() == "identifier" && y.Field() != "type" && y.Field() != "path" {
				bind(y.Text(), nil)
			}
			return y.Kind() != "scoped_identifier"
		})
	}
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "parameter", "let_declaration":
			pat := x.ChildByField("pattern")
			if pat.Kind() != "identifier" {
				names(pat)
				return true
			}
			var p []string
			if t := x.ChildByField("type"); !t.IsNull() {
				p = stated(t)
			} else if x.Kind() == "let_declaration" {
				p = initial(x.ChildByField("value"))
			}
			bind(pat.Text(), p)
		case "let_condition", "match_arm", "for_expression", "closure_parameters":
			if pat := x.ChildByField("pattern"); !pat.IsNull() {
				names(pat)
			} else if x.Kind() == "closure_parameters" {
				names(x)
			}
		}
		return true
	})
	for name := range untyped {
		delete(typed, name)
	}
	return typed
}

// isTypeName: Rust types are UpperCamelCase.
func isTypeName(s string) bool { return s != "" && s[0] >= 'A' && s[0] <= 'Z' }

// tokenCalls recovers calls inside a macro's token tree: `name(` and
// `a::b::name(`.
func (f *file) tokenCalls(tt ts.Node, add func(resolve.Use)) {
	kids := tt.Children()
	for i, c := range kids {
		switch c.Kind() {
		case "token_tree":
			if c.FirstChild().Kind() == "(" && i > 0 && kids[i-1].Kind() == "identifier" {
				p := []string{kids[i-1].Text()}
				for j := i - 2; j >= 1 && kids[j].Kind() == "::" && (kids[j-1].Kind() == "identifier" ||
					kids[j-1].Kind() == "crate" || kids[j-1].Kind() == "self" || kids[j-1].Kind() == "super"); j -= 2 {
					p = append([]string{kids[j-1].Text()}, p...)
				}
				if i >= 3 && kids[i-2].Kind() == "." && kids[i-3].Kind() == "self" {
					add(resolve.Use{Path: []string{resolve.Self, p[len(p)-1]}, Line: c.StartLine(), Call: true})
				} else if i >= 2 && kids[i-2].Kind() == "." {
					if !commonMethods[p[len(p)-1]] {
						add(resolve.Use{Path: []string{"", p[len(p)-1]}, Line: c.StartLine(), Call: true})
					}
				} else {
					if p[0] == "Self" {
						p[0] = resolve.Self
					}
					add(resolve.Use{Path: p, Line: c.StartLine(), Call: true})
				}
			}
			f.tokenCalls(c, add)
		}
	}
}

// exprPath is the path of an expression path (a::b::c, Self::x); nil for
// anything else.
func exprPath(n ts.Node) []string {
	switch n.Kind() {
	case "identifier", "crate", "super", "metavariable":
		return []string{n.Text()}
	case "self":
		return []string{"self"}
	case "scoped_identifier":
		segs := pathSegs(n)
		if segs == nil {
			return nil
		}
		if segs[0] == "Self" {
			segs[0] = resolve.Self
		}
		return segs
	}
	return nil
}

// pathSegs splits a scoped path; generic arguments are dropped.
func pathSegs(n ts.Node) []string {
	switch n.Kind() {
	case "identifier", "crate", "super", "self", "metavariable", "type_identifier":
		return []string{n.Text()}
	case "scoped_identifier", "scoped_type_identifier":
		name := n.ChildByField("name").Text()
		p := n.ChildByField("path")
		if p.IsNull() {
			return []string{name} // ::name
		}
		prefix := pathSegs(p)
		if prefix == nil {
			return nil
		}
		return append(prefix, name)
	case "generic_type":
		return pathSegs(n.ChildByField("type"))
	case "bracketed_type", "qualified_type":
		return nil
	}
	return nil
}

// typePath is the path a type names, without references, generics or
// pointers.
func typePath(n ts.Node) []string {
	switch n.Kind() {
	case "type_identifier":
		if n.Text() == "Self" {
			return []string{resolve.Self}
		}
		return []string{n.Text()}
	case "scoped_type_identifier", "scoped_identifier":
		return pathSegs(n)
	case "generic_type":
		return typePath(n.ChildByField("type"))
	case "reference_type", "pointer_type":
		return typePath(n.ChildByField("type"))
	}
	return nil
}

// signature is an item's text up to its body, without attributes.
func signature(n, body ts.Node) string {
	s := n.Text()
	if !body.IsNull() && body.StartByte() > n.StartByte() {
		s = s[:body.StartByte()-n.StartByte()]
	}
	return resolve.Flatten(strings.TrimRight(strings.TrimSpace(s), ";"))
}

// outerDoc is the /// or /** documentation directly above n, and where it
// starts.
func outerDoc(n ts.Node) (string, int) {
	var docs []ts.Node
	expect := n.StartLine() - 1
	var sibs []ts.Node
	for c := n.Parent().FirstChild(); !c.IsNull() && c.StartByte() < n.StartByte(); c = c.NextSibling() {
		sibs = append(sibs, c)
	}
	for i := len(sibs) - 1; i >= 0; i-- {
		c := sibs[i]
		if c.Kind() == "attribute_item" && c.EndLine() >= expect {
			expect = c.StartLine() - 1
			continue
		}
		if (c.Kind() == "line_comment" || c.Kind() == "block_comment") && isOuterDoc(c.Text()) && c.EndLine() >= expect {
			docs = append([]ts.Node{c}, docs...)
			expect = c.StartLine() - 1
			continue
		}
		break
	}
	if len(docs) == 0 {
		return "", 0
	}
	var lines []string
	for _, c := range docs {
		lines = append(lines, resolve.CleanComment(c.Text()))
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), docs[0].StartByte()
}

// innerDoc is a file's leading //! or /*! documentation.
func innerDoc(root ts.Node) string {
	var lines []string
	for _, c := range root.Children() {
		k := c.Kind()
		if k != "line_comment" && k != "block_comment" {
			if k == "inner_attribute_item" {
				continue
			}
			break
		}
		t := c.Text()
		if strings.HasPrefix(t, "//!") || strings.HasPrefix(t, "/*!") {
			lines = append(lines, resolve.CleanComment(t))
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func isOuterDoc(t string) bool {
	return strings.HasPrefix(t, "///") && !strings.HasPrefix(t, "////") || strings.HasPrefix(t, "/**") && !strings.HasPrefix(t, "/**/")
}

func isDoc(t string) bool {
	return isOuterDoc(t) || strings.HasPrefix(t, "//!") || strings.HasPrefix(t, "/*!")
}

// pathAttr is the value of a #[path = "..."] attribute.
func pathAttr(attrs []ts.Node) string {
	for _, a := range attrs {
		t := strings.ReplaceAll(a.Text(), " ", "")
		if strings.HasPrefix(t, `#[path="`) && strings.HasSuffix(t, `"]`) {
			return strings.TrimSuffix(strings.TrimPrefix(t, `#[path="`), `"]`)
		}
	}
	return ""
}

func lineCount(src []byte) int {
	n := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		n++
	}
	return n
}

// Environment access: std::env functions called with a string literal
// first, and env!/option_env! with a string literal.
var envCalls = map[string]bool{ // true: the call sets the variable
	"std::env::var": false, "env::var": false, "std::env::var_os": false, "env::var_os": false,
	"std::env::set_var": true, "env::set_var": true, "std::env::remove_var": true, "env::remove_var": true,
}

func envAccess(m *resolve.Module, n ts.Node) {
	var lit ts.Node
	sets := false
	switch n.Kind() {
	case "call_expression":
		s, ok := envCalls[strings.Join(strings.Fields(n.ChildByField("function").Text()), "")]
		if !ok {
			return
		}
		if args := n.ChildByField("arguments").NamedChildren(); len(args) > 0 {
			lit, sets = args[0], s
		}
	case "macro_invocation":
		switch strings.TrimPrefix(n.ChildByField("macro").Text(), "std::") {
		case "env", "option_env":
		default:
			return
		}
		if tt := n.ChildOfKind("token_tree"); !tt.IsNull() {
			if c := tt.NamedChildren(); len(c) > 0 {
				lit = c[0]
			}
		}
	}
	if lit.IsNull() || lit.Kind() != "string_literal" {
		return
	}
	var b strings.Builder
	for _, c := range lit.NamedChildren() {
		if c.Kind() != "string_content" {
			return // escapes: not a plain name
		}
		b.WriteString(c.Text())
	}
	m.AddEnv(b.String(), n.StartLine(), sets)
}
