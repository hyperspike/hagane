// Package csharp extracts C# code graphs with tree-sitter.
//
// Namespaces do not follow directories, so keys are file-based:
// `src/Cart.cs::Shop.Orders.Cart.Add`, qualified `Shop.Orders.Cart.Add`.
// Each file's namespace is a `namespace` node, and a namespace is a scope
// shared by every file that declares it (types need no `using` within it,
// and see their enclosing namespaces). `using X.Y;` imports a namespace and
// `using A = X.Y.Z;` aliases a type. The parts of a `partial` type are
// nodes in their files; the first part (by path) is the type, the others
// `define` it, and every part's members belong to it.
//
// Inside a type a bare name is a member first (implicit this), and the
// types parameters, locals, fields, properties and return values state
// carry calls through receivers; `var x = new T()` takes T.
package csharp

import (
	"bytes"
	"context"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/complexity"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Extractor is the C# extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "csharp" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, warnings, err := x.ExtractRefs(ctx, opts)
	return files, warnings, err
}

// ExtractRefs implements extract.Linker: client requests link to routes
// and OpenAPI operations, and annotated actions and DTOs to operations and
// schemas (http.go).
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool { return strings.HasSuffix(name, ".cs") },
		func(rel string) error {
			paths = append(paths, rel)
			return nil
		}); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	raws, ok, warnings, err := ts.ParseFiles(ctx, fsys, paths, func(string) *ts.Language { return ts.CSharp },
		func(rel string, tree *ts.Tree) *file {
			r := parseFile(rel, tree)
			complexity.Measure(tree, complexity.CSharp, r.m.Defs)
			return r
		})
	if err != nil {
		return nil, nil, nil, err
	}
	var mods []*resolve.Module
	var refs []extract.Ref
	var facts []efFact
	flags := map[string]efFlags{}
	msb := newMSBuild(fsys, walkMSBuild(fsys, opts))
	// Namespaces the corpus declares are its own, not a package's, even
	// where a package of that name exists (a repository of the package).
	own := map[string]bool{}
	// names are every name the corpus declares: a use of one is not a
	// package's type.
	names := map[string]bool{}
	for i, f := range raws {
		if !ok[i] {
			continue
		}
		if f.m.Package != "" {
			own[f.m.Package] = true
		}
		for _, d := range f.m.Defs {
			names[d.Name] = true
		}
	}
	for i, f := range raws {
		if ok[i] {
			if proj := msb.projectOf(f.rel); proj != "" {
				p := msb.project(proj)
				f.implicit, f.manifests = p.usings, p.files
			}
			mods = append(mods, f.m)
			refs = append(refs, f.refs...)
			refs = append(refs, f.externalRefs(own, names)...)
			for _, fc := range f.efFacts {
				fc.file = f.rel
				facts = append(facts, fc)
			}
			flags[f.rel] = f.efFlags
		}
	}
	out, w := resolve.Resolve(mods)
	refs = append(refs, efTables(fsys, out, facts, flags)...)
	return out, refs, append(warnings, w...), nil
}

type file struct {
	rel string
	m   *resolve.Module
	// refs are requests and OpenAPI links for extract.Link, and ctrl the
	// types' routing attributes (http.go).
	refs []extract.Ref
	ctrl map[*resolve.Def]*controller
	vars map[string][]ts.Node // initializers by declared name (http.go)
	// efFacts and efFlags are what the file says about Entity Framework
	// entities (ef.go).
	efFacts []efFact
	efFlags efFlags
	// usings are the file's using directives, for packages (external.go);
	// implicit its project's <Using> items, and manifests the MSBuild
	// files the project reads (msbuild.go).
	usings    []csUsing
	implicit  []csUsing
	manifests []string
}

func isTest(rel string) bool {
	for _, s := range strings.Split(path.Dir(rel), "/") {
		if s == "test" || s == "tests" || strings.HasSuffix(s, ".Tests") || strings.HasSuffix(s, ".Test") ||
			s == "Tests" || s == "Test" {
			return true
		}
	}
	b := strings.TrimSuffix(path.Base(rel), ".cs")
	return strings.HasSuffix(b, "Tests") || strings.HasSuffix(b, "Test")
}

func parseFile(rel string, tree *ts.Tree) *file {
	src := tree.Source()
	m := &resolve.Module{Path: rel, Language: "csharp", Lines: lineCount(src), ImplicitSelf: true, Test: isTest(rel),
		Generated: extract.IsGenerated(src) || strings.HasSuffix(rel, ".g.cs") || strings.HasSuffix(rel, ".Designer.cs")}
	f := &file{rel: rel, m: m, ctrl: map[*resolve.Def]*controller{}}
	root := tree.Root()
	f.members(root, nil)
	f.minimal(root)
	f.grpc(root)
	f.ef(root)
	// Using directives anywhere at the top (also inside namespaces).
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "using_directive":
			f.using(n)
			return false
		case "comment":
			if !strings.HasPrefix(n.Text(), "///") {
				m.Comments = append(m.Comments, resolve.Comment{Line: n.StartLine(), Pos: n.StartByte(), Text: n.Text()})
			}
			return false
		case "invocation_expression":
			envAccess(m, n)
		}
		return true
	})
	// A namespace sees its enclosing namespaces' types.
	if m.Package != "" {
		segs := strings.Split(m.Package, ".")
		for i := len(segs) - 1; i >= 1; i-- {
			m.Imports = append(m.Imports, &resolve.Import{Package: strings.Join(segs[:i], "."), Star: true})
		}
	}
	m.Compact()
	return f
}

// qualified is a name's segments: Shop.Orders, global::X.
func qualified(n ts.Node) []string {
	switch n.Kind() {
	case "identifier":
		return []string{n.Text()}
	case "qualified_name":
		return append(qualified(n.ChildByField("qualifier")), qualified(n.ChildByField("name"))...)
	case "generic_name":
		return qualified(n.ChildOfKind("identifier"))
	case "alias_qualified_name":
		return qualified(n.ChildByField("name"))
	}
	return nil
}

func (f *file) using(n ts.Node) {
	static := false
	for _, c := range n.Children() {
		static = static || c.Kind() == "static"
	}
	alias := n.ChildByField("name")
	var target ts.Node
	for _, c := range n.NamedChildren() {
		if c.Field() != "name" {
			target = c
		}
	}
	segs := qualified(target)
	if len(segs) == 0 {
		return
	}
	line := n.StartLine()
	f.usings = append(f.usings, csUsing{line: line, segs: segs, static: static, alias: !alias.IsNull()})
	if !alias.IsNull() {
		f.usings[len(f.usings)-1].local = alias.Text()
	}
	if static {
		return // static members of a type: not modelled
	}
	if !alias.IsNull() {
		// using A = X.Y.Z: most aliases name a type.
		f.m.Imports = append(f.m.Imports, &resolve.Import{Line: line, Local: alias.Text(),
			Package: strings.Join(segs[:len(segs)-1], "."), Names: segs[len(segs)-1:]})
		return
	}
	f.m.Imports = append(f.m.Imports, &resolve.Import{Line: line, Package: strings.Join(segs, "."), Star: true})
}

var typeKinds = map[string]string{"class_declaration": "class", "struct_declaration": "struct",
	"interface_declaration": "interface", "enum_declaration": "enum", "record_declaration": "record",
	"record_struct_declaration": "record"}

// members handles a compilation unit, namespace body or type body; parent
// is the enclosing namespace or type.
func (f *file) members(n ts.Node, parent *resolve.Def) {
	for _, c := range n.NamedChildren() {
		switch c.Kind() {
		case "file_scoped_namespace_declaration":
			// Every later declaration of the file is in it.
			parent = f.namespace(c, parent)
		case "namespace_declaration":
			ns := f.namespace(c, parent)
			f.members(c.ChildByField("body"), ns)
		default:
			f.member(c, parent)
		}
	}
}

// namespace records a namespace node in this file.
func (f *file) namespace(n ts.Node, parent *resolve.Def) *resolve.Def {
	segs := qualified(n.ChildByField("name"))
	if len(segs) == 0 {
		return parent
	}
	name := strings.Join(segs, ".")
	if parent != nil {
		name = parent.Qualified + "." + name
	}
	d := &resolve.Def{Key: f.rel + "::" + name, Kind: "namespace", Name: name, Qualified: name, StartLine: n.StartLine(),
		EndLine: n.EndLine(), Signature: "namespace " + name, Scope: true, SpanStart: n.StartByte(), SpanEnd: n.EndByte()}
	f.m.Defs = append(f.m.Defs, d)
	if f.m.Package == "" {
		f.m.Package = name
	}
	return d
}

func (f *file) def(n ts.Node, parent *resolve.Def, kind, name string, body ts.Node) *resolve.Def {
	if name == "" {
		return nil
	}
	qualified := name
	if parent != nil {
		qualified = parent.Qualified + "." + name
	}
	d := &resolve.Def{Key: f.rel + "::" + qualified, Kind: kind, Name: name, Qualified: qualified,
		StartLine: n.StartLine(), EndLine: n.EndLine(), Signature: signature(n, body), Parent: parent,
		SpanStart: n.StartByte(), SpanEnd: n.EndByte()}
	if doc, start := xmlDoc(n); doc != "" {
		d.Summary, d.SpanStart = doc, start
	}
	f.m.Defs = append(f.m.Defs, d)
	f.attributes(n, d)
	return d
}

// member handles a type or a type's member.
func (f *file) member(n ts.Node, parent *resolve.Def) {
	if kind, ok := typeKinds[n.Kind()]; ok {
		f.typeDecl(n, parent, kind)
		return
	}
	if parent == nil || parent.Kind == "namespace" {
		if n.Kind() == "delegate_declaration" {
			if d := f.def(n, parent, "delegate", n.ChildByField("name").Text(), ts.Node{}); d != nil {
				f.function(n, d)
			}
		}
		return
	}
	switch n.Kind() {
	case "method_declaration", "operator_declaration", "conversion_operator_declaration", "local_function_statement":
		name := n.ChildByField("name").Text()
		if n.Kind() != "method_declaration" && name == "" {
			name = "operator"
		}
		if d := f.memberDef(n, parent, "method", name, n.ChildByField("body")); d != nil {
			d.Type = typeRef(n.ChildByField("returns"))
			f.function(n, d)
			if n.Kind() == "method_declaration" {
				f.actionRoutes(n, d, f.ctrl[parent])
				testMethod(n, d)
			}
		}
	case "constructor_declaration", "destructor_declaration":
		name := ".ctor"
		if n.Kind() == "destructor_declaration" {
			name = "Finalize"
		}
		if d := f.memberDef(n, parent, "method", name, n.ChildByField("body")); d != nil {
			f.function(n, d)
		}
	case "property_declaration", "indexer_declaration", "event_declaration":
		name := n.ChildByField("name").Text()
		if n.Kind() == "indexer_declaration" {
			name = "this[]"
		}
		body := n.ChildByField("accessors")
		if body.IsNull() {
			body = n.ChildByField("value")
		}
		if d := f.memberDef(n, parent, "property", name, body); d != nil {
			d.Type = typeRef(n.ChildByField("type"))
			f.function(n, d)
		}
	case "field_declaration", "event_field_declaration":
		vd := n.ChildOfKind("variable_declaration")
		typ := vd.ChildByField("type")
		for _, dc := range vd.NamedChildren() {
			if dc.Kind() != "variable_declarator" {
				continue
			}
			d := f.memberDef(n, parent, resolve.FieldKind, dc.ChildByField("name").Text(), ts.Node{})
			if d == nil {
				continue
			}
			d.Type = typeRef(typ)
			f.uses(typ, d, nil)
			f.uses(dc, d, locals(dc))
		}
	default:
		if _, ok := typeKinds[n.Kind()]; ok {
			f.typeDecl(n, parent, typeKinds[n.Kind()])
		}
	}
}

// memberDef records a member; a member of a partial type belongs to the
// type through ImplOf (so every part's members are the type's).
func (f *file) memberDef(n ts.Node, parent *resolve.Def, kind, name string, body ts.Node) *resolve.Def {
	if !parent.Partial {
		return f.def(n, parent, kind, name, body)
	}
	d := f.def(n, parent, kind, name, body)
	if d == nil {
		return nil
	}
	d.Parent = nil
	d.ImplOf = &resolve.Ref{Path: []string{parent.Name}, Line: n.StartLine()}
	return d
}

func hasModifier(n ts.Node, word string) bool {
	for _, c := range n.Children() {
		if c.Kind() == "modifier" && c.Text() == word {
			return true
		}
	}
	return false
}

func (f *file) typeDecl(n ts.Node, parent *resolve.Def, kind string) {
	body := n.ChildByField("body")
	var d *resolve.Def
	if parent != nil && parent.Partial {
		d = f.memberDef(n, parent, kind, n.ChildByField("name").Text(), body)
	} else {
		d = f.def(n, parent, kind, n.ChildByField("name").Text(), body)
	}
	if d == nil {
		return
	}
	f.ctrl[d] = f.typeLinks(n, d, kind)
	if hasModifier(n, "partial") && (parent == nil || parent.Kind == "namespace") {
		d.Partial = true
		d.ImplOf = &resolve.Ref{Path: []string{d.Name}, Line: n.StartLine()}
	}
	for _, c := range n.NamedChildren() {
		switch c.Kind() {
		case "base_list":
			for _, b := range c.NamedChildren() {
				t := b
				if b.Kind() == "primary_constructor_base_type" {
					t = b.NamedChildren()[0]
				}
				if p := typePath(t); p != nil {
					// Class or interface is the target's to say.
					d.Bases = append(d.Bases, resolve.Ref{Path: p, Line: b.StartLine()})
				}
				f.typeArgs(b, d)
			}
		case "type_parameter_list", "type_parameter_constraints_clause":
			f.uses(c, d, nil)
		case "parameter_list":
			// A record's positional parameters are its properties.
			for _, p := range c.NamedChildren() {
				if p.Kind() != "parameter" {
					continue
				}
				if pd := f.def(p, d, "property", p.ChildByField("name").Text(), ts.Node{}); pd != nil {
					pd.Type = typeRef(p.ChildByField("type"))
					f.uses(p.ChildByField("type"), pd, nil)
				}
			}
		}
	}
	if kind == "enum" {
		for _, m := range body.NamedChildren() {
			if m.Kind() == "enum_member_declaration" {
				if e := f.def(m, d, resolve.EnumMemberKind, m.ChildByField("name").Text(), ts.Node{}); e != nil {
					e.Signature = m.ChildByField("name").Text()
					f.uses(m.ChildByField("value"), e, nil)
				}
			}
		}
		return
	}
	for _, m := range body.NamedChildren() {
		f.member(m, d)
	}
}

// function records a member's parameter, result and body uses.
func (f *file) function(n ts.Node, d *resolve.Def) {
	loc := locals(n)
	for _, c := range n.Children() {
		switch c.Field() {
		case "returns", "type", "parameters", "body", "accessors", "value", "type_parameters":
			f.uses(c, d, loc)
		}
		switch c.Kind() {
		case "constructor_initializer", "arrow_expression_clause", "type_parameter_constraints_clause":
			f.uses(c, d, loc)
		}
	}
}

// attributes are uses of their types: [Serializable] names
// SerializableAttribute or Serializable.
func (f *file) attributes(n ts.Node, d *resolve.Def) {
	for _, al := range n.Children() {
		if al.Kind() != "attribute_list" {
			continue
		}
		for _, a := range al.NamedChildren() {
			if a.Kind() != "attribute" {
				continue
			}
			if p := qualified(a.ChildByField("name")); p != nil {
				d.AddUse(resolve.Use{Path: p, Line: a.StartLine()})
				q := slices.Clone(p)
				q[len(q)-1] += "Attribute"
				d.AddUse(resolve.Use{Path: q, Line: a.StartLine()})
			}
			f.uses(a.ChildOfKind("attribute_argument_list"), d, nil)
		}
	}
}

// typePath is the path a type names, without type arguments,
// nullability or arrays; nil for predefined types and var.
func typePath(n ts.Node) []string {
	switch n.Kind() {
	case "identifier":
		if n.Text() == "var" || n.Text() == "dynamic" {
			return nil
		}
		return []string{n.Text()}
	case "qualified_name", "generic_name", "alias_qualified_name":
		return qualified(n)
	case "nullable_type":
		return typePath(n.ChildByField("type"))
	}
	return nil
}

func typeRef(n ts.Node) *resolve.Ref {
	if p := typePath(n); p != nil {
		return &resolve.Ref{Path: p, Line: n.StartLine()}
	}
	return nil
}

func (f *file) typeArgs(n ts.Node, d *resolve.Def) {
	n.Walk(func(x ts.Node) bool {
		if x.Kind() == "type_argument_list" {
			f.uses(x, d, nil)
			return false
		}
		return true
	})
}

// commonMethods are .NET method names; calls to them on receivers of
// unknown type are not matched to corpus methods by name.
var commonMethods = map[string]bool{}

func init() {
	for _, m := range strings.Fields(`Add AddRange Remove RemoveAt Clear Contains ContainsKey TryGetValue Count Any All
		Select Where First FirstOrDefault Single SingleOrDefault Last LastOrDefault ToList ToArray ToDictionary
		OrderBy OrderByDescending ThenBy GroupBy Sum Min Max Average Aggregate Skip Take Distinct Concat
		Equals GetHashCode ToString GetType CompareTo Dispose DisposeAsync ConfigureAwait Wait Result
		Append AppendLine Format Join Split Trim Substring IndexOf StartsWith EndsWith Replace ToLower ToUpper
		Get Set Insert Keys Values GetEnumerator MoveNext Write WriteLine Read ReadLine Flush Close
		Invoke BeginInvoke SetResult SetException Cancel Log LogInformation LogWarning LogError LogDebug`) {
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
			f.m.AddUse(u)
		} else {
			d.AddUse(u)
		}
	}
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "invocation_expression":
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
		case "member_access_expression":
			if p := f.receiverPath(x, loc); len(p) >= 2 {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			if e := x.ChildByField("expression"); e.Kind() != "this" && e.Kind() != "base" {
				f.uses(e, d, loc)
			}
			return false
		case "identifier":
			if _, local := loc[x.Text()]; !local {
				add(resolve.Use{Path: []string{x.Text()}, Line: x.StartLine()})
			}
			return false
		case "qualified_name", "generic_name":
			if p := typePath(x); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			f.typeArgs(x, d)
			return false
		case "attribute_list":
			return false
		case "parameter":
			for _, c := range x.NamedChildren() {
				if c.Field() != "name" {
					f.uses(c, d, loc)
				}
			}
			return false
		case "variable_declarator":
			for _, c := range x.NamedChildren() {
				if c.Field() != "name" {
					f.uses(c, d, loc)
				}
			}
			return false
		case "comment", "string_literal", "verbatim_string_literal", "raw_string_literal", "character_literal",
			"integer_literal", "real_literal", "boolean_literal", "null_literal", "predefined_type", "this", "base":
			return false
		}
		return true
	})
}

// invocation records a call: a bare name, this.M, base.M, or a receiver
// whose type the path can follow.
func (f *file) invocation(x ts.Node, add func(resolve.Use), d *resolve.Def, loc map[string][]string) {
	fn := x.ChildByField("function")
	line := x.StartLine()
	defer f.uses(x.ChildByField("arguments"), d, loc)
	switch fn.Kind() {
	case "identifier", "generic_name":
		name := qualified(fn)
		if len(name) == 0 {
			return
		}
		if _, local := loc[name[0]]; !local {
			add(resolve.Use{Path: name, Line: line, Call: true})
		}
		f.typeArgs(fn, d)
	case "member_access_expression":
		e := fn.ChildByField("expression")
		name := qualified(fn.ChildByField("name"))
		if len(name) == 0 {
			return
		}
		f.typeArgs(fn.ChildByField("name"), d)
		switch e.Kind() {
		case "this":
			add(resolve.Use{Path: []string{resolve.Self, name[0]}, Line: line, Call: true})
			return
		case "base":
			add(resolve.Use{Path: []string{resolve.Super, name[0]}, Line: line, Call: true})
			return
		}
		if p := f.receiverPath(e, loc); p != nil {
			add(resolve.Use{Path: append(p, name[0]), Line: line, Call: true, Method: true, Strict: commonMethods[name[0]]})
		} else if !commonMethods[name[0]] {
			add(resolve.Use{Path: []string{"", name[0]}, Line: line, Call: true})
		}
		if e.Kind() != "identifier" {
			f.uses(e, d, loc)
		}
	default:
		f.uses(fn, d, loc)
	}
}

// receiverPath is the path of an expression whose type the resolver can
// follow. nil otherwise.
func (f *file) receiverPath(n ts.Node, loc map[string][]string) []string {
	switch n.Kind() {
	case "this":
		return []string{resolve.Self}
	case "base":
		return []string{resolve.Super}
	case "identifier":
		if t, ok := loc[n.Text()]; ok {
			return slices.Clone(t)
		}
		return []string{n.Text()}
	case "generic_name", "qualified_name":
		return qualified(n)
	case "member_access_expression":
		base := f.receiverPath(n.ChildByField("expression"), loc)
		name := qualified(n.ChildByField("name"))
		if base == nil || len(name) == 0 {
			return nil
		}
		return append(base, name[0])
	case "invocation_expression":
		fn := n.ChildByField("function")
		var base []string
		switch fn.Kind() {
		case "identifier", "generic_name":
			if _, local := loc[fn.Text()]; local {
				return nil
			}
			base = qualified(fn)
		case "member_access_expression":
			base = f.receiverPath(fn, loc)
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
	case "await_expression":
		if kids := n.NamedChildren(); len(kids) == 1 {
			return f.receiverPath(kids[0], loc)
		}
	}
	return nil
}

// locals are the names n binds, with the types they state.
func locals(n ts.Node) map[string][]string {
	loc := map[string][]string{}
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "parameter":
			if name := x.ChildByField("name"); !name.IsNull() {
				loc[name.Text()] = typePath(x.ChildByField("type"))
			}
		case "variable_declaration":
			typ := typePath(x.ChildByField("type"))
			for _, dc := range x.NamedChildren() {
				if dc.Kind() != "variable_declarator" {
					continue
				}
				t := typ
				if t == nil {
					for _, c := range dc.NamedChildren() {
						if c.Kind() == "object_creation_expression" {
							t = typePath(c.ChildByField("type"))
						}
					}
				}
				loc[dc.ChildByField("name").Text()] = t
			}
		case "foreach_statement":
			if l := x.ChildByField("left"); l.Kind() == "identifier" {
				loc[l.Text()] = typePath(x.ChildByField("type"))
			}
		case "catch_declaration", "declaration_pattern", "declaration_expression":
			if name := x.ChildByField("name"); !name.IsNull() {
				loc[name.Text()] = typePath(x.ChildByField("type"))
			}
		case "lambda_expression":
			for _, c := range x.ChildByField("parameters").NamedChildren() {
				if c.Kind() == "identifier" {
					loc[c.Text()] = nil
				}
			}
			if p := x.ChildByField("parameters"); p.Kind() == "identifier" {
				loc[p.Text()] = nil
			}
		case "local_function_statement":
			loc[x.ChildByField("name").Text()] = nil
		}
		return true
	})
	return loc
}

// signature is a declaration's text up to its body, without attributes.
func signature(n, body ts.Node) string {
	start := n.StartByte()
	for _, c := range n.Children() {
		if c.Kind() != "attribute_list" && c.Kind() != "comment" {
			start = c.StartByte()
			break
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

var (
	summaryRe = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
	tagRe     = regexp.MustCompile(`<see\s+cref="([^"]*)"\s*/>|<[^>]+>`)
)

// xmlDoc is the /// documentation directly above n: its <summary>, else
// its text, with tags dropped (<see cref="X"/> keeps X).
func xmlDoc(n ts.Node) (string, int) {
	var sibs []ts.Node
	for c := n.Parent().FirstChild(); !c.IsNull() && c.StartByte() < n.StartByte(); c = c.NextSibling() {
		sibs = append(sibs, c)
	}
	var docs []ts.Node
	expect := n.StartLine() - 1
	for i := len(sibs) - 1; i >= 0; i-- {
		c := sibs[i]
		if c.Kind() == "comment" && strings.HasPrefix(c.Text(), "///") && c.EndLine() >= expect {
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
		lines = append(lines, strings.TrimSpace(strings.TrimPrefix(c.Text(), "///")))
	}
	text := strings.Join(lines, "\n")
	if m := summaryRe.FindStringSubmatch(text); m != nil {
		text = m[1]
	}
	text = tagRe.ReplaceAllStringFunc(text, func(t string) string {
		if m := tagRe.FindStringSubmatch(t); m[1] != "" {
			return strings.TrimPrefix(m[1], "T:")
		}
		return ""
	})
	return strings.Join(strings.Fields(text), " "), docs[0].StartByte()
}

func lineCount(src []byte) int {
	n := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		n++
	}
	return n
}

// envAccess links Environment.GetEnvironmentVariable("X") and
// SetEnvironmentVariable("X", ...).
func envAccess(m *resolve.Module, n ts.Node) {
	fn := n.ChildByField("function")
	if fn.Kind() != "member_access_expression" {
		return
	}
	e := fn.ChildByField("expression").Text()
	if e != "Environment" && e != "System.Environment" {
		return
	}
	sets := false
	switch fn.ChildByField("name").Text() {
	case "GetEnvironmentVariable":
	case "SetEnvironmentVariable":
		sets = true
	default:
		return
	}
	args := n.ChildByField("arguments").NamedChildren()
	if len(args) == 0 {
		return
	}
	lit := args[0].NamedChildren()
	if len(lit) != 1 || lit[0].Kind() != "string_literal" {
		return
	}
	var b strings.Builder
	for _, c := range lit[0].NamedChildren() {
		if c.Kind() != "string_literal_content" {
			return
		}
		b.WriteString(c.Text())
	}
	m.AddEnv(b.String(), n.StartLine(), sets)
}
