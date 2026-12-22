// Package lua extracts Lua code graphs with tree-sitter.
//
// A Lua module is the value its file returns, usually a table (`local M =
// {} ... return M`), and `require("a.b")` is that value. Keys follow files
// (`lua/shop/cart.lua::M.add`). Tables are nodes: the returned one is a
// `module`, one used as a class (colon methods, `T.__index`, the
// metatable of `setmetatable`) a `class`, any other top-level table an
// `object`. Their function fields are functions, and `function T:m()`
// defines a method. Top-level constants (string, number and boolean
// literals) are nodes too; locals that only name something else (`local
// insert = table.insert`, `local utils = require("utils")`) are bindings.
//
// require resolves under Lua roots (require.go): LuaRocks rockspec
// `build.modules`, then `lua/` and `src/` directories and the repository
// root. A binding carries the module's members, so `utils.f()` calls
// utils.lua's `M.f`, and a value returned by a constructor carries its
// class's (`local p = Picker:new(); p:find()`).
package lua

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

// Extractor is the Lua extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "lua" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, warnings, err := x.ExtractRefs(ctx, opts)
	return files, warnings, err
}

// shebangLen bounds how much of an extensionless file is read to find its
// interpreter.
const shebangLen = 128

var shebang = regexp.MustCompile(`^#!\s*(?:/usr/bin/env\s+(?:-S\s+)?)?(?:\S*/)?(?:lua|luajit)[0-9.]*(?:\s|$)`)

// IsLua reports a Lua file: by extension (rockspecs included), or for an
// extensionless file by its shebang (only the first bytes are read).
func IsLua(fsys fs.FS, rel string) bool {
	switch path.Ext(rel) {
	case ".lua", ".rockspec":
		return true
	case "":
	default:
		return false
	}
	f, err := fsys.Open(rel)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, shebangLen)
	n, _ := f.Read(buf)
	line, _, _ := bytes.Cut(buf[:n], []byte("\n"))
	return shebang.Match(line)
}

// ExtractRefs implements extract.Linker: a rockspec references the files
// its build.modules name.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool {
		e := path.Ext(name)
		return e == ".lua" || e == ".rockspec" || e == ""
	}, func(rel string) error {
		if IsLua(fsys, rel) {
			paths = append(paths, rel)
		}
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	raws, ok, warnings, err := ts.ParseFiles(ctx, fsys, paths, func(string) *ts.Language { return ts.Lua },
		func(rel string, tree *ts.Tree) *file {
			r := parseFile(rel, tree)
			complexity.Measure(tree, complexity.Lua, r.mod.Defs)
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
	rs := newRoots(files)
	var mods []*resolve.Module
	var refs []extract.Ref
	for _, f := range files {
		for _, r := range f.requires {
			target := rs.resolve(f.rel, r.name)
			r.imp.File = target
			if ret := rs.returns[target]; ret != "" {
				r.imp.Names = []string{ret}
			}
		}
		for _, m := range f.rockspec {
			refs = append(refs, extract.Ref{Src: f.rel, Kind: "references", Path: m.path, Line: m.line})
		}
		mods = append(mods, f.mod)
	}
	out, w := resolve.Resolve(mods)
	return out, refs, append(warnings, w...), nil
}

// file is the parser state for one file.
type file struct {
	rel string
	mod *resolve.Module
	// returns is the name of the table the file returns ("" for none, or
	// for a table constructor, whose fields are top-level declarations).
	returns string
	// requires are the imports of module names, bound once every file is
	// known.
	requires []requireRef
	// rockspec are a rockspec's build.modules.
	rockspec []rockModule
	// imports are the synthetic bindings of required modules, by module
	// name, and binds every top-level binding name.
	imports map[string]*resolve.Import
	binds   map[string]bool
	// tables are the table nodes by path ("M", "M.sub"); classes the
	// paths of tables used as classes.
	tables  map[string]*resolve.Def
	classes map[string]bool
	// hosts are the paths of tables functions are declared in.
	hosts map[string]bool
	// defs are the top-level declarations' names; fileLoc the file's other
	// locals, with the path of what they hold (nil when unknown).
	defs    map[string]bool
	fileLoc map[string][]string
	// later are function bodies and statements, walked once every
	// top-level name is declared.
	later []func()
}

type requireRef struct {
	imp  *resolve.Import
	name string
}

// scope is what a function body sees: its locals (paths of what they
// hold, nil when unknown).
type scope struct {
	loc map[string][]string
}

func (s *scope) clone() *scope {
	if s == nil {
		return &scope{loc: map[string][]string{}}
	}
	l := make(map[string][]string, len(s.loc))
	for k, v := range s.loc {
		l[k] = v
	}
	return &scope{loc: l}
}

func isTestPath(rel string) bool {
	for _, d := range strings.Split(path.Dir(rel), "/") {
		if d == "test" || d == "tests" || d == "spec" || d == "specs" {
			return true
		}
	}
	b := strings.TrimSuffix(path.Base(rel), ".lua")
	return strings.HasSuffix(b, "_spec") || strings.HasSuffix(b, "_test") || strings.HasPrefix(b, "test_")
}

func parseFile(rel string, tree *ts.Tree) *file {
	src := tree.Source()
	m := &resolve.Module{Path: rel, Language: "lua", Lines: lineCount(src), NameFallback: true,
		Test: isTestPath(rel), Generated: extract.IsGenerated(src)}
	f := &file{rel: rel, mod: m, imports: map[string]*resolve.Import{}, binds: map[string]bool{},
		tables: map[string]*resolve.Def{}, classes: map[string]bool{}, hosts: map[string]bool{}, defs: map[string]bool{}, fileLoc: map[string][]string{}}
	root := tree.Root()
	if path.Ext(rel) == ".rockspec" {
		f.rockspec = parseRockspec(rel, root)
		return f
	}
	m.Summary = fileDoc(root)
	f.chunk(root)
	root.Walk(func(n ts.Node) bool {
		if n.Kind() == "comment" {
			if t := n.Text(); !strings.HasPrefix(t, "---") {
				m.Comments = append(m.Comments, resolve.Comment{Line: n.StartLine(), Pos: n.StartByte(), Text: stripDashes(t)})
			}
			return false
		}
		return true
	})
	m.Compact()
	return f
}

// stripDashes removes Lua comment markers, so resolve.CleanComment sees
// plain lines.
func stripDashes(t string) string {
	t = strings.TrimPrefix(t, "--")
	if strings.HasPrefix(t, "[") {
		if i := strings.IndexByte(t[1:], '['); i >= 0 && strings.Trim(t[1:i+1], "=") == "" {
			t = strings.TrimRight(strings.TrimSpace(t[i+2:]), "]=")
			t = strings.TrimSuffix(t, "--")
		}
	}
	lines := strings.Split(t, "\n")
	for i, ln := range lines {
		lines[i] = strings.TrimLeft(strings.TrimSpace(ln), "-")
	}
	return strings.Join(lines, "\n")
}

// statements are a chunk's or block's statements, comments aside.
func statements(n ts.Node) []ts.Node {
	var out []ts.Node
	for _, c := range n.NamedChildren() {
		if c.Kind() != "comment" && c.Kind() != "hash_bang_line" {
			out = append(out, c)
		}
	}
	return out
}

// chunk declares a file's top level, then walks bodies and statements.
func (f *file) chunk(root ts.Node) {
	sts := statements(root)
	f.prescan(root)
	if n := len(sts); n > 0 && sts[n-1].Kind() == "return_statement" {
		f.returns = returnedName(sts[n-1])
	}
	file := &scope{loc: map[string][]string{}}
	for _, st := range sts {
		f.topStatement(st, file)
	}
	for i := 0; i < len(f.later); i++ {
		f.later[i]()
	}
	f.later = nil
}

// prescan finds the tables used as classes: those with colon methods, an
// __index field assigned, or used as a metatable.
func (f *file) prescan(root ts.Node) {
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "function_declaration":
			switch name := n.ChildByField("name"); name.Kind() {
			case "method_index_expression":
				if p := chainPath(name.ChildByField("table")); p != nil {
					f.classes[strings.Join(p, ".")] = true
					f.host(p)
				}
			case "dot_index_expression":
				if p := chainPath(name); p != nil {
					f.host(p[:len(p)-1])
				}
			}
		case "assignment_statement":
			vals := exprs(n.ChildOfKind("expression_list"))
			for i, t := range n.ChildOfKind("variable_list").ChildrenByField("name") {
				if p := chainPath(t); len(p) > 1 && i < len(vals) && vals[i].Kind() == "function_definition" {
					f.host(p[:len(p)-1])
				}
				if t.Kind() == "dot_index_expression" && t.ChildByField("field").Text() == "__index" {
					if p := chainPath(t.ChildByField("table")); p != nil {
						f.classes[strings.Join(p, ".")] = true
					}
				}
			}
		case "function_call":
			if n.ChildByField("name").Text() == "setmetatable" {
				if args := callArgs(n); len(args) == 2 {
					mt := args[1]
					if mt.Kind() == "table_constructor" {
						mt = tableField(mt, "__index")
					}
					if p := chainPath(mt); p != nil {
						f.classes[strings.Join(p, ".")] = true
					}
				}
			}
		}
		return true
	})
}

// host records that functions are declared in the table at p, and in
// the tables enclosing it.
func (f *file) host(p []string) {
	for i := 1; i <= len(p); i++ {
		f.hosts[strings.Join(p[:i], ".")] = true
	}
}

// namespace reports a table at p worth a node: one that holds functions.
func (f *file) namespace(p []string, ctor ts.Node) bool {
	q := strings.Join(p, ".")
	return f.hosts[q] || f.classes[q] || !ctor.IsNull() && hasFunction(ctor)
}

// returnedName is the table a return statement returns by name: `return
// M` or `return setmetatable(M, mt)`.
func returnedName(ret ts.Node) string {
	vals := exprs(ret.ChildOfKind("expression_list"))
	if len(vals) != 1 {
		return ""
	}
	v := vals[0]
	if v.Kind() == "function_call" && v.ChildByField("name").Text() == "setmetatable" {
		if args := callArgs(v); len(args) > 0 {
			v = args[0]
		}
	}
	if v.Kind() == "identifier" {
		return v.Text()
	}
	return ""
}

// exprs are an expression list's expressions.
func exprs(n ts.Node) []ts.Node {
	var out []ts.Node
	for _, c := range n.NamedChildren() {
		if c.Kind() != "comment" {
			out = append(out, c)
		}
	}
	return out
}

// callArgs are a call's arguments: `f(a, b)`, `f "s"` and `f {t}`.
func callArgs(call ts.Node) []ts.Node {
	args := call.ChildByField("arguments")
	switch args.Kind() {
	case "arguments":
		return exprs(args)
	case "":
		return nil
	}
	return []ts.Node{args}
}

// chainPath is the names of an identifier or a chain of dotted names.
func chainPath(n ts.Node) []string {
	switch n.Kind() {
	case "identifier":
		return []string{n.Text()}
	case "dot_index_expression":
		p := chainPath(n.ChildByField("table"))
		if p == nil {
			return nil
		}
		return append(p, n.ChildByField("field").Text())
	}
	return nil
}

// tableField is the value of a table constructor's field name, or null.
func tableField(t ts.Node, name string) ts.Node {
	for _, fl := range t.NamedChildren() {
		if fl.Kind() == "field" && fieldName(fl) == name {
			return fl.ChildByField("value")
		}
	}
	return ts.Node{}
}

// fieldName is a field's name: `name = v` or `["name"] = v`.
func fieldName(fl ts.Node) string {
	n := fl.ChildByField("name")
	switch n.Kind() {
	case "identifier":
		return n.Text()
	case "string":
		if s, ok := stringLit(n); ok && identRe.MatchString(s) {
			return s
		}
	}
	return ""
}

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// stringLit is a string literal's value; ok is false for escapes.
func stringLit(n ts.Node) (string, bool) {
	if n.Kind() != "string" {
		return "", false
	}
	c := n.ChildByField("content")
	if c.IsNull() {
		return "", true
	}
	if c.HasChild("escape_sequence") {
		return "", false
	}
	return c.Text(), true
}

// requireArg is the module name a `require "x"` call loads, or "".
func requireArg(call ts.Node) string {
	if call.Kind() != "function_call" || call.ChildByField("name").Kind() != "identifier" ||
		call.ChildByField("name").Text() != "require" {
		return ""
	}
	args := callArgs(call)
	if len(args) != 1 {
		return ""
	}
	s, _ := stringLit(args[0])
	return strings.TrimSpace(s)
}

// importOf is the binding of module name, one per file.
func (f *file) importOf(name string, line int) *resolve.Import {
	if imp := f.imports[name]; imp != nil {
		return imp
	}
	imp := &resolve.Import{Line: line, Local: "require(" + name + ")"}
	f.imports[name] = imp
	f.requires = append(f.requires, requireRef{imp: imp, name: name})
	f.mod.Imports = append(f.mod.Imports, imp)
	return imp
}

// bind binds a top-level name to a path in this file, which the resolver
// follows: an alias or a required module's binding.
func (f *file) bind(name string, p []string, line int) {
	if f.binds[name] || f.defs[name] {
		return
	}
	f.binds[name] = true
	delete(f.fileLoc, name)
	f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: line, Local: name, File: f.rel, Names: p})
}

// def records a declaration named by path p (its last name), under parent.
func (f *file) def(n ts.Node, parent *resolve.Def, p []string, kind, sig string) *resolve.Def {
	name := p[len(p)-1]
	if name == "" {
		return nil
	}
	q := strings.Join(p, ".")
	d := &resolve.Def{Key: f.rel + "::" + q, Kind: kind, Name: name, Qualified: q, StartLine: n.StartLine(),
		EndLine: n.EndLine(), Signature: sig, Parent: parent, SpanStart: n.StartByte(), SpanEnd: n.EndByte()}
	if doc, start := docComment(n); doc != "" {
		d.Summary, d.SpanStart = doc, start
	}
	f.mod.Defs = append(f.mod.Defs, d)
	if parent == nil && len(p) == 1 {
		f.defs[name] = true
		delete(f.fileLoc, name)
	}
	return d
}

// topStatement declares what a top-level statement defines.
func (f *file) topStatement(st ts.Node, sc *scope) {
	switch st.Kind() {
	case "variable_declaration":
		local := !st.HasChild("global")
		if as := st.ChildOfKind("assignment_statement"); !as.IsNull() {
			f.assignment(st, as, local, sc)
			return
		}
		for _, n := range st.ChildOfKind("variable_list").ChildrenByField("name") {
			if n.Kind() == "identifier" && !f.defs[n.Text()] && !f.binds[n.Text()] {
				f.fileLoc[n.Text()] = nil
			}
		}
	case "assignment_statement":
		f.assignment(st, st, false, sc)
	case "function_declaration":
		f.functionDecl(st, sc)
	case "return_statement":
		vals := exprs(st.ChildOfKind("expression_list"))
		if len(vals) == 1 && vals[0].Kind() == "table_constructor" {
			// return { f = f, g = function() end }: the module's members
			// are top-level names.
			f.fields(vals[0], nil, nil, sc)
			return
		}
		f.later = append(f.later, func() { f.uses(st, nil, sc) })
	default:
		if f.mod.Test && f.testStatement(st, nil, sc) {
			return
		}
		f.later = append(f.later, func() { f.uses(st, nil, sc) })
	}
}

// assignment declares `local a, b = x, y` (st the declaration, as its
// assignment) and `a, M.f = x, y` at the top level.
func (f *file) assignment(st, as ts.Node, local bool, sc *scope) {
	targets := as.ChildOfKind("variable_list").ChildrenByField("name")
	vals := exprs(as.ChildOfKind("expression_list"))
	var rest []ts.Node
	for i, t := range targets {
		var v ts.Node
		if i < len(vals) {
			v = vals[i]
		}
		switch t.Kind() {
		case "identifier":
			if !f.topValue(st, t.Text(), v, local, sc) {
				rest = append(rest, v)
			}
		case "dot_index_expression":
			p := chainPath(t)
			if p == nil || !f.memberValue(st, p, v, sc) {
				rest = append(rest, t, v)
			}
		default:
			rest = append(rest, t, v)
		}
	}
	rest = append(rest, vals[min(len(targets), len(vals)):]...)
	if len(rest) > 0 {
		f.later = append(f.later, func() {
			for _, n := range rest {
				f.uses(n, nil, sc)
			}
		})
	}
}

// topValue declares the top-level name a value is assigned to, and
// reports whether its value was taken care of.
func (f *file) topValue(st ts.Node, name string, v ts.Node, local bool, sc *scope) bool {
	if v.IsNull() {
		if local && !f.defs[name] && !f.binds[name] {
			f.fileLoc[name] = nil
		}
		return true
	}
	switch v.Kind() {
	case "table_constructor":
		if f.defs[name] {
			return false
		}
		f.table(st, v, []string{name}, nil, local, sc)
		return true
	case "function_definition":
		if f.defs[name] {
			return false
		}
		f.function(st, []string{name}, nil, nil, "function", v, local, sc)
		return true
	case "string", "number", "true", "false":
		if f.defs[name] || f.binds[name] {
			return false
		}
		d := f.def(st, nil, []string{name}, "constant", valueSignature(st.Text()))
		d.FilePrivate = local
		return true
	}
	if f.defs[name] || f.binds[name] {
		return false
	}
	if mod := requireArg(v); mod != "" {
		imp := f.importOf(mod, v.StartLine())
		f.bind(name, []string{imp.Local}, st.StartLine())
		return true
	}
	if v.Kind() == "function_call" && v.ChildByField("name").Text() == "setmetatable" || f.classes[name] {
		// local M = setmetatable({}, mt), local Cart = class(): a table.
		var ctor ts.Node
		if args := callArgs(v); v.ChildByField("name").Text() == "setmetatable" && len(args) > 0 &&
			args[0].Kind() == "table_constructor" {
			ctor = args[0]
		}
		d := f.table(st, ctor, []string{name}, nil, local, sc)
		if d != nil {
			f.later = append(f.later, func() { f.uses(v, d, sc) })
		}
		return true
	}
	if p := f.valuePath(v, sc); p != nil && p[0] != "" && (len(p) != 1 || p[0] != name) {
		// An alias (local insert = table.insert), or a value of a known
		// type (local p = Picker:new()).
		f.bind(name, p, st.StartLine())
		return false
	}
	if local {
		f.fileLoc[name] = nil
	}
	return false
}

// memberValue declares `M.f = function() end` and `M.sub = {}` on a table
// of this file (or, through ImplOf, of an imported module), and reports
// whether the value was taken care of.
func (f *file) memberValue(st ts.Node, p []string, v ts.Node, sc *scope) bool {
	parent := f.tables[strings.Join(p[:len(p)-1], ".")]
	switch v.Kind() {
	case "function_definition":
		f.function(st, p, parent, owner(parent, p), "function", v, false, sc)
		return true
	case "table_constructor":
		if parent == nil || !f.namespace(p, v) {
			return false
		}
		f.table(st, v, p, parent, false, sc)
		return true
	}
	return false
}

// owner is the table a member path names when it is not a table of this
// file: the resolver attaches the member to it (resolve.Def.ImplOf).
func owner(parent *resolve.Def, p []string) []string {
	if parent != nil || len(p) < 2 {
		return nil
	}
	return slices.Clone(p[:len(p)-1])
}

// tableKind is a table node's kind.
func (f *file) tableKind(p []string) string {
	q := strings.Join(p, ".")
	switch {
	case f.classes[q]:
		return "class"
	case len(p) == 1 && p[0] == f.returns:
		return "module"
	}
	return "object"
}

// table declares a table at path p and its constructor's fields.
func (f *file) table(st, ctor ts.Node, p []string, parent *resolve.Def, private bool, sc *scope) *resolve.Def {
	d := f.def(st, parent, p, f.tableKind(p), tableSignature(st, ctor))
	if d == nil {
		return nil
	}
	d.FilePrivate = private
	f.tables[strings.Join(p, ".")] = d
	if !ctor.IsNull() {
		f.fields(ctor, d, p, sc)
	}
	return d
}

// fields declares a table constructor's function and table fields as
// members of d (top-level names when d is nil), and walks the rest.
func (f *file) fields(ctor ts.Node, d *resolve.Def, p []string, sc *scope) {
	for _, fl := range ctor.NamedChildren() {
		if fl.Kind() != "field" {
			continue
		}
		name, v := fieldName(fl), fl.ChildByField("value")
		switch {
		case name != "" && v.Kind() == "function_definition":
			f.function(fl, appendPath(p, name), d, nil, "function", v, false, sc)
			continue
		case name != "" && v.Kind() == "table_constructor" && (d != nil || !f.defs[name]) && f.namespace(appendPath(p, name), v):
			f.table(fl, v, appendPath(p, name), d, false, sc)
			continue
		}
		f.later = append(f.later, func() {
			if fn := fl.ChildByField("name"); fn.Kind() != "identifier" {
				f.uses(fn, d, sc)
			}
			f.uses(v, d, sc)
		})
	}
}

// hasFunction reports a table constructor with a function field, at any
// depth: a namespace rather than data, whose nested tables are nodes.
func hasFunction(ctor ts.Node) bool {
	for _, fl := range ctor.NamedChildren() {
		if fl.Kind() != "field" {
			continue
		}
		switch v := fl.ChildByField("value"); v.Kind() {
		case "function_definition":
			return true
		case "table_constructor":
			if hasFunction(v) {
				return true
			}
		}
	}
	return false
}

func appendPath(p []string, name string) []string { return append(slices.Clone(p), name) }

// functionDecl declares `function f()`, `local function f()`, `function
// M.f()` and `function M:m()`.
func (f *file) functionDecl(st ts.Node, sc *scope) {
	name := st.ChildByField("name")
	switch name.Kind() {
	case "identifier":
		local := st.HasChild("local")
		n := name.Text()
		if _, ok := f.fileLoc[n]; ok {
			local = true // local f; function f() end
		}
		f.function(st, []string{n}, nil, nil, "function", st, local, sc)
	case "dot_index_expression":
		p := chainPath(name)
		if p == nil {
			f.later = append(f.later, func() { f.uses(st.ChildByField("body"), nil, sc) })
			return
		}
		parent := f.tables[strings.Join(p[:len(p)-1], ".")]
		f.function(st, p, parent, owner(parent, p), "function", st, false, sc)
	case "method_index_expression":
		tp := chainPath(name.ChildByField("table"))
		if tp == nil {
			f.later = append(f.later, func() { f.uses(st.ChildByField("body"), nil, sc) })
			return
		}
		p := append(tp, name.ChildByField("method").Text())
		parent := f.tables[strings.Join(tp, ".")]
		f.function(st, p, parent, owner(parent, p), "method", st, false, sc)
	}
}

// function declares a function at path p: n is the declaring node (for
// lines and documentation), fn has its parameters and body.
func (f *file) function(n ts.Node, p []string, parent *resolve.Def, implOf []string, kind string, fn ts.Node,
	private bool, sc *scope) {
	params := fn.ChildByField("parameters")
	sig := resolve.Flatten(n.Text()[:max(0, params.EndByte()-n.StartByte())])
	if len(p) > 1 && parent == nil && implOf == nil {
		return
	}
	var d *resolve.Def
	if implOf != nil {
		// A member of a table this file does not declare: no top-level
		// name of its own.
		q := strings.Join(p, ".")
		d = &resolve.Def{Key: f.rel + "::" + q, Kind: kind, Name: p[len(p)-1], Qualified: q, StartLine: n.StartLine(),
			EndLine: n.EndLine(), Signature: sig, SpanStart: n.StartByte(), SpanEnd: n.EndByte(),
			ImplOf: &resolve.Ref{Path: implOf, Line: n.StartLine()}}
		if doc, start := docComment(n); doc != "" {
			d.Summary, d.SpanStart = doc, start
		}
		f.mod.Defs = append(f.mod.Defs, d)
	} else {
		d = f.def(n, parent, p, kind, sig)
		if d == nil {
			return
		}
	}
	d.FilePrivate = private
	self := []string(nil)
	if kind == "method" {
		self = slices.Clone(p[:len(p)-1])
	}
	f.later = append(f.later, func() { f.body(d, fn, self, sc) })
}

// body walks a function's body for d: its locals, the type it returns,
// and its calls and references.
func (f *file) body(d *resolve.Def, fn ts.Node, self []string, outer *scope) {
	sc := outer.clone()
	if self != nil {
		sc.loc["self"] = self
	}
	for _, pn := range fn.ChildByField("parameters").ChildrenByField("name") {
		sc.loc[pn.Text()] = nil
	}
	body := fn.ChildByField("body")
	if body.IsNull() {
		return
	}
	f.locals(body, sc)
	if ret := f.returnType(body, sc); ret != nil {
		d.Type = &resolve.Ref{Path: ret, Line: d.StartLine}
	}
	f.uses(body, d, sc)
}

// locals adds the names a body binds, in order, with the paths of what
// they hold: locals, loop variables and nested functions' parameters.
func (f *file) locals(body ts.Node, sc *scope) {
	body.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "variable_declaration":
			as := x.ChildOfKind("assignment_statement")
			if as.IsNull() {
				for _, n := range x.ChildOfKind("variable_list").ChildrenByField("name") {
					sc.loc[n.Text()] = nil
				}
				return true
			}
			vals := exprs(as.ChildOfKind("expression_list"))
			for i, n := range as.ChildOfKind("variable_list").ChildrenByField("name") {
				var p []string
				if i < len(vals) {
					p = f.valuePath(vals[i], sc)
					if len(p) == 1 && p[0] == n.Text() {
						p = nil
					}
				}
				sc.loc[n.Text()] = p
			}
		case "function_declaration":
			if x.HasChild("local") {
				sc.loc[x.ChildByField("name").Text()] = nil
			}
		case "parameters":
			for _, n := range x.ChildrenByField("name") {
				sc.loc[n.Text()] = nil
			}
		case "for_generic_clause":
			for _, n := range x.ChildOfKind("variable_list").ChildrenByField("name") {
				sc.loc[n.Text()] = nil
			}
		case "for_numeric_clause":
			sc.loc[x.ChildByField("name").Text()] = nil
		}
		return true
	})
}

// returnType is the path of what a body returns, when its first return
// statement with a value says.
func (f *file) returnType(body ts.Node, sc *scope) []string {
	var out []string
	body.Walk(func(x ts.Node) bool {
		if out != nil {
			return false
		}
		switch x.Kind() {
		case "function_definition", "function_declaration":
			return false
		case "return_statement":
			if vals := exprs(x.ChildOfKind("expression_list")); len(vals) > 0 {
				if p := f.valuePath(vals[0], sc); p != nil && p[0] != "" {
					out = p
				}
			}
			return false
		}
		return true
	})
	return out
}

// namePath is the path a bare name resolves to: a local's (nil when its
// value is unknown), else the name for the resolver to find among the
// file's declarations and bindings.
func (f *file) namePath(name string, sc *scope) []string {
	if p, ok := sc.loc[name]; ok {
		return slices.Clone(p)
	}
	if p, ok := f.fileLoc[name]; ok {
		return slices.Clone(p)
	}
	return []string{name}
}

// known reports a name bound in scope: a local, or a top-level
// declaration or binding of the file.
func (f *file) known(name string, sc *scope) bool {
	if _, ok := sc.loc[name]; ok {
		return true
	}
	if _, ok := f.fileLoc[name]; ok {
		return true
	}
	return f.defs[name] || f.binds[name]
}

// valuePath is the path of an expression the resolver can follow: a
// name, a field chain, a required module, a call's result (by the
// function's return type), or the metatable setmetatable gives. nil
// otherwise.
func (f *file) valuePath(n ts.Node, sc *scope) []string {
	switch n.Kind() {
	case "identifier":
		return f.namePath(n.Text(), sc)
	case "dot_index_expression":
		base := f.valuePath(n.ChildByField("table"), sc)
		if base == nil {
			return nil
		}
		return append(base, n.ChildByField("field").Text())
	case "parenthesized_expression":
		if e := exprs(n); len(e) == 1 {
			return f.valuePath(e[0], sc)
		}
	case "binary_expression":
		switch n.ChildByField("operator").Text() {
		case "or":
			return f.valuePath(n.ChildByField("left"), sc)
		case "and":
			return f.valuePath(n.ChildByField("right"), sc)
		}
	case "function_call":
		if mod := requireArg(n); mod != "" {
			return []string{f.importOf(mod, n.StartLine()).Local}
		}
		name := n.ChildByField("name")
		switch name.Kind() {
		case "identifier":
			if name.Text() == "setmetatable" && !f.known("setmetatable", sc) {
				args := callArgs(n)
				if len(args) != 2 {
					return nil
				}
				mt := args[1]
				if mt.Kind() == "table_constructor" {
					mt = tableField(mt, "__index")
				}
				return f.valuePath(mt, sc)
			}
		case "method_index_expression":
			base := f.valuePath(name.ChildByField("table"), sc)
			if base == nil {
				return nil
			}
			return append(base, name.ChildByField("method").Text(), resolve.Call)
		}
		p := f.valuePath(name, sc)
		if p == nil {
			return nil
		}
		return append(p, resolve.Call)
	}
	return nil
}

// builtins are Lua's global functions, which never match a corpus
// function by name.
var builtins = map[string]bool{}

// commonMethods are standard library method names (strings, files):
// calls to them on receivers of unknown type are not matched by name.
var commonMethods = map[string]bool{}

func init() {
	for _, b := range strings.Fields(`assert collectgarbage dofile error getmetatable ipairs load loadfile loadstring
		module next pairs pcall print rawequal rawget rawlen rawset require select setmetatable tonumber tostring
		type unpack xpcall getfenv setfenv`) {
		builtins[b] = true
	}
	for _, m := range strings.Fields(`byte char find format gmatch gsub len lower match rep reverse sub upper close
		flush lines read seek setvbuf write get set insert remove push pop clear append contains add call run
		start stop next iter each map filter keys values size`) {
		commonMethods[m] = true
	}
}

// envReads and envWrites are functions taking an environment variable's
// name first.
var (
	envReads  = map[string]bool{"os.getenv": true, "vim.fn.getenv": true, "vim.loop.os_getenv": true, "vim.uv.os_getenv": true}
	envWrites = map[string]bool{"vim.fn.setenv": true, "vim.loop.os_setenv": true, "vim.uv.os_setenv": true}
)

// uses records calls and references in n for d (the file when d is nil).
func (f *file) uses(n ts.Node, d *resolve.Def, sc *scope) {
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
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "function_call":
			f.call(x, add, d, sc)
			return false
		case "dot_index_expression":
			if p := chainPath(x); len(p) == 3 && p[0] == "vim" && p[1] == "env" && !f.known("vim", sc) {
				f.mod.AddEnv(p[2], x.StartLine(), x.Parent().Kind() == "variable_list")
				return false
			}
			if p := f.valuePath(x, sc); len(p) >= 2 && p[0] != "" {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			if t := x.ChildByField("table"); t.Kind() != "identifier" && t.Kind() != "dot_index_expression" {
				f.uses(t, d, sc)
			}
			return false
		case "identifier":
			if name := x.Text(); !builtins[name] && name != "self" {
				if p := f.namePath(name, sc); p != nil && p[0] != "" {
					add(resolve.Use{Path: p, Line: x.StartLine()})
				}
			}
			return false
		case "field":
			if fn := x.ChildByField("name"); fn.Kind() != "identifier" {
				f.uses(fn, d, sc)
			}
			f.uses(x.ChildByField("value"), d, sc)
			return false
		case "variable_declaration":
			if as := x.ChildOfKind("assignment_statement"); !as.IsNull() {
				f.uses(as.ChildOfKind("expression_list"), d, sc)
			}
			return false
		case "function_declaration":
			if name := x.ChildByField("name"); name.Kind() != "identifier" {
				f.uses(name, d, sc)
			}
			f.uses(x.ChildByField("body"), d, sc)
			return false
		case "function_definition":
			f.uses(x.ChildByField("body"), d, sc)
			return false
		case "for_generic_clause":
			f.uses(x.ChildOfKind("expression_list"), d, sc)
			return false
		case "for_numeric_clause":
			for _, c := range []string{"start", "end", "step"} {
				f.uses(x.ChildByField(c), d, sc)
			}
			return false
		case "method_index_expression":
			f.uses(x.ChildByField("table"), d, sc)
			return false
		case "parameters", "comment", "string", "number", "label_statement", "goto_statement", "attribute",
			"vararg_expression", "nil", "true", "false":
			return false
		}
		return true
	})
}

// call records a call: of a name, of a function through a path the
// resolver can follow (a required module, a table, a typed value), or of
// a method on a receiver of unknown type, matched by name.
func (f *file) call(x ts.Node, add func(resolve.Use), d *resolve.Def, sc *scope) {
	fn := x.ChildByField("name")
	line := x.StartLine()
	defer func() {
		for _, a := range callArgs(x) {
			f.uses(a, d, sc)
		}
	}()
	if requireArg(x) != "" {
		f.valuePath(x, sc) // records the import
		return
	}
	switch fn.Kind() {
	case "identifier":
		name := fn.Text()
		if p := f.namePath(name, sc); p != nil && p[0] != "" {
			add(resolve.Use{Path: p, Line: line, Call: true, Strict: builtins[name] || f.known(name, sc)})
		}
	case "dot_index_expression":
		chain := chainPath(fn)
		if chain != nil && !f.known(chain[0], sc) {
			if q := strings.Join(chain, "."); envReads[q] || envWrites[q] {
				if args := callArgs(x); len(args) > 0 {
					if s, ok := stringLit(args[0]); ok {
						f.mod.AddEnv(s, line, envWrites[q])
					}
				}
			}
		}
		p := f.valuePath(fn, sc)
		if p != nil && p[0] != "" {
			// A path from an unbound global (string.format, vim.api.x) has
			// no name fallback.
			strict := chain == nil || !f.known(chain[0], sc)
			add(resolve.Use{Path: p, Line: line, Call: true, Strict: strict})
		}
		if t := fn.ChildByField("table"); t.Kind() != "identifier" && t.Kind() != "dot_index_expression" {
			f.uses(t, d, sc)
		}
	case "method_index_expression":
		obj := fn.ChildByField("table")
		name := fn.ChildByField("method").Text()
		p := f.valuePath(obj, sc)
		switch {
		case p == nil || p[0] == "":
			if !commonMethods[name] {
				add(resolve.Use{Path: []string{"", name}, Line: line, Call: true, Method: true})
			}
		default:
			if c := chainPath(obj); c != nil && !f.known(c[0], sc) {
				break // a method of an unbound global
			}
			add(resolve.Use{Path: append(p, name), Line: line, Call: true, Method: true, Strict: commonMethods[name]})
		}
		if obj.Kind() != "identifier" && obj.Kind() != "dot_index_expression" {
			f.uses(obj, d, sc)
		}
	default:
		f.uses(fn, d, sc)
	}
}

// valueSignature is a declaration's text, its value elided when long.
func valueSignature(text string) string {
	s := resolve.Flatten(text)
	if len(s) > 120 {
		s = s[:117] + "..."
	}
	return s
}

// tableSignature is `local M = {}`, without the constructor's body.
func tableSignature(st, ctor ts.Node) string {
	s := st.Text()
	if !ctor.IsNull() && ctor.EndByte()-ctor.StartByte() > 2 {
		s = s[:ctor.StartByte()-st.StartByte()] + "{...}" + s[ctor.EndByte()-st.StartByte():]
	}
	return valueSignature(firstLine(s))
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return strings.TrimSpace(s)
}

// docLines are a comment block's lines without markers.
func docLines(cs []ts.Node) []string {
	var lines []string
	for _, c := range cs {
		for _, ln := range strings.Split(stripDashes(c.Text()), "\n") {
			lines = append(lines, strings.TrimSpace(ln))
		}
	}
	return lines
}

// docSummary is a doc block's text up to its first tag (@param) or, for
// the file, its first blank line.
func docSummary(lines []string, para bool) string {
	var out []string
	for _, ln := range lines {
		if strings.HasPrefix(ln, "@") || para && ln == "" && len(out) > 0 {
			break
		}
		out = append(out, ln)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// docComment is the LuaDoc or EmmyLua comment directly above n (a block
// whose first line starts with ---), and where it starts.
func docComment(n ts.Node) (string, int) {
	var prevs []ts.Node
	for c := n.Parent().FirstChild(); !c.IsNull() && c.StartByte() < n.StartByte(); c = c.NextSibling() {
		prevs = append(prevs, c)
	}
	next := n.StartLine()
	var block []ts.Node
	for i := len(prevs) - 1; i >= 0; i-- {
		c := prevs[i]
		if c.Kind() != "comment" || c.EndLine() < next-1 {
			break
		}
		if i > 0 && prevs[i-1].Kind() != "comment" && prevs[i-1].EndLine() == c.StartLine() {
			break // trailing the statement before
		}
		block = append([]ts.Node{c}, block...)
		next = c.StartLine()
	}
	// Up to the last --- line that starts a block.
	for len(block) > 0 && !strings.HasPrefix(block[0].Text(), "---") {
		block = block[1:]
	}
	if len(block) == 0 {
		return "", 0
	}
	return docSummary(docLines(block), false), block[0].StartByte()
}

// fileDoc is the file's summary: a --- block at its top that documents
// no declaration (a blank line follows it, or it has a @module tag).
func fileDoc(root ts.Node) string {
	var block []ts.Node
	var first ts.Node
	for _, c := range root.NamedChildren() {
		if c.Kind() == "hash_bang_line" {
			continue
		}
		if c.Kind() != "comment" {
			first = c
			break
		}
		if len(block) > 0 && c.StartLine() > block[len(block)-1].EndLine()+1 {
			break
		}
		block = append(block, c)
	}
	if len(block) == 0 || !strings.HasPrefix(block[0].Text(), "---") {
		return ""
	}
	lines := docLines(block)
	tagged := false
	for _, ln := range lines {
		for _, t := range []string{"@module", "@classmod", "@submodule", "@script", "@file"} {
			if strings.HasPrefix(ln, t) {
				tagged = true
			}
		}
	}
	if !tagged && !first.IsNull() && first.StartLine() <= block[len(block)-1].EndLine()+1 {
		return "" // the first declaration's
	}
	return docSummary(lines, true)
}

func lineCount(src []byte) int {
	n := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		n++
	}
	return n
}
