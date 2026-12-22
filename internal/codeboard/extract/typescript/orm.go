package typescript

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// ORM models link to their tables (docs/decisions/orm-table-links.md):
// Drizzle tables (pgTable("users", ...), mysqlTable, sqliteTable,
// pgSchema("s").table) and TypeORM entities (@Entity, @Entity("name"),
// @Entity({ name, schema })).

// prismaMethods are Prisma Client's model methods.
var prismaMethods = map[string]bool{}

func init() {
	for _, m := range strings.Fields(`findMany findUnique findUniqueOrThrow findFirst findFirstOrThrow create createMany
		createManyAndReturn update updateMany updateManyAndReturn upsert delete deleteMany count aggregate groupBy`) {
		prismaMethods[m] = true
	}
}

// prismaCall: client.user.findMany(...) references the Prisma model User
// (the accessor is the model's name with its first letter lower-cased),
// inferred; there is no edge unless a schema defines that model.
func (f *file) prismaCall(n ts.Node) {
	fn := n.ChildByField("function")
	if fn.Kind() != "member_expression" || !prismaMethods[fn.ChildByField("property").Text()] {
		return
	}
	acc := fn.ChildByField("object")
	if acc.Kind() != "member_expression" {
		return
	}
	name := acc.ChildByField("property").Text()
	if name == "" || strings.HasPrefix(name, "$") {
		return
	}
	line := n.StartLine()
	model := strings.ToUpper(name[:1]) + name[1:]
	f.refs = append(f.refs, extract.Ref{Src: f.innermost(line), Kind: "references", Line: line, NodeKind: "model",
		Name: model, Unique: true})
	if model != name {
		f.refs = append(f.refs, extract.Ref{Src: f.innermost(line), Kind: "references", Line: line, NodeKind: "model",
			Name: name, Unique: true})
	}
}

var drizzleTables = map[string]bool{"pgTable": true, "mysqlTable": true, "sqliteTable": true, "singlestoreTable": true}

func (f *file) ormModels(root ts.Node) {
	schemas := map[string]string{} // const s = pgSchema("name")
	root.Walk(func(n ts.Node) bool {
		if n.Kind() == "variable_declarator" {
			if v := n.ChildByField("value"); v.Kind() == "call_expression" {
				fn := v.ChildByField("function").Text()
				if fn == "pgSchema" || fn == "mysqlSchema" {
					if s, ok := tsString(firstArg(v)); ok {
						schemas[n.ChildByField("name").Text()] = s
					}
				}
			}
		}
		return true
	})
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "variable_declarator":
			f.drizzleTable(n, schemas)
		case "class_declaration", "abstract_class_declaration", "class":
			f.typeormEntity(n)
		case "call_expression":
			f.prismaCall(n)
		}
		return true
	})
}

func (f *file) drizzleTable(n ts.Node, schemas map[string]string) {
	v := n.ChildByField("value")
	name := n.ChildByField("name")
	if v.Kind() != "call_expression" || name.Kind() != "identifier" {
		return
	}
	fn := v.ChildByField("function")
	schema := ""
	switch fn.Kind() {
	case "identifier":
		if !drizzleTables[fn.Text()] {
			return
		}
	case "member_expression":
		if fn.ChildByField("property").Text() != "table" {
			return
		}
		obj := fn.ChildByField("object")
		switch obj.Kind() {
		case "identifier":
			s, ok := schemas[obj.Text()]
			if !ok {
				return
			}
			schema = s
		case "call_expression":
			if g := obj.ChildByField("function").Text(); g != "pgSchema" && g != "mysqlSchema" {
				return
			}
			schema, _ = tsString(firstArg(obj))
		default:
			return
		}
	default:
		return
	}
	table, ok := tsString(firstArg(v))
	if !ok || table == "" {
		return
	}
	if d := f.defNamed(name.Text(), n.StartLine(), "constant", "variable"); d != nil {
		f.model(d, "drizzle", schema, table, true)
	}
}

func (f *file) typeormEntity(n ts.Node) {
	decs := decorators(n)
	for _, dec := range decs {
		call := dec.NamedChildren()
		if len(call) == 0 {
			continue
		}
		c := call[0]
		var args []ts.Node
		switch c.Kind() {
		case "call_expression":
			if c.ChildByField("function").Text() != "Entity" {
				continue
			}
			args = c.ChildByField("arguments").NamedChildren()
		case "identifier":
			if c.Text() != "Entity" {
				continue
			}
		default:
			continue
		}
		cls := n.ChildByField("name").Text()
		d := f.defNamed(cls, n.StartLine(), "class")
		if d == nil {
			return
		}
		table, schema, explicit := "", "", false
		if len(args) > 0 {
			if s, ok := tsString(args[0]); ok {
				table, explicit = s, true
			} else if args[0].Kind() == "object" {
				table, _ = objString(args[0], "name")
				schema, _ = objString(args[0], "schema")
				explicit = table != ""
			}
		}
		if table == "" {
			table = extract.SnakeCase(cls) // TypeORM's DefaultNamingStrategy
		}
		f.model(d, "typeorm", schema, table, explicit)
		return
	}
}

// decorators are a class's decorators, also those written before
// `export`.
func decorators(n ts.Node) []ts.Node {
	var out []ts.Node
	for _, c := range n.Children() {
		if c.Kind() == "decorator" {
			out = append(out, c)
		}
	}
	if p := n.Parent(); p.Kind() == "export_statement" {
		for _, c := range p.Children() {
			if c.Kind() == "decorator" {
				out = append(out, c)
			}
		}
	}
	return out
}

func (f *file) model(d *resolve.Def, orm, schema, table string, explicit bool) {
	if f.models == nil {
		f.models = map[string]map[string]any{}
	}
	f.models[d.Key] = extract.ModelAttrs(orm, schema, table)
	f.refs = append(f.refs, extract.TableRef(d.Key, schema, table, d.StartLine, explicit))
}

// defNamed is the declaration named name, of one of kinds, spanning line.
func (f *file) defNamed(name string, line int, kinds ...string) *resolve.Def {
	for _, d := range f.mod.Defs {
		if d.Name != name || d.StartLine > line || line > d.EndLine {
			continue
		}
		for _, k := range kinds {
			if d.Kind == k {
				return d
			}
		}
	}
	return nil
}

func firstArg(call ts.Node) ts.Node {
	if a := call.ChildByField("arguments").NamedChildren(); len(a) > 0 {
		return a[0]
	}
	return ts.Node{}
}

// tsString is a string literal's or substitution-free template's value.
func tsString(n ts.Node) (string, bool) {
	switch n.Kind() {
	case "string", "template_string":
		var b strings.Builder
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "string_fragment":
				b.WriteString(c.Text())
			case "template_substitution":
				return "", false
			}
		}
		return b.String(), true
	}
	return "", false
}

// objString is an object literal's string property.
func objString(obj ts.Node, key string) (string, bool) {
	for _, p := range obj.NamedChildren() {
		if p.Kind() != "pair" {
			continue
		}
		k := p.ChildByField("key").Text()
		k = strings.Trim(k, `"'`)
		if k == key {
			return tsString(p.ChildByField("value"))
		}
	}
	return "", false
}
