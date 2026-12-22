// Package swift extracts Swift code graphs with tree-sitter.
//
// Keys are file-based: `Sources/Shop/Cart.swift::Cart`,
// `Sources/Shop/Cart.swift::Cart.add` for a member, and the same form for an
// extension's members (`Sources/Shop/Cart+Codable.swift::Cart.encode`),
// which the resolver attaches to the extended type wherever it is declared.
//
// Every file of a Swift module sees the module's top-level declarations
// without importing them, so files are grouped into modules first: SwiftPM
// targets from each Package.swift (declared targets with their paths, plus
// every directory under Sources/, Tests/ and Plugins/), then, for other files, the
// directories beside an Xcode project, then a file's top-level directory.
// Each module is a `module` node keyed by its directory, and `import M` is
// an `imports` edge from the file to it. Modules outside the corpus (the SDK
// and dependencies) are bound, so names through them get no fallback.
//
// Inside a type, a bare name may be a member (implicit self); locals
// (parameters, bindings, closure parameters) are kept apart so they do not
// match members of the same name.
package swift

import (
	"bytes"
	"context"
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/complexity"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Extractor is the Swift language extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "swift" }

const (
	manifestName = "Package.swift"
	xcodeProject = ".xcodeproj/project.pbxproj"
)

// isManifest reports a SwiftPM manifest, including the version-specific
// Package@swift-5.9.swift form.
func isManifest(rel string) bool {
	b := path.Base(rel)
	return b == manifestName || strings.HasPrefix(b, "Package@swift-") && strings.HasSuffix(b, ".swift")
}

// Extract implements extract.Extractor.
func (e Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, warnings, err := e.ExtractRefs(ctx, opts)
	return files, warnings, err
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths, projects []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool {
		return strings.HasSuffix(name, ".swift") || name == "project.pbxproj"
	}, func(rel string) error {
		switch {
		case strings.HasSuffix(rel, ".swift"):
			paths = append(paths, rel)
		case strings.HasSuffix(rel, xcodeProject):
			projects = append(projects, path.Dir(strings.TrimSuffix(rel, xcodeProject)))
		}
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	// SwiftPM's build output (.build) is hidden and so already skipped.
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	raws, ok, warnings, err := ts.ParseFiles(ctx, fsys, paths, func(string) *ts.Language { return ts.Swift },
		func(rel string, tree *ts.Tree) *raw {
			r := parseFile(rel, tree)
			complexity.Measure(tree, complexity.Swift, r.mod.Defs)
			return r
		})
	if err != nil {
		return nil, nil, nil, err
	}
	var files []*raw
	for i, r := range raws {
		if ok[i] {
			files = append(files, r)
		}
	}
	mods := group(files, projects)
	var refs []extract.Ref
	for _, r := range files {
		refs = append(refs, r.refs...)
	}
	out, w := resolve.Resolve(link(files, mods))
	return addModules(out, mods), refs, append(warnings, w...), nil
}

// module is a Swift module: a SwiftPM target or a group of other files.
type module struct {
	dir, name string
	test      bool
	pkg       string // directory of the Package.swift declaring it, if any
	files     []*raw
}

// target is a target a manifest declares.
type target struct {
	kind, name, path string
}

// sourceDirs are SwiftPM's predefined source directories, in its order.
var sourceDirs = []string{"Sources", "Source", "src", "srcs"}

// group assigns every file except manifests to a module.
func group(files []*raw, projects []string) []*module {
	byDir := map[string]*module{}
	var order []*module
	add := func(m *module) *module {
		if prev := byDir[m.dir]; prev != nil {
			return prev
		}
		byDir[m.dir] = m
		order = append(order, m)
		return m
	}
	has := func(dir string) bool {
		return slices.ContainsFunc(files, func(r *raw) bool { return strings.HasPrefix(r.mod.Path, dir+"/") })
	}
	var pkgs []string
	for _, r := range files {
		if !isManifest(r.mod.Path) {
			continue
		}
		dir := path.Dir(r.mod.Path)
		if !slices.Contains(pkgs, dir) {
			pkgs = append(pkgs, dir)
		}
		for _, t := range r.targets {
			test := t.kind == "testTarget"
			d := ""
			switch {
			case t.path != "":
				d = path.Join(dir, t.path)
			case test:
				d = path.Join(dir, "Tests", t.name)
			case t.kind == "plugin":
				d = path.Join(dir, "Plugins", t.name)
			default:
				for _, s := range sourceDirs {
					if has(path.Join(dir, s, t.name)) {
						d = path.Join(dir, s, t.name)
						break
					}
				}
			}
			if d != "" {
				add(&module{dir: d, name: t.name, test: test, pkg: dir})
			}
		}
	}
	slices.Sort(pkgs)
	// Undeclared directories under a package's source, test and plugin
	// directories are targets too (manifests often build target lists in
	// code).
	for _, r := range files {
		for _, p := range pkgs {
			rel, ok := strings.CutPrefix(r.mod.Path, p+"/")
			if p == "." {
				rel, ok = r.mod.Path, true
			}
			segs := strings.Split(rel, "/")
			if !ok || len(segs) < 3 || !slices.Contains(append(slices.Clone(sourceDirs), "Tests", "Plugins"), segs[0]) ||
				slices.ContainsFunc(order, func(m *module) bool { return m.pkg == p && strings.HasPrefix(r.mod.Path, m.dir+"/") }) {
				continue
			}
			add(&module{dir: path.Join(p, segs[0], segs[1]), name: segs[1], test: segs[0] == "Tests", pkg: p})
		}
	}
	slices.SortFunc(projects, func(a, b string) int { return len(b) - len(a) })
	for _, r := range files {
		if isManifest(r.mod.Path) {
			continue
		}
		var best *module
		for _, m := range order {
			if m.pkg != "" && strings.HasPrefix(r.mod.Path, m.dir+"/") && (best == nil || len(m.dir) > len(best.dir)) {
				best = m
			}
		}
		if best == nil {
			best = add(fallback(r.mod.Path, projects))
		}
		best.files = append(best.files, r)
	}
	order = slices.DeleteFunc(order, func(m *module) bool { return len(m.files) == 0 })
	slices.SortFunc(order, func(a, b *module) int { return strings.Compare(a.dir, b.dir) })
	return order
}

// fallback is the module of a file outside every SwiftPM target: the
// directory beside the nearest enclosing Xcode project that holds it (or
// the project's own directory), else the file's top-level directory.
func fallback(rel string, projects []string) *module {
	for _, p := range projects { // longest first
		var rest string
		switch {
		case p == ".":
			rest = rel
		case strings.HasPrefix(rel, p+"/"):
			rest = strings.TrimPrefix(rel, p+"/")
		default:
			continue
		}
		seg, _, nested := strings.Cut(rest, "/")
		if !nested {
			// Beside the project file: the project's own module.
			name := ""
			if p != "." {
				name = moduleName(p)
			}
			return &module{dir: p, name: name}
		}
		return &module{dir: path.Join(p, seg), name: moduleName(seg)}
	}
	seg, _, nested := strings.Cut(rel, "/")
	if !nested {
		return &module{dir: ".", name: ""}
	}
	return &module{dir: seg, name: moduleName(seg)}
}

// moduleName is the Swift module a directory compiles to: its name, with
// characters an identifier cannot hold replaced, as Xcode does.
func moduleName(dir string) string {
	ident := func(c byte) bool {
		return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
	}
	b := []byte(path.Base(dir))
	for i, c := range b {
		if !ident(c) {
			b[i] = '_'
		}
	}
	if len(b) > 0 && b[0] >= '0' && b[0] <= '9' {
		return "_" + string(b)
	}
	return string(b)
}

func isTestDir(rel string) bool {
	return slices.ContainsFunc(strings.Split(path.Dir(rel), "/"), func(s string) bool { return strings.HasSuffix(s, "Tests") })
}

// link fills in each module's package, qualified names and imports.
func link(files []*raw, mods []*module) []*resolve.Module {
	byName := map[string][]*module{}
	of := map[*raw]*module{}
	for _, m := range mods {
		if m.name != "" {
			byName[m.name] = append(byName[m.name], m)
		}
		for _, r := range m.files {
			of[r] = m
		}
	}
	// find resolves an imported module name, preferring the importer's own
	// package.
	find := func(name string, from *module) *module {
		cands := byName[name]
		for _, c := range cands {
			if from != nil && from.pkg != "" && c.pkg == from.pkg {
				return c
			}
		}
		if len(cands) > 0 {
			return cands[0]
		}
		return nil
	}
	out := make([]*resolve.Module, 0, len(files))
	for _, r := range files {
		m := r.mod
		own := of[r]
		if own != nil {
			m.Package = own.dir
			m.Test = m.Test || own.test || isTestDir(m.Path)
			if own.name != "" {
				for _, d := range m.Defs {
					d.Qualified = own.name + "." + d.Qualified
				}
			}
		}
		for _, imp := range r.imports {
			target := find(imp.module, own)
			if target == own && target != nil && len(imp.names) == 0 {
				continue
			}
			switch {
			case target == nil && len(imp.names) == 0:
				m.Imports = append(m.Imports, &resolve.Import{Line: imp.line, Local: imp.module})
			case target == nil:
				m.Imports = append(m.Imports, &resolve.Import{Line: imp.line, Local: imp.names[len(imp.names)-1]})
			case len(imp.names) == 0:
				m.Imports = append(m.Imports, &resolve.Import{Line: imp.line, Package: target.dir, Star: true},
					&resolve.Import{Line: imp.line, Package: target.dir, Local: imp.module})
				r.edges = append(r.edges, codegraph.Edge{Src: m.Path, Dst: target.dir, Kind: "imports", Line: imp.line})
			default:
				m.Imports = append(m.Imports, &resolve.Import{Line: imp.line, Package: target.dir,
					Local: imp.names[len(imp.names)-1], Names: imp.names})
				r.edges = append(r.edges, codegraph.Edge{Src: m.Path, Dst: target.dir, Kind: "imports", Line: imp.line})
			}
		}
		out = append(out, m)
	}
	return out
}

// addModules adds the module nodes, each in its first file, with the
// module's containment and the files' imports of it.
func addModules(files []codegraph.File, mods []*module) []codegraph.File {
	idx := map[string]int{}
	for i, f := range files {
		idx[f.Path] = i
	}
	touched := map[int]bool{}
	edge := func(file, src, dst, kind string, line int) {
		i, ok := idx[file]
		if !ok || src == dst {
			return
		}
		files[i].Edges = append(files[i].Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind,
			Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: line})
		touched[i] = true
	}
	for _, m := range mods {
		slices.SortFunc(m.files, func(a, b *raw) int { return strings.Compare(a.mod.Path, b.mod.Path) })
		first := m.files[0].mod.Path
		i, ok := idx[first]
		if !ok {
			continue
		}
		name := m.name
		if name == "" {
			name = m.dir
		}
		var attrs map[string]any
		if m.test || isTestDir(m.dir+"/") {
			attrs = map[string]any{"test": true}
		}
		files[i].Nodes = append(files[i].Nodes, codegraph.Node{Key: m.dir, Kind: "module", Name: name, QualifiedName: m.name, Attrs: attrs})
		touched[i] = true
		for _, r := range m.files {
			edge(first, m.dir, r.mod.Path, "contains", 0)
		}
	}
	for _, m := range mods {
		for _, r := range m.files {
			seen := map[string]bool{}
			for _, e := range r.edges {
				if !seen[e.Dst] {
					seen[e.Dst] = true
					edge(r.mod.Path, e.Src, e.Dst, e.Kind, e.Line)
				}
			}
		}
	}
	for i := range touched {
		f := &files[i]
		slices.SortFunc(f.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
		slices.SortFunc(f.Edges, func(a, b codegraph.Edge) int {
			if x := strings.Compare(a.Src, b.Src); x != 0 {
				return x
			}
			if x := strings.Compare(a.Dst, b.Dst); x != 0 {
				return x
			}
			return strings.Compare(a.Kind, b.Kind)
		})
	}
	return files
}

// raw is a parsed file before its module is known.
type raw struct {
	mod     *resolve.Module
	imports []rawImport
	targets []target // a manifest's
	edges   []codegraph.Edge
	refs    []extract.Ref // gRPC rpcs, for Link
}

// rawImport is `import M` (names empty) or `import struct M.T` (names
// ["T"]).
type rawImport struct {
	line   int
	module string
	names  []string
}

type file struct {
	rel  string
	r    *raw
	refs []extract.Ref
	// typed are the stated types of the locals of the declaration being
	// read (typedLocals), set with its locals by scope.
	typed map[string][]string
}

// scope reads n's locals, and their stated types into f.typed.
func (f *file) scope(n ts.Node) map[string]bool {
	f.typed = typedLocals(n)
	return locals(n)
}

// member is where a declaration sits: in a type (parent), in an extension
// of the type ext names, or at the top level.
type member struct {
	parent *resolve.Def
	ext    *resolve.Ref
	extKey string // the extended type as written, for keys
}

func parseFile(rel string, tree *ts.Tree) *raw {
	src := tree.Source()
	r := &raw{mod: &resolve.Module{Path: rel, Language: "swift", Lines: lineCount(src), ImplicitSelf: true, Generated: extract.IsGenerated(src)}}
	f := &file{rel: rel, r: r}
	root := tree.Root()
	for _, c := range root.NamedChildren() {
		f.decl(c, member{}, true)
	}
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "comment", "multiline_comment":
			if !isDoc(n.Text()) {
				r.mod.Comments = append(r.mod.Comments, resolve.Comment{Line: n.StartLine(), Pos: n.StartByte(), Text: n.Text()})
			}
			return false
		case "call_expression":
			envAccess(r.mod, n)
		}
		return true
	})
	if isManifest(rel) {
		r.targets = targets(root)
	}
	f.grpc(src)
	f.xctests()
	r.refs = f.refs
	r.mod.Compact()
	return r
}

// decl handles one declaration or, at the top level, a statement.
func (f *file) decl(n ts.Node, in member, top bool) {
	switch n.Kind() {
	case "class_declaration":
		if n.ChildByField("declaration_kind").Text() == "extension" {
			f.extension(n)
			return
		}
		kind := map[string]string{"class": "class", "actor": "class", "struct": "struct", "enum": "enum"}[n.ChildByField("declaration_kind").Text()]
		if kind == "" {
			kind = "class"
		}
		body := n.ChildByField("body")
		d := f.def(n, in, kind, n.ChildByField("name").Text(), body)
		if d == nil {
			return
		}
		f.typeDecl(n, d)
		for _, c := range body.NamedChildren() {
			if c.Kind() == "enum_entry" {
				f.enumEntry(c, d)
				continue
			}
			f.decl(c, member{parent: d}, false)
		}
	case "protocol_declaration":
		body := n.ChildByField("body")
		d := f.def(n, in, "protocol", n.ChildByField("name").Text(), body)
		if d == nil {
			return
		}
		f.typeDecl(n, d)
		for _, c := range body.NamedChildren() {
			f.decl(c, member{parent: d}, false)
		}
	case "function_declaration", "protocol_function_declaration":
		kind := "method"
		if in.parent == nil && in.ext == nil {
			kind = "function"
		}
		if d := f.def(n, in, kind, n.ChildByField("name").Text(), n.ChildByField("body")); d != nil {
			f.function(n, d)
		}
	case "init_declaration", "deinit_declaration", "subscript_declaration":
		name := strings.TrimSuffix(n.Kind(), "_declaration")
		body := n.ChildByField("body")
		if body.IsNull() {
			body = n.ChildOfKind("computed_property")
		}
		if d := f.def(n, in, "method", name, body); d != nil {
			f.function(n, d)
		}
	case "property_declaration", "protocol_property_declaration":
		f.property(n, in, top)
	case "typealias_declaration", "associatedtype_declaration":
		if d := f.def(n, in, "type_alias", n.ChildByField("name").Text(), ts.Node{}); d != nil {
			names := n.ChildrenByField("name")
			for _, x := range names[1:] {
				f.uses(x, d, nil)
			}
			for _, c := range n.Children() {
				if c.Kind() == "type_constraints" || c.Kind() == "type_parameters" {
					f.uses(c, d, nil)
				}
			}
		}
	case "macro_declaration":
		if d := f.def(n, in, "macro", n.ChildOfKind("simple_identifier").Text(), n.ChildByField("definition")); d != nil {
			f.function(n, d)
		}
	case "import_declaration":
		f.importDecl(n)
	case "comment", "multiline_comment", "directive", "diagnostic":
	default:
		if top {
			f.uses(n, nil, f.scope(n))
		} else if in.parent != nil {
			f.uses(n, in.parent, f.scope(n))
		}
	}
}

// def records a declaration; body bounds its signature (the text before
// it).
func (f *file) def(n ts.Node, in member, kind, name string, body ts.Node) *resolve.Def {
	if name == "" {
		return nil
	}
	member, qualified := name, name
	switch {
	case in.parent != nil:
		member = strings.TrimPrefix(in.parent.Key, f.rel+"::") + "." + name
		qualified = in.parent.Qualified + "." + name
	case in.ext != nil:
		member = in.extKey + "." + name
		qualified = member
	}
	d := &resolve.Def{Key: f.rel + "::" + member, Kind: kind, Name: name, Qualified: qualified,
		StartLine: n.StartLine(), EndLine: n.EndLine(), Signature: signature(n, body), Parent: in.parent,
		SpanStart: n.StartByte(), SpanEnd: n.EndByte(), ImplOf: in.ext}
	if in.parent == nil && in.ext == nil {
		v := modifier(n, "visibility_modifier")
		d.FilePrivate = strings.HasPrefix(v, "private") || strings.HasPrefix(v, "fileprivate")
	}
	if doc, start := outerDoc(n); doc != "" {
		d.Summary, d.SpanStart = doc, start
	}
	f.r.mod.Defs = append(f.r.mod.Defs, d)
	f.attributes(n, d)
	return d
}

// typeDecl records a type's supertypes, generic parameters and constraints.
func (f *file) typeDecl(n ts.Node, d *resolve.Def) {
	for _, c := range n.Children() {
		switch c.Kind() {
		case "inheritance_specifier":
			if p := typePath(c.ChildByField("inherits_from")); p != nil {
				d.Bases = append(d.Bases, resolve.Ref{Path: p, Line: c.StartLine()})
			}
		case "type_parameters", "type_constraints":
			f.uses(c, d, nil)
		}
	}
}

// extension records an extension's conformances and its members, which the
// resolver attaches to the extended type.
func (f *file) extension(n ts.Node) {
	typ := n.ChildByField("name")
	p := typePath(typ)
	if p == nil {
		return
	}
	of := &resolve.Ref{Path: p, Line: typ.StartLine()}
	x := resolve.Extension{Of: *of}
	for _, c := range n.Children() {
		if c.Kind() == "inheritance_specifier" {
			if bp := typePath(c.ChildByField("inherits_from")); bp != nil {
				x.Bases = append(x.Bases, resolve.Ref{Path: bp, Line: c.StartLine()})
			}
		}
	}
	if len(x.Bases) > 0 {
		f.r.mod.Extensions = append(f.r.mod.Extensions, x)
	}
	in := member{ext: of, extKey: strings.Join(p, ".")}
	for _, c := range n.ChildByField("body").NamedChildren() {
		f.decl(c, in, false)
	}
}

func (f *file) enumEntry(n ts.Node, d *resolve.Def) {
	for _, c := range n.ChildrenByField("name") {
		if x := f.def(n, member{parent: d}, resolve.EnumMemberKind, c.Text(), ts.Node{}); x != nil {
			x.Signature = "case " + c.Text()
			f.uses(n.ChildByField("data_contents"), x, nil)
		}
	}
}

// property records each name a property declaration binds: a field in a
// type, else a top-level constant (let) or variable (var). Locals inside
// bodies are not declarations.
func (f *file) property(n ts.Node, in member, top bool) {
	if !top && in.parent == nil && in.ext == nil {
		return
	}
	kind := resolve.FieldKind
	if in.parent == nil && in.ext == nil {
		kind = "variable"
		if strings.Contains(n.ChildOfKind("value_binding_pattern").Text(), "let") ||
			strings.Contains(n.ChildByField("name").ChildOfKind("value_binding_pattern").Text(), "let") {
			kind = "constant"
		}
	}
	body := n.ChildByField("value")
	if body.IsNull() {
		body = n.ChildByField("computed_value")
	}
	if body.IsNull() {
		body = n.ChildOfKind("protocol_property_requirements")
	}
	loc := f.scope(n)
	for _, p := range n.ChildrenByField("name") {
		var name ts.Node
		p.Walk(func(x ts.Node) bool {
			if name.IsNull() && x.Field() == "bound_identifier" {
				name = x
			}
			return name.IsNull()
		})
		d := f.def(n, in, kind, name.Text(), body)
		if d == nil {
			continue
		}
		for _, c := range n.Children() {
			switch c.Kind() {
			case "type_annotation", "computed_property", "willset_didset_block":
				f.uses(c, d, loc)
			}
			if c.Field() == "value" {
				f.uses(c, d, loc)
			}
		}
	}
}

// function records a function's parameter and result types, generics and
// body.
func (f *file) function(n ts.Node, d *resolve.Def) {
	loc := f.scope(n)
	for _, c := range n.Children() {
		switch {
		case c.Kind() == "modifiers", c.Kind() == "simple_identifier" && c.Field() == "name", !c.Named():
		default:
			f.uses(c, d, loc)
		}
	}
}

// attributes records the types an attribute names (property wrappers,
// result builders, global actors, attached macros) as uses of d.
func (f *file) attributes(n ts.Node, d *resolve.Def) {
	var attrs []ts.Node
	for _, c := range n.Children() {
		switch c.Kind() {
		case "attribute":
			attrs = append(attrs, c)
		case "modifiers":
			for _, a := range c.Children() {
				if a.Kind() == "attribute" {
					attrs = append(attrs, a)
				}
			}
		}
	}
	for _, a := range attrs {
		f.uses(a, d, nil)
		testAttribute(a, d)
	}
}

func (f *file) importDecl(n ts.Node) {
	id := n.ChildOfKind("identifier")
	var segs []string
	for _, c := range id.NamedChildren() {
		segs = append(segs, c.Text())
	}
	if len(segs) == 0 {
		return
	}
	imp := rawImport{line: n.StartLine(), module: segs[0]}
	// `import struct M.T` imports one declaration; `import M.Sub` a
	// (Clang) submodule, treated as its module.
	kinded := false
	for _, c := range n.Children() {
		switch c.Kind() {
		case "typealias", "struct", "class", "enum", "protocol", "let", "var", "func":
			kinded = true
		}
	}
	if kinded && len(segs) > 1 {
		imp.names = segs[1:]
	}
	f.r.imports = append(f.r.imports, imp)
}

// commonMethods are standard-library and Foundation method names. Calls to
// them on receivers of unknown type are not matched to corpus methods by
// name: nearly every such call is the standard one.
var commonMethods = map[string]bool{}

func init() {
	for _, m := range strings.Fields(`append appending allSatisfy async asyncAfter cancel capitalized compactMap
		components contains count data decode description dropFirst dropLast encode enumerated filter first
		firstIndex flatMap forEach formIndex formUnion hasPrefix hasSuffix hash index insert intersection
		isEmpty joined keys last lastIndex lock lowercased makeIterator map mapValues max merge min next
		popLast prefix reduce remove removeAll removeFirst removeLast removeValue replacingOccurrences reserveCapacity
		resume reversed sink sort sorted split store subtract suffix swapAt sync trimmingCharacters union unlock
		updateValue uppercased values wait write zip send receive assign eraseToAnyPublisher yield finish
		signal value string range distance shuffled randomElement starts sum compare isSubset isSuperset
		contains removeSubrange replaceSubrange init copy close read flush fulfill`) {
		commonMethods[m] = true
	}
}

// uses records calls and references in n for d (the file when d is nil).
// loc are the local names in scope.
func (f *file) uses(n ts.Node, d *resolve.Def, loc map[string]bool) {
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
			kids := x.NamedChildren()
			if len(kids) == 0 {
				return false
			}
			f.callee(kids[0], add, d, loc)
			for _, c := range kids[1:] {
				f.uses(c, d, loc)
			}
			return false
		case "macro_invocation":
			if name := x.ChildOfKind("simple_identifier"); !name.IsNull() {
				add(resolve.Use{Path: []string{name.Text()}, Line: x.StartLine(), Call: true})
			}
			for _, c := range x.NamedChildren() {
				if c.Kind() != "simple_identifier" {
					f.uses(c, d, loc)
				}
			}
			return false
		case "navigation_expression":
			f.navigation(x, false, add, d, loc)
			return false
		case "simple_identifier":
			if name := x.Text(); !loc[name] && name != "_" {
				add(resolve.Use{Path: []string{name}, Line: x.StartLine()})
			}
			return false
		case "user_type":
			f.typeUse(x, add, d, loc)
			return false
		case "pattern", "switch_pattern":
			// Bindings and enum case names: only the types and paths a
			// pattern names count.
			x.Walk(func(y ts.Node) bool {
				switch y.Kind() {
				case "user_type":
					f.typeUse(y, add, d, loc)
					return false
				case "navigation_expression":
					f.navigation(y, false, add, d, loc)
					return false
				case "call_expression", "line_string_literal":
					f.uses(y, d, loc)
					return false
				}
				return true
			})
			return false
		case "prefix_expression":
			if x.ChildByField("operation").Text() == "." {
				return false // .member: the type is inferred
			}
		case "parameter", "lambda_parameter":
			// Labels and names are not uses; types and defaults are.
			for _, c := range x.NamedChildren() {
				if c.Kind() != "simple_identifier" {
					f.uses(c, d, loc)
				}
			}
			return false
		case "value_argument_label", "comment", "multiline_comment", "directive", "diagnostic", "key_path_expression",
			"key_path_string_expression", "self_expression", "super_expression", "value_binding_pattern",
			"modifiers", "line_str_text", "str_escaped_char":
			return false
		}
		return true
	})
}

// callee records what a call calls.
func (f *file) callee(fn ts.Node, add func(resolve.Use), d *resolve.Def, loc map[string]bool) {
	switch fn.Kind() {
	case "simple_identifier":
		name := fn.Text()
		if loc[name] || name == "defer" {
			return
		}
		add(resolve.Use{Path: []string{name}, Line: fn.StartLine(), Call: true})
	case "navigation_expression":
		f.navigation(fn, true, add, d, loc)
	case "prefix_expression":
		if fn.ChildByField("operation").Text() != "." {
			f.uses(fn, d, loc)
		}
	default:
		f.uses(fn, d, loc)
	}
}

// navigation records a member access a.b.c, called when call is set.
func (f *file) navigation(n ts.Node, call bool, add func(resolve.Use), d *resolve.Def, loc map[string]bool) {
	var segs []string
	cur := n
	for cur.Kind() == "navigation_expression" {
		name := cur.ChildByField("suffix").ChildByField("suffix")
		if name.Kind() != "simple_identifier" {
			segs = nil // a tuple element: nothing named past it
		} else {
			segs = append([]string{name.Text()}, segs...)
		}
		cur = cur.ChildByField("target")
	}
	method := func() {
		if call && len(segs) > 0 && !commonMethods[segs[len(segs)-1]] {
			add(resolve.Use{Path: []string{"", segs[len(segs)-1]}, Line: n.StartLine(), Call: true})
		}
	}
	var head string
	switch cur.Kind() {
	case "simple_identifier":
		head = cur.Text()
		if head == "Self" {
			head = resolve.Self
		}
	case "self_expression":
		head = resolve.Self
	case "super_expression":
		head = resolve.Super
	case "key_path_expression":
		return
	case "user_type":
		f.typeUse(cur, add, d, loc)
		return
	default:
		f.uses(cur, d, loc)
		method()
		return
	}
	if len(segs) == 0 {
		if head != resolve.Self && head != resolve.Super && !loc[head] {
			add(resolve.Use{Path: []string{head}, Line: n.StartLine()})
		}
		return
	}
	switch {
	case head == resolve.Self || head == resolve.Super:
		if call && len(segs) == 1 {
			add(resolve.Use{Path: []string{head, segs[0]}, Line: n.StartLine(), Call: true})
			return
		}
		add(resolve.Use{Path: []string{head, segs[0]}, Line: n.StartLine()})
		if len(segs) > 1 {
			method()
		}
	case loc[head] && f.typed[head] != nil:
		// A local of a stated type: key: EndpointKey makes key.sign()
		// EndpointKey.sign.
		// Method keeps the name match should the type not have it.
		p := append(slices.Clone(f.typed[head]), segs...)
		if call && commonMethods[segs[len(segs)-1]] {
			p, call = p[:len(p)-1], false
		}
		add(resolve.Use{Path: p, Line: n.StartLine(), Call: call, Method: call})
	case loc[head]:
		method()
	default:
		p := append([]string{head}, segs...)
		if call && commonMethods[segs[len(segs)-1]] {
			p, call = p[:len(p)-1], false
		}
		add(resolve.Use{Path: p, Line: n.StartLine(), Call: call})
	}
}

// typeUse records the type a user_type names and its generic arguments.
func (f *file) typeUse(n ts.Node, add func(resolve.Use), d *resolve.Def, loc map[string]bool) {
	if p := typePath(n); p != nil && p[0] != resolve.Self {
		add(resolve.Use{Path: p, Line: n.StartLine()})
	}
	for _, c := range n.NamedChildren() {
		if c.Kind() == "type_arguments" {
			f.uses(c, d, loc)
		}
	}
}

// locals are the names n binds: parameters, closure parameters, bindings
// in let/var, if/guard/case patterns, for-in and catch, and nested
// functions. Swift scoping is not modelled; a name bound anywhere in n is
// local throughout it.
func locals(n ts.Node) map[string]bool {
	loc := map[string]bool{"newValue": true, "oldValue": true}
	n.Walk(func(x ts.Node) bool {
		switch {
		case x.Field() == "bound_identifier":
			loc[x.Text()] = true
		case x.Kind() == "parameter" || x.Kind() == "lambda_parameter":
			for _, c := range x.ChildrenByField("name") {
				if c.Kind() == "simple_identifier" {
					loc[c.Text()] = true
				}
			}
		case x.Kind() == "for_statement":
			x.ChildByField("item").Walk(func(y ts.Node) bool {
				if y.Kind() == "simple_identifier" {
					loc[y.Text()] = true
				}
				return true
			})
		case x.Kind() == "catch_block":
			loc["error"] = true
		case x.Kind() == "function_declaration" && x != n:
			loc[x.ChildByField("name").Text()] = true
		case x.Kind() == "simple_identifier" && strings.HasPrefix(x.Text(), "$"):
			loc[x.Text()] = true
		}
		return true
	})
	return loc
}

// typedLocals are the locals of n whose type is stated, by name: a
// parameter's annotation (key: EndpointKey, or EndpointKey?), a let or var
// with a type annotation, or one initialised by calling a type
// (let k = SoftwareKey()). Swift scoping is not modelled, so a name bound
// anywhere in n another way, or with another type, has none.
func typedLocals(n ts.Node) map[string][]string {
	typed := map[string][]string{}
	untyped := map[string]bool{}
	bind := func(name string, p []string) {
		switch q, ok := typed[name]; {
		case p == nil:
			untyped[name] = true
		case ok && !slices.Equal(p, q):
			untyped[name] = true
		default:
			typed[name] = p
		}
	}
	stated := func(t ts.Node) []string {
		if t.Kind() == "optional_type" {
			t = t.ChildOfKind("user_type")
		}
		if t.IsNull() || t.Kind() != "user_type" {
			return nil
		}
		if p := typePath(t); len(p) > 0 && p[0] != resolve.Self {
			return p
		}
		return nil
	}
	var visit func(x ts.Node) bool
	visit = func(x ts.Node) bool {
		switch x.Kind() {
		case "parameter", "lambda_parameter":
			var name string
			var p []string
			for _, c := range x.NamedChildren() {
				switch c.Kind() {
				case "simple_identifier":
					name = c.Text() // the last is the name, after any label
				case "user_type", "optional_type":
					p = stated(c)
				}
			}
			if name != "" {
				bind(name, p)
			}
			return true
		case "property_declaration":
			var p []string
			if a := x.ChildOfKind("type_annotation"); !a.IsNull() {
				for _, c := range a.NamedChildren() {
					p = stated(c)
				}
			} else if v := x.ChildByField("value"); v.Kind() == "call_expression" {
				if callee := v.NamedChildren(); len(callee) > 0 && callee[0].Kind() == "simple_identifier" && isUpper(callee[0].Text()[0]) {
					p = []string{callee[0].Text()}
				}
			}
			names := x.ChildrenByField("name")
			for _, pat := range names {
				pat.Walk(func(y ts.Node) bool {
					if y.Field() == "bound_identifier" {
						if len(names) == 1 {
							bind(y.Text(), p)
						} else {
							bind(y.Text(), nil)
						}
					}
					return true
				})
			}
			// The value may bind names of its own (a closure's parameters).
			for _, c := range x.NamedChildren() {
				if c.Field() != "name" {
					c.Walk(visit)
				}
			}
			return false
		}
		if x.Field() == "bound_identifier" {
			bind(x.Text(), nil) // if let, case let, for-in: no stated type
		}
		return true
	}
	n.Walk(visit)
	for name := range untyped {
		delete(typed, name)
	}
	return typed
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }

// typePath is the path a type names (Shop.Item), without generics or
// optionality.
func typePath(n ts.Node) []string {
	switch n.Kind() {
	case "user_type":
		var p []string
		for _, c := range n.NamedChildren() {
			if c.Kind() == "type_identifier" {
				p = append(p, c.Text())
			}
		}
		if len(p) > 0 && p[0] == "Self" {
			p[0] = resolve.Self
		}
		return p
	case "optional_type":
		return typePath(n.ChildByField("wrapped"))
	}
	return nil
}

// modifier is the text of n's first modifier of the given kind.
func modifier(n ts.Node, kind string) string {
	return n.ChildOfKind("modifiers").ChildOfKind(kind).Text()
}

// signature is a declaration's text up to its body, without attributes.
func signature(n, body ts.Node) string {
	start := n.StartByte()
	for _, c := range n.Children() {
		if c.Kind() == "attribute" {
			continue
		}
		if c.Kind() == "modifiers" {
			found := false
			for _, m := range c.Children() {
				if m.Kind() != "attribute" {
					start, found = m.StartByte(), true
					break
				}
			}
			if found {
				break
			}
			continue
		}
		start = c.StartByte()
		break
	}
	end := n.EndByte()
	if !body.IsNull() && body.StartByte() > start {
		end = body.StartByte()
	}
	if end < start {
		return ""
	}
	s := string(n.Text()[start-n.StartByte() : end-n.StartByte()])
	return resolve.Flatten(strings.TrimRight(strings.TrimSpace(s), "= "))
}

// outerDoc is the /// or /** documentation directly above n, and where it
// starts.
func outerDoc(n ts.Node) (string, int) {
	var sibs []ts.Node
	for c := n.Parent().FirstChild(); !c.IsNull() && c.StartByte() < n.StartByte(); c = c.NextSibling() {
		sibs = append(sibs, c)
	}
	var docs []ts.Node
	expect := n.StartLine() - 1
	for i := len(sibs) - 1; i >= 0; i-- {
		c := sibs[i]
		if (c.Kind() == "comment" || c.Kind() == "multiline_comment") && isDoc(c.Text()) && c.EndLine() >= expect {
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

func isDoc(t string) bool {
	return strings.HasPrefix(t, "///") && !strings.HasPrefix(t, "////") || strings.HasPrefix(t, "/**") && !strings.HasPrefix(t, "/**/")
}

func lineCount(src []byte) int {
	n := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		n++
	}
	return n
}

// targets reads the targets a manifest declares with literal names:
// `.target(name: "Shop", path: "src")` and the other source target kinds.
func targets(root ts.Node) []target {
	var out []target
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "call_expression" {
			return true
		}
		kids := n.NamedChildren()
		if len(kids) < 2 {
			return true
		}
		var kind string
		switch fn := kids[0]; fn.Kind() {
		case "prefix_expression":
			kind = fn.ChildByField("target").Text()
		case "navigation_expression":
			if fn.ChildByField("target").Text() == "Target" {
				kind = fn.ChildByField("suffix").ChildByField("suffix").Text()
			}
		}
		switch kind {
		case "target", "executableTarget", "testTarget", "macro", "plugin":
		default:
			return true
		}
		t := target{kind: kind}
		for _, a := range kids[1].ChildOfKind("value_arguments").NamedChildren() {
			v, ok := stringLiteral(a.ChildByField("value"))
			if !ok {
				continue
			}
			switch a.ChildByField("name").Text() {
			case "name":
				t.name = v
			case "path":
				t.path = path.Clean(v)
			}
		}
		if t.name != "" && !strings.HasPrefix(t.path, "..") && !path.IsAbs(t.path) {
			if t.path == "." {
				t.path = ""
			}
			out = append(out, t)
		}
		return true
	})
	return out
}

// stringLiteral is the value of a string literal without interpolation or
// escapes.
func stringLiteral(n ts.Node) (string, bool) {
	if n.Kind() != "line_string_literal" {
		return "", false
	}
	var b strings.Builder
	for _, c := range n.NamedChildren() {
		if c.Kind() != "line_str_text" {
			return "", false
		}
		b.WriteString(c.Text())
	}
	return b.String(), true
}

// Environment access: getenv, setenv and unsetenv, and
// ProcessInfo.processInfo.environment["X"], with a literal name.
func envAccess(m *resolve.Module, n ts.Node) {
	kids := n.NamedChildren()
	if len(kids) < 2 {
		return
	}
	fn := strings.Join(strings.Fields(kids[0].Text()), "")
	sets := false
	switch {
	case fn == "getenv":
	case fn == "setenv" || fn == "unsetenv":
		sets = true
	case strings.HasSuffix(fn, "processInfo.environment"):
	default:
		return
	}
	args := kids[1].ChildOfKind("value_arguments").NamedChildren()
	if len(args) == 0 {
		return
	}
	if name, ok := stringLiteral(args[0].ChildByField("value")); ok {
		m.AddEnv(name, n.StartLine(), sets)
	}
}
