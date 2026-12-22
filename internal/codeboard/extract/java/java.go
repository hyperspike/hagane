// Package java extracts Java and Kotlin code graphs with tree-sitter, in
// one resolver pass so calls between the two languages link (kotlin.go).
//
// Keys use the package, as Go's do, because Java's package and directory
// agree by convention: `com.shop.Cart`, `com.shop.Cart.add`,
// `com.shop.Cart.Line` for a nested type. Classes in the default package
// (no package declaration) are keyed by file instead
// (`examples/Hello.java::Hello`), since example and test code repeats
// such names. Each package is a `package` node keyed `com.shop.*`,
// summarised by its package-info.java Javadoc.
//
// Same-package names resolve without imports (a package scope), imports
// bind classes by fully qualified name, `import a.b.*` star-imports a
// package, and static imports bind members. Inside a class a bare name is
// a member first (implicit this). The types parameters, locals, fields and
// return values state carry calls through receivers (`pricer.quote(x)`,
// `cart.items().get(0)`); `var x = new T()` takes T.
package java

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

// Extractor is the Java extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "java" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, warnings, err := x.ExtractRefs(ctx, opts)
	return files, warnings, err
}

// ExtractRefs implements extract.Linker: client requests link to routes
// and OpenAPI operations, and annotated methods and models to operations
// and schemas (http.go).
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool { return strings.HasSuffix(name, ".java") || isKotlin(name) },
		func(rel string) error {
			paths = append(paths, rel)
			return nil
		}); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	lang := func(rel string) *ts.Language {
		if isKotlin(rel) {
			return ts.Kotlin
		}
		return ts.Java
	}
	raws, ok, warnings, err := ts.ParseFiles(ctx, fsys, paths, lang, func(rel string, tree *ts.Tree) *raw {
		if isKotlin(rel) {
			r := parseKotlin(rel, tree)
			complexity.Measure(tree, complexity.Kotlin, r.mod.Defs)
			return r
		}
		r := parseFile(rel, tree)
		complexity.Measure(tree, complexity.Java, r.mod.Defs)
		return r
	})
	if err != nil {
		return nil, nil, nil, err
	}
	var files []*raw
	var mods []*resolve.Module
	var refs []extract.Ref
	for i, r := range raws {
		if ok[i] {
			files = append(files, r)
			mods = append(mods, r.mod)
			refs = append(refs, r.refs...)
		}
	}
	deferredEntries(files, fsys, opts)
	cmdEdges := picocliCommands(files)
	out, w := resolve.Resolve(mods)
	out, ext := addPackages(out, files)
	out = commandEdges(out, cmdEdges)
	return out, append(refs, ext...), append(warnings, w...), nil
}

// raw is a parsed file.
type raw struct {
	mod     *resolve.Module
	pkg     string
	pkgDoc  string // package-info.java's Javadoc
	imports []rawImport
	// refs are requests and OpenAPI links for extract.Link (http.go).
	refs []extract.Ref
	// ep is the file's entry points (entrypoints.go).
	ep entryState
}

type rawImport struct {
	line     int
	pkg      string
	names    []string // empty for a package wildcard
	wildcard bool
	// alias is a Kotlin `import a.B as C`'s C.
	alias string
	// members marks an import of a class's members: Java's `import
	// static a.B.*`, Kotlin's `import a.B.*` (names ends with B).
	members bool
}

// addPackages adds a package node per package, in its first file, with
// its files and each file's imports. Imports from packages outside the
// corpus become dependency refs (external.go).
func addPackages(files []codegraph.File, raws []*raw) ([]codegraph.File, []extract.Ref) {
	idx := map[string]int{}
	keys := map[string]bool{}
	for i, f := range files {
		idx[f.Path] = i
		for _, n := range f.Nodes {
			keys[n.Key] = true
		}
	}
	byPkg := map[string][]*raw{}
	var pkgs []string
	for _, r := range raws {
		if r.pkg == "" {
			continue
		}
		if byPkg[r.pkg] == nil {
			pkgs = append(pkgs, r.pkg)
		}
		byPkg[r.pkg] = append(byPkg[r.pkg], r)
	}
	slices.Sort(pkgs)
	touched := map[int]bool{}
	edge := func(file, src, dst, kind string, line int) {
		i, ok := idx[file]
		if !ok || src == dst {
			return
		}
		for _, e := range files[i].Edges {
			if e.Src == src && e.Dst == dst && e.Kind == kind {
				return
			}
		}
		files[i].Edges = append(files[i].Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind,
			Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: line})
		touched[i] = true
	}
	for _, p := range pkgs {
		rs := byPkg[p]
		slices.SortFunc(rs, func(a, b *raw) int { return strings.Compare(a.mod.Path, b.mod.Path) })
		first := rs[0].mod.Path
		i, ok := idx[first]
		if !ok {
			continue
		}
		doc := ""
		for _, r := range rs {
			if r.pkgDoc != "" {
				doc = r.pkgDoc
			}
		}
		key := p + ".*"
		files[i].Nodes = append(files[i].Nodes, codegraph.Node{Key: key, Kind: "package", Name: p, QualifiedName: p, Summary: doc})
		keys[key] = true
		touched[i] = true
		for _, r := range rs {
			edge(first, key, r.mod.Path, "contains", 0)
		}
	}
	for _, r := range raws {
		for _, imp := range r.imports {
			dst := imp.pkg + ".*"
			if !imp.wildcard {
				// The imported class (a static import's class).
				dst = imp.pkg + "." + imp.names[0]
			}
			if keys[dst] {
				edge(r.mod.Path, r.mod.Path, dst, "imports", imp.line)
			}
		}
	}
	var ext []extract.Ref
	for _, r := range raws {
		ext = append(ext, externalRefs(r, byPkg, keys)...)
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
	return files, ext
}

// file is the parser state for one file.
type file struct {
	rel, pkg string
	r        *raw
	// classes are the types whose annotations shape their methods'
	// routes (http.go).
	classes map[*resolve.Def]*webClass
}

func isTest(rel string) bool {
	if strings.Contains("/"+rel, "/src/test/") || strings.Contains("/"+rel, "/test/") {
		return true
	}
	b := strings.TrimSuffix(path.Base(rel), ".java")
	return strings.HasSuffix(b, "Test") || strings.HasSuffix(b, "Tests") || strings.HasSuffix(b, "IT")
}

func parseFile(rel string, tree *ts.Tree) *raw {
	src := tree.Source()
	r := &raw{mod: &resolve.Module{Path: rel, Language: "java", Lines: lineCount(src), ImplicitSelf: true,
		Test: isTest(rel), Generated: extract.IsGenerated(src)}}
	f := &file{rel: rel, r: r, classes: map[*resolve.Def]*webClass{}}
	root := tree.Root()
	for _, c := range root.NamedChildren() {
		switch c.Kind() {
		case "package_declaration":
			f.pkg = strings.Join(scoped(c.NamedChildren()[0]), ".")
			r.pkg = f.pkg
			r.mod.Package = f.pkg
			if path.Base(rel) == "package-info.java" {
				r.pkgDoc, _ = javadoc(c)
			}
		case "import_declaration":
			f.importDecl(c)
		}
	}
	for _, c := range root.NamedChildren() {
		f.decl(c, nil)
	}
	f.requests(root)
	f.grpc(root)
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "line_comment", "block_comment":
			if !strings.HasPrefix(n.Text(), "/**") {
				r.mod.Comments = append(r.mod.Comments, resolve.Comment{Line: n.StartLine(), Pos: n.StartByte(), Text: n.Text()})
			}
			return false
		case "method_invocation":
			envAccess(r.mod, n)
		}
		return true
	})
	r.mod.Compact()
	return r
}

// scoped is a dotted name's segments.
func scoped(n ts.Node) []string {
	switch n.Kind() {
	case "identifier", "type_identifier":
		return []string{n.Text()}
	case "scoped_identifier", "scoped_type_identifier":
		var out []string
		for _, c := range n.NamedChildren() {
			out = append(out, scoped(c)...)
		}
		return out
	}
	return nil
}

// splitQualified splits a qualified name at its first capitalised segment:
// the package before it, the class (and member) after.
func splitQualified(segs []string) (pkg string, rest []string) {
	for i, s := range segs {
		if s != "" && s[0] >= 'A' && s[0] <= 'Z' {
			return strings.Join(segs[:i], "."), segs[i:]
		}
	}
	return strings.Join(segs, "."), nil
}

func (f *file) importDecl(n ts.Node) {
	var name ts.Node
	star := false
	for _, c := range n.Children() {
		switch c.Kind() {
		case "asterisk":
			star = true
		case "scoped_identifier", "identifier":
			name = c
		}
	}
	segs := scoped(name)
	if len(segs) == 0 {
		return
	}
	pkg, rest := splitQualified(segs)
	line := n.StartLine()
	switch {
	case star && len(rest) == 0:
		f.r.mod.Imports = append(f.r.mod.Imports, &resolve.Import{Line: line, Package: pkg, Star: true})
		f.r.imports = append(f.r.imports, rawImport{line: line, pkg: pkg, wildcard: true})
	case star:
		// import static a.b.C.*: C's members, not modelled; C itself.
		f.r.imports = append(f.r.imports, rawImport{line: line, pkg: pkg, names: rest, members: true})
	case len(rest) > 0:
		f.r.mod.Imports = append(f.r.mod.Imports, &resolve.Import{Line: line, Package: pkg,
			Local: rest[len(rest)-1], Names: rest})
		f.r.imports = append(f.r.imports, rawImport{line: line, pkg: pkg, names: rest})
	}
}

// keyOf is a declaration's key: package-qualified, or file-based in the
// default package.
func (f *file) keyOf(member string) string {
	if f.pkg == "" {
		return f.rel + "::" + member
	}
	return f.pkg + "." + member
}

func (f *file) def(n ts.Node, parent *resolve.Def, kind, name string, body ts.Node) *resolve.Def {
	if name == "" {
		return nil
	}
	member := name
	if parent != nil {
		member = parent.Qualified + "." + name
		if f.pkg != "" {
			member = strings.TrimPrefix(member, f.pkg+".")
		}
	}
	qualified := member
	if f.pkg != "" {
		qualified = f.pkg + "." + member
	}
	d := &resolve.Def{Key: f.keyOf(member), Kind: kind, Name: name, Qualified: qualified, StartLine: n.StartLine(),
		EndLine: n.EndLine(), Signature: signature(n, body), Parent: parent, SpanStart: n.StartByte(), SpanEnd: n.EndByte()}
	if doc, start := javadoc(n); doc != "" {
		d.Summary, d.SpanStart = doc, start
	}
	if parent == nil && hasModifier(n, "private") {
		d.FilePrivate = true
	}
	f.r.mod.Defs = append(f.r.mod.Defs, d)
	f.annotations(n, d)
	return d
}

var typeKinds = map[string]string{"class_declaration": "class", "interface_declaration": "interface",
	"enum_declaration": "enum", "record_declaration": "record", "annotation_type_declaration": "interface"}

// decl handles a type declaration or a member of one.
func (f *file) decl(n ts.Node, parent *resolve.Def) {
	if kind, ok := typeKinds[n.Kind()]; ok {
		f.typeDecl(n, parent, kind)
		return
	}
	if parent == nil {
		return
	}
	switch n.Kind() {
	case "method_declaration", "annotation_type_element_declaration":
		if d := f.def(n, parent, "method", n.ChildByField("name").Text(), n.ChildByField("body")); d != nil {
			d.Type = typeRef(n.ChildByField("type"))
			f.function(n, d)
			f.methodRoutes(n, d, f.classes[parent])
			f.r.methodEntries(annotationsOf(n), d)
			f.generatedAPI(n, d)
			f.testMethod(n, d)
		}
	case "constructor_declaration", "compact_constructor_declaration":
		// <init>, the JVM's name: a constructor named like its class would
		// capture every Cart.x inside Cart through implicit this.
		if d := f.def(n, parent, "method", "<init>", n.ChildByField("body")); d != nil {
			f.function(n, d)
		}
	case "field_declaration", "constant_declaration":
		typ := n.ChildByField("type")
		for _, dc := range n.ChildrenByField("declarator") {
			d := f.def(n, parent, resolve.FieldKind, dc.ChildByField("name").Text(), dc.ChildByField("value"))
			if d == nil {
				continue
			}
			d.Type = typeRef(typ)
			f.uses(typ, d, nil)
			f.uses(dc.ChildByField("value"), d, locals(dc))
			if parent.Kind == "interface" || hasModifier(n, "static") && hasModifier(n, "final") {
				f.r.constant(d, typ.Text(), dc.ChildByField("value"))
			}
		}
	case "static_initializer", "block":
		f.uses(n, parent, locals(n))
	}
}

func (f *file) typeDecl(n ts.Node, parent *resolve.Def, kind string) {
	body := n.ChildByField("body")
	d := f.def(n, parent, kind, n.ChildByField("name").Text(), body)
	if d == nil {
		return
	}
	if w := webClassOf(n); w != nil {
		f.classes[d] = w
	}
	f.typeSchema(n, d)
	f.r.entryClass(d, annotationsOf(n))
	base := func(t ts.Node, rk string) {
		if p := typePath(t); p != nil {
			d.Bases = append(d.Bases, resolve.Ref{Path: p, Line: t.StartLine(), Kind: rk})
		}
		f.typeArgs(t, d)
	}
	for _, c := range n.Children() {
		switch c.Kind() {
		case "superclass":
			for _, t := range c.NamedChildren() {
				base(t, "inherits")
			}
		case "super_interfaces", "extends_interfaces":
			rk := "implements"
			if c.Kind() == "extends_interfaces" {
				rk = "inherits"
			}
			for _, tl := range c.NamedChildren() {
				for _, t := range tl.NamedChildren() {
					base(t, rk)
				}
			}
		case "type_parameters":
			f.uses(c, d, nil)
		case "formal_parameters":
			// A record's components are its fields.
			for _, p := range c.NamedChildren() {
				if fd := f.def(p, d, resolve.FieldKind, p.ChildByField("name").Text(), ts.Node{}); fd != nil {
					fd.Type = typeRef(p.ChildByField("type"))
					f.uses(p.ChildByField("type"), fd, nil)
				}
			}
		}
	}
	for _, c := range body.NamedChildren() {
		switch c.Kind() {
		case "enum_constant":
			if m := f.def(c, d, resolve.EnumMemberKind, c.ChildByField("name").Text(), ts.Node{}); m != nil {
				m.Signature = c.ChildByField("name").Text()
				f.uses(c.ChildByField("arguments"), m, nil)
				f.uses(c.ChildByField("body"), m, nil)
			}
		case "enum_body_declarations":
			for _, x := range c.NamedChildren() {
				f.decl(x, d)
			}
		default:
			f.decl(c, d)
		}
	}
	f.r.classEntries(d, header(n.Text(), n.StartByte(), body.StartByte()))
}

// header is a declaration's text before its body.
func header(text string, start, body int) string {
	if body > start && body-start <= len(text) {
		return text[:body-start]
	}
	return text
}

// function records a method's parameter, result and thrown types and its
// body.
func (f *file) function(n ts.Node, d *resolve.Def) {
	loc := locals(n)
	for _, c := range n.Children() {
		switch c.Field() {
		case "type", "parameters", "body", "type_parameters":
			f.uses(c, d, loc)
		}
		if c.Kind() == "throws" {
			f.uses(c, d, loc)
		}
	}
}

// annotations are uses of their types.
func (f *file) annotations(n ts.Node, d *resolve.Def) {
	mods := n.ChildOfKind("modifiers")
	for _, a := range mods.NamedChildren() {
		if a.Kind() == "marker_annotation" || a.Kind() == "annotation" {
			if p := scoped(a.ChildByField("name")); p != nil {
				d.AddUse(resolve.Use{Path: p, Line: a.StartLine()})
			}
			f.uses(a.ChildByField("arguments"), d, nil)
		}
	}
}

func hasModifier(n ts.Node, word string) bool {
	mods := n.ChildOfKind("modifiers")
	for _, c := range mods.Children() {
		if c.Text() == word {
			return true
		}
	}
	return false
}

// typePath is the path a type names, without type arguments or array
// brackets; nil for primitive types and var.
func typePath(n ts.Node) []string {
	switch n.Kind() {
	case "type_identifier":
		if n.Text() == "var" {
			return nil
		}
		return []string{n.Text()}
	case "scoped_type_identifier":
		return scoped(n)
	case "generic_type":
		for _, c := range n.NamedChildren() {
			if c.Kind() != "type_arguments" {
				return typePath(c)
			}
		}
	case "array_type":
		return nil // an array's members are not the element type's
	case "annotated_type":
		for _, c := range n.NamedChildren() {
			if p := typePath(c); p != nil {
				return p
			}
		}
	}
	return nil
}

func typeRef(n ts.Node) *resolve.Ref {
	if p := typePath(n); p != nil && !boxed[p[len(p)-1]] {
		return &resolve.Ref{Path: p, Line: n.StartLine()}
	}
	return nil
}

// boxed are java.lang types whose members are never the corpus's.
var boxed = map[string]bool{"String": true, "Object": true, "Integer": true, "Long": true, "Boolean": true,
	"Double": true, "Float": true, "Short": true, "Byte": true, "Character": true, "Void": true}

func (f *file) typeArgs(n ts.Node, d *resolve.Def) {
	n.Walk(func(x ts.Node) bool {
		if x.Kind() == "type_arguments" {
			f.uses(x, d, nil)
			return false
		}
		return true
	})
}

// commonMethods are JDK method names; calls to them on receivers of
// unknown type are not matched to corpus methods by name.
var commonMethods = map[string]bool{}

func init() {
	for _, m := range strings.Fields(`add addAll append apply accept size isEmpty get set put putAll remove contains
		containsKey containsValue clear equals hashCode toString compareTo stream map filter collect forEach
		iterator hasNext next length charAt substring indexOf startsWith endsWith trim split format valueOf
		getClass close read write flush keySet values entrySet getKey getValue orElse orElseThrow isPresent
		ifPresent of ofNullable sort subList toArray asList join wait notify notifyAll run call start
		getName getMessage printStackTrace println print intValue longValue name ordinal build builder
		then thenApply thenAccept complete join lock unlock await signal test reduce findFirst anyMatch`) {
		commonMethods[m] = true
	}
}

// uses records calls and references in n for d (the file when d is nil).
func (f *file) uses(n ts.Node, d *resolve.Def, loc map[string][]string) {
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
		case "method_invocation":
			f.invocation(x, add, d, loc)
			return false
		case "object_creation_expression":
			t := x.ChildByField("type")
			if p := typePath(t); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine(), Call: true})
			}
			f.typeArgs(t, d)
			for _, c := range x.NamedChildren() {
				if c.Field() != "type" {
					f.uses(c, d, loc)
				}
			}
			return false
		case "field_access":
			if p := f.receiverPath(x, loc); len(p) >= 2 {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			if o := x.ChildByField("object"); o.Kind() != "this" && o.Kind() != "super" {
				f.uses(o, d, loc)
			}
			return false
		case "method_reference":
			// Cart::add, this::go
			kids := x.NamedChildren()
			if len(kids) == 2 {
				if p := f.receiverPath(kids[0], loc); p != nil {
					if kids[0].Kind() == "type_identifier" || kids[0].Kind() == "scoped_type_identifier" {
						p = typePath(kids[0])
					}
					add(resolve.Use{Path: append(p, kids[1].Text()), Line: x.StartLine(), Call: true, Method: true,
						Strict: commonMethods[kids[1].Text()]})
				}
			}
			return false
		case "identifier":
			if _, local := loc[x.Text()]; !local {
				add(resolve.Use{Path: []string{x.Text()}, Line: x.StartLine()})
			}
			return false
		case "type_identifier", "scoped_type_identifier":
			if p := typePath(x); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			return false
		case "marker_annotation", "annotation":
			if p := scoped(x.ChildByField("name")); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			f.uses(x.ChildByField("arguments"), d, loc)
			return false
		case "line_comment", "block_comment", "string_literal", "character_literal", "this", "super",
			"decimal_integer_literal", "hex_integer_literal", "decimal_floating_point_literal", "true", "false",
			"null_literal", "integral_type", "floating_point_type", "boolean_type", "void_type":
			return false
		case "formal_parameter", "catch_formal_parameter", "spread_parameter":
			// Names are locals; types are uses.
			for _, c := range x.NamedChildren() {
				if c.Field() != "name" && c.Kind() != "identifier" {
					f.uses(c, d, loc)
				}
			}
			return false
		case "variable_declarator":
			f.uses(x.ChildByField("value"), d, loc)
			return false
		}
		return true
	})
}

// invocation records a method call: on this, super, a receiver whose type
// the path can follow, or a bare name (a member or a static import).
func (f *file) invocation(x ts.Node, add func(resolve.Use), d *resolve.Def, loc map[string][]string) {
	name := x.ChildByField("name").Text()
	obj := x.ChildByField("object")
	line := x.StartLine()
	defer f.uses(x.ChildByField("arguments"), d, loc)
	switch {
	case obj.IsNull():
		if _, local := loc[name]; !local {
			add(resolve.Use{Path: []string{name}, Line: line, Call: true})
		}
	case obj.Kind() == "this":
		add(resolve.Use{Path: []string{resolve.Self, name}, Line: line, Call: true})
	case obj.Kind() == "super":
		add(resolve.Use{Path: []string{resolve.Super, name}, Line: line, Call: true})
	default:
		if p := f.receiverPath(obj, loc); p != nil {
			add(resolve.Use{Path: append(p, name), Line: line, Call: true, Method: true, Strict: commonMethods[name]})
		} else if !commonMethods[name] {
			add(resolve.Use{Path: []string{"", name}, Line: line, Call: true})
		}
		if obj.Kind() != "identifier" {
			f.uses(obj, d, loc)
		}
	}
}

// receiverPath is the path of an expression whose type the resolver can
// follow: this, a local by its stated type, a name, a field, a call's
// result or a new object. nil otherwise.
func (f *file) receiverPath(n ts.Node, loc map[string][]string) []string {
	switch n.Kind() {
	case "this":
		return []string{resolve.Self}
	case "identifier":
		if t, ok := loc[n.Text()]; ok {
			return slices.Clone(t)
		}
		return []string{n.Text()}
	case "type_identifier", "scoped_type_identifier", "scoped_identifier":
		return scoped(n)
	case "field_access":
		o := n.ChildByField("object")
		var base []string
		switch o.Kind() {
		case "this":
			base = []string{resolve.Self}
		case "super":
			base = []string{resolve.Super}
		default:
			base = f.receiverPath(o, loc)
		}
		if base == nil {
			return nil
		}
		return append(base, n.ChildByField("field").Text())
	case "method_invocation":
		o := n.ChildByField("object")
		name := n.ChildByField("name").Text()
		var base []string
		switch {
		case o.IsNull():
			base = []string{name}
		case o.Kind() == "this":
			base = []string{resolve.Self, name}
		default:
			if b := f.receiverPath(o, loc); b != nil {
				base = append(b, name)
			}
		}
		if base == nil {
			return nil
		}
		return append(base, resolve.Call)
	case "object_creation_expression":
		return typePath(n.ChildByField("type"))
	case "parenthesized_expression":
		if kids := n.NamedChildren(); len(kids) == 1 {
			return f.receiverPath(kids[0], loc)
		}
	case "cast_expression":
		return typePath(n.ChildByField("type"))
	}
	return nil
}

// locals are the names n binds, with the types they state (nil when
// none, or var without new): parameters, local variables, catch and
// for-each variables, lambda parameters, resources and patterns.
func locals(n ts.Node) map[string][]string {
	loc := map[string][]string{}
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "formal_parameter", "spread_parameter", "catch_formal_parameter", "enhanced_for_statement",
			"resource", "type_pattern", "record_pattern_component":
			name := x.ChildByField("name")
			if name.IsNull() {
				for _, c := range x.NamedChildren() {
					if c.Kind() == "identifier" {
						name = c
					}
				}
			}
			if !name.IsNull() {
				loc[name.Text()] = typePath(x.ChildByField("type"))
			}
		case "local_variable_declaration":
			typ := typePath(x.ChildByField("type"))
			for _, dc := range x.ChildrenByField("declarator") {
				t := typ
				if t == nil && x.ChildByField("type").Text() == "var" {
					if v := dc.ChildByField("value"); v.Kind() == "object_creation_expression" {
						t = typePath(v.ChildByField("type"))
					}
				}
				loc[dc.ChildByField("name").Text()] = t
			}
		case "lambda_expression":
			params := x.ChildByField("parameters")
			if params.Kind() == "identifier" {
				loc[params.Text()] = nil
			}
			for _, c := range params.NamedChildren() {
				if c.Kind() == "identifier" {
					loc[c.Text()] = nil
				}
			}
		}
		return true
	})
	return loc
}

// signature is a declaration's text up to its body, without annotations.
func signature(n, body ts.Node) string {
	start := n.StartByte()
	if mods := n.ChildOfKind("modifiers"); !mods.IsNull() {
		start = -1
		for _, c := range mods.Children() {
			if c.Kind() != "marker_annotation" && c.Kind() != "annotation" && c.Kind() != "line_comment" && c.Kind() != "block_comment" {
				start = c.StartByte()
				break
			}
		}
		if start < 0 {
			start = mods.EndByte()
		}
	}
	end := n.EndByte()
	if !body.IsNull() && body.StartByte() > start {
		end = body.StartByte()
	}
	if end < start {
		return ""
	}
	s := n.Text()[start-n.StartByte() : end-n.StartByte()]
	return resolve.Flatten(strings.TrimRight(strings.TrimSpace(s), ";={"))
}

// javadoc is the /** */ comment directly above n, and where it starts.
func javadoc(n ts.Node) (string, int) {
	var prev ts.Node
	for c := n.Parent().FirstChild(); !c.IsNull() && c.StartByte() < n.StartByte(); c = c.NextSibling() {
		prev = c
	}
	if prev.IsNull() || prev.Kind() != "block_comment" || !strings.HasPrefix(prev.Text(), "/**") ||
		prev.EndLine() < n.StartLine()-1 {
		return "", 0
	}
	lines := strings.Split(resolve.CleanComment(prev.Text()), "\n")
	var out []string
	for _, l := range lines {
		if strings.HasPrefix(l, "@") {
			break // block tags (@param, @return) after the description
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n")), prev.StartByte()
}

func lineCount(src []byte) int {
	n := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		n++
	}
	return n
}

// envAccess links System.getenv("X").
func envAccess(m *resolve.Module, n ts.Node) {
	if n.ChildByField("name").Text() != "getenv" {
		return
	}
	if o := n.ChildByField("object").Text(); o != "System" && o != "java.lang.System" {
		return
	}
	args := n.ChildByField("arguments").NamedChildren()
	if len(args) == 0 || args[0].Kind() != "string_literal" {
		return
	}
	var b strings.Builder
	for _, c := range args[0].NamedChildren() {
		if c.Kind() != "string_fragment" {
			return
		}
		b.WriteString(c.Text())
	}
	m.AddEnv(b.String(), n.StartLine(), false)
}
