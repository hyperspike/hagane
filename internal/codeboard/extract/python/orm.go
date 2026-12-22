package python

import (
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// ORM models link to their tables (docs/decisions/orm-table-links.md):
// Django models, SQLAlchemy declarative classes and Core Table objects,
// SQLModel tables and Flask-SQLAlchemy models. Each file records its
// candidate classes; after resolution, Django model-ness follows the
// inherits edges (a subclass of a model is a model).

type pyModel struct {
	key, name string
	line      int
	bases     []string // superclass texts: "models.Model", "db.Model", "Base"
	table     string   // __tablename__, Meta.db_table, Table("n")
	schema    string
	explicit  bool
	abstract  bool // Meta.abstract, __abstract__
	proxy     bool // Meta.proxy: the parent's table
	sqlModel  bool // class X(SQLModel, table=True)
	core      bool // a Table(...) assignment
	appLabel  string
	django    bool // the file mentions django
	modelBase bool // a base is imported from a models module (wagtail.models.Page)
	sqla      bool // the file mentions sqlalchemy
}

// ormModels records the file's candidate models.
func (f *file) ormModels(root ts.Node) {
	src := string(f.tree.Source())
	django, sqla := strings.Contains(src, "django"), strings.Contains(src, "sqlalchemy")
	// Names imported from a models module are Django model bases when the
	// file is Django's: wagtail.models.Page, modelcluster.models
	// .ClusterableModel, taggit.models.TaggedItemBase.
	modelBases := map[string]bool{}
	for _, st := range root.NamedChildren() {
		if st.Kind() != "import_from_statement" {
			continue
		}
		mod := st.ChildByField("module_name").Text()
		if mod != "models" && mod != ".models" && !strings.HasSuffix(mod, ".models") {
			continue
		}
		for _, c := range st.NamedChildren() {
			if c.Field() != "name" {
				continue
			}
			if c.Kind() == "aliased_import" {
				modelBases[c.ChildByField("alias").Text()] = true
			} else {
				modelBases[c.Text()] = true
			}
		}
	}
	for _, st := range root.NamedChildren() {
		n := st
		if n.Kind() == "decorated_definition" {
			n = n.ChildByField("definition")
		}
		switch n.Kind() {
		case "class_definition":
			if m, ok := f.ormClass(n, st); ok {
				m.django, m.sqla = django, sqla
				m.modelBase = slices.ContainsFunc(m.bases, func(b string) bool { return modelBases[b] })
				f.models = append(f.models, m)
			}
		case "expression_statement":
			f.coreTable(n)
		}
	}
}

func (f *file) ormClass(n, outer ts.Node) (pyModel, bool) {
	name := n.ChildByField("name").Text()
	m := pyModel{key: f.rel + "::" + name, name: name, line: outer.StartLine()}
	for _, a := range n.ChildByField("superclasses").NamedChildren() {
		if a.Kind() == "keyword_argument" {
			if a.ChildByField("name").Text() == "table" && a.ChildByField("value").Text() == "True" {
				m.sqlModel = true
			}
			continue
		}
		m.bases = append(m.bases, a.Text())
	}
	for _, st := range n.ChildByField("body").NamedChildren() {
		switch st.Kind() {
		case "expression_statement":
			left, right, ok := assign(st)
			if !ok {
				continue
			}
			switch left {
			case "__tablename__":
				if s, ok := pyString(right); ok {
					m.table, m.explicit = s, true
				}
			case "__abstract__":
				m.abstract = right.Text() == "True"
			case "__table_args__":
				m.schema = dictString(right, "schema")
			}
		case "class_definition":
			if st.ChildByField("name").Text() != "Meta" {
				continue
			}
			for _, ms := range st.ChildByField("body").NamedChildren() {
				left, right, ok := assign(ms)
				if !ok {
					continue
				}
				switch left {
				case "db_table":
					if s, ok := pyString(right); ok {
						m.table, m.explicit = s, true
					}
				case "abstract":
					m.abstract = right.Text() == "True"
				case "proxy":
					m.proxy = right.Text() == "True"
				case "app_label":
					m.appLabel, _ = pyString(right)
				}
			}
		}
	}
	return m, len(m.bases) > 0 || m.sqlModel
}

// coreTable: users = Table("users", metadata, ..., schema="s").
func (f *file) coreTable(st ts.Node) {
	left, right, ok := assign(st)
	if !ok || right.Kind() != "call" {
		return
	}
	fn := right.ChildByField("function").Text()
	if fn != "Table" && !strings.HasSuffix(fn, ".Table") {
		return
	}
	args := right.ChildByField("arguments").NamedChildren()
	if len(args) < 2 {
		return
	}
	name, ok := pyString(args[0])
	if !ok || name == "" {
		return
	}
	m := pyModel{key: f.rel + "::" + left, name: left, line: st.StartLine(), table: name, explicit: true, core: true}
	for _, a := range args[1:] {
		if a.Kind() == "keyword_argument" && a.ChildByField("name").Text() == "schema" {
			m.schema, _ = pyString(a.ChildByField("value"))
		}
	}
	f.models = append(f.models, m)
}

// assign is an "x = value" statement's target name and value.
func assign(st ts.Node) (string, ts.Node, bool) {
	if st.Kind() != "expression_statement" {
		return "", ts.Node{}, false
	}
	kids := st.NamedChildren()
	if len(kids) != 1 || kids[0].Kind() != "assignment" {
		return "", ts.Node{}, false
	}
	l := kids[0].ChildByField("left")
	r := kids[0].ChildByField("right")
	if l.Kind() != "identifier" || r.IsNull() {
		return "", ts.Node{}, false
	}
	return l.Text(), r, true
}

func pyString(n ts.Node) (string, bool) {
	if n.Kind() != "string" {
		return "", false
	}
	for _, c := range n.NamedChildren() {
		if c.Kind() == "interpolation" {
			return "", false
		}
	}
	return stringText(n), true
}

// dictString is a {"k": "v"} literal's string value for k, also as the
// last element of a tuple (SQLAlchemy's __table_args__).
func dictString(n ts.Node, k string) string {
	if n.Kind() == "tuple" || n.Kind() == "parenthesized_expression" {
		kids := n.NamedChildren()
		if len(kids) == 0 {
			return ""
		}
		n = kids[len(kids)-1]
	}
	if n.Kind() != "dictionary" {
		return ""
	}
	for _, p := range n.NamedChildren() {
		if p.Kind() != "pair" {
			continue
		}
		if key, ok := pyString(p.ChildByField("key")); ok && key == k {
			v, _ := pyString(p.ChildByField("value"))
			return v
		}
	}
	return ""
}

// djangoAppLabel is the label Django gives the app a models file is in:
// the app package's name (shop/models.py and shop/models/order.py are
// "shop").
func djangoAppLabel(rel string) string {
	dir := path.Dir(rel)
	if path.Base(dir) == "models" {
		dir = path.Dir(dir)
	}
	if dir == "." {
		return ""
	}
	return path.Base(dir)
}

// ormTables decides which candidates are models, names their tables,
// marks their nodes and returns the table refs.
func ormTables(files []codegraph.File, models []pyModel) []extract.Ref {
	if len(models) == 0 {
		return nil
	}
	nodes := map[string]*codegraph.Node{}
	for i := range files {
		for j := range files[i].Nodes {
			n := &files[i].Nodes[j]
			nodes[n.Key] = n
		}
	}
	parents := map[string][]string{}
	for _, f := range files {
		for _, e := range f.Edges {
			if e.Kind == "inherits" {
				parents[e.Src] = append(parents[e.Src], e.Dst)
			}
		}
	}
	byKey := map[string]*pyModel{}
	for i := range models {
		byKey[models[i].key] = &models[i]
	}
	// Django models: models.Model among the bases, or a model's subclass.
	djangoModel := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for _, m := range models {
			if djangoModel[m.key] || !m.django || m.core {
				continue
			}
			is := m.modelBase || slices.ContainsFunc(m.bases, func(b string) bool { return b == "models.Model" || b == "Model" })
			for _, p := range parents[m.key] {
				is = is || djangoModel[p]
			}
			if is {
				djangoModel[m.key], changed = true, true
			}
		}
	}
	var refs []extract.Ref
	for _, m := range models {
		n := nodes[m.key]
		if n == nil || m.abstract {
			continue
		}
		orm, table := "", m.table
		switch {
		case m.core:
			orm = "sqlalchemy"
		case djangoModel[m.key]:
			if m.proxy {
				continue
			}
			orm = "django"
			if table == "" {
				label := m.appLabel
				if label == "" {
					label = djangoAppLabel(m.key[:strings.Index(m.key, "::")])
				}
				if label == "" {
					continue
				}
				table = label + "_" + strings.ToLower(m.name)
			}
		case m.sqlModel:
			orm = "sqlmodel"
			if table == "" {
				table = strings.ToLower(m.name)
			}
		case m.explicit:
			orm = "sqlalchemy"
		case slices.ContainsFunc(m.bases, func(b string) bool {
			return b == "db.Model" || m.sqla && strings.HasSuffix(b, ".Model") && b != "models.Model"
		}):
			// Flask-SQLAlchemy names a db.Model subclass in snake_case; a
			// subclass of another model is single-table inheritance.
			if slices.ContainsFunc(parents[m.key], func(p string) bool { return byKey[p] != nil }) {
				continue
			}
			orm, table = "flask_sqlalchemy", extract.SnakeCase(m.name)
		default:
			continue
		}
		if n.Attrs == nil {
			n.Attrs = map[string]any{}
		}
		n.Attrs["orm"], n.Attrs["table"] = orm, table
		if m.schema != "" {
			n.Attrs["schema"] = m.schema
		}
		refs = append(refs, extract.TableRef(m.key, m.schema, table, m.line, m.explicit))
	}
	return refs
}
