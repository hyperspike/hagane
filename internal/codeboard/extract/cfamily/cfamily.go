// Package cfamily extracts C and C++ code graphs with tree-sitter.
//
// Keys are file-based: `src/net/conn.c::conn_open`,
// `include/net/conn.hpp::net.Conn.open`; qualified names use the
// language's own form (`conn_open`, `net::Conn::open`).
//
// A declaration and its definition are both nodes, each in its own file,
// joined by `defines` (definition → declaration): header prototypes and
// their definitions, extern variables, and C++ members defined out of line
// (`void Conn::open() {}` in a .cpp). Uses resolve to what the using file
// sees through its includes, transitively.
//
// #include "x.h" resolves relative to the including file, then, like
// <x.h>, by unique path suffix in the corpus (inferred, or ambiguous for
// two or three matches). compile_commands.json is not read, so output does
// not depend on build configuration. Code under `#if 0` is skipped; other
// conditionals contribute both branches.
package cfamily

import (
	"bytes"
	"context"
	"io/fs"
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

// Extractor is the C and C++ extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "cfamily" }

var (
	cExt   = map[string]bool{".c": true}
	cppExt = map[string]bool{".cc": true, ".cpp": true, ".cxx": true, ".hh": true, ".hpp": true, ".hxx": true, ".ipp": true}
)

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

// ExtractRefs implements extract.Linker: CONFIG_FOO in C and C++ refers to
// every Kconfig definition of FOO.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	files, refs, warnings, err := extractAll(ctx, opts)
	return files, refs, warnings, err
}

func extractAll(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	grammars := map[string]*grammar{}
	if err := extract.WalkFiles(fsys, opts, func(name string) bool {
		e := path.Ext(name)
		return cExt[e] || cppExt[e] || e == ".h" || grammarExt[e]
	}, func(rel string) error {
		if grammarExt[path.Ext(rel)] {
			src, err := fs.ReadFile(fsys, rel)
			if err != nil || len(src) > ts.MaxSource || !isGrammar(rel, src) {
				return nil // LLVM IR (.ll), or not Flex or Bison
			}
			grammars[rel] = scanGrammar(rel, src)
		}
		paths = append(paths, rel)
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	cpp := languages(fsys, paths, grammars)
	raws, ok, warnings, err := ts.ParseFilesPrep(ctx, fsys, paths, func(p string) *ts.Language {
		if cpp[p] {
			return ts.CPP
		}
		return ts.C
	}, func(p string, src []byte) []byte {
		if g := grammars[p]; g != nil && len(g.view) == len(src) {
			return maskMacros(g.view)
		}
		return maskMacros(src)
	}, func(rel string, tree *ts.Tree) *raw {
		r := parseFile(rel, tree, cpp[rel], grammars[rel])
		complexity.Measure(tree, complexity.CFamily, r.mod.Defs)
		return r
	})
	if err != nil {
		return nil, nil, nil, err
	}
	var files []*raw
	var refs []extract.Ref
	for i, r := range raws {
		if ok[i] {
			files = append(files, r)
			refs = append(refs, r.refs...)
		}
	}
	parsed := make([]string, len(files))
	for i, r := range files {
		parsed[i] = r.mod.Path
	}
	idx := newIndex(parsed)
	headers := grammarHeaders(grammars, parsed)
	mods := make([]*resolve.Module, 0, len(files))
	for _, r := range files {
		for _, inc := range r.includes {
			targets, prov, conf := idx.resolve(r.mod.Path, inc)
			if len(targets) == 0 {
				targets, prov, conf = headers.resolve(r.mod.Path, inc)
			}
			for _, t := range targets {
				if t == r.mod.Path {
					continue
				}
				r.mod.Includes = append(r.mod.Includes, t)
				r.edges = append(r.edges, codegraph.Edge{Src: r.mod.Path, Dst: t, Kind: "imports", Provenance: prov,
					Confidence: conf, Line: inc.line})
			}
		}
		r.edges = append(r.edges, generatedFrom(r, idx, grammars)...)
		mods = append(mods, r.mod)
	}
	lexerEdges(files, grammars)
	out, w := resolve.Resolve(mods)
	return addEdges(out, files), refs, append(warnings, w...), nil
}

var (
	includeRe = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*include[ \t]*([<"])([^>"\n]+)[>"]`)
	cppSyntax = regexp.MustCompile(`(?m)^[ \t]*(namespace\s+\w+\s*\{|template\s*<|class\s+\w+\s*(final\s*)?(:[^:]|\{)|(public|private|protected)\s*:|extern\s+"C\+\+")`)
)

// languages decides which files are C++. A .h file is C++ when only C++
// files include it (transitively), or when it uses C++ syntax; one no file
// includes is C++ when its directory has C++ sources and no C sources, or
// the corpus has no C sources at all. Every rule reads only paths and file
// contents.
func languages(fsys fs.FS, paths []string, grammars map[string]*grammar) map[string]bool {
	cpp := map[string]bool{}
	hasC, hasCPP := map[string]bool{}, map[string]bool{}
	anyC := false
	idx := newIndex(paths)
	incs := map[string][]string{}
	syntax := map[string]bool{}
	for _, p := range paths {
		e := path.Ext(p)
		switch g := grammars[p]; {
		case g != nil && g.cpp:
			cpp[p] = true
		case g != nil:
		case cExt[e]:
			hasC[path.Dir(p)], anyC = true, true
		case cppExt[e]:
			hasCPP[path.Dir(p)] = true
			cpp[p] = true
		}
		src, err := fs.ReadFile(fsys, p)
		if err != nil || len(src) > ts.MaxSource {
			continue
		}
		if e == ".h" {
			syntax[p] = cppSyntax.Match(src)
		}
		for _, m := range includeRe.FindAllSubmatch(src, -1) {
			targets, _, _ := idx.resolve(p, include{path: string(m[2]), angle: string(m[1]) == "<"})
			incs[p] = append(incs[p], targets...)
		}
	}
	// Spread each source's language through the headers it reaches.
	fromC, fromCPP := map[string]bool{}, map[string]bool{}
	spread := func(seed string, seen map[string]bool) {
		queue := []string{seed}
		for len(queue) > 0 {
			x := queue[0]
			queue = queue[1:]
			for _, h := range incs[x] {
				if path.Ext(h) == ".h" && !seen[h] {
					seen[h] = true
					queue = append(queue, h)
				}
			}
		}
	}
	for _, p := range paths {
		switch e := path.Ext(p); {
		case grammars[p] != nil && cpp[p]:
			spread(p, fromCPP)
		case cExt[e], grammars[p] != nil:
			spread(p, fromC)
		case cppExt[e]:
			spread(p, fromCPP)
		}
	}
	for _, p := range paths {
		if path.Ext(p) != ".h" {
			continue
		}
		d := path.Dir(p)
		switch {
		case syntax[p]:
			cpp[p] = true
		case fromC[p] || fromCPP[p]:
			cpp[p] = fromCPP[p] && !fromC[p]
		default:
			cpp[p] = hasCPP[d] && !hasC[d] || !anyC && len(hasCPP) > 0
		}
	}
	return cpp
}

// index finds include targets among the corpus files.
type index struct {
	files  map[string]bool
	byBase map[string][]string
}

func newIndex(paths []string) *index {
	x := &index{files: map[string]bool{}, byBase: map[string][]string{}}
	for _, p := range paths {
		x.files[p] = true
		x.byBase[path.Base(p)] = append(x.byBase[path.Base(p)], p)
	}
	return x
}

// Provenance of include edges.
const (
	certain   = 100
	suffixOne = 60
	suffixFew = 25
	maxFew    = 3
)

// resolve finds what an include names: relative to the including file for
// a quoted include, else by unique path suffix (inferred), or two or three
// suffix matches (ambiguous).
func (x *index) resolve(from string, inc include) ([]string, string, int) {
	name := path.Clean(inc.path)
	if !inc.angle {
		if p := path.Join(path.Dir(from), name); x.files[p] {
			return []string{p}, codegraph.ProvenanceExtracted, certain
		}
	}
	if strings.HasPrefix(name, "../") || name == ".." || path.IsAbs(name) {
		return nil, "", 0
	}
	var cands []string
	for _, p := range x.byBase[path.Base(name)] {
		if p == name || strings.HasSuffix(p, "/"+name) {
			cands = append(cands, p)
		}
	}
	switch {
	case len(cands) == 1:
		return cands, codegraph.ProvenanceInferred, suffixOne
	case len(cands) > 1 && len(cands) <= maxFew:
		return cands, codegraph.ProvenanceAmbiguous, suffixFew
	}
	return nil, "", 0
}

// addEdges adds the include edges, keeping each file's edges sorted.
func addEdges(files []codegraph.File, raws []*raw) []codegraph.File {
	idx := map[string]int{}
	for i, f := range files {
		idx[f.Path] = i
	}
	for _, r := range raws {
		i, ok := idx[r.mod.Path]
		if !ok || len(r.edges) == 0 {
			continue
		}
		f := &files[i]
		seen := map[string]bool{}
		for _, e := range f.Edges {
			if e.Kind == "imports" {
				seen[e.Dst] = true
			}
		}
		for _, e := range r.edges {
			if !seen[e.Dst] {
				seen[e.Dst] = true
				f.Edges = append(f.Edges, e)
			}
		}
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

// raw is a parsed file before includes are resolved.
type raw struct {
	mod      *resolve.Module
	includes []include
	edges    []codegraph.Edge
	refs     []extract.Ref // CONFIG_ symbols, for the Kconfig extractor
	// genFrom are the grammar files a Bison or Flex output's #line
	// directives name.
	genFrom []include
	// output is "bison" or "flex" for a parser or scanner one of them
	// wrote.
	output string
}

type include struct {
	line  int
	path  string
	angle bool
}

// file is the parser state for one file.
type file struct {
	rel   string
	cpp   bool
	r     *raw
	byKey map[string]*resolve.Def
	alias map[string][]string // using a::B: B -> [a B]
	// gram is the Flex or Bison grammar this file is, with the declaration
	// each of its actions belongs to.
	gram   *grammar
	owners []*resolve.Def
}

// scope is where a declaration sits.
type scope struct {
	parent  *resolve.Def // enclosing class, struct or namespace
	ns      []string     // enclosing namespaces, outermost first
	private bool         // anonymous namespace
}

func parseFile(rel string, tree *ts.Tree, cpp bool, g *grammar) *raw {
	lang := "c"
	switch {
	case g != nil && g.flex:
		lang = "flex"
	case g != nil:
		lang = "bison"
	case cpp:
		lang = "cpp"
	}
	src := tree.Source()
	r := &raw{mod: &resolve.Module{Path: rel, Language: lang, Lines: lineCount(src), Generated: extract.IsGenerated(src), IncludeScope: true, ImplicitSelf: cpp,
		Test: isTest(rel)}}
	f := &file{rel: rel, cpp: cpp, r: r, byKey: map[string]*resolve.Def{}, alias: map[string][]string{}}
	if g != nil {
		f.grammarDefs(g)
	} else {
		if r.genFrom, r.output = grammarOutput(src); r.output != "" {
			r.mod.Generated = true
		}
	}
	root := tree.Root()
	f.items(root, scope{})
	if g != nil {
		f.grammarUses()
	}
	var configs []config
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "comment":
			r.mod.Comments = append(r.mod.Comments, resolve.Comment{Line: n.StartLine(), Pos: n.StartByte(), Text: n.Text()})
			return false
		case "call_expression":
			envAccess(r.mod, n)
		case "identifier":
			if name, ok := strings.CutPrefix(n.Text(), "CONFIG_"); ok && name != "" {
				configs = append(configs, config{n.StartLine(), name})
			}
		}
		return true
	})
	r.refs = configRefs(r.mod, configs)
	if cpp {
		f.grpc(root, src)
		f.catchTests(src)
	}
	r.mod.Compact()
	return r
}

type config struct {
	line int
	name string
}

// configRefs links each CONFIG_FOO (in #ifdef, #if, IS_ENABLED() or code)
// to the Kconfig symbol FOO, from the innermost declaration spanning its
// line, else the file.
func configRefs(m *resolve.Module, configs []config) []extract.Ref {
	var out []extract.Ref
	seen := map[[2]string]bool{}
	for _, c := range configs {
		src, span := m.Path, -1
		for _, d := range m.Defs {
			if d.StartLine <= c.line && c.line <= d.EndLine && (span < 0 || d.EndLine-d.StartLine < span) {
				src, span = d.Key, d.EndLine-d.StartLine
			}
		}
		if k := [2]string{src, c.name}; !seen[k] {
			seen[k] = true
			out = append(out, extract.Ref{Src: src, Kind: "references", Line: c.line, NodeKind: "config", Name: c.name})
		}
	}
	return out
}

// isTest reports test code by path: a test directory, or a name such as
// foo_test.cc, test_foo.c or FooTest.cpp.
func isTest(rel string) bool {
	for _, s := range strings.Split(path.Dir(rel), "/") {
		switch strings.ToLower(s) {
		case "test", "tests", "testing", "unittest", "unittests":
			return true
		}
	}
	b := strings.TrimSuffix(path.Base(rel), path.Ext(rel))
	lb := strings.ToLower(b)
	return strings.HasSuffix(lb, "_test") || strings.HasSuffix(lb, "_unittest") || strings.HasPrefix(lb, "test_") ||
		strings.HasSuffix(b, "Test") || strings.HasSuffix(b, "Tests")
}

// items handles a translation unit, declaration list, class body or
// preprocessor block.
func (f *file) items(n ts.Node, sc scope) {
	for _, c := range n.NamedChildren() {
		f.item(c, sc)
	}
}

func (f *file) item(n ts.Node, sc scope) {
	if d, ok := f.actionOwner(n); ok {
		f.uses(n, d, locals(n))
		return
	}
	switch n.Kind() {
	case "preproc_if", "preproc_ifdef", "preproc_elif", "preproc_else", "preproc_elifdef":
		skip := n.Kind() == "preproc_if" && isZero(n.ChildByField("condition"))
		guard := includeGuard(n)
		for _, c := range n.NamedChildren() {
			switch {
			case c.Field() == "condition" || c.Field() == "name", c == guard:
			case c.Field() == "alternative":
				f.item(c, sc)
			case !skip:
				f.item(c, sc)
			}
		}
	case "preproc_include":
		p := n.ChildByField("path")
		inc := include{line: n.StartLine()}
		switch p.Kind() {
		case "string_literal":
			inc.path = p.ChildOfKind("string_content").Text()
		case "system_lib_string":
			inc.path, inc.angle = strings.Trim(p.Text(), "<>"), true
		}
		if inc.path != "" {
			f.r.includes = append(f.r.includes, inc)
		}
	case "preproc_def", "preproc_function_def":
		name := n.ChildByField("name").Text()
		d := f.def(n, n, sc, "macro", name, false)
		if d == nil {
			return
		}
		d.Signature = "#define " + name + n.ChildByField("parameters").Text()
		d.FilePrivate = false
		tokenCalls(n.ChildByField("value").Text(), n.StartLine(), d)
	case "function_definition":
		f.function(n, n, sc)
	case "declaration", "field_declaration":
		f.declaration(n, n, sc)
	case "type_definition":
		f.typedef(n, sc)
	case "struct_specifier", "union_specifier", "enum_specifier", "class_specifier":
		f.typeSpec(n, n, sc, "")
	case "namespace_definition":
		f.namespace(n, sc)
	case "template_declaration":
		for _, c := range n.NamedChildren() {
			if c.Field() == "parameters" {
				continue
			}
			switch c.Kind() {
			case "function_definition":
				f.function(c, n, sc)
			case "declaration", "field_declaration":
				f.declaration(c, n, sc)
			case "class_specifier", "struct_specifier", "union_specifier":
				f.typeSpec(c, n, sc, "")
			case "alias_declaration":
				f.aliasDecl(c, n, sc)
			case "template_declaration":
				f.item(c, sc)
			}
		}
	case "linkage_specification":
		if b := n.ChildByField("body"); b.Kind() == "declaration_list" {
			f.items(b, sc)
		} else {
			f.item(b, sc)
		}
	case "alias_declaration":
		f.aliasDecl(n, n, sc)
	case "using_declaration":
		f.using(n, sc)
	case "ERROR":
		f.errorItems(n, sc)
	case "comment", "access_specifier", "friend_declaration", "preproc_call", "static_assert_declaration", "concept_definition":
	default:
		if sc.parent != nil {
			f.uses(n, sc.parent, nil)
		} else {
			f.uses(n, nil, nil)
		}
	}
}

// includeGuard is the `#define X` right after `#ifndef X`, which is not a
// macro anyone uses.
func includeGuard(n ts.Node) ts.Node {
	if n.Kind() != "preproc_ifdef" || !strings.HasPrefix(n.Text(), "#ifndef") {
		return ts.Node{}
	}
	name := n.ChildByField("name").Text()
	for _, c := range n.NamedChildren() {
		if c.Field() == "name" || c.Kind() == "comment" {
			continue
		}
		if c.Kind() == "preproc_def" && c.ChildByField("name").Text() == name && c.ChildByField("value").IsNull() {
			return c
		}
		break
	}
	return ts.Node{}
}

// validName matches the names declarations get: identifiers, destructors,
// operators and macro-defined functions (TEST(Suite, Name)).
var validName = regexp.MustCompile(`^(~?[A-Za-z_$][A-Za-z0-9_$]*|operator\b.*|[A-Z_][A-Z0-9_]*\([^()]*\))$`)

const maxName = 200

var identRe = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// errorItems reads the declarations inside an ERROR node: tree-sitter
// keeps well-formed subtrees there when it cannot fit them into the tree,
// often everything after one unparsable line. A `namespace x {` whose
// structure was lost scopes the rest of the node.
func (f *file) errorItems(n ts.Node, sc scope) {
	kids := n.Children()
	for i := 0; i < len(kids); i++ {
		c := kids[i]
		if c.Kind() == "namespace" && i+1 < len(kids) {
			next := kids[i+1]
			switch next.Kind() {
			case "namespace_identifier", "identifier":
				if d := f.def(c, c, sc, "namespace", next.Text(), false); d != nil {
					d.Scope = true
					d.Signature = "namespace " + d.Qualified
					sc = scope{parent: d, ns: append(slices.Clone(sc.ns), next.Text()), private: sc.private}
				}
				i++
				continue
			case "{":
				sc.private = true
				continue
			}
		}
		if c.Named() {
			f.item(c, sc)
		}
	}
}

// isZero reports an `#if 0` condition.
func isZero(n ts.Node) bool {
	return n.Kind() == "number_literal" && strings.TrimSpace(n.Text()) == "0"
}

// def records a declaration. n bounds the declaration and doc is the node
// comments sit above (a template_declaration wrapping n, or n). A key the
// file already has merges into it: a definition after its prototype takes
// over the node.
func (f *file) def(n, doc ts.Node, sc scope, kind, name string, decl bool) *resolve.Def {
	name = resolve.Flatten(name)
	if !validName.MatchString(name) || len(name) > maxName {
		return nil // error recovery around unexpanded macros
	}
	member, qualified := name, name
	if p := sc.parent; p != nil {
		member = strings.TrimPrefix(p.Key, f.rel+"::") + "." + name
		qualified = p.Qualified + "::" + name
	} else if len(sc.ns) > 0 {
		member = strings.Join(sc.ns, ".") + "." + name
		qualified = strings.Join(sc.ns, "::") + "::" + name
	}
	key := f.rel + "::" + member
	summary, spanStart := comments(doc)
	if spanStart == 0 {
		spanStart = doc.StartByte()
	}
	if prev := f.byKey[key]; prev != nil {
		if prev.Decl && !decl {
			prev.Decl = false
			prev.StartLine, prev.EndLine = doc.StartLine(), doc.EndLine()
			prev.SpanStart, prev.SpanEnd = spanStart, doc.EndByte()
			if summary != "" {
				prev.Summary = summary
			}
		}
		return prev
	}
	d := &resolve.Def{Key: key, Kind: kind, Name: name, Qualified: qualified, StartLine: doc.StartLine(), EndLine: doc.EndLine(),
		Parent: sc.parent, SpanStart: spanStart, SpanEnd: doc.EndByte(), Summary: summary, Decl: decl, FilePrivate: sc.private}
	f.byKey[key] = d
	f.r.mod.Defs = append(f.r.mod.Defs, d)
	return d
}

// declarator unwraps a declarator to the name it declares. fn is the
// function declarator when it declares a function (not a pointer to one).
func declarator(d ts.Node) (name ts.Node, fn ts.Node) {
	for !d.IsNull() {
		switch d.Kind() {
		case "function_declarator":
			inner := d.ChildByField("declarator")
			switch inner.Kind() {
			case "identifier", "field_identifier", "qualified_identifier", "destructor_name", "operator_name",
				"template_function", "operator_cast", "type_identifier":
				return inner, d
			case "parenthesized_declarator":
				// int (f)(void) declares f; int (*f)(void) is a pointer.
				if kids := inner.NamedChildren(); len(kids) == 1 && kids[0].Kind() == "identifier" {
					return kids[0], d
				}
			}
			d = inner
		case "pointer_declarator", "array_declarator", "init_declarator", "attributed_declarator":
			d = d.ChildByField("declarator")
		case "reference_declarator", "parenthesized_declarator":
			kids := d.NamedChildren()
			if len(kids) == 0 {
				return ts.Node{}, ts.Node{}
			}
			d = kids[0]
		case "identifier", "field_identifier", "qualified_identifier", "type_identifier", "destructor_name", "operator_name":
			return d, ts.Node{}
		default:
			return ts.Node{}, ts.Node{}
		}
	}
	return ts.Node{}, ts.Node{}
}

// nameOf splits a declarator name into its qualifier and simple name:
// `net::Conn::open` gives [net Conn] and "open".
func nameOf(n ts.Node) (qual []string, name string) {
	switch n.Kind() {
	case "qualified_identifier":
		var segs []string
		cur := n
		for cur.Kind() == "qualified_identifier" {
			if s := cur.ChildByField("scope"); !s.IsNull() {
				segs = append(segs, scopeName(s))
			}
			cur = cur.ChildByField("name")
		}
		_, last := nameOf(cur)
		return segs, last
	case "destructor_name":
		return nil, "~" + strings.TrimSpace(strings.TrimPrefix(n.Text(), "~"))
	case "operator_name", "operator_cast":
		return nil, resolve.Flatten(n.Text())
	case "template_function", "template_type":
		return nameOf(n.ChildByField("name"))
	}
	return nil, n.Text()
}

// scopeName is a qualifier segment without template arguments.
func scopeName(n ts.Node) string {
	if n.Kind() == "template_type" {
		return n.ChildByField("name").Text()
	}
	return n.Text()
}

// function records a function definition, member or free, in line or out
// of line.
func (f *file) function(n, doc ts.Node, sc scope) {
	nameNode, fn := declarator(n.ChildByField("declarator"))
	if nameNode.IsNull() {
		f.uses(n, sc.parent, nil)
		return
	}
	qual, name := nameOf(nameNode)
	// TEST(Suite, Name) { ... }: a macro-defined function (gtest and
	// similar), named by its arguments.
	fixture, macro, macroParams := "", "", ""
	if n.ChildByField("type").IsNull() && len(qual) == 0 && isMacroName(name) && !fn.IsNull() {
		params := fn.ChildByField("parameters")
		macro, macroParams = name, params.Text()
		switch name {
		case "TEST_F", "TEST_P", "TYPED_TEST", "TYPED_TEST_P":
			// The body is a method of a subclass of the fixture.
			if ps := params.NamedChildren(); len(ps) > 0 && identRe.MatchString(strings.TrimSpace(ps[0].Text())) {
				fixture = strings.TrimSpace(ps[0].Text())
			}
		}
		name = name + resolve.Flatten(params.Text())
	}
	kind := "function"
	if sc.parent != nil && isType(sc.parent.Kind) {
		kind = "method"
	}
	var d *resolve.Def
	if len(qual) > 0 {
		d = f.outOfLine(n, doc, sc, qual, name, "method")
	} else {
		d = f.def(n, doc, sc, kind, name, false)
	}
	if d == nil {
		return
	}
	if !sc.private && hasStorage(n, "static") && sc.parent == nil {
		d.FilePrivate = true
	}
	if fixture != "" && d.ImplOf == nil {
		d.ImplOf = &resolve.Ref{Path: []string{fixture}, Line: n.StartLine()}
	}
	if macro != "" {
		gtestAttrs(d, macro, macroParams)
	}
	d.Signature = signature(n, n.ChildByField("body"))
	f.setType(d, n.ChildByField("type"), n.StartLine())
	loc := locals(n)
	for _, c := range n.Children() {
		switch {
		case c.Field() == "declarator":
			// Parameter types and defaults; trailing return types.
			f.uses(fn.ChildByField("parameters"), d, loc)
			for _, x := range fn.NamedChildren() {
				if x.Kind() == "trailing_return_type" {
					f.uses(x, d, loc)
				}
			}
		case c.Kind() == "storage_class_specifier", c.Kind() == "comment", !c.Named():
		default:
			f.uses(c, d, loc)
		}
	}
}

// outOfLine records a definition whose name is qualified: a member of the
// class the qualifier names (attached by the resolver) or a function of a
// namespace. Its key and qualified name follow the qualifier.
func (f *file) outOfLine(n, doc ts.Node, sc scope, qual []string, name, kind string) *resolve.Def {
	for _, q := range qual {
		if !identRe.MatchString(q) {
			return nil
		}
	}
	base := sc.ns
	if p := sc.parent; p != nil {
		if p.Kind != "namespace" {
			// Qualified inside a class body (rare): keep it a member.
			return f.def(n, doc, sc, kind, name, false)
		}
		base = strings.Split(p.Qualified, "::")
	}
	d := f.def(n, doc, scope{ns: append(slices.Clone(base), qual...), private: sc.private}, kind, name, false)
	if d == nil {
		return nil
	}
	if d.ImplOf == nil && d.Parent == nil {
		d.ImplOf = &resolve.Ref{Path: qual, Line: n.StartLine()}
		// Names inside resolve in the namespaces enclosing the qualified
		// name too, innermost first; the class itself is reached as
		// implicit this.
		full := append(slices.Clone(base), qual...)
		var lookup []string
		for i := len(full) - 1; i >= 1; i-- {
			lookup = append(lookup, strings.Join(full[:i], "::"))
		}
		d.Lookup = lookup
	}
	return d
}

func isMacroName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func hasStorage(n ts.Node, word string) bool {
	for _, c := range n.Children() {
		if c.Kind() == "storage_class_specifier" && c.Text() == word {
			return true
		}
	}
	return false
}

// declaration records what a declaration declares: prototypes, variables
// at file or namespace scope, members of a class, and any type it defines.
func (f *file) declaration(n, doc ts.Node, sc scope) {
	typ := n.ChildByField("type")
	if f.anonymousMembers(n, typ, sc) {
		return
	}
	var typeDef *resolve.Def
	if hasBody(typ) {
		typeDef = f.typeSpec(typ, doc, sc, "")
	}
	inClass := sc.parent != nil && isType(sc.parent.Kind)
	extern := hasStorage(n, "extern")
	static := hasStorage(n, "static")
	for _, dc := range n.ChildrenByField("declarator") {
		nameNode, fn := declarator(dc)
		if nameNode.IsNull() {
			continue
		}
		qual, name := nameOf(nameNode)
		var d *resolve.Def
		switch {
		case !fn.IsNull():
			kind := "function"
			if inClass {
				kind = "method"
			}
			if len(qual) > 0 {
				continue // a qualified redeclaration
			}
			d = f.def(n, doc, sc, kind, name, !isDefaulted(n))
			if d != nil {
				d.Signature = signature(n, ts.Node{})
				f.setType(d, typ, n.StartLine())
				if static && !inClass {
					d.FilePrivate = true
				}
				f.uses(fn.ChildByField("parameters"), d, locals(fn))
				f.uses(typ, d, nil)
			}
			continue
		case inClass:
			d = f.def(n, doc, sc, resolve.FieldKind, name, static && !hasStorage(n, "inline") && !hasStorage(n, "constexpr"))
		case len(qual) > 0:
			// int Conn::count = 0;
			d = f.outOfLine(n, doc, sc, qual, name, resolve.FieldKind)
		default:
			d = f.def(n, doc, sc, "variable", name, extern)
			if d != nil && static {
				d.FilePrivate = true
			}
		}
		if d == nil {
			continue
		}
		f.setType(d, typ, n.StartLine())
		d.Signature = signature(n, valueOf(dc))
		if typeDef != nil {
			if d.Type == nil {
				d.Type = &resolve.Ref{Path: []string{typeDef.Name}, Line: n.StartLine()}
			}
			d.AddUse(resolve.Use{Path: []string{typeDef.Name}, Line: n.StartLine()})
		} else {
			f.uses(typ, d, nil)
		}
		f.uses(valueOf(dc), d, nil)
		if v := n.ChildByField("default_value"); !v.IsNull() {
			f.uses(v, d, nil)
		}
	}
}

// anonymousMembers flattens an anonymous struct or union member (C11):
// its fields are the enclosing type's.
func (f *file) anonymousMembers(n, typ ts.Node, sc scope) bool {
	if n.Kind() != "field_declaration" || !n.ChildByField("declarator").IsNull() {
		return false
	}
	if (typ.Kind() == "struct_specifier" || typ.Kind() == "union_specifier") && typ.ChildByField("name").IsNull() {
		f.fields(typ.ChildByField("body"), sc)
		return true
	}
	return false
}

func isDefaulted(n ts.Node) bool {
	for _, c := range n.Children() {
		if c.Kind() == "default_method_clause" || c.Kind() == "delete_method_clause" {
			return true
		}
	}
	return false
}

func valueOf(dc ts.Node) ts.Node {
	if dc.Kind() == "init_declarator" {
		return dc.ChildByField("value")
	}
	return ts.Node{}
}

func hasBody(t ts.Node) bool {
	switch t.Kind() {
	case "struct_specifier", "union_specifier", "enum_specifier", "class_specifier":
		return !t.ChildByField("body").IsNull()
	}
	return false
}

func isType(kind string) bool {
	switch kind {
	case "class", "struct", "union", "enum":
		return true
	}
	return false
}

// typedef records `typedef T name;`. A typedef naming an anonymous struct,
// union or enum names that type instead; one repeating its struct's tag
// (typedef struct x x) adds nothing.
func (f *file) typedef(n ts.Node, sc scope) {
	typ := n.ChildByField("type")
	decls := n.ChildrenByField("declarator")
	if hasBody(typ) {
		first := ""
		if len(decls) > 0 {
			if nn, _ := declarator(decls[0]); !nn.IsNull() {
				first = nn.Text()
			}
		}
		if typ.ChildByField("name").IsNull() {
			f.typeSpec(typ, n, sc, first)
			decls = decls[min(1, len(decls)):]
		} else {
			f.typeSpec(typ, n, sc, "")
		}
	}
	for _, dc := range decls {
		nn, _ := declarator(dc)
		if nn.IsNull() {
			continue
		}
		name := nn.Text()
		if typ.ChildByField("name").Text() == name {
			continue
		}
		if d := f.def(n, n, sc, "typedef", name, false); d != nil {
			d.Signature = signature(n, typ.ChildByField("body"))
			if hasBody(typ) {
				if tn := typ.ChildByField("name").Text(); tn != "" {
					d.AddUse(resolve.Use{Path: []string{tn}, Line: n.StartLine()})
				}
			} else {
				f.uses(typ, d, nil)
			}
			f.uses(dc, d, map[string][]string{name: nil})
		}
	}
}

// aliasDecl records `using Name = T;`.
func (f *file) aliasDecl(n, doc ts.Node, sc scope) {
	if d := f.def(n, doc, sc, "typedef", n.ChildByField("name").Text(), false); d != nil {
		d.Signature = signature(n, ts.Node{})
		f.uses(n.ChildByField("type"), d, nil)
	}
}

// using records `using namespace X;` and `using X::Y;`.
func (f *file) using(n ts.Node, sc scope) {
	isNS := false
	for _, c := range n.Children() {
		if c.Kind() == "namespace" {
			isNS = true
		}
	}
	var target ts.Node
	for _, c := range n.NamedChildren() {
		if c.Kind() == "identifier" || c.Kind() == "qualified_identifier" || c.Kind() == "namespace_identifier" {
			target = c
		}
	}
	if target.IsNull() {
		return
	}
	segs := qualifiedPath(target)
	if len(segs) == 0 {
		return
	}
	if isNS {
		q := strings.Join(segs, "::")
		if len(sc.ns) > 0 {
			f.r.mod.Using = append(f.r.mod.Using, strings.Join(sc.ns, "::")+"::"+q)
		}
		f.r.mod.Using = append(f.r.mod.Using, q)
		return
	}
	if len(segs) > 1 {
		f.alias[segs[len(segs)-1]] = segs
	}
}

// qualifiedPath is a qualified name's segments, without template
// arguments; a leading :: gives an empty first segment dropped.
func qualifiedPath(n ts.Node) []string {
	switch n.Kind() {
	case "qualified_identifier":
		var segs []string
		cur := n
		for cur.Kind() == "qualified_identifier" {
			if s := cur.ChildByField("scope"); !s.IsNull() {
				segs = append(segs, scopeName(s))
			}
			cur = cur.ChildByField("name")
		}
		return append(segs, qualifiedPath(cur)...)
	case "template_function", "template_type", "template_method":
		return qualifiedPath(n.ChildByField("name"))
	case "identifier", "type_identifier", "namespace_identifier", "field_identifier":
		return []string{n.Text()}
	case "destructor_name", "operator_name":
		_, name := nameOf(n)
		return []string{name}
	}
	return nil
}

// typeSpec records a struct, union, enum or class with a body. name names
// an anonymous one (from its typedef).
func (f *file) typeSpec(n, doc ts.Node, sc scope, name string) *resolve.Def {
	body := n.ChildByField("body")
	if body.IsNull() {
		return nil
	}
	var outer []string // the class of a nested type defined out of line
	if nm := n.ChildByField("name"); !nm.IsNull() {
		qual, simple := nameOf(nm)
		if len(qual) > 0 {
			// struct DBImpl::CompactionState { ... }
			if sc.parent != nil && sc.parent.Kind != "namespace" {
				return nil
			}
			for _, q := range qual {
				if !identRe.MatchString(q) {
					return nil
				}
			}
			outer = qual
		}
		name = simple
	}
	kind := strings.TrimSuffix(n.Kind(), "_specifier")
	// In C, a struct nested in a struct is at file scope.
	inner := sc
	if !f.cpp && sc.parent != nil {
		inner = scope{private: sc.private}
	}
	var base []string
	if outer != nil {
		base = sc.ns
		if sc.parent != nil {
			base = strings.Split(sc.parent.Qualified, "::")
		}
		inner = scope{ns: append(slices.Clone(base), outer...), private: sc.private}
	}
	d := f.def(n, doc, inner, kind, name, false)
	if d == nil {
		return nil
	}
	if outer != nil && d.ImplOf == nil && d.Parent == nil {
		d.ImplOf = &resolve.Ref{Path: outer, Line: n.StartLine()}
		for i := len(base); i >= 1; i-- {
			d.Lookup = append(d.Lookup, strings.Join(base[:i], "::"))
		}
	}
	d.Signature = signature(n, body)
	if n.ChildByField("name").IsNull() {
		d.Signature = "typedef " + d.Signature + " " + name
	}
	for _, c := range n.NamedChildren() {
		if c.Kind() == "base_class_clause" {
			for _, b := range c.NamedChildren() {
				if p := qualifiedPath(b); p != nil && b.Kind() != "access_specifier" {
					d.Bases = append(d.Bases, resolve.Ref{Path: f.rewrite(p), Line: b.StartLine(), Kind: "inherits"})
				}
				if b.Kind() == "template_type" {
					f.uses(b.ChildByField("arguments"), d, nil)
				}
			}
		}
	}
	if kind == "enum" {
		scoped := false
		for _, c := range n.Children() {
			if c.Kind() == "class" || c.Kind() == "struct" {
				scoped = true
			}
		}
		for _, e := range body.NamedChildren() {
			if e.Kind() != "enumerator" {
				continue
			}
			m := f.def(e, e, scope{parent: d, ns: inner.ns, private: inner.private}, resolve.EnumMemberKind, e.ChildByField("name").Text(), false)
			if m == nil {
				continue
			}
			m.Signature = resolve.Flatten(e.Text())
			// Unscoped enumerators belong to the enclosing scope.
			if !scoped {
				switch {
				case d.Parent != nil:
					m.Qualified = d.Parent.Qualified + "::" + m.Name
				case len(inner.ns) > 0:
					m.Qualified = strings.Join(inner.ns, "::") + "::" + m.Name
				default:
					m.Qualified = m.Name
				}
			}
			f.uses(e.ChildByField("value"), m, nil)
		}
		return d
	}
	f.fields(body, scope{parent: d, ns: inner.ns, private: inner.private})
	return d
}

// fields handles a struct, union or class body.
func (f *file) fields(body ts.Node, sc scope) {
	for _, c := range body.NamedChildren() {
		f.item(c, sc)
	}
}

// namespace records a namespace (one node per file that opens it) and its
// declarations. An anonymous namespace's declarations have internal
// linkage.
func (f *file) namespace(n ts.Node, sc scope) {
	body := n.ChildByField("body")
	nm := n.ChildByField("name")
	if nm.IsNull() {
		f.items(body, scope{parent: sc.parent, ns: sc.ns, private: true})
		return
	}
	var names []string
	if nm.Kind() == "nested_namespace_specifier" {
		for _, c := range nm.NamedChildren() {
			names = append(names, c.Text())
		}
	} else {
		names = []string{nm.Text()}
	}
	cur := sc
	for _, name := range names {
		d := f.def(n, n, cur, "namespace", name, false)
		if d == nil {
			return
		}
		d.Scope = true
		d.Signature = "namespace " + d.Qualified
		cur = scope{parent: d, ns: append(slices.Clone(cur.ns), name), private: cur.private}
	}
	f.items(body, cur)
}

// rewrite applies `using a::B;` aliases to a path's head.
func (f *file) rewrite(p []string) []string {
	if a, ok := f.alias[p[0]]; ok && len(p) > 0 {
		return append(slices.Clone(a), p[1:]...)
	}
	return p
}

// commonMethods are standard-library member names. Calls to them on
// receivers of unknown type are not matched to corpus methods by name.
var commonMethods = map[string]bool{}

func init() {
	for _, m := range strings.Fields(`append assign at back begin c_str capacity cbegin cend clear compare count
		data detach emplace emplace_back emplace_front empty end erase fetch_add fetch_sub find first front get
		has_value insert join joinable load lock notify_all notify_one pop pop_back pop_front push push_back
		push_front rbegin release rend reserve reset resize second size store str substr swap top try_lock
		unlock value value_or wait wait_for what write read close open flush get_future set_value then
		length starts_with ends_with contains`) {
		commonMethods[m] = true
	}
}

// cKeywords are words that look like calls in macro bodies.
var cKeywords = map[string]bool{}

func init() {
	for _, k := range strings.Fields(`if while for switch return sizeof defined do else case typeof __typeof__
		_Alignof alignof decltype static_assert _Static_assert __attribute__ __builtin_expect offsetof va_arg`) {
		cKeywords[k] = true
	}
}

var callRe = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*\(`)

// tokenCalls records `name(` patterns in a macro body as calls.
func tokenCalls(body string, line int, d *resolve.Def) {
	for _, m := range callRe.FindAllStringSubmatch(body, -1) {
		if !cKeywords[m[1]] && m[1] != d.Name {
			d.AddUse(resolve.Use{Path: []string{m[1]}, Line: line, Call: true})
		}
	}
}

// uses records calls and references in n for d (the file when d is nil).
// loc are local names.
func (f *file) uses(n ts.Node, d *resolve.Def, loc map[string][]string) {
	if n.IsNull() {
		return
	}
	add := func(u resolve.Use) {
		if len(u.Path) > 0 && u.Path[0] != resolve.Self && u.Path[0] != "" {
			u.Path = f.rewrite(u.Path)
		}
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
			f.callee(fn, add, d, loc)
			f.uses(x.ChildByField("arguments"), d, loc)
			return false
		case "field_expression":
			// a.b, p->q.r, this->x, make().field: through stated types.
			if p := f.receiverPath(x, loc); len(p) >= 2 {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			if arg := x.ChildByField("argument"); arg.Kind() != "this" {
				f.uses(arg, d, loc)
			}
			return false
		case "identifier":
			if name := x.Text(); !has(loc, name) {
				add(resolve.Use{Path: []string{name}, Line: x.StartLine()})
			}
			return false
		case "type_identifier":
			if name := x.Text(); !has(loc, name) {
				add(resolve.Use{Path: []string{name}, Line: x.StartLine()})
			}
			return false
		case "qualified_identifier":
			if p := qualifiedPath(x); len(p) > 0 {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			f.templateArgs(x, d, loc)
			return false
		case "template_type", "template_function":
			if p := qualifiedPath(x.ChildByField("name")); len(p) > 0 {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			f.uses(x.ChildByField("arguments"), d, loc)
			return false
		case "new_expression":
			if p := qualifiedPath(x.ChildByField("type")); len(p) > 0 {
				add(resolve.Use{Path: p, Line: x.StartLine(), Call: true})
			}
			f.templateArgs(x.ChildByField("type"), d, loc)
			f.uses(x.ChildByField("arguments"), d, loc)
			f.uses(x.ChildByField("placement"), d, loc)
			return false
		case "preproc_if":
			if isZero(x.ChildByField("condition")) {
				f.uses(x.ChildByField("alternative"), d, loc)
				return false
			}
			for _, c := range x.NamedChildren() {
				if c.Field() != "condition" {
					f.uses(c, d, loc)
				}
			}
			return false
		case "preproc_ifdef":
			for _, c := range x.NamedChildren() {
				if c.Field() != "name" {
					f.uses(c, d, loc)
				}
			}
			return false
		case "string_literal", "raw_string_literal", "char_literal", "number_literal", "comment", "field_identifier",
			"statement_identifier", "this", "primitive_type", "sized_type_specifier", "system_lib_string",
			"preproc_include", "preproc_def", "preproc_function_def", "preproc_call", "concatenated_string",
			"namespace_identifier", "auto", "placeholder_type_specifier", "template_parameter_list":
			return false
		}
		return true
	})
}

// receiverPath is the path of an expression whose type the resolver can
// follow: this, a local (by its stated type), a name, a qualified name, a
// field of one of these, or a call's result (resolve.Call). nil otherwise,
// including for locals without a stated type.
func (f *file) receiverPath(n ts.Node, loc map[string][]string) []string {
	switch n.Kind() {
	case "this":
		return []string{resolve.Self}
	case "identifier":
		if t, ok := loc[n.Text()]; ok {
			return slices.Clone(t)
		}
		return []string{n.Text()}
	case "qualified_identifier":
		return qualifiedPath(n)
	case "field_expression":
		base := f.receiverPath(n.ChildByField("argument"), loc)
		_, name := nameOf(n.ChildByField("field"))
		if base == nil || name == "" {
			return nil
		}
		return append(base, name)
	case "call_expression":
		fn := n.ChildByField("function")
		var p []string
		switch fn.Kind() {
		case "identifier":
			if has(loc, fn.Text()) {
				return nil
			}
			p = []string{fn.Text()}
		case "qualified_identifier", "template_function":
			p = qualifiedPath(fn)
		case "field_expression":
			p = f.receiverPath(fn, loc)
		}
		if p == nil {
			return nil
		}
		return append(p, resolve.Call)
	case "parenthesized_expression":
		if kids := n.NamedChildren(); len(kids) == 1 {
			return f.receiverPath(kids[0], loc)
		}
	case "pointer_expression":
		return f.receiverPath(n.ChildByField("argument"), loc)
	}
	return nil
}

// setType records the type a declaration states, for paths through it.
func (f *file) setType(d *resolve.Def, typ ts.Node, line int) {
	if d.Type != nil {
		return
	}
	if p := statedType(typ); p != nil {
		d.Type = &resolve.Ref{Path: f.rewrite(p), Line: line}
	}
}

// templateArgs walks the template arguments inside a qualified name.
func (f *file) templateArgs(n ts.Node, d *resolve.Def, loc map[string][]string) {
	n.Walk(func(x ts.Node) bool {
		if x.Kind() == "template_argument_list" {
			f.uses(x, d, loc)
			return false
		}
		return true
	})
}

// callee records what a call calls.
func (f *file) callee(fn ts.Node, add func(resolve.Use), d *resolve.Def, loc map[string][]string) {
	switch fn.Kind() {
	case "identifier":
		if !has(loc, fn.Text()) {
			add(resolve.Use{Path: []string{fn.Text()}, Line: fn.StartLine(), Call: true})
		}
	case "qualified_identifier", "template_function":
		if p := qualifiedPath(fn); len(p) > 0 {
			add(resolve.Use{Path: p, Line: fn.StartLine(), Call: true})
		}
		f.templateArgs(fn, d, loc)
	case "field_expression":
		arg := fn.ChildByField("argument")
		field := fn.ChildByField("field")
		_, name := nameOf(field)
		if field.Kind() == "template_method" {
			f.uses(field.ChildByField("arguments"), d, loc)
		}
		if arg.Kind() == "this" {
			add(resolve.Use{Path: []string{resolve.Self, name}, Line: fn.StartLine(), Call: true})
			return
		}
		if p := f.receiverPath(arg, loc); p != nil && name != "" {
			// A method of a receiver reached through stated types (a typed
			// local, a field, a call's result). If its type is unknown the
			// method is matched by name, unless the name is a common one.
			add(resolve.Use{Path: append(p, name), Line: fn.StartLine(), Call: true, Method: true,
				Strict: commonMethods[name]})
			if arg.Kind() != "identifier" {
				f.uses(arg, d, loc)
			}
			return
		}
		f.uses(arg, d, loc)
		if f.cpp && name != "" && !commonMethods[name] {
			add(resolve.Use{Path: []string{"", name}, Line: fn.StartLine(), Call: true})
		}
	default:
		f.uses(fn, d, loc)
	}
}

func has(loc map[string][]string, name string) bool {
	_, ok := loc[name]
	return ok
}

// locals are the names a function binds, each with the type path its
// declaration states (nil for auto and the like): parameters, local
// variables (including loop, condition and structured bindings), lambda
// parameters and catch parameters. Block scoping is not modelled.
func locals(n ts.Node) map[string][]string {
	loc := map[string][]string{}
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "parameter_declaration", "optional_parameter_declaration", "variadic_parameter_declaration",
			"declaration", "for_range_loop", "condition_clause":
			typ := statedType(x.ChildByField("type"))
			for _, dc := range x.ChildrenByField("declarator") {
				if nn, _ := declarator(dc); !nn.IsNull() && nn.Kind() == "identifier" {
					loc[nn.Text()] = typ
				}
			}
		case "structured_binding_declarator":
			for _, c := range x.NamedChildren() {
				if c.Kind() == "identifier" {
					loc[c.Text()] = nil
				}
			}
		case "compound_statement":
			// Only the function's own declarator binds outside the body;
			// keep walking inside it for locals.
		}
		return true
	})
	return loc
}

// statedType is the type path a declaration's type names: a class, struct
// or typedef, without template arguments; nil for primitive types, auto
// and anything else.
func statedType(t ts.Node) []string {
	switch t.Kind() {
	case "type_identifier", "qualified_identifier", "template_type":
		if p := qualifiedPath(t); len(p) > 0 && p[0] != "std" {
			return p
		}
	case "struct_specifier", "class_specifier", "union_specifier":
		if t.ChildByField("body").IsNull() {
			return qualifiedPath(t.ChildByField("name"))
		}
	}
	return nil
}

// signature is a declaration's text up to its body, flattened.
func signature(n, body ts.Node) string {
	s := n.Text()
	if !body.IsNull() && body.StartByte() > n.StartByte() {
		s = s[:body.StartByte()-n.StartByte()]
	}
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, "{;= ")
	return resolve.Flatten(s)
}

// comments is the comment block directly above n (any style), cleaned,
// and where it starts.
func comments(n ts.Node) (string, int) {
	var sibs []ts.Node
	for c := n.Parent().FirstChild(); !c.IsNull() && c.StartByte() < n.StartByte(); c = c.NextSibling() {
		sibs = append(sibs, c)
	}
	var docs []ts.Node
	expect := n.StartLine() - 1
	for i := len(sibs) - 1; i >= 0; i-- {
		c := sibs[i]
		if c.Kind() == "comment" && c.EndLine() >= expect && c.EndLine() <= n.StartLine() {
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

func lineCount(src []byte) int {
	n := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		n++
	}
	return n
}

// Environment access with a literal name: getenv and secure_getenv read;
// setenv, unsetenv and putenv("X=...") write.
func envAccess(m *resolve.Module, n ts.Node) {
	p := qualifiedPath(n.ChildByField("function"))
	if len(p) == 0 || len(p) > 2 || len(p) == 2 && p[0] != "std" {
		return
	}
	sets := false
	switch p[len(p)-1] {
	case "getenv", "secure_getenv":
	case "setenv", "unsetenv", "putenv":
		sets = true
	default:
		return
	}
	args := n.ChildByField("arguments").NamedChildren()
	if len(args) == 0 || args[0].Kind() != "string_literal" {
		return
	}
	var b strings.Builder
	for _, c := range args[0].NamedChildren() {
		if c.Kind() != "string_content" {
			return
		}
		b.WriteString(c.Text())
	}
	name := b.String()
	if p[len(p)-1] == "putenv" {
		name, _, _ = strings.Cut(name, "=")
	}
	m.AddEnv(name, n.StartLine(), sets)
}
