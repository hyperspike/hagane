package java

// Kotlin, parsed with tree-sitter-kotlin (fwcd) and resolved together with
// Java (docs/decisions/extraction-coverage.md, "Kotlin"). Kotlin's packages
// are Java's, so keys follow Java's scheme (com.shop.Cart.add, constructors
// <init>) and one resolver pass links calls between the two languages in
// both directions.
//
//   - Classes, interfaces (fun interface too), enum classes and annotation
//     classes are Java's kinds; object declarations are classes, and a
//     companion object's members belong to the enclosing class
//     (Cart.empty), as Kotlin code calls them.
//   - Top-level functions and properties are package members
//     (com.shop.cartTotal). Extension functions and properties are members
//     of their receiver type (com.shop.Cart.discount for fun
//     Cart.discount()), attached to it when the corpus declares it.
//   - Primary-constructor val and var parameters are fields. The primary
//     and secondary constructors and init blocks are <init>.
//   - Calls resolve through stated types and, since Kotlin has no new,
//     through a call of a capitalised name (val p = Pricer()). Inside the
//     lambda of apply, run and with, bare names may be members of the
//     receiver; it in let and also is the receiver.
//   - Summaries are KDoc up to its block tags.

import (
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// isKotlin reports whether a file name is Kotlin source or script.
func isKotlin(name string) bool {
	return strings.HasSuffix(name, ".kt") || strings.HasSuffix(name, ".kts")
}

// kfile is the parser state for one Kotlin file.
type kfile struct {
	rel, pkg string
	r        *raw
	// classes are the types whose annotations shape their methods'
	// routes (http.go).
	classes map[*resolve.Def]*webClass
}

func parseKotlin(rel string, tree *ts.Tree) *raw {
	src := tree.Source()
	r := &raw{mod: &resolve.Module{Path: rel, Language: "kotlin", Lines: lineCount(src), ImplicitSelf: true,
		Test: isTest(rel) || ktIsTestFile(rel), Generated: extract.IsGenerated(src)}}
	f := &kfile{rel: rel, r: r, classes: map[*resolve.Def]*webClass{}}
	root := tree.Root()
	for _, c := range root.NamedChildren() {
		switch c.Kind() {
		case "package_header":
			for _, id := range c.NamedChildren() {
				if id.Kind() == "identifier" {
					f.pkg = strings.Join(ktSegments(id), ".")
				}
			}
			r.pkg, r.mod.Package = f.pkg, f.pkg
		case "import_list":
			for _, h := range c.NamedChildren() {
				if h.Kind() == "import_header" {
					f.importHeader(h)
				}
			}
		case "import_header":
			f.importHeader(c)
		}
	}
	for _, c := range root.NamedChildren() {
		f.decl(c, nil)
	}
	f.ktRequests(root)
	f.grpc(root)
	// Script files (build.gradle.kts, *.main.kts) run their top-level
	// statements.
	for _, c := range root.NamedChildren() {
		switch c.Kind() {
		case "statements":
			f.uses(c, nil, f.ktLocals(c), nil)
		case "call_expression", "navigation_expression", "assignment":
			f.uses(c, nil, nil, nil)
		}
	}
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "line_comment", "multiline_comment":
			if !strings.HasPrefix(n.Text(), "/**") {
				r.mod.Comments = append(r.mod.Comments, resolve.Comment{Line: n.StartLine(), Pos: n.StartByte(), Text: n.Text()})
			}
			return false
		case "call_expression":
			ktEnvAccess(r.mod, n)
		}
		return true
	})
	r.mod.Compact()
	return r
}

// ktSegments are an identifier's dotted segments.
func ktSegments(n ts.Node) []string {
	var out []string
	for _, c := range n.NamedChildren() {
		if c.Kind() == "simple_identifier" {
			out = append(out, ktName(c))
		}
	}
	if len(out) == 0 && n.Kind() == "simple_identifier" {
		out = []string{ktName(n)}
	}
	return out
}

// ktName is an identifier without backticks.
func ktName(n ts.Node) string { return strings.Trim(n.Text(), "`") }

func (f *kfile) importHeader(n ts.Node) {
	var segs []string
	star := false
	alias := ""
	for _, c := range n.NamedChildren() {
		switch c.Kind() {
		case "identifier":
			segs = ktSegments(c)
		case "wildcard_import":
			star = true
		case "import_alias":
			for _, a := range c.NamedChildren() {
				alias = ktName(a)
			}
		}
	}
	if len(segs) == 0 {
		return
	}
	line := n.StartLine()
	pkg, rest := splitQualified(segs)
	if star {
		if len(rest) == 0 {
			f.r.mod.Imports = append(f.r.mod.Imports, &resolve.Import{Line: line, Package: pkg, Star: true})
			f.r.imports = append(f.r.imports, rawImport{line: line, pkg: pkg, wildcard: true})
		} else {
			// import a.b.C.*: C's members (an object's, an enum's), not
			// modelled; C itself.
			f.r.imports = append(f.r.imports, rawImport{line: line, pkg: pkg, names: rest, members: true})
		}
		return
	}
	if len(rest) == 0 {
		// A top-level function or property: import com.shop.util.format.
		if len(segs) < 2 {
			return
		}
		pkg, rest = strings.Join(segs[:len(segs)-1], "."), segs[len(segs)-1:]
	}
	local := rest[len(rest)-1]
	if alias != "" {
		local = alias
	}
	f.r.mod.Imports = append(f.r.mod.Imports, &resolve.Import{Line: line, Package: pkg, Local: local, Names: rest})
	f.r.imports = append(f.r.imports, rawImport{line: line, pkg: pkg, names: rest, alias: alias})
}

func (f *kfile) keyOf(member string) string {
	if f.pkg == "" {
		return f.rel + "::" + member
	}
	return f.pkg + "." + member
}

// def declares n. A receiver (an extension) keys it under the receiver's
// type name and attaches it to that type.
func (f *kfile) def(n ts.Node, parent *resolve.Def, kind, name string, body ts.Node, receiver []string) *resolve.Def {
	if name == "" {
		return nil
	}
	member := name
	switch {
	case parent != nil:
		member = parent.Qualified + "." + name
		if f.pkg != "" {
			member = strings.TrimPrefix(member, f.pkg+".")
		}
	case receiver != nil:
		member = receiver[len(receiver)-1] + "." + name
	}
	qualified := member
	if f.pkg != "" {
		qualified = f.pkg + "." + member
	}
	d := &resolve.Def{Key: f.keyOf(member), Kind: kind, Name: name, Qualified: qualified, StartLine: n.StartLine(),
		EndLine: n.EndLine(), Signature: ktSignature(n, body), Parent: parent, SpanStart: n.StartByte(), SpanEnd: n.EndByte()}
	if receiver != nil && parent == nil {
		d.ImplOf = &resolve.Ref{Path: receiver, Line: n.StartLine()}
		d.Attrs = map[string]any{"receiver": strings.Join(receiver, ".")}
	}
	if doc, start := kdoc(n); doc != "" {
		d.Summary, d.SpanStart = doc, start
	}
	if parent == nil && ktModifier(n, "private") {
		d.FilePrivate = true
	}
	f.r.mod.Defs = append(f.r.mod.Defs, d)
	f.annotations(n, d)
	return d
}

// decl handles a declaration at the top level or in a class body.
func (f *kfile) decl(n ts.Node, parent *resolve.Def) {
	switch n.Kind() {
	case "class_declaration":
		f.classDecl(n, parent, ktClassKind(n))
	case "object_declaration":
		f.classDecl(n, parent, "class")
	case "companion_object":
		// Members of the enclosing class, as Kotlin code calls them.
		if parent == nil {
			return
		}
		// Java reaches the members through a field holding the companion
		// (Cart.Companion.empty(), or the companion's own name), typed as
		// the class.
		cname := "Companion"
		if id := n.ChildOfKind("type_identifier"); !id.IsNull() {
			cname = id.Text()
		}
		if fd := f.def(n, parent, resolve.FieldKind, cname, n.ChildOfKind("class_body"), nil); fd != nil {
			fd.Summary, fd.SpanStart = "", n.StartByte()
			fd.Type = &resolve.Ref{Path: strings.Split(strings.TrimPrefix(parent.Qualified, f.pkg+"."), "."), Line: n.StartLine()}
		}
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "class_body":
				for _, m := range c.NamedChildren() {
					f.decl(m, parent)
				}
			case "delegation_specifier":
				f.uses(c, parent, nil, nil)
			}
		}
	case "function_declaration":
		f.function(n, parent)
	case "property_declaration":
		f.property(n, parent)
	case "secondary_constructor":
		if parent == nil {
			return
		}
		if d := f.def(n, parent, "method", "<init>", n.ChildOfKind("statements"), nil); d != nil {
			loc := f.ktLocals(n)
			for _, c := range n.NamedChildren() {
				f.uses(c, d, loc, nil)
			}
		}
	case "anonymous_initializer":
		if parent == nil {
			return
		}
		if d := f.def(n, parent, "method", "<init>", n.ChildOfKind("statements"), nil); d != nil {
			f.uses(n, d, f.ktLocals(n), nil)
		}
	case "type_alias":
		var name string
		var target ts.Node
		for _, c := range n.NamedChildren() {
			switch {
			case c.Kind() == "type_identifier" && name == "":
				name = c.Text()
			case c.Kind() != "modifiers" && c.Kind() != "type_parameters" && name != "":
				target = c
			}
		}
		if d := f.def(n, parent, "type", name, ts.Node{}, nil); d != nil {
			f.uses(target, d, nil, nil)
		}
	}
}

// ktClassKind is a class declaration's kind: interface (fun interface
// too), enum, an annotation class as Java's annotation types, or class.
func ktClassKind(n ts.Node) string {
	for _, c := range n.Children() {
		switch c.Kind() {
		case "interface":
			return "interface"
		case "enum":
			return "enum"
		case "modifiers":
			for _, m := range c.NamedChildren() {
				if m.Kind() == "class_modifier" {
					switch m.Text() {
					case "enum":
						return "enum"
					case "annotation":
						return "interface"
					}
				}
			}
		case "class_body", "enum_class_body":
			return "class"
		}
	}
	return "class"
}

func (f *kfile) classDecl(n ts.Node, parent *resolve.Def, kind string) {
	var name string
	var body ts.Node
	for _, c := range n.NamedChildren() {
		switch c.Kind() {
		case "type_identifier":
			if name == "" {
				name = c.Text()
			}
		case "class_body", "enum_class_body":
			body = c
		}
	}
	d := f.def(n, parent, kind, name, body, nil)
	if d == nil {
		return
	}
	anns := ktAnnotationsOf(n)
	if w := webClassFrom(anns); w != nil {
		f.classes[d] = w
	}
	f.r.typeSchema(anns, d)
	f.r.entryClass(d, anns)
	var ctor *resolve.Def
	ctorOf := func() *resolve.Def {
		if ctor == nil {
			ctor = f.def(n, d, "method", "<init>", body, nil)
		}
		return ctor
	}
	for _, c := range n.NamedChildren() {
		switch c.Kind() {
		case "delegation_specifier":
			f.supertype(c, d, kind, ctorOf)
		case "type_parameters", "type_constraints":
			f.uses(c, d, nil, nil)
		case "primary_constructor":
			init := ctorOf()
			for _, p := range c.NamedChildren() {
				if p.Kind() != "class_parameter" {
					continue
				}
				var pname string
				var ptype ts.Node
				for _, x := range p.NamedChildren() {
					switch x.Kind() {
					case "simple_identifier":
						pname = ktName(x)
					case "user_type", "nullable_type", "function_type":
						ptype = x
					default:
						if x.Kind() != "modifiers" && x.Kind() != "binding_pattern_kind" {
							// A default value.
							f.uses(x, init, nil, nil)
						}
					}
				}
				f.uses(ptype, init, nil, nil)
				if p.ChildOfKind("binding_pattern_kind").IsNull() {
					continue // a constructor parameter, not a property
				}
				if fd := f.def(p, d, resolve.FieldKind, pname, ts.Node{}, nil); fd != nil {
					fd.Type = ktTypeRef(ptype)
					f.uses(ptype, fd, nil, nil)
				}
			}
		}
	}
	for _, c := range body.NamedChildren() {
		switch c.Kind() {
		case "enum_entry":
			var ename string
			for _, x := range c.NamedChildren() {
				if x.Kind() == "simple_identifier" {
					ename = ktName(x)
					break
				}
			}
			if m := f.def(c, d, resolve.EnumMemberKind, ename, ts.Node{}, nil); m != nil {
				m.Signature = ename
				for _, x := range c.NamedChildren() {
					switch x.Kind() {
					case "value_arguments":
						f.uses(x, m, nil, nil)
					case "class_body":
						// An entry's own members run as the entry.
						for _, mem := range x.NamedChildren() {
							f.uses(mem, m, f.ktLocals(mem), nil)
						}
					}
				}
			}
		case "anonymous_initializer":
			if f.isKotestSpec(d) {
				f.kotestBlock(c, d, d, nil)
				continue
			}
			f.decl(c, d)
		default:
			f.decl(c, d)
		}
	}
	f.r.classEntries(d, header(n.Text(), n.StartByte(), body.StartByte()))
}

// isKotestSpec reports whether d extends a kotest spec style.
func (f *kfile) isKotestSpec(d *resolve.Def) bool {
	for _, b := range d.Bases {
		if kotestSpec(b.Path) {
			return true
		}
	}
	return false
}

// supertype records one entry of a class's supertype list: a constructor
// call is a base class; a bare type is decided by the resolver (an
// interface is implemented), except that an interface's supertypes are
// inherited; `I by x` delegates to x.
func (f *kfile) supertype(n ts.Node, d *resolve.Def, kind string, ctor func() *resolve.Def) {
	for _, c := range n.NamedChildren() {
		switch c.Kind() {
		case "constructor_invocation":
			t := c.ChildOfKind("user_type")
			p := ktTypePath(t)
			if p != nil {
				d.Bases = append(d.Bases, resolve.Ref{Path: p, Line: t.StartLine(), Kind: "inherits"})
			}
			f.typeArgs(t, d)
			args := c.ChildOfKind("value_arguments")
			if kotestSpec(p) {
				// class CartSpec : FunSpec({ test("x") { } })
				for _, a := range args.NamedChildren() {
					for _, x := range a.NamedChildren() {
						if x.Kind() == "lambda_literal" {
							f.kotestBlock(x, d, d, nil)
						} else {
							f.uses(x, ctor(), nil, nil)
						}
					}
				}
				continue
			}
			f.uses(args, ctor(), nil, nil)
		case "user_type", "explicit_delegation":
			t := c
			if c.Kind() == "explicit_delegation" {
				t = c.ChildOfKind("user_type")
				for _, x := range c.NamedChildren() {
					if x.Kind() != "user_type" {
						f.uses(x, d, nil, nil)
					}
				}
			}
			rk := ""
			if kind == "interface" {
				rk = "inherits"
			}
			if p := ktTypePath(t); p != nil {
				d.Bases = append(d.Bases, resolve.Ref{Path: p, Line: t.StartLine(), Kind: rk})
			}
			f.typeArgs(t, d)
		}
	}
}

func (f *kfile) typeArgs(n ts.Node, d *resolve.Def) {
	n.Walk(func(x ts.Node) bool {
		if x.Kind() == "type_arguments" {
			f.uses(x, d, nil, nil)
			return false
		}
		return true
	})
}

// receiverOf is an extension's receiver type path, nil for none.
func receiverOf(n ts.Node) []string {
	rt := n.ChildByField("receiver")
	if rt.IsNull() {
		return nil
	}
	for _, c := range rt.NamedChildren() {
		if p := ktTypePath(c); p != nil {
			return p
		}
	}
	return nil
}

func (f *kfile) function(n ts.Node, parent *resolve.Def) {
	var name string
	var body, result ts.Node
	params := false
	for _, c := range n.NamedChildren() {
		switch c.Kind() {
		case "simple_identifier":
			if name == "" {
				name = ktName(c)
			}
		case "function_value_parameters":
			params = true
		case "function_body":
			body = c
		case "user_type", "nullable_type", "function_type":
			if params && c.Field() != "receiver" {
				result = c
			}
		}
	}
	recv := receiverOf(n)
	kind := "function"
	if parent != nil || recv != nil {
		kind = "method"
	}
	d := f.def(n, parent, kind, name, body, recv)
	if d == nil {
		return
	}
	d.Type = ktTypeRef(result)
	loc := f.ktLocals(n)
	for _, c := range n.NamedChildren() {
		switch c.Kind() {
		case "modifiers", "simple_identifier":
		default:
			f.uses(c, d, loc, nil)
		}
	}
	f.testFunction(n, d)
	f.r.annotatedRoutes(ktAnnotationsOf(n), d, f.classes[parent])
	f.r.lambdaResult(d, result)
	f.r.methodEntries(ktAnnotationsOf(n), d)
	f.r.generatedAPI(d, ktModifier(n, "override"))
	f.ktorRoutes(body, d)
}

func (f *kfile) property(n ts.Node, parent *resolve.Def) {
	recv := receiverOf(n)
	var typ, init ts.Node
	var names []string
	for _, c := range n.NamedChildren() {
		switch c.Kind() {
		case "variable_declaration":
			for _, x := range c.NamedChildren() {
				switch x.Kind() {
				case "simple_identifier":
					names = append(names, ktName(x))
				case "user_type", "nullable_type", "function_type":
					typ = x
				}
			}
		case "multi_variable_declaration":
			for _, v := range c.NamedChildren() {
				if id := v.ChildOfKind("simple_identifier"); !id.IsNull() {
					names = append(names, ktName(id))
				}
			}
		case "modifiers", "binding_pattern_kind", "receiver_type", "type_parameters", "type_constraints":
		default:
			if init.IsNull() {
				init = c
			}
		}
	}
	kind := resolve.FieldKind
	switch {
	case parent == nil && recv == nil && ktModifier(n, "const"):
		kind = "constant"
	case parent == nil && recv == nil:
		kind = "variable"
	}
	for _, name := range names {
		d := f.def(n, parent, kind, name, init, recv)
		if d == nil {
			continue
		}
		d.Type = ktTypeRef(typ)
		if d.Type == nil {
			d.Type = constructed(init)
		}
		if ktModifier(n, "const") && recv == nil {
			f.r.constant(d, "", init)
		}
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "modifiers", "binding_pattern_kind", "receiver_type":
			case "variable_declaration":
				f.uses(typ, d, nil, nil)
			default:
				f.uses(c, d, f.ktLocals(c), nil)
			}
		}
	}
}

// constructed is the type an initialiser constructs: Pricer() or
// shop.Pricer(), by the capitalised name called; nil otherwise.
func constructed(n ts.Node) *resolve.Ref {
	if n.Kind() != "call_expression" {
		return nil
	}
	callee := n.NamedChildren()[0]
	var p []string
	switch callee.Kind() {
	case "simple_identifier":
		p = []string{ktName(callee)}
	case "navigation_expression":
		p = ktDotted(callee)
	}
	if len(p) == 0 || !upper(p[len(p)-1]) || ktBuiltins[p[len(p)-1]] {
		return nil
	}
	return &resolve.Ref{Path: p, Line: n.StartLine()}
}

// ktDotted is a.b.C's segments when n is only names, nil otherwise.
func ktDotted(n ts.Node) []string {
	switch n.Kind() {
	case "simple_identifier":
		return []string{ktName(n)}
	case "navigation_expression":
		kids := n.NamedChildren()
		if len(kids) != 2 {
			return nil
		}
		base := ktDotted(kids[0])
		name := suffixName(kids[1])
		if base == nil || name == "" {
			return nil
		}
		return append(base, name)
	}
	return nil
}

// suffixName is a navigation suffix's name (.x or ?.x), "" for others.
func suffixName(n ts.Node) string {
	if n.Kind() != "navigation_suffix" {
		return ""
	}
	if id := n.ChildOfKind("simple_identifier"); !id.IsNull() {
		return ktName(id)
	}
	return ""
}

func upper(s string) bool {
	for _, r := range s {
		return unicode.IsUpper(r)
	}
	return false
}

// annotations are uses of their types.
func (f *kfile) annotations(n ts.Node, d *resolve.Def) {
	for _, a := range n.ChildOfKind("modifiers").NamedChildren() {
		if a.Kind() == "annotation" {
			f.uses(a, d, nil, nil)
		}
	}
}

// ktAnnotationNames are the simple names of n's annotations.
func ktAnnotationNames(n ts.Node) []string {
	var out []string
	for _, a := range n.ChildOfKind("modifiers").NamedChildren() {
		if a.Kind() != "annotation" {
			continue
		}
		a.Walk(func(x ts.Node) bool {
			if x.Kind() == "user_type" {
				if p := ktTypePath(x); p != nil {
					out = append(out, p[len(p)-1])
				}
				return false
			}
			return true
		})
	}
	return out
}

func ktModifier(n ts.Node, word string) bool {
	for _, c := range n.ChildOfKind("modifiers").NamedChildren() {
		if c.Kind() != "annotation" && c.Text() == word {
			return true
		}
	}
	return false
}

// ktTypePath is the path a type names, without type arguments; nil for
// function types.
func ktTypePath(n ts.Node) []string {
	switch n.Kind() {
	case "user_type":
		var out []string
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "type_identifier":
				out = append(out, c.Text())
			case "user_type":
				out = append(out, ktTypePath(c)...)
			}
		}
		return out
	case "type_identifier":
		return []string{n.Text()}
	case "nullable_type", "parenthesized_type", "non_nullable_type":
		for _, c := range n.NamedChildren() {
			if p := ktTypePath(c); p != nil {
				return p
			}
		}
	}
	return nil
}

func ktTypeRef(n ts.Node) *resolve.Ref {
	if p := ktTypePath(n); p != nil && !ktBuiltins[p[len(p)-1]] {
		return &resolve.Ref{Path: p, Line: n.StartLine()}
	}
	return nil
}

// ktBuiltins are Kotlin and JDK types whose members are never the
// corpus's.
var ktBuiltins = map[string]bool{}

// ktCommon are standard-library function names; calls to them on
// receivers of unknown type are not matched to corpus methods by name.
var ktCommon = map[string]bool{}

// Scope functions: in apply, run and with the lambda's receiver is the
// value; in let, also, use and takeIf it is the lambda's parameter.
var (
	scopeThis = map[string]bool{"apply": true, "run": true, "with": true}
	scopeIt   = map[string]bool{"let": true, "also": true, "use": true, "takeIf": true, "takeUnless": true}
	// scopeSelf are the scope functions that return their receiver.
	scopeSelf = map[string]bool{"apply": true, "also": true, "takeIf": true, "takeUnless": true}
)

func init() {
	for _, t := range strings.Fields(`Any Unit Nothing String Int Long Short Byte Boolean Char Double Float Number
		UInt ULong Array IntArray LongArray ByteArray CharArray BooleanArray DoubleArray FloatArray
		List MutableList Set MutableSet Map MutableMap Collection MutableCollection Iterable Sequence Pair Triple
		Result Lazy Regex StringBuilder Throwable Exception RuntimeException Error Comparable CharSequence
		Object Integer Character Void`) {
		ktBuiltins[t] = true
	}
	for _, m := range strings.Fields(`let also apply run with use takeIf takeUnless repeat lazy require check error
		requireNotNull checkNotNull println print listOf mutableListOf setOf mutableSetOf mapOf mutableMapOf
		emptyList emptyMap emptySet arrayOf to map mapNotNull flatMap filter filterNot filterIsInstance forEach
		forEachIndexed first firstOrNull last lastOrNull single singleOrNull any all none count sum sumOf
		sortedBy sortedWith sorted reversed associate associateBy associateWith groupBy partition zip
		joinToString toList toMutableList toSet toMap getOrNull getOrElse getOrPut orEmpty isNullOrEmpty
		isNullOrBlank isEmpty isNotEmpty isBlank isNotBlank contains containsKey get set put remove add addAll
		removeAll clear size length substring startsWith endsWith trim split replace format lowercase uppercase
		toInt toLong toDouble toString equals hashCode compareTo iterator hasNext next copy component1 component2
		launch async await runBlocking withContext delay emit collect flow invoke close
		post put patch delete head options respond respondText respondRedirect receive send redirect
		compareAndSet getAndSet incrementAndGet decrementAndGet getAndIncrement getAndDecrement lazySet`) {
		ktCommon[m] = true
	}
	for m := range commonMethods {
		ktCommon[m] = true
	}
}

// ktLocals are the names n binds, with the types they state or the paths
// of the values they are initialised from: parameters, local properties,
// loop and catch variables, and lambda parameters.
func (f *kfile) ktLocals(n ts.Node) map[string][]string {
	loc := map[string][]string{}
	if n.IsNull() {
		return loc
	}
	bind := func(v ts.Node, init ts.Node) {
		id := v.ChildOfKind("simple_identifier")
		if id.IsNull() {
			return
		}
		var t []string
		for _, x := range v.NamedChildren() {
			if p := ktTypePath(x); p != nil {
				t = p
			}
		}
		if t == nil && !init.IsNull() {
			// val q = pricer.quote(x): q is what the call returns.
			t = f.ktReceiverPath(init, loc)
		}
		if t != nil && ktBuiltins[t[len(t)-1]] {
			t = nil
		}
		loc[ktName(id)] = t
	}
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "parameter", "class_parameter":
			bind(x, ts.Node{})
		case "property_declaration":
			var init ts.Node
			for _, c := range x.NamedChildren() {
				switch c.Kind() {
				case "variable_declaration", "multi_variable_declaration", "modifiers", "binding_pattern_kind", "receiver_type":
				default:
					if init.IsNull() {
						init = c
					}
				}
			}
			for _, c := range x.NamedChildren() {
				switch c.Kind() {
				case "variable_declaration":
					bind(c, init)
				case "multi_variable_declaration":
					for _, v := range c.NamedChildren() {
						bind(v, ts.Node{})
					}
				}
			}
		case "for_statement", "lambda_parameters":
			for _, c := range x.NamedChildren() {
				switch c.Kind() {
				case "variable_declaration":
					bind(c, ts.Node{})
				case "multi_variable_declaration":
					for _, v := range c.NamedChildren() {
						bind(v, ts.Node{})
					}
				}
			}
		case "catch_block":
			if id := x.ChildOfKind("simple_identifier"); !id.IsNull() {
				loc[ktName(id)] = ktTypePath(x.ChildOfKind("user_type"))
			}
		}
		return true
	})
	return loc
}

// uses records calls and references in n for d (the file when d is nil).
// recv, when set, is the implicit receiver of a scope function's lambda
// that n is in.
func (f *kfile) uses(n ts.Node, d *resolve.Def, loc map[string][]string, recv []string) {
	if n.IsNull() {
		return
	}
	w := &ktWalker{f: f, d: d}
	w.walk(n, loc, recv)
}

// ktWalker records the uses of one declaration.
type ktWalker struct {
	f *kfile
	d *resolve.Def
}

func (w *ktWalker) add(u resolve.Use) {
	if w.d == nil {
		w.f.r.mod.AddUse(u)
	} else {
		w.d.AddUse(u)
	}
}

// bare records a bare name: a member of the enclosing type, a local
// declaration or an import; inside apply, run or with also a member of
// the receiver.
func (w *ktWalker) bare(name string, line int, call bool, loc map[string][]string, recv []string) {
	if _, ok := loc[name]; ok || name == "it" || name == "field" {
		return
	}
	w.add(resolve.Use{Path: []string{name}, Line: line, Call: call})
	if recv != nil {
		w.add(resolve.Use{Path: append(slices.Clone(recv), name), Line: line, Call: call, Method: call, Strict: true})
	}
}

func (w *ktWalker) children(x ts.Node, loc map[string][]string, recv []string, skip ...string) {
	for _, c := range x.NamedChildren() {
		if !slices.Contains(skip, c.Kind()) {
			w.walk(c, loc, recv)
		}
	}
}

func (w *ktWalker) walk(x ts.Node, loc map[string][]string, recv []string) {
	switch x.Kind() {
	case "call_expression":
		w.call(x, loc, recv)
	case "navigation_expression":
		if p := w.f.ktReceiverPath(x, loc); len(p) >= 2 {
			w.add(resolve.Use{Path: p, Line: x.StartLine()})
		}
		if kids := x.NamedChildren(); len(kids) > 0 {
			switch k := kids[0]; k.Kind() {
			case "this_expression", "super_expression":
			case "simple_identifier":
				if recv != nil {
					w.bare(ktName(k), k.StartLine(), false, loc, recv)
				}
			default:
				w.walk(k, loc, recv)
			}
		}
	case "callable_reference":
		// Cart::add, ::helper, this::go
		var typ []string
		var name string
		for _, c := range x.NamedChildren() {
			switch c.Kind() {
			case "type_identifier", "user_type":
				typ = ktTypePath(c)
			case "simple_identifier":
				name = ktName(c)
			}
		}
		switch {
		case name == "":
		case typ != nil:
			w.add(resolve.Use{Path: append(typ, name), Line: x.StartLine(), Call: true, Method: true, Strict: ktCommon[name]})
		default:
			w.bare(name, x.StartLine(), true, loc, nil)
		}
	case "simple_identifier":
		w.bare(ktName(x), x.StartLine(), false, loc, recv)
	case "user_type":
		if p := ktTypePath(x); p != nil && !ktBuiltins[p[len(p)-1]] {
			w.add(resolve.Use{Path: p, Line: x.StartLine()})
		}
		w.children(x, loc, recv, "type_identifier", "user_type")
	case "value_argument":
		// A named argument's name is the parameter's.
		named := false
		for _, c := range x.Children() {
			if c.Kind() == "=" {
				named = true
			}
		}
		for i, c := range x.NamedChildren() {
			if named && i == 0 && c.Kind() == "simple_identifier" {
				continue
			}
			w.walk(c, loc, recv)
		}
	case "line_comment", "multiline_comment", "string_content", "this_expression", "super_expression",
		"integer_literal", "long_literal", "hex_literal", "bin_literal", "real_literal", "boolean_literal",
		"character_literal", "null_literal", "unsigned_literal", "label", "type_identifier":
	case "function_declaration":
		// A local function: its body is d's.
		w.children(x, loc, recv, "simple_identifier", "modifiers")
	case "variable_declaration", "parameter", "class_parameter", "catch_block":
		// Names bound here are locals; their types are uses.
		w.children(x, loc, recv, "simple_identifier")
	default:
		w.children(x, loc, recv)
	}
}

// call records a call: of a bare name (a function, a member, a type's
// constructor), on this or super, or on a receiver whose type the path can
// follow. Scope functions set the receiver their lambda sees.
func (w *ktWalker) call(x ts.Node, loc map[string][]string, recv []string) {
	f := w.f
	kids := x.NamedChildren()
	if len(kids) == 0 {
		return
	}
	callee, line := kids[0], x.StartLine()
	var suffix ts.Node
	for _, c := range kids[1:] {
		if c.Kind() == "call_suffix" {
			suffix = c
		}
	}
	name := ""
	lambdaRecv, lambdaLoc := recv, loc
	switch callee.Kind() {
	case "simple_identifier":
		name = ktName(callee)
		switch {
		case name == "with":
			// with(x) { ... }: x is the lambda's receiver.
			if args := suffix.ChildOfKind("value_arguments").NamedChildren(); len(args) > 0 {
				if a := args[0].NamedChildren(); len(a) > 0 {
					lambdaRecv = f.ktReceiverPath(a[0], loc)
				}
			}
		case ktCommon[name] && !f.declaresTop(name):
			// listOf(), println(), run { }: the standard library.
		default:
			w.bare(name, line, true, loc, recv)
		}
	case "navigation_expression":
		nk := callee.NamedChildren()
		obj := nk[0]
		name = suffixName(nk[len(nk)-1])
		switch obj.Kind() {
		case "this_expression":
			w.add(resolve.Use{Path: []string{resolve.Self, name}, Line: line, Call: true})
		case "super_expression":
			w.add(resolve.Use{Path: []string{resolve.Super, name}, Line: line, Call: true})
		default:
			p := f.ktReceiverPath(obj, loc)
			switch {
			case scopeThis[name]:
				// x.apply { }: no call to record; the lambda sees x.
				lambdaRecv = p
			case scopeIt[name]:
				lambdaLoc = withLocal(loc, "it", p)
			case p != nil:
				w.add(resolve.Use{Path: append(p, name), Line: line, Call: true, Method: true, Strict: ktCommon[name]})
			case !ktCommon[name] && name != "":
				w.add(resolve.Use{Path: []string{"", name}, Line: line, Call: true})
			}
			if obj.Kind() == "simple_identifier" {
				if recv != nil {
					w.bare(ktName(obj), obj.StartLine(), false, loc, recv)
				}
			} else {
				w.walk(obj, loc, recv)
			}
		}
	default:
		w.walk(callee, loc, recv)
	}
	for _, c := range suffix.NamedChildren() {
		if c.Kind() == "annotated_lambda" {
			w.walk(c, lambdaLoc, lambdaRecv)
		} else {
			w.walk(c, loc, recv)
		}
	}
}

// withLocal is loc, copied, with name bound to t.
func withLocal(loc map[string][]string, name string, t []string) map[string][]string {
	out := make(map[string][]string, len(loc)+1)
	for k, v := range loc {
		out[k] = v
	}
	out[name] = t
	return out
}

// declaresTop reports whether the file declares or imports a top-level
// function of that name, which then shadows the standard library's.
func (f *kfile) declaresTop(name string) bool {
	for _, im := range f.r.mod.Imports {
		if im.Local == name {
			return true
		}
	}
	for _, d := range f.r.mod.Defs {
		if d.Parent == nil && d.ImplOf == nil && d.Name == name {
			return true
		}
	}
	return false
}

// ktReceiverPath is the path of an expression whose type the resolver can
// follow: this, a local by its stated type, a name, a property, a call's
// result or a constructed object. nil otherwise.
func (f *kfile) ktReceiverPath(n ts.Node, loc map[string][]string) []string {
	switch n.Kind() {
	case "this_expression":
		return []string{resolve.Self}
	case "simple_identifier":
		name := ktName(n)
		if t, ok := loc[name]; ok {
			return slices.Clone(t)
		}
		return []string{name}
	case "navigation_expression":
		kids := n.NamedChildren()
		if len(kids) != 2 {
			return nil
		}
		name := suffixName(kids[1])
		if name == "" {
			return nil
		}
		var base []string
		switch kids[0].Kind() {
		case "super_expression":
			base = []string{resolve.Super}
		default:
			base = f.ktReceiverPath(kids[0], loc)
		}
		if base == nil {
			return nil
		}
		return append(base, name)
	case "call_expression":
		kids := n.NamedChildren()
		callee := kids[0]
		switch callee.Kind() {
		case "simple_identifier":
			name := ktName(callee)
			if _, ok := loc[name]; ok {
				return nil
			}
			if upper(name) {
				if ktBuiltins[name] {
					return nil
				}
				return []string{name} // Pricer(): a Pricer
			}
			if ktCommon[name] && !f.declaresTop(name) {
				return nil
			}
			return []string{name, resolve.Call}
		case "navigation_expression":
			nk := callee.NamedChildren()
			name := suffixName(nk[len(nk)-1])
			if name == "" {
				return nil
			}
			if scopeSelf[name] {
				return f.ktReceiverPath(nk[0], loc) // x.apply { }: x
			}
			if scopeThis[name] || scopeIt[name] || ktCommon[name] {
				return nil
			}
			base := f.ktReceiverPath(nk[0], loc)
			if base == nil {
				return nil
			}
			if upper(name) {
				return append(base, name) // shop.Pricer(), Outer.Inner()
			}
			return append(base, name, resolve.Call)
		}
	case "parenthesized_expression":
		if kids := n.NamedChildren(); len(kids) == 1 {
			return f.ktReceiverPath(kids[0], loc)
		}
	case "as_expression":
		for _, c := range n.NamedChildren() {
			if p := ktTypePath(c); p != nil {
				return p
			}
		}
	case "postfix_expression":
		// x!!
		if kids := n.NamedChildren(); len(kids) >= 1 {
			return f.ktReceiverPath(kids[0], loc)
		}
	}
	return nil
}

// ktSignature is a declaration's text up to its body, without
// annotations.
func ktSignature(n, body ts.Node) string {
	start := n.StartByte()
	if mods := n.ChildOfKind("modifiers"); !mods.IsNull() {
		start = -1
		for _, c := range mods.Children() {
			if c.Kind() != "annotation" && c.Kind() != "line_comment" && c.Kind() != "multiline_comment" {
				start = c.StartByte()
				break
			}
		}
		if start < 0 {
			// Only annotations: the declaration starts after them.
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
	return resolve.Flatten(strings.TrimRight(strings.TrimSpace(s), ";={ \n"))
}

// kdoc is the /** */ comment directly above n, up to its block tags, and
// where it starts.
func kdoc(n ts.Node) (string, int) {
	var prev ts.Node
	for c := n.Parent().FirstChild(); !c.IsNull() && c.StartByte() < n.StartByte(); c = c.NextSibling() {
		prev = c
	}
	if prev.IsNull() || prev.Kind() != "multiline_comment" || !strings.HasPrefix(prev.Text(), "/**") ||
		prev.EndLine() < n.StartLine()-1 {
		return "", 0
	}
	var out []string
	for _, l := range strings.Split(resolve.CleanComment(prev.Text()), "\n") {
		if strings.HasPrefix(l, "@") {
			break
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n")), prev.StartByte()
}

// ktEnvAccess links System.getenv("X").
func ktEnvAccess(m *resolve.Module, n ts.Node) {
	kids := n.NamedChildren()
	if len(kids) < 2 || kids[0].Kind() != "navigation_expression" {
		return
	}
	p := ktDotted(kids[0])
	if len(p) < 2 || p[len(p)-1] != "getenv" || (p[len(p)-2] != "System") {
		return
	}
	args := kids[1].ChildOfKind("value_arguments").NamedChildren()
	if len(args) == 0 {
		return
	}
	lit := args[0].NamedChildren()
	if len(lit) != 1 || lit[0].Kind() != "string_literal" {
		return
	}
	var b strings.Builder
	for _, c := range lit[0].NamedChildren() {
		if c.Kind() != "string_content" {
			return
		}
		b.WriteString(c.Text())
	}
	m.AddEnv(b.String(), n.StartLine(), false)
}

// ktIsTestFile reports Kotlin test source sets beyond isTest's rules.
func ktIsTestFile(rel string) bool {
	for _, dir := range []string{"/src/test/", "/src/androidTest/", "/src/commonTest/", "/src/jvmTest/", "/src/jsTest/", "/src/nativeTest/"} {
		if strings.Contains("/"+rel, dir) {
			return true
		}
	}
	b := strings.TrimSuffix(strings.TrimSuffix(path.Base(rel), ".kts"), ".kt")
	return strings.HasSuffix(b, "Test") || strings.HasSuffix(b, "Tests") || strings.HasSuffix(b, "Spec")
}
