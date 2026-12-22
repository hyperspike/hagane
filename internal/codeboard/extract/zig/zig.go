// Package zig extracts Zig code graphs with tree-sitter.
//
// A Zig file is a struct: its top-level fields and declarations are the
// struct's, and `@import("cart.zig")` is that struct. Keys follow files
// (`src/cart.zig::Cart.add`); the file node is the file's struct, so a
// value typed by an imported file (`cart: Cart` after `const Cart =
// @import("Cart.zig")`) carries calls into the file's functions
// (resolve.Module.FileType).
//
// Declarations are lexically scoped: a bare name inside a container is
// the innermost container's declaration of that name, else the file's.
// Constants that only name something else (`const mem = std.mem`, `const
// Self = @This()`, `const Item = @import("item.zig").Item`) are bindings,
// not nodes. Functions that return a type (`fn List(comptime T: type) type
// { return struct { ... }; }`) keep the returned struct's members as
// their own.
//
// `@import` of a relative path imports that file; a package name resolves
// through the module names build.zig declares (build.go); `std`, `builtin`
// and `root` are outside the corpus.
package zig

import (
	"bytes"
	"context"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/complexity"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Extractor is the Zig extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "zig" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, warnings, err := x.ExtractRefs(ctx, opts)
	return files, warnings, err
}

// ExtractRefs implements extract.Linker: @embedFile references files of
// any type.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool {
		return strings.HasSuffix(name, ".zig") || strings.HasSuffix(name, ".zon")
	}, func(rel string) error {
		paths = append(paths, rel)
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	raws, ok, warnings, err := ts.ParseFiles(ctx, fsys, paths, func(string) *ts.Language { return ts.Zig },
		func(rel string, tree *ts.Tree) *file {
			r := parseFile(rel, tree)
			complexity.Measure(tree, complexity.Zig, r.mod.Defs)
			return r
		})
	if err != nil {
		return nil, nil, nil, err
	}
	var files []*file
	for i, f := range raws {
		if ok[i] {
			files = append(files, f)
		}
	}
	walked := make(map[string]bool, len(paths))
	for _, p := range paths {
		walked[p] = true
	}
	for _, f := range files {
		for _, p := range f.paths {
			// @import("x.zig") of no file in the repository
			// (codegraph.AttrUnresolvedImports).
			if !walked[p.file] {
				f.mod.MissingImports = append(f.mod.MissingImports, p.line)
			}
		}
	}
	pk := newPackages(files)
	var mods []*resolve.Module
	var refs []extract.Ref
	for _, f := range files {
		for _, p := range f.pkgs {
			p.imp.File = pk.resolve(f.rel, p.name)
		}
		mods = append(mods, f.mod)
		refs = append(refs, f.refs...)
	}
	out, w := resolve.Resolve(mods)
	return addFileEdges(out, files, pk), refs, append(warnings, w...), nil
}

// file is the parser state for one file.
type file struct {
	rel string
	mod *resolve.Module
	// pkgs are imports of package names, bound once every build.zig is
	// read.
	pkgs []pkgImport
	// files are references to other Zig files (build.zig's root source
	// files), from a node key; refs are @embedFile's, to files of any type.
	files []fileRef
	refs  []extract.Ref
	// build is what build.zig declares; zon what build.zig.zon does.
	build *buildScript
	zon   *manifest
	// imported are the import bindings by local name, for aliases.
	imported map[string]*resolve.Import
	// paths are the @import paths of repository files, for counting
	// those that match no file.
	paths []pathImport
}

type pkgImport struct {
	imp  *resolve.Import
	name string
}

type fileRef struct {
	src, path, kind string
	line            int
}

// scope is a container: the file (path nil) or a struct, enum, union or
// opaque type, or a function returning one.
type scope struct {
	parent *scope
	def    *resolve.Def
	path   []string
	kind   string
	// names are the container's declarations and aliases, by name, as
	// paths from the file.
	names map[string][]string
}

func isTestPath(rel string) bool {
	for _, d := range strings.Split(path.Dir(rel), "/") {
		if d == "test" || d == "tests" {
			return true
		}
	}
	b := strings.TrimSuffix(path.Base(rel), ".zig")
	return strings.HasSuffix(b, "_test") || strings.HasSuffix(b, "_tests") || strings.HasPrefix(b, "test_")
}

func parseFile(rel string, tree *ts.Tree) *file {
	src := tree.Source()
	m := &resolve.Module{Path: rel, Language: "zig", Lines: lineCount(src), FileType: true,
		Test: isTestPath(rel), Generated: extract.IsGenerated(src)}
	f := &file{rel: rel, mod: m, imported: map[string]*resolve.Import{}}
	root := tree.Root()
	if strings.HasSuffix(rel, ".zon") {
		if path.Base(rel) == "build.zig.zon" {
			f.zon = parseManifest(rel, root)
		}
		return f
	}
	m.Summary = containerDoc(root)
	sc := &scope{path: nil, kind: "struct", names: map[string][]string{}}
	f.container(root, nil, sc)
	if path.Base(rel) == "build.zig" {
		f.build = parseBuild(rel, root)
		for _, r := range f.build.roots {
			f.files = append(f.files, fileRef{src: rel, path: r.path, kind: "references", line: r.line})
		}
	}
	root.Walk(func(n ts.Node) bool {
		if n.Kind() == "comment" {
			t := n.Text()
			if !strings.HasPrefix(t, "///") && !strings.HasPrefix(t, "//!") {
				m.Comments = append(m.Comments, resolve.Comment{Line: n.StartLine(), Pos: n.StartByte(), Text: t})
			}
			return false
		}
		return true
	})
	m.Compact()
	return f
}

// containerKinds are the declarations of named types, by node kind.
var containerKinds = map[string]string{"struct_declaration": "struct", "enum_declaration": "enum",
	"union_declaration": "union", "opaque_declaration": "struct"}

// container declares the members of n, a source file or container
// declaration, in sc, whose node is d (nil for the file).
func (f *file) container(n ts.Node, d *resolve.Def, sc *scope) {
	kids := n.NamedChildren()
	if n.Kind() == "source_file" {
		// A struct file: its top-level fields make its functions methods.
		for _, c := range kids {
			if c.Kind() == "container_field" {
				sc.kind = "struct+fields"
			}
		}
	}
	// Declarations first, so aliases and bodies see every name.
	for _, c := range kids {
		switch c.Kind() {
		case "function_declaration":
			if name := identText(c.ChildByField("name")); name != "" {
				sc.names[name] = appendPath(sc.path, name)
			}
		case "variable_declaration":
			if name, v, ok := varParts(c); ok && !f.isAlias(v) {
				sc.names[name] = appendPath(sc.path, name)
			}
		}
	}
	// Aliases next, in order.
	for _, c := range kids {
		if c.Kind() != "variable_declaration" {
			continue
		}
		if name, v, ok := varParts(c); ok && f.isAlias(v) {
			f.alias(c, name, v, sc)
		}
	}
	for _, c := range kids {
		switch c.Kind() {
		case "container_field":
			f.field(c, d, sc)
		case "function_declaration":
			f.function(c, d, sc)
		case "variable_declaration":
			if name, v, ok := varParts(c); ok && !f.isAlias(v) {
				f.variable(c, name, v, d, sc)
			}
		case "test_declaration":
			f.test(c, d, sc)
		case "comptime_declaration":
			f.uses(c, d, nil, sc)
		case "using_namespace_declaration":
			if v := firstNamed(c); isImport(v) {
				if imp := f.importOf(v, ""); imp != nil {
					imp.Star = true
				}
			} else {
				f.uses(c, d, nil, sc)
			}
		}
	}
}

// varParts are a declaration's name and value; ok is false for an
// assignment (which the grammar parses alike) or a destructuring.
func varParts(n ts.Node) (name string, value ts.Node, ok bool) {
	decl, eq := false, false
	for _, c := range n.Children() {
		switch k := c.Kind(); {
		case k == "const" || k == "var":
			decl = true
		case k == "=":
			eq = true
		case !c.Named() || c.Field() == "type":
		case !eq && k == "identifier" && name == "":
			name = identText(c)
		case eq && value.IsNull():
			value = c
		}
	}
	return name, value, decl && name != "" && name != "_"
}

// isAlias reports a value that only names something: an import, @This(),
// or a name or field chain.
func (f *file) isAlias(v ts.Node) bool {
	switch v.Kind() {
	case "builtin_function":
		b := builtinName(v)
		return b == "@import" || b == "@This"
	case "identifier":
		return true
	case "field_expression":
		for o := v; ; o = o.ChildByField("object") {
			switch o.Kind() {
			case "identifier":
				return true
			case "builtin_function":
				return builtinName(o) == "@import" || builtinName(o) == "@This"
			case "field_expression":
				continue
			}
			return false
		}
	}
	return false
}

// alias binds name to what v names: an import binding at the file's top
// level (and for imports anywhere), a scoped name inside a container.
func (f *file) alias(n ts.Node, name string, v ts.Node, sc *scope) {
	// An import chain: @import("x").A.B.
	var chain []string
	o := v
	for o.Kind() == "field_expression" {
		chain = append([]string{identText(o.ChildByField("member"))}, chain...)
		o = o.ChildByField("object")
	}
	line := n.StartLine()
	if isImport(o) {
		if imp := f.importOf(o, name); imp != nil {
			imp.Names = chain
			imp.Line = line
		}
		return
	}
	if o.Kind() == "builtin_function" { // @This()
		if sc.path == nil {
			f.bind(&resolve.Import{Line: line, Local: name, File: f.rel, Names: chain})
		} else {
			sc.names[name] = append(slices.Clone(sc.path), chain...)
		}
		return
	}
	p := f.namePath(v, nil, sc)
	if len(p) == 0 || p[0] == name && len(p) == 1 {
		return
	}
	if sc.path != nil {
		sc.names[name] = p
		return
	}
	// const Cart = cart.Cart: through the binding of cart; std.mem: bound
	// outside the corpus.
	f.bind(&resolve.Import{Line: line, Local: name, File: f.rel, Names: p})
}

func (f *file) bind(imp *resolve.Import) {
	if imp.Local != "" {
		if _, dup := f.imported[imp.Local]; dup {
			return
		}
		f.imported[imp.Local] = imp
	}
	f.mod.Imports = append(f.mod.Imports, imp)
}

// builtinName is a builtin call's name (@import).
func builtinName(n ts.Node) string {
	return n.ChildOfKind("builtin_identifier").Text()
}

func isImport(n ts.Node) bool { return n.Kind() == "builtin_function" && builtinName(n) == "@import" }

// builtinArg is a builtin call's first argument as a string literal.
func builtinArg(n ts.Node) (string, bool) {
	args := n.ChildOfKind("arguments").NamedChildren()
	if len(args) == 0 {
		return "", false
	}
	return stringLit(args[0])
}

// stringLit is a string literal's value, without escapes.
func stringLit(n ts.Node) (string, bool) {
	if n.Kind() != "string" {
		return "", false
	}
	var b strings.Builder
	for _, c := range n.NamedChildren() {
		if c.Kind() != "string_content" {
			return "", false
		}
		b.WriteString(c.Text())
	}
	return b.String(), true
}

// importOf records the import @import(...) n makes, bound to local (or to
// a name of its own when local is empty, for an import used in place).
func (f *file) importOf(n ts.Node, local string) *resolve.Import {
	target, ok := builtinArg(n)
	if !ok {
		return nil
	}
	if local == "" {
		local = importLocal(target)
		if imp := f.imported[local]; imp != nil {
			return imp
		}
	}
	imp := &resolve.Import{Line: n.StartLine(), Local: local}
	switch {
	case strings.HasSuffix(target, ".zig") || strings.HasSuffix(target, ".zon"):
		imp.File = relPath(path.Dir(f.rel), target)
		if imp.File != "" {
			f.paths = append(f.paths, pathImport{imp.File, imp.Line})
		}
	case target == "std" || target == "builtin" || target == "root":
	default:
		f.pkgs = append(f.pkgs, pkgImport{imp: imp, name: target})
	}
	f.bind(imp)
	return imp
}

// pathImport is an @import of a file path, and its line.
type pathImport struct {
	file string
	line int
}

// importLocal is the binding name of an import used in place.
func importLocal(target string) string { return "@import(" + target + ")" }

// relPath joins a relative path to dir, or "" when it leaves the corpus.
func relPath(dir, p string) string {
	if path.IsAbs(p) {
		return ""
	}
	j := path.Join(dir, p)
	if j == ".." || strings.HasPrefix(j, "../") {
		return ""
	}
	return j
}

func appendPath(p []string, name string) []string { return append(slices.Clone(p), name) }

// identText is an identifier's name, @"quoted" ones unquoted.
func identText(n ts.Node) string {
	if n.Kind() != "identifier" {
		return ""
	}
	if s := n.ChildOfKind("string"); !s.IsNull() {
		v, _ := stringLit(s)
		return v
	}
	return n.Text()
}

func firstNamed(n ts.Node) ts.Node {
	for _, c := range n.NamedChildren() {
		if c.Kind() != "comment" {
			return c
		}
	}
	return ts.Node{}
}

func isPub(n ts.Node) bool { return n.HasChild("pub") }

// def records a declaration of sc named name.
func (f *file) def(n ts.Node, parent *resolve.Def, sc *scope, kind, name, sig string) *resolve.Def {
	if name == "" {
		return nil
	}
	p := appendPath(sc.path, name)
	q := strings.Join(p, ".")
	d := &resolve.Def{Key: f.rel + "::" + q, Kind: kind, Name: name, Qualified: q, StartLine: n.StartLine(),
		EndLine: n.EndLine(), Signature: sig, Parent: parent, SpanStart: n.StartByte(), SpanEnd: n.EndByte()}
	if doc, start := docComment(n); doc != "" {
		d.Summary, d.SpanStart = doc, start
	}
	if !isPub(n) && kind != resolve.FieldKind && kind != resolve.EnumMemberKind && kind != "test" {
		d.FilePrivate = true
	}
	f.mod.Defs = append(f.mod.Defs, d)
	return d
}

func (f *file) field(n ts.Node, parent *resolve.Def, sc *scope) {
	nameNode := n.ChildByField("name")
	name := identText(nameNode)
	if name == "" {
		return
	}
	kind := resolve.FieldKind
	if sc.kind == "enum" {
		kind = resolve.EnumMemberKind
	}
	sig := resolve.Flatten(strings.TrimRight(strings.TrimSpace(n.Text()), ","))
	d := f.def(n, parent, sc, kind, name, sig)
	if d == nil {
		return
	}
	typ := n.ChildByField("type")
	if p := f.typePath(typ, nil, sc); p != nil {
		d.Type = &resolve.Ref{Path: p, Line: typ.StartLine()}
	}
	for _, c := range n.NamedChildren() {
		if c.Field() != "name" {
			f.uses(c, d, nil, sc)
		}
	}
}

func (f *file) function(n ts.Node, parent *resolve.Def, sc *scope) {
	name := identText(n.ChildByField("name"))
	kind := "function"
	if sc.path != nil && sc.kind != "" || sc.kind == "struct+fields" {
		kind = "method"
	}
	body := n.ChildByField("body")
	d := f.def(n, parent, sc, kind, name, signature(n, body))
	if d == nil {
		return
	}
	loc := map[string][]string{}
	params := n.ChildOfKind("parameters")
	for _, p := range params.NamedChildren() {
		if pn := identText(p.ChildByField("name")); pn != "" {
			loc[pn] = f.typePath(p.ChildByField("type"), nil, sc)
		}
	}
	ret := n.ChildByField("type")
	if p := f.typePath(ret, loc, sc); p != nil {
		d.Type = &resolve.Ref{Path: p, Line: ret.StartLine()}
	}
	f.uses(params, d, loc, sc)
	f.uses(ret, d, loc, sc)
	if body.IsNull() {
		return
	}
	// A function returning a type: the struct it returns is its own.
	inner := sc
	var ret0 ts.Node
	if ret.Text() == "type" {
		ret0 = returnedContainer(body)
		if !ret0.IsNull() {
			inner = &scope{parent: sc, def: d, path: appendPath(sc.path, name), kind: containerKinds[ret0.Kind()],
				names: map[string][]string{}}
		}
	}
	f.locals(body, loc, inner)
	if !ret0.IsNull() {
		f.container(ret0, d, inner)
		// The rest of the body: what precedes and follows the struct.
		body.Walk(func(x ts.Node) bool {
			if x.StartByte() == ret0.StartByte() && x.Kind() == ret0.Kind() {
				return false
			}
			if x.Kind() == "block" || x.Kind() == "return_expression" || x.Kind() == "expression_statement" {
				return true
			}
			f.uses(x, d, loc, inner)
			return false
		})
		return
	}
	f.uses(body, d, loc, inner)
}

// returnedContainer is the container declaration a type function's body
// returns directly, or null.
func returnedContainer(body ts.Node) ts.Node {
	for _, st := range body.NamedChildren() {
		if st.Kind() != "expression_statement" {
			continue
		}
		r := firstNamed(st)
		if r.Kind() != "return_expression" {
			continue
		}
		if v := firstNamed(r); containerKinds[v.Kind()] != "" {
			return v
		}
	}
	return ts.Node{}
}

func (f *file) variable(n ts.Node, name string, v ts.Node, parent *resolve.Def, sc *scope) {
	if kind, ok := containerKinds[v.Kind()]; ok {
		d := f.def(n, parent, sc, kind, name, containerSignature(n, v))
		if d == nil {
			return
		}
		if d.Summary == "" {
			d.Summary = containerDoc(v)
		}
		inner := &scope{parent: sc, def: d, path: appendPath(sc.path, name), kind: kind, names: map[string][]string{}}
		// enum(u8), union(enum), union(Tag): the tag type.
		for _, c := range v.NamedChildren() {
			switch c.Kind() {
			case "container_field", "function_declaration", "variable_declaration", "test_declaration",
				"comptime_declaration", "using_namespace_declaration", "comment":
			default:
				f.uses(c, d, nil, sc)
			}
		}
		f.container(v, d, inner)
		return
	}
	if v.Kind() == "error_set_declaration" {
		f.def(n, parent, sc, "error_set", name, varSignature(n, v))
		return
	}
	kind := "constant"
	if n.HasChild("var") {
		kind = "variable"
	}
	d := f.def(n, parent, sc, kind, name, varSignature(n, v))
	if d == nil {
		return
	}
	typ := n.ChildByField("type")
	if p := f.typePath(typ, nil, sc); p != nil {
		d.Type = &resolve.Ref{Path: p, Line: typ.StartLine()}
	} else if p := f.valuePath(v, nil, sc); p != nil && p[0] != "" {
		d.Type = &resolve.Ref{Path: p, Line: v.StartLine()}
	}
	f.uses(typ, d, nil, sc)
	f.uses(v, d, nil, sc)
}

// test records a test block: `test "name" {}` and `test decl {}` are test
// nodes; an unnamed `test {}` (usually referencing other files' tests)
// is its container's.
func (f *file) test(n ts.Node, parent *resolve.Def, sc *scope) {
	var title string
	var decl ts.Node
	for _, c := range n.NamedChildren() {
		switch c.Kind() {
		case "string":
			title, _ = stringLit(c)
		case "identifier":
			decl = c
			title = identText(c)
		}
	}
	title = clipTitle(title)
	block := n.ChildOfKind("block")
	if title == "" {
		f.uses(block, parent, f.blockLocals(block, sc), sc)
		return
	}
	d := f.def(n, parent, sc, "test", "test."+title, "test "+resolve.Flatten(firstLine(n.Text()[:max(0, block.StartByte()-n.StartByte())])))
	if d == nil {
		return
	}
	d.Name = title
	d.Attrs = map[string]any{"test": true, "test_kind": "test", "test_framework": "zig", "test_id": title}
	if !decl.IsNull() {
		f.uses(decl, d, nil, sc)
	}
	f.uses(block, d, f.blockLocals(block, sc), sc)
}

func (f *file) blockLocals(block ts.Node, sc *scope) map[string][]string {
	loc := map[string][]string{}
	f.locals(block, loc, sc)
	return loc
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(strings.TrimPrefix(s, "test"))
}

// clipTitle keeps a title to one line of at most 200 characters.
func clipTitle(t string) string {
	t = strings.Join(strings.Fields(t), " ")
	if len(t) > 200 {
		t = t[:200]
	}
	return t
}

// locals adds the names a body binds, with the paths of what they hold
// (nil when unknown): variables, and payloads (|x|) of unknown type.
func (f *file) locals(body ts.Node, loc map[string][]string, sc *scope) {
	body.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "variable_declaration":
			name, v, ok := varParts(x)
			if !ok {
				return true
			}
			if p := f.typePath(x.ChildByField("type"), loc, sc); p != nil {
				loc[name] = p
			} else if !v.IsNull() {
				loc[name] = f.valuePath(v, loc, sc)
			} else {
				loc[name] = nil
			}
		case "payload":
			for _, c := range x.NamedChildren() {
				if c.Kind() == "identifier" {
					loc[identText(c)] = nil
				}
			}
		case "struct_declaration", "enum_declaration", "union_declaration", "opaque_declaration":
			return false
		}
		return true
	})
}

// namePath is the path a bare name resolves to: a local's (nil when its
// value is unknown), the innermost container's declaration, else the
// name itself for the resolver to find at the top level or in the
// imports.
func (f *file) namePath(n ts.Node, loc map[string][]string, sc *scope) []string {
	switch n.Kind() {
	case "identifier":
		name := identText(n)
		if name == "" || name == "_" {
			return nil
		}
		if p, ok := loc[name]; ok {
			return slices.Clone(p)
		}
		for s := sc; s != nil && s.path != nil; s = s.parent {
			if p, ok := s.names[name]; ok {
				return slices.Clone(p)
			}
		}
		return []string{name}
	case "field_expression":
		obj := n.ChildByField("object")
		if obj.IsNull() {
			return nil
		}
		base := f.valuePath(obj, loc, sc)
		if base == nil {
			return nil
		}
		return append(base, identText(n.ChildByField("member")))
	}
	return nil
}

// valuePath is the path of an expression the resolver can follow: a
// name, a field chain, a call's result (by its stated return type), a
// struct literal's type, an import, or @This(). nil otherwise.
func (f *file) valuePath(n ts.Node, loc map[string][]string, sc *scope) []string {
	switch n.Kind() {
	case "identifier", "field_expression":
		return f.namePath(n, loc, sc)
	case "call_expression":
		fn := n.ChildByField("function")
		p := f.valuePath(fn, loc, sc)
		if p == nil {
			return nil
		}
		// List(u8): a type function's result is the type it returns, kept
		// as the function, whose members are the type's.
		if last := p[len(p)-1]; last != "" && unicode.IsUpper(rune(last[0])) {
			return p
		}
		return append(p, resolve.Call)
	case "builtin_function":
		switch builtinName(n) {
		case "@import":
			if imp := f.importOf(n, ""); imp != nil {
				return []string{imp.Local}
			}
		case "@This":
			if sc.path == nil {
				f.bind(&resolve.Import{Line: n.StartLine(), Local: "@This()", File: f.rel})
				return []string{"@This()"}
			}
			return slices.Clone(sc.path)
		}
	case "struct_initializer":
		return f.typePath(firstNamed(n), loc, sc)
	case "try_expression", "parenthesized_expression", "dereference_expression", "null_coercion_expression",
		"comptime_expression", "nosuspend_expression", "await_expression":
		return f.valuePath(firstNamed(n), loc, sc)
	case "unary_expression":
		if n.ChildByField("operator").Text() == "&" {
			return f.valuePath(n.ChildByField("argument"), loc, sc)
		}
	case "catch_expression":
		return f.valuePath(firstNamed(n), loc, sc)
	}
	return nil
}

// typePath is the path of the type a type expression names, through
// pointers, optionals and error unions; nil for builtin types, slices and
// arrays.
func (f *file) typePath(n ts.Node, loc map[string][]string, sc *scope) []string {
	switch n.Kind() {
	case "pointer_type", "nullable_type", "comptime_type_expression":
		kids := n.NamedChildren()
		for i := len(kids) - 1; i >= 0; i-- {
			switch kids[i].Kind() {
			case "address_space", "byte_alignment", "integer", "comment":
				continue
			}
			return f.typePath(kids[i], loc, sc)
		}
		return nil
	case "error_union_type":
		return f.typePath(n.ChildByField("ok"), loc, sc)
	case "identifier", "field_expression", "call_expression", "builtin_function":
		return f.valuePath(n, loc, sc)
	}
	return nil
}

// commonMethods are standard library method names; calls to them on
// receivers of unknown type are not matched to corpus methods by name.
var commonMethods = map[string]bool{}

func init() {
	for _, m := range strings.Fields(`init deinit append appendSlice appendAssumeCapacity items len get put getOrPut
		getPtr remove orderedRemove swapRemove contains count clear clearRetainingCapacity clearAndFree pop
		popOrNull resize ensureTotalCapacity ensureUnusedCapacity toOwnedSlice iterator next writer reader
		print write writeAll read readAll alloc free create destroy dupe realloc close open lock unlock wait
		signal format eql hash fetchPut fetchRemove insert keys values first last at set unset isSet
		capacity start join spawn run call reset flush seekTo items_ptr`) {
		commonMethods[m] = true
	}
}

// envFuncs read an environment variable named by their first string
// argument.
var envFuncs = map[string]bool{"getenv": true, "getEnvVarOwned": true, "hasEnvVar": true,
	"hasEnvVarConstant": true, "parseEnvVarInt": true}

// uses records calls and references in n for d (the file when d is nil).
func (f *file) uses(n ts.Node, d *resolve.Def, loc map[string][]string, sc *scope) {
	if n.IsNull() {
		return
	}
	add := func(u resolve.Use) {
		if len(u.Path) == 0 {
			return
		}
		if d == nil {
			f.mod.AddUse(u)
		} else {
			d.AddUse(u)
		}
	}
	src := f.rel
	if d != nil {
		src = d.Key
	}
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "call_expression":
			f.call(x, add, d, loc, sc)
			return false
		case "field_expression":
			obj := x.ChildByField("object")
			if obj.IsNull() {
				return false // .enum_literal, .field = value
			}
			if p := f.namePath(x, loc, sc); len(p) >= 2 && p[0] != "" {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			if obj.Kind() != "identifier" {
				f.uses(obj, d, loc, sc)
			}
			return false
		case "identifier":
			if p := f.namePath(x, loc, sc); p != nil && p[0] != "" {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			return false
		case "struct_initializer":
			t := firstNamed(x)
			tp := f.typePath(t, loc, sc)
			if tp != nil {
				add(resolve.Use{Path: tp, Line: x.StartLine()})
			} else {
				f.uses(t, d, loc, sc)
			}
			for _, il := range x.NamedChildren() {
				if il.Kind() != "initializer_list" {
					continue
				}
				for _, a := range il.NamedChildren() {
					if a.Kind() == "assignment_expression" {
						if l := a.ChildByField("left"); tp != nil && l.Kind() == "field_expression" && l.ChildByField("object").IsNull() {
							add(resolve.Use{Path: appendPath(tp, identText(l.ChildByField("member"))), Line: l.StartLine(), Field: true})
						}
						f.uses(a.ChildByField("right"), d, loc, sc)
						continue
					}
					f.uses(a, d, loc, sc)
				}
			}
			return false
		case "builtin_function":
			switch builtinName(x) {
			case "@import":
				f.importOf(x, "")
				return false
			case "@embedFile":
				if p, ok := builtinArg(x); ok {
					if rp := relPath(path.Dir(f.rel), p); rp != "" {
						f.refs = append(f.refs, extract.Ref{Src: src, Kind: "references", Path: rp, Line: x.StartLine()})
					}
				}
				return false
			case "@This":
				return false
			}
			return true
		case "variable_declaration":
			if _, v, ok := varParts(x); ok {
				f.uses(x.ChildByField("type"), d, loc, sc)
				f.uses(v, d, loc, sc)
				return false
			}
			return true
		case "parameter":
			f.uses(x.ChildByField("type"), d, loc, sc)
			return false
		case "payload", "comment", "string", "multiline_string", "character", "integer", "float", "builtin_type",
			"boolean", "break_label", "block_label", "asm_expression":
			return false
		}
		return true
	})
}

// call records a call: of a name, or of a function through a receiver
// whose path the resolver can follow (an import, a type, a typed value).
func (f *file) call(x ts.Node, add func(resolve.Use), d *resolve.Def, loc map[string][]string, sc *scope) {
	fn := x.ChildByField("function")
	line := x.StartLine()
	defer func() {
		for _, a := range callArgs(x) {
			f.uses(a, d, loc, sc)
		}
	}()
	switch fn.Kind() {
	case "identifier":
		if p := f.namePath(fn, loc, sc); p != nil && p[0] != "" {
			if _, local := loc[identText(fn)]; !local {
				add(resolve.Use{Path: p, Line: line, Call: true})
			}
		}
	case "field_expression":
		obj := fn.ChildByField("object")
		name := identText(fn.ChildByField("member"))
		if obj.IsNull() || name == "" {
			return
		}
		if envFuncs[name] {
			f.env(x, line)
		}
		p := f.valuePath(obj, loc, sc)
		// A method of a value (a local, a parameter): matched by name when
		// its type is unknown.
		value := obj.Kind() != "identifier" && obj.Kind() != "field_expression" && obj.Kind() != "builtin_function"
		if obj.Kind() == "identifier" {
			_, value = loc[identText(obj)]
		}
		switch {
		case p == nil || p[0] == "":
			if !commonMethods[name] {
				add(resolve.Use{Path: []string{"", name}, Line: line, Call: true})
			}
		default:
			add(resolve.Use{Path: append(p, name), Line: line, Call: true, Method: value, Strict: commonMethods[name]})
		}
		if obj.Kind() != "identifier" {
			f.uses(obj, d, loc, sc)
		}
	default:
		f.uses(fn, d, loc, sc)
	}
}

// env records an environment variable read by name.
func (f *file) env(call ts.Node, line int) {
	for _, a := range call.NamedChildren() {
		if a.Field() == "function" {
			continue
		}
		if s, ok := stringLit(a); ok {
			f.mod.AddEnv(s, line, false)
			return
		}
	}
}

// signature is a function's text up to its body.
func signature(n, body ts.Node) string {
	end := n.EndByte()
	if !body.IsNull() {
		end = body.StartByte()
	}
	s := n.Text()[:end-n.StartByte()]
	return resolve.Flatten(strings.TrimRight(strings.TrimSpace(s), ";{"))
}

// containerSignature is `pub const Cart = struct`, without the body.
func containerSignature(n, v ts.Node) string {
	s := n.Text()
	if i := strings.IndexByte(s[v.StartByte()-n.StartByte():], '{'); i >= 0 {
		s = s[:v.StartByte()-n.StartByte()+i]
	}
	return resolve.Flatten(strings.TrimSpace(s))
}

// varSignature is a declaration's text before its value, with the value
// when it is short.
func varSignature(n, v ts.Node) string {
	s := n.Text()
	if !v.IsNull() && v.EndByte()-v.StartByte() > 80 {
		s = strings.TrimRight(strings.TrimSpace(s[:v.StartByte()-n.StartByte()]), "=")
	}
	return resolve.Flatten(strings.TrimRight(strings.TrimSpace(s), ";"))
}

// docComment is the /// comment directly above n, and where it starts.
func docComment(n ts.Node) (string, int) {
	var lines []string
	start := 0
	next := n.StartLine()
	var prevs []ts.Node
	for c := n.Parent().FirstChild(); !c.IsNull() && c.StartByte() < n.StartByte(); c = c.NextSibling() {
		prevs = append(prevs, c)
	}
	for i := len(prevs) - 1; i >= 0; i-- {
		c := prevs[i]
		t := c.Text()
		if c.Kind() != "comment" || !strings.HasPrefix(t, "///") || strings.HasPrefix(t, "////") || c.EndLine() < next-1 {
			break
		}
		lines = append([]string{strings.TrimSpace(strings.TrimPrefix(t, "///"))}, lines...)
		start, next = c.StartByte(), c.StartLine()
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), start
}

// containerDoc is a container's //! comments: the file's, or a struct's
// at the start of its body.
func containerDoc(n ts.Node) string {
	var lines []string
	for _, c := range n.NamedChildren() {
		if c.Kind() != "comment" {
			if len(lines) > 0 {
				break
			}
			continue
		}
		if t := c.Text(); strings.HasPrefix(t, "//!") {
			lines = append(lines, strings.TrimSpace(strings.TrimPrefix(t, "//!")))
		} else if len(lines) > 0 {
			break
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func lineCount(src []byte) int {
	n := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		n++
	}
	return n
}

// addFileEdges adds the references and imports to whole files that
// resolve does not make: build.zig's root source files, and a
// manifest's path dependencies.
func addFileEdges(files []codegraph.File, raws []*file, pk *packages) []codegraph.File {
	idx := map[string]int{}
	for i, f := range files {
		idx[f.Path] = i
	}
	touched := map[int]bool{}
	edge := func(r fileRef) {
		i, ok := idx[path.Clean(strings.SplitN(r.src, "::", 2)[0])]
		if _, exists := idx[r.path]; !ok || !exists || r.src == r.path {
			return
		}
		for _, e := range files[i].Edges {
			if e.Src == r.src && e.Dst == r.path && e.Kind == r.kind {
				return
			}
		}
		files[i].Edges = append(files[i].Edges, codegraph.Edge{Src: r.src, Dst: r.path, Kind: r.kind,
			Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: r.line})
		touched[i] = true
	}
	for _, f := range raws {
		for _, r := range f.files {
			edge(r)
		}
		if f.zon != nil {
			for _, dep := range f.zon.deps {
				if b := pk.byDir[dep.dir]; b != nil {
					edge(fileRef{src: f.rel, path: b.rel, kind: "imports", line: dep.line})
				}
			}
		}
	}
	for i := range touched {
		slices.SortFunc(files[i].Edges, func(a, b codegraph.Edge) int {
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
