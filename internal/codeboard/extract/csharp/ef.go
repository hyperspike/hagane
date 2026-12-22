package csharp

import (
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Entity Framework entities link to their tables
// (docs/decisions/orm-table-links.md). While parsing, each file records
// what it says about entities, as efFacts owned by the declaration they
// appear in; after resolution an entity named by its simple name is the
// type its owner's references reach.

type efSource int

// Sources of an entity's table name, weakest first.
const (
	efEntity   efSource = iota // Entity<T>(), IEntityTypeConfiguration<T>: an entity, conventional name
	efDbSet                    // DbSet<T> Name: the property's name
	efExplicit                 // [Table], ToTable
	efSnapshot                 // the migrations' model snapshot
)

type efFact struct {
	owner     string // key of the declaration the fact is in
	typeName  string // the entity's simple name; "" for the owner itself ([Table])
	qualified string // the entity's full name (snapshot)
	table     string
	schema    string
	src       efSource
	line      int
	file      string // the fact's file, whose project's flags name the entity
}

// efFlags are a project's EF settings: the files under the nearest
// directory with a .csproj (the corpus when there is none).
type efFlags struct {
	ef6, core, snake bool
}

// ef records f's entity facts.
func (f *file) ef(root ts.Node) {
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "using_directive":
			t := n.Text()
			if strings.Contains(t, "System.Data.Entity") {
				f.efFlags.ef6 = true
			}
			if strings.Contains(t, "Microsoft.EntityFrameworkCore") {
				f.efFlags.core = true
			}
		case "class_declaration", "record_declaration":
			f.efType(n)
		case "property_declaration":
			f.efDbSet(n)
		case "invocation_expression":
			f.efInvocation(n)
		}
		return true
	})
}

func (f *file) defAt(n ts.Node, kinds ...string) *resolve.Def {
	name := n.ChildByField("name").Text()
	for _, d := range f.m.Defs {
		if d.Name == name && d.StartLine == n.StartLine() && slices.Contains(kinds, d.Kind) {
			return d
		}
	}
	return nil
}

// efType: [Table("n", Schema = "s")] on the type, and
// IEntityTypeConfiguration<T> among its bases.
func (f *file) efType(n ts.Node) {
	d := f.defAt(n, "class", "record")
	if d == nil {
		return
	}
	for _, a := range attrsOf(n) {
		if a.name != "Table" {
			continue
		}
		if t, ok := a.str(0); ok && t != "" {
			f.efFacts = append(f.efFacts, efFact{owner: d.Key, table: t, schema: a.namedStr("Schema"), src: efExplicit, line: a.line})
		}
	}
	for _, c := range n.NamedChildren() {
		if c.Kind() != "base_list" {
			continue
		}
		for _, b := range c.NamedChildren() {
			if g, arg := genericOf(b); g == "IEntityTypeConfiguration" && arg != "" {
				f.efFacts = append(f.efFacts, efFact{owner: d.Key, typeName: arg, src: efEntity, line: b.StartLine()})
			}
		}
	}
}

// genericOf is a generic type's name and its single type argument's
// simple name: DbSet<Shop.Blog> is ("DbSet", "Blog").
func genericOf(n ts.Node) (string, string) {
	if n.Kind() == "qualified_name" {
		kids := n.NamedChildren()
		n = kids[len(kids)-1]
	}
	if n.Kind() != "generic_name" {
		return "", ""
	}
	kids := n.NamedChildren()
	if len(kids) < 2 {
		return "", ""
	}
	targs := kids[1].NamedChildren()
	if len(targs) != 1 {
		return kids[0].Text(), ""
	}
	p := typePath(targs[0])
	if len(p) == 0 {
		return kids[0].Text(), ""
	}
	return kids[0].Text(), p[len(p)-1]
}

// efDbSet: DbSet<T> Name { get; set; } (also IDbSet<T>).
func (f *file) efDbSet(n ts.Node) {
	g, arg := genericOf(n.ChildByField("type"))
	if (g != "DbSet" && g != "IDbSet") || arg == "" {
		return
	}
	d := f.defAt(n, "property")
	if d == nil {
		return
	}
	f.efFacts = append(f.efFacts, efFact{owner: d.Key, typeName: arg, table: d.Name, src: efDbSet, line: n.StartLine()})
}

// efInvocation: ToTable(...) on an entity's builder, Entity<T>() alone,
// and UseSnakeCaseNamingConvention().
func (f *file) efInvocation(n ts.Node) {
	fn := n.ChildByField("function")
	if fn.Kind() != "member_access_expression" {
		return
	}
	switch memberName(fn) {
	case "UseSnakeCaseNamingConvention":
		f.efFlags.snake = true
	case "Entity":
		if _, arg := genericOf(fn.ChildByField("name")); arg != "" {
			f.efFacts = append(f.efFacts, efFact{owner: f.innermost(n.StartLine()), typeName: arg, src: efEntity, line: n.StartLine()})
		}
	case "ToTable", "ToView":
		table, schema, ok := toTableArgs(n)
		if !ok {
			return
		}
		fact := efFact{owner: f.innermost(n.StartLine()), table: table, schema: schema, src: efExplicit, line: n.StartLine()}
		if !f.efEntityOf(fn.ChildByField("expression"), &fact) {
			return
		}
		f.efFacts = append(f.efFacts, fact)
	}
}

// toTableArgs reads ToTable("name"), ToTable("name", "schema"),
// ToTable("name", schema: "s") and ToTable("name", t => ...).
func toTableArgs(call ts.Node) (string, string, bool) {
	var table, schema string
	pos := 0
	for _, a := range call.ChildByField("arguments").NamedChildren() {
		if a.Kind() != "argument" {
			continue
		}
		kids := a.NamedChildren()
		if len(kids) == 0 {
			continue
		}
		v := kids[len(kids)-1]
		if nm := a.ChildByField("name"); !nm.IsNull() {
			if nm.Text() == "schema" {
				schema, _ = csString(v)
			} else if nm.Text() == "name" {
				table, _ = csString(v)
			}
			continue
		}
		s, ok := csString(v)
		switch {
		case pos == 0 && ok:
			table = s
		case pos == 1 && ok:
			schema = s
		}
		pos++
	}
	return table, schema, table != ""
}

// efEntityOf finds the entity a builder expression configures:
// Entity<T>() in its call chain, a lambda parameter of Entity<T>(b => ...)
// or of the snapshot's Entity("Ns.T", b => ...), or a parameter of type
// EntityTypeBuilder<T>.
func (f *file) efEntityOf(x ts.Node, fact *efFact) bool {
	for !x.IsNull() {
		switch x.Kind() {
		case "invocation_expression":
			fn := x.ChildByField("function")
			if fn.Kind() == "member_access_expression" && memberName(fn) == "Entity" {
				if _, arg := genericOf(fn.ChildByField("name")); arg != "" {
					fact.typeName = arg
					return true
				}
				return false
			}
			if fn.Kind() != "member_access_expression" {
				return false
			}
			x = fn.ChildByField("expression")
		case "member_access_expression":
			x = x.ChildByField("expression")
		case "identifier":
			return f.efBuilderParam(x, fact)
		default:
			return false
		}
	}
	return false
}

// efBuilderParam resolves a builder variable to its entity.
func (f *file) efBuilderParam(id ts.Node, fact *efFact) bool {
	name := id.Text()
	for p := id.Parent(); !p.IsNull(); p = p.Parent() {
		switch p.Kind() {
		case "lambda_expression":
			if !lambdaHasParam(p, name) {
				continue
			}
			// The lambda is an argument of Entity<T>(...) or Entity("Q", ...).
			call := p.Parent()
			for !call.IsNull() && call.Kind() != "invocation_expression" {
				if call.Kind() != "argument" && call.Kind() != "argument_list" {
					return false
				}
				call = call.Parent()
			}
			if call.IsNull() {
				return false
			}
			fn := call.ChildByField("function")
			if fn.Kind() != "member_access_expression" || memberName(fn) != "Entity" {
				return false
			}
			if _, arg := genericOf(fn.ChildByField("name")); arg != "" {
				fact.typeName = arg
				return true
			}
			if q, ok := firstArgString(call); ok && q != "" {
				fact.qualified, fact.src = q, efSnapshot
				return true
			}
			return false
		case "method_declaration", "local_function_statement":
			for _, prm := range p.ChildByField("parameters").NamedChildren() {
				if prm.Kind() == "parameter" && prm.ChildByField("name").Text() == name {
					if g, arg := genericOf(prm.ChildByField("type")); g == "EntityTypeBuilder" && arg != "" {
						fact.typeName = arg
						return true
					}
				}
			}
			return false
		}
	}
	return false
}

func lambdaHasParam(l ts.Node, name string) bool {
	ps := l.ChildByField("parameters")
	if ps.IsNull() {
		return false
	}
	if ps.Kind() == "identifier" || ps.Kind() == "implicit_parameter" {
		return ps.Text() == name
	}
	found := false
	ps.Walk(func(x ts.Node) bool {
		if x.Kind() == "identifier" && x.Text() == name {
			found = true
		}
		return !found
	})
	return found
}

// efTables resolves the corpus's entity facts against the resolved files,
// marks each entity's node with its table and returns the table refs.
func efTables(fsys fs.FS, files []codegraph.File, facts []efFact, fileFlags map[string]efFlags) []extract.Ref {
	if len(facts) == 0 {
		return nil
	}
	projects := map[string]string{} // dir -> project dir
	projectOf := func(rel string) string {
		var seen []string
		dir := path.Dir(rel)
		for {
			if p, ok := projects[dir]; ok {
				dir = p
				break
			}
			seen = append(seen, dir)
			if m, _ := fs.Glob(fsys, path.Join(dir, "*.csproj")); len(m) > 0 {
				break
			}
			if dir == "." {
				dir = ""
				break
			}
			dir = path.Dir(dir)
		}
		for _, s := range seen {
			projects[s] = dir
		}
		return dir
	}
	flagsOf := map[string]efFlags{}
	for rel, fl := range fileFlags {
		p := projectOf(rel)
		g := flagsOf[p]
		g.ef6, g.core, g.snake = g.ef6 || fl.ef6, g.core || fl.core, g.snake || fl.snake
		flagsOf[p] = g
	}
	nodes := map[string]*codegraph.Node{}
	byQual := map[string][]string{}
	for i := range files {
		for j := range files[i].Nodes {
			n := &files[i].Nodes[j]
			nodes[n.Key] = n
			if n.Kind == "class" || n.Kind == "record" {
				byQual[n.QualifiedName] = append(byQual[n.QualifiedName], n.Key)
			}
		}
	}
	targets := map[string][]string{} // src -> dsts
	for _, f := range files {
		for _, e := range f.Edges {
			targets[e.Src] = append(targets[e.Src], e.Dst)
		}
	}
	entityOf := func(fc efFact) string {
		switch {
		case fc.qualified != "":
			if ks := byQual[fc.qualified]; len(ks) > 0 {
				slices.Sort(ks)
				return ks[0] // partial types: the first part is the type
			}
			return ""
		case fc.typeName == "":
			return fc.owner
		}
		var found string
		for _, k := range targets[fc.owner] {
			if n := nodes[k]; n != nil && n.Name == fc.typeName && (n.Kind == "class" || n.Kind == "record") {
				if found != "" && found != k {
					return ""
				}
				found = k
			}
		}
		return found
	}
	type choice struct {
		fact efFact
		set  bool
	}
	best := map[string]choice{}
	for _, fc := range facts {
		k := entityOf(fc)
		if k == "" {
			continue
		}
		c, ok := best[k]
		if !ok || fc.src > c.fact.src || fc.src == c.fact.src && fc.table != "" && (c.fact.table == "" || fc.table < c.fact.table) {
			best[k] = choice{fact: fc, set: true}
		}
	}
	keys := make([]string, 0, len(best))
	for k := range best {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var refs []extract.Ref
	for _, k := range keys {
		fc, n := best[k].fact, nodes[k]
		table, explicit := fc.table, fc.src >= efExplicit
		flags := flagsOf[projectOf(fc.file)]
		if !explicit {
			switch {
			case flags.ef6 && !flags.core:
				table = extract.Plural(n.Name) // EF 6 pluralizes the class name
			case table == "":
				table = n.Name
			}
			if flags.snake {
				table = extract.SnakeCase(table)
			}
		}
		if n.Attrs == nil {
			n.Attrs = map[string]any{}
		}
		n.Attrs["orm"], n.Attrs["table"] = "ef", table
		if fc.schema != "" {
			n.Attrs["schema"] = fc.schema
		}
		refs = append(refs, extract.TableRef(k, fc.schema, table, n.StartLine, explicit))
	}
	return refs
}
