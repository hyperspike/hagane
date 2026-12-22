// Package python extracts Python code graphs with tree-sitter. The grammar
// covers Python 3.15, including PEP 810 lazy imports.
//
// Modules are files. Keys are file-based: `pkg/mod.py::Class.method`.
// Imports resolve against the corpus: a module's dotted name counts from the
// highest directory of its chain of packages (directories with
// __init__.py), so src layouts and top-level scripts both resolve.
package python

import (
	"bytes"
	"context"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/complexity"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Extractor is the Python language extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "python" }

// Extract implements extract.Extractor. It drops the refs to other
// extractors' nodes (requests, schemas); extract.Extract calls ExtractRefs.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, warnings, err := x.ExtractRefs(ctx, opts)
	return files, warnings, err
}

// ExtractRefs implements extract.Linker: client requests link to routes
// and OpenAPI operations, and models to schemas (http.go).
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool { return strings.HasSuffix(name, ".py") },
		func(rel string) error { paths = append(paths, rel); return nil }); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	ix := newIndex(paths)
	var (
		mu     sync.Mutex
		refs   []extract.Ref
		webs   = map[string]web{}
		ents   = map[string]entries{}
		models []pyModel
		reexp  = map[string][][2]string{}
	)
	mods, ok, warnings, err := ts.ParseFiles(ctx, fsys, paths, func(string) *ts.Language { return ts.Python },
		func(rel string, tree *ts.Tree) *resolve.Module {
			f := &file{ix: ix, rel: rel, tree: tree}
			m := f.module()
			complexity.Measure(tree, complexity.Python, m.Defs)
			mu.Lock()
			refs = append(refs, f.refs...)
			if len(f.reexports) > 0 {
				reexp[rel] = f.reexports
			}
			webs[rel] = f.web
			ents[rel] = f.entry
			models = append(models, f.models...)
			mu.Unlock()
			return m
		})
	if err != nil {
		return nil, nil, nil, err
	}
	var parsed []*resolve.Module
	byPath := map[string]*resolve.Module{}
	for i, m := range mods {
		if ok[i] {
			parsed = append(parsed, m)
			byPath[m.Path] = m
		}
	}
	resolveRoutes(webs, byPath, ix)
	resolveEntrypoints(ents, byPath)
	addLambdas(lambdaFunctions(fsys, opts, ix), byPath)
	files, w := resolve.Resolve(parsed)
	extract.MarkReexports(files, reexp)
	slices.SortFunc(models, func(a, b pyModel) int { return strings.Compare(a.key, b.key) })
	refs = append(refs, ormTables(files, models)...)
	slices.SortFunc(refs, func(a, b extract.Ref) int {
		return strings.Compare(a.Src+"\x00"+a.Kind+"\x00"+a.Route+"\x00"+a.Name+"\x00"+strconv.Itoa(a.Line)+"\x00"+a.Dependency+"\x00"+a.Symbol,
			b.Src+"\x00"+b.Kind+"\x00"+b.Route+"\x00"+b.Name+"\x00"+strconv.Itoa(b.Line)+"\x00"+b.Dependency+"\x00"+b.Symbol)
	})
	return files, refs, append(warnings, w...), nil
}

// index maps dotted module names to files.
type index struct {
	files   map[string]bool
	dotted  map[string]string   // file -> dotted module name
	modules map[string][]string // dotted name -> files
}

func newIndex(paths []string) *index {
	ix := &index{files: map[string]bool{}, dotted: map[string]string{}, modules: map[string][]string{}}
	for _, p := range paths {
		ix.files[p] = true
	}
	for _, p := range paths {
		dir := path.Dir(p)
		parts := []string{strings.TrimSuffix(path.Base(p), ".py")}
		if parts[0] == "__init__" {
			parts = nil
		}
		// Climb while the directory is a package.
		for dir != "." && ix.files[dir+"/__init__.py"] {
			parts = append([]string{path.Base(dir)}, parts...)
			dir = path.Dir(dir)
		}
		if len(parts) == 0 {
			continue
		}
		name := strings.Join(parts, ".")
		ix.dotted[p] = name
		ix.modules[name] = append(ix.modules[name], p)
	}
	return ix
}

// resolve finds the file of an absolute dotted module name, preferring the
// candidate nearest the importing file.
func (ix *index) resolve(from, name string) string {
	cands := ix.modules[name]
	switch len(cands) {
	case 0:
		return ""
	case 1:
		return cands[0]
	}
	best, bestN := "", -1
	for _, c := range cands {
		if n := commonPrefix(path.Dir(from), path.Dir(c)); n > bestN {
			best, bestN = c, n
		}
	}
	return best
}

// relative resolves a module relative to dir (a package directory).
func (ix *index) relative(dir, name string) string {
	p := dir
	if name != "" {
		p = path.Join(dir, strings.ReplaceAll(name, ".", "/"))
	}
	if ix.files[p+".py"] {
		return p + ".py"
	}
	if ix.files[p+"/__init__.py"] {
		return p + "/__init__.py"
	}
	return ""
}

func commonPrefix(a, b string) int {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	n := 0
	for n < len(as) && n < len(bs) && as[n] == bs[n] {
		n++
	}
	return n
}

type file struct {
	ix   *index
	rel  string
	tree *ts.Tree
	// attrs are the attribute names already declared per class.
	attrs map[*resolve.Def]map[string]bool
	mod   *resolve.Module
	// std are the standard library modules imported
	// (codegraph.AttrStdImports).
	std    extract.StdImports
	dotted string
	// deferred counts enclosing blocks that do not run when the module is
	// imported (if TYPE_CHECKING:, if __name__ == "__main__":).
	deferred int
	// web are the file's routes and refs its requests and models
	// (http.go).
	web  web
	refs []extract.Ref
	// entry are the file's schedules, consumers and commands
	// (entrypoints.go).
	entry entries
	// decorators are each definition's decorators, without the @, and
	// params its parameter names (tests.go).
	decorators map[*resolve.Def][]string
	params     map[*resolve.Def][]string
	// models are the file's candidate ORM models (orm.go).
	models []pyModel
	// ext binds local names to modules outside the corpus, and reexports
	// are a package __init__'s aliases (external.go).
	ext       map[string]string
	reexports [][2]string
}

func (f *file) module() *resolve.Module {
	src := f.tree.Source()
	f.dotted = f.ix.dotted[f.rel]
	f.mod = &resolve.Module{Path: f.rel, Language: "python", Lines: lineCount(src), Test: isTest(f.rel), Generated: extract.IsGenerated(src)}
	root := f.tree.Root()
	f.mod.Summary = docstring(root)
	f.block(root, nil, true)
	f.http(root, src)
	f.entrypoints(root)
	f.grpc(root)
	f.tests()
	f.sqlRefs(root)
	f.ormModels(root)
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "comment":
			f.mod.Comments = append(f.mod.Comments, resolve.Comment{Line: n.StartLine(), Pos: n.StartByte(), Text: n.Text()})
		case "call", "subscript":
			envAccess(f.mod, n)
		case "import_statement", "import_from_statement":
			f.stdImport(n)
		}
		return true
	})
	f.externalUses()
	f.mod.StdImports = f.std.List()
	f.mod.Compact()
	return f.mod
}

// stdImport records an import statement anywhere in the file, inside
// functions too (lazy imports), of a standard library module that is not
// in the corpus: std:python:os/path (codegraph.AttrStdImports). Unlike
// imports(), it binds nothing.
func (f *file) stdImport(st ts.Node) {
	add := func(module string) {
		if top, _, _ := strings.Cut(module, "."); stdlib[top] && f.ix.resolve(f.rel, module) == "" {
			f.std.Add(strings.ReplaceAll(module, ".", "/"), st.StartLine())
		}
	}
	if st.Kind() == "import_from_statement" {
		if m := st.ChildByField("module_name"); m.Kind() != "relative_import" {
			add(m.Text())
		}
		return
	}
	for _, n := range st.ChildrenByField("name") {
		if n.Kind() == "aliased_import" {
			n = n.ChildByField("name")
		}
		add(n.Text())
	}
}

// block handles the statements of a module or class body. Module-level
// compound statements (if, try, with, for, while, match) are entered so
// that conditional definitions and imports count.
func (f *file) block(n ts.Node, class *resolve.Def, moduleLevel bool) {
	for _, st := range n.NamedChildren() {
		f.statement(st, class, moduleLevel)
	}
}

func (f *file) statement(st ts.Node, class *resolve.Def, moduleLevel bool) {
	switch st.Kind() {
	case "decorated_definition":
		def := st.ChildByField("definition")
		d := f.definition(def, class, st)
		for _, dec := range st.NamedChildren() {
			if dec.Kind() == "decorator" {
				f.uses(dec, d, true)
				if d != class {
					if f.decorators == nil {
						f.decorators = map[*resolve.Def][]string{}
					}
					f.decorators[d] = append(f.decorators[d], strings.TrimSpace(strings.TrimPrefix(dec.Text(), "@")))
				}
			}
		}
	case "function_definition", "class_definition":
		f.definition(st, class, st)
	case "import_statement", "import_from_statement", "future_import_statement":
		f.imports(st)
	case "expression_statement":
		f.assignment(st, class, moduleLevel)
	case "block":
		// The body of a compound statement: its statements, not its uses.
		f.block(st, class, moduleLevel)
	case "if_statement", "try_statement", "with_statement", "for_statement", "while_statement", "match_statement",
		"elif_clause", "else_clause", "except_clause", "except_group_clause", "finally_clause", "case_clause":
		deferred := st.Kind() == "if_statement" && deferredCondition(st.ChildByField("condition"))
		for _, c := range st.NamedChildren() {
			switch c.Kind() {
			case "block", "elif_clause", "else_clause", "except_clause", "except_group_clause", "finally_clause",
				"case_clause":
				if deferred && c.Field() == "consequence" {
					f.deferred++
					f.statement(c, class, moduleLevel)
					f.deferred--
					continue
				}
				f.statement(c, class, moduleLevel)
			default:
				// Conditions, iterables and context managers.
				f.uses(c, class, false)
			}
		}
	default:
		if !st.Extra() {
			f.uses(st, class, false)
		}
	}
}

// definition records a function or class; outer is the statement
// including decorators.
func (f *file) definition(n ts.Node, class *resolve.Def, outer ts.Node) *resolve.Def {
	name := n.ChildByField("name").Text()
	if name == "" {
		return class
	}
	body := n.ChildByField("body")
	kind := "function"
	if n.Kind() == "class_definition" {
		kind = "class"
	} else if class != nil && class.Kind == "class" {
		kind = "method"
	}
	member := name
	if class != nil {
		member = strings.TrimPrefix(class.Key, f.rel+"::") + "." + name
	}
	d := &resolve.Def{Key: f.rel + "::" + member, Kind: kind, Name: name, Qualified: qualify(f.dotted, member),
		StartLine: outer.StartLine(), EndLine: n.EndLine(), Signature: header(n, body), Summary: docstring(body),
		Parent: class, SpanStart: outer.StartByte(), SpanEnd: outer.EndByte()}
	f.mod.Defs = append(f.mod.Defs, d)
	if kind == "class" {
		for _, arg := range n.ChildByField("superclasses").NamedChildren() {
			if p := chain(arg); p != nil {
				d.Bases = append(d.Bases, resolve.Ref{Path: p, Line: arg.StartLine(), Kind: "inherits"})
			}
		}
		f.block(body, d, false)
		return d
	}
	f.uses(n.ChildByField("parameters"), d, false)
	f.uses(n.ChildByField("return_type"), d, false)
	if f.mod.Test || pytestFile(f.rel) {
		f.recordParams(d, n.ChildByField("parameters"))
	}
	f.uses(body, d, false)
	if kind == "method" {
		f.instanceAttrs(n, body, class)
	}
	return d
}

// instanceAttrs declares the attributes a method assigns on its first
// parameter (self.x = ...) as fields of the class, unless the class body or
// an earlier method already did.
func (f *file) instanceAttrs(fn, body ts.Node, class *resolve.Def) {
	params := fn.ChildByField("parameters").NamedChildren()
	if len(params) == 0 || params[0].Kind() != "identifier" {
		return // static methods, or *args
	}
	self := params[0].Text()
	var targets func(n ts.Node, st ts.Node)
	targets = func(n, st ts.Node) {
		switch n.Kind() {
		case "attribute":
			if obj := n.ChildByField("object"); obj.Kind() == "identifier" && obj.Text() == self {
				f.attr(class, n.ChildByField("attribute").Text(), resolve.FieldKind, st)
			}
		case "pattern_list", "tuple_pattern", "list_pattern":
			for _, c := range n.NamedChildren() {
				targets(c, st)
			}
		}
	}
	body.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "function_definition", "class_definition", "lambda":
			return false
		case "assignment":
			targets(x.ChildByField("left"), x)
		}
		return true
	})
}

// attr declares a class attribute once, keyed as a member of the class.
func (f *file) attr(class *resolve.Def, name, kind string, st ts.Node) *resolve.Def {
	if name == "" || strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__") {
		return nil
	}
	if f.attrs == nil {
		f.attrs = map[*resolve.Def]map[string]bool{}
	}
	if f.attrs[class] == nil {
		f.attrs[class] = map[string]bool{}
	}
	if f.attrs[class][name] {
		return nil
	}
	f.attrs[class][name] = true
	member := strings.TrimPrefix(class.Key, f.rel+"::") + "." + name
	d := &resolve.Def{Key: f.rel + "::" + member, Kind: kind, Name: name, Qualified: qualify(f.dotted, member),
		StartLine: st.StartLine(), EndLine: st.EndLine(), Signature: resolve.Flatten(clipLine(st.Text())),
		Parent: class, SpanStart: st.StartByte(), SpanEnd: st.EndByte()}
	f.mod.Defs = append(f.mod.Defs, d)
	return d
}

// enumBases are the standard library's enum classes: attributes of their
// subclasses are enum members.
var enumBases = map[string]bool{"Enum": true, "IntEnum": true, "StrEnum": true, "Flag": true, "IntFlag": true, "ReprEnum": true}

func isEnum(class *resolve.Def) bool {
	for _, b := range class.Bases {
		if len(b.Path) > 0 && enumBases[b.Path[len(b.Path)-1]] {
			return true
		}
	}
	return false
}

// assignment records module-level variables (UPPER_CASE ones as constants)
// and attributes their values' uses to them; elsewhere the uses go to the
// enclosing class or the file.
func (f *file) assignment(st ts.Node, class *resolve.Def, moduleLevel bool) {
	a := st.NamedChildren()
	if len(a) == 1 && a[0].Kind() == "assignment" && moduleLevel && class == nil {
		left := a[0].ChildByField("left")
		if left.Kind() == "identifier" && !strings.HasPrefix(left.Text(), "__") {
			name := left.Text()
			kind := "variable"
			if isConstant(name) {
				kind = "constant"
			}
			d := &resolve.Def{Key: f.rel + "::" + name, Kind: kind, Name: name, Qualified: qualify(f.dotted, name),
				StartLine: st.StartLine(), EndLine: st.EndLine(), Signature: resolve.Flatten(clipLine(st.Text())),
				SpanStart: st.StartByte(), SpanEnd: st.EndByte()}
			f.mod.Defs = append(f.mod.Defs, d)
			f.uses(a[0].ChildByField("type"), d, false)
			f.uses(a[0].ChildByField("right"), d, false)
			return
		}
	}
	if len(a) == 1 && a[0].Kind() == "assignment" && class != nil && class.Kind == "class" {
		// A class attribute: a field, or an enum member. Its uses count for
		// the class too.
		if left := a[0].ChildByField("left"); left.Kind() == "identifier" {
			kind := resolve.FieldKind
			if isEnum(class) && !strings.HasPrefix(left.Text(), "_") {
				kind = resolve.EnumMemberKind
			}
			if d := f.attr(class, left.Text(), kind, st); d != nil {
				f.uses(a[0].ChildByField("type"), d, false)
				f.uses(a[0].ChildByField("right"), d, false)
			}
		}
	}
	f.uses(st, class, false)
}

// deferredCondition recognises the conditions of blocks that do not run
// when a module is imported: typing's TYPE_CHECKING, and the script guard
// __name__ == "__main__".
func deferredCondition(c ts.Node) bool {
	if c.IsNull() {
		return false
	}
	t := strings.Join(strings.Fields(c.Text()), "")
	t = strings.ReplaceAll(t, "'", `"`)
	return t == "TYPE_CHECKING" || strings.HasSuffix(t, ".TYPE_CHECKING") ||
		t == `__name__=="__main__"` || t == `"__main__"==__name__`
}

func (f *file) imports(st ts.Node) {
	line := st.StartLine()
	defer func(n int) {
		for _, imp := range f.mod.Imports[n:] {
			imp.Deferred = f.deferred > 0
		}
	}(len(f.mod.Imports))
	pkgDir := path.Dir(f.rel)
	switch st.Kind() {
	case "future_import_statement":
		return
	case "import_statement":
		for _, n := range st.ChildrenByField("name") {
			name, alias := n, ""
			if n.Kind() == "aliased_import" {
				name, alias = n.ChildByField("name"), n.ChildByField("alias").Text()
			}
			dotted := name.Text()
			target := f.ix.resolve(f.rel, dotted)
			if target == "" {
				f.extern(line, alias, dotted, "")
			}
			if alias != "" {
				f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: line, Local: alias, File: target})
				continue
			}
			f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: line, Local: dotted, File: target})
			// `import a.b` also binds the package a.
			if head, _, nested := strings.Cut(dotted, "."); nested {
				f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: line, Local: head, File: f.ix.resolve(f.rel, head)})
			}
		}
	case "import_from_statement":
		modNode := st.ChildByField("module_name")
		var base, modName string // base: package directory for relative imports
		relative := modNode.Kind() == "relative_import"
		if relative {
			dots := len(modNode.ChildOfKind("import_prefix").Text())
			base = pkgDir
			for range dots - 1 {
				base = path.Dir(base)
			}
			modName = modNode.ChildOfKind("dotted_name").Text()
		} else {
			modName = modNode.Text()
		}
		find := func(name string) string {
			if relative {
				return f.ix.relative(base, name)
			}
			return f.ix.resolve(f.rel, name)
		}
		target := find(modName)
		missing := relative && target == ""
		defer func() {
			if missing {
				f.mod.MissingImports = append(f.mod.MissingImports, line)
			}
		}()
		if st.HasChild("wildcard_import") {
			f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: line, File: target, Star: true})
			f.reexport("*", target, "*")
			return
		}
		for _, n := range st.ChildrenByField("name") {
			name, alias := n, ""
			if n.Kind() == "aliased_import" {
				name, alias = n.ChildByField("name"), n.ChildByField("alias").Text()
			}
			sym := name.Text()
			if alias == "" {
				alias = sym
			}
			// `from pkg import mod` names a submodule when there is one.
			sub := strings.TrimPrefix(modName+"."+sym, ".")
			if file := find(sub); file != "" {
				missing = false // from . import mod: a submodule
				f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: line, Local: alias, File: file})
				f.reexport(alias, file, "")
				continue
			}
			f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: line, Local: alias, File: target,
				Names: strings.Split(sym, ".")})
			if target != "" {
				f.reexport(alias, target, sym)
			} else if !relative {
				f.extern(line, alias, modName, sym)
			}
		}
	}
}

// uses records calls and references in n, attributed to d (or to the file
// when d is nil). call marks n itself as called (a decorator).
func (f *file) uses(n ts.Node, d *resolve.Def, call bool) {
	if n.IsNull() {
		return
	}
	add := func(u resolve.Use) {
		if d == nil {
			f.mod.AddUse(u)
		} else {
			d.AddUse(u)
		}
	}
	if call && n.Kind() == "decorator" {
		if x := n.NamedChildren(); len(x) == 1 {
			if p := chain(x[0]); p != nil {
				add(resolve.Use{Path: p, Line: x[0].StartLine(), Call: true})
				return
			}
		}
	}
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "call":
			fn := x.ChildByField("function")
			if p := callee(fn); p != nil {
				add(resolve.Use{Path: p, Line: fn.StartLine(), Call: true})
				if fn.Kind() == "attribute" {
					// Arguments, and any call inside the receiver.
					f.uses(fn.ChildByField("object"), d, false)
				}
				f.uses(x.ChildByField("arguments"), d, false)
				return false
			}
		case "attribute":
			if p := chain(x); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
				return false
			}
		case "identifier":
			switch x.Field() {
			case "left", "name", "alias", "attribute", "parameter":
				return false
			}
			if p := x.Parent(); p.Kind() == "parameters" || p.Kind() == "lambda_parameters" ||
				p.Kind() == "keyword_argument" && x.Field() == "name" || p.Kind() == "global_statement" ||
				p.Kind() == "nonlocal_statement" {
				return false
			}
			add(resolve.Use{Path: []string{x.Text()}, Line: x.StartLine()})
			return false
		case "function_definition", "class_definition":
			// Nested definitions are not graph nodes; their bodies count for
			// the enclosing declaration, their names do not.
			for _, c := range x.NamedChildren() {
				if c.Field() != "name" {
					f.uses(c, d, false)
				}
			}
			return false
		case "keyword_argument":
			f.uses(x.ChildByField("value"), d, false)
			return false
		case "default_parameter", "typed_default_parameter":
			f.uses(x.ChildByField("type"), d, false)
			f.uses(x.ChildByField("value"), d, false)
			return false
		case "typed_parameter":
			f.uses(x.ChildByField("type"), d, false)
			return false
		case "string", "comment":
			return x.Kind() == "string" && x.HasChild("interpolation")
		}
		return true
	})
}

// callee is a call's target path: a name or attribute chain, self/cls
// members, super() members, or a method on an unknown receiver ("" head).
func callee(fn ts.Node) []string {
	if p := chain(fn); p != nil {
		return p
	}
	if fn.Kind() == "attribute" {
		obj := fn.ChildByField("object")
		attr := fn.ChildByField("attribute").Text()
		if obj.Kind() == "call" && obj.ChildByField("function").Text() == "super" {
			return []string{resolve.Super, attr}
		}
		return []string{"", attr}
	}
	return nil
}

// chain is the path of a dotted name (a.b.c), with self and cls as
// resolve.Self; nil for anything else.
func chain(n ts.Node) []string {
	switch n.Kind() {
	case "identifier":
		switch t := n.Text(); t {
		case "self", "cls":
			return []string{resolve.Self}
		default:
			return []string{t}
		}
	case "attribute":
		p := chain(n.ChildByField("object"))
		if p == nil {
			return nil
		}
		return append(p, n.ChildByField("attribute").Text())
	}
	return nil
}

// header is a definition's text up to the colon before its body.
func header(n, body ts.Node) string {
	end := n.EndByte()
	for c := n.FirstChild(); !c.IsNull(); c = c.NextSibling() {
		if c.Kind() == ":" {
			end = c.StartByte()
		}
		if c.StartByte() >= body.StartByte() && !body.IsNull() {
			break
		}
	}
	return resolve.Flatten(n.Text()[:end-n.StartByte()])
}

// docstring is the leading string literal of a module, class or function
// body.
func docstring(body ts.Node) string {
	for _, st := range body.NamedChildren() {
		if st.Kind() == "comment" {
			continue
		}
		if st.Kind() != "expression_statement" {
			return ""
		}
		s := st.NamedChildren()
		if len(s) != 1 || s[0].Kind() != "string" {
			return ""
		}
		var b strings.Builder
		for _, c := range s[0].NamedChildren() {
			if c.Kind() == "string_content" {
				b.WriteString(c.Text())
			}
		}
		return cleandoc(b.String())
	}
	return ""
}

// cleandoc trims a docstring like inspect.cleandoc.
func cleandoc(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\t", "    "), "\n")
	indent := -1
	for _, ln := range lines[1:] {
		if t := strings.TrimLeft(ln, " "); t != "" {
			if n := len(ln) - len(t); indent < 0 || n < indent {
				indent = n
			}
		}
	}
	lines[0] = strings.TrimSpace(lines[0])
	for i := 1; i < len(lines); i++ {
		if indent > 0 && len(lines[i]) >= indent {
			lines[i] = lines[i][indent:]
		}
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func qualify(dotted, member string) string {
	if dotted == "" {
		return member
	}
	return dotted + "." + member
}

func isConstant(name string) bool {
	hasLetter := false
	for _, r := range name {
		if unicode.IsLower(r) {
			return false
		}
		hasLetter = hasLetter || unicode.IsUpper(r)
	}
	return hasLetter
}

func isTest(rel string) bool {
	base := path.Base(rel)
	if strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") || base == "conftest.py" {
		return true
	}
	return slices.ContainsFunc(strings.Split(path.Dir(rel), "/"), func(s string) bool { return s == "tests" || s == "test" })
}

func lineCount(src []byte) int {
	n := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		n++
	}
	return n
}

// clipLine keeps the first line of a statement, for variable signatures.
func clipLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// Environment access: os.environ (or a from-imported environ) subscripted
// by a string, and the functions below called with a string first.
var (
	envObjects = map[string]bool{"os.environ": true, "environ": true}
	envCalls   = map[string]bool{ // true: the call sets the variable
		"os.getenv": false, "getenv": false, "os.environ.get": false, "environ.get": false,
		"os.environ.setdefault": false, "environ.setdefault": false,
		"os.putenv": true, "putenv": true, "os.unsetenv": true, "unsetenv": true,
		"os.environ.pop": true, "environ.pop": true,
		"monkeypatch.setenv": true, "monkeypatch.delenv": true,
	}
)

// envAccess records n if it reads or sets an environment variable. A
// subscript sets the variable when it is assigned or deleted.
func envAccess(m *resolve.Module, n ts.Node) {
	switch n.Kind() {
	case "subscript":
		if !envObjects[compact(n.ChildByField("value").Text())] {
			return
		}
		name, ok := plainString(n.ChildByField("subscript"))
		if !ok {
			return
		}
		p := n.Parent()
		sets := (p.Kind() == "assignment" || p.Kind() == "augmented_assignment") && n.Field() == "left" ||
			p.Kind() == "delete_statement" || p.Kind() == "expression_list" && p.Parent().Kind() == "delete_statement"
		m.AddEnv(name, n.StartLine(), sets)
	case "call":
		sets, ok := envCalls[compact(n.ChildByField("function").Text())]
		if !ok {
			return
		}
		args := n.ChildByField("arguments").NamedChildren()
		if len(args) == 0 {
			return
		}
		if name, ok := plainString(args[0]); ok {
			m.AddEnv(name, n.StartLine(), sets)
		}
	}
}

// plainString is the text of a string literal with no interpolation.
func plainString(n ts.Node) (string, bool) {
	if n.IsNull() || n.Kind() != "string" || n.HasChild("interpolation") {
		return "", false
	}
	var b strings.Builder
	for _, c := range n.NamedChildren() {
		if c.Kind() == "string_content" {
			b.WriteString(c.Text())
		}
	}
	return b.String(), b.Len() > 0
}

func compact(s string) string { return strings.Join(strings.Fields(s), "") }
