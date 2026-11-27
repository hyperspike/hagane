package extract

import (
	"regexp"
	"strings"

	"github.com/jinzhu/inflection"

	"vouchersecurity.com/codeboard/internal/codegraph"
)

// ORM models link to the tables they map (docs/decisions/orm-table-links.md).
// Language extractors find the models and the table names their ORM gives
// them, as Ref.Table; tableLinks resolves them against the corpus's table
// and view nodes before any other ref, so that a model whose table no SQL
// defines can stand in for it.

// TableRef is the table ref for an ORM model: schema may be empty, and
// explicit says the code states the name (an attribute, __tablename__,
// @@map) rather than the ORM's naming convention giving it.
func TableRef(src, schema, name string, line int, explicit bool) Ref {
	t := name
	if schema != "" {
		t = schema + "." + name
	}
	return Ref{Src: src, Kind: "references", Line: line, Table: t, Inferred: !explicit}
}

func (l *linker) tableLinks(refs []Ref) {
	l.tables, l.standIns = map[string][]string{}, map[string][]string{}
	has := false
	for _, r := range refs {
		has = has || r.Table != ""
	}
	if !has {
		return
	}
	for _, f := range l.files {
		for _, n := range f.Nodes {
			if (n.Kind == "table" || n.Kind == "view") && n.Name != "" {
				k := strings.ToLower(n.Name)
				l.tables[k] = append(l.tables[k], n.Key)
			}
		}
	}
	for _, r := range refs {
		if r.Table == "" || r.Kind == "" {
			continue
		}
		if _, ok := l.keyFile[r.Src]; !ok {
			continue
		}
		schema, name := "", r.Table
		if i := strings.LastIndexByte(r.Table, '.'); i >= 0 {
			schema, name = r.Table[:i], r.Table[i+1:]
		}
		keys := l.tableMatches(schema, name)
		switch {
		case len(keys) == 0:
			k := strings.ToLower(name)
			l.standIns[k] = append(l.standIns[k], r.Src)
		case len(keys) == 1 && r.Inferred:
			l.edge(r, keys[0], codegraph.ProvenanceInferred, linkUnique)
		case len(keys) == 1:
			l.edge(r, keys[0], codegraph.ProvenanceExtracted, linkCertain)
		case len(keys) <= maxSpanCandidates:
			for _, k := range keys {
				l.edge(r, k, codegraph.ProvenanceAmbiguous, linkAmbiguous)
			}
		}
	}
}

// tableMatches are the table and view nodes named name (in schema, when
// given): exact matches when there are any, else case-insensitive ones,
// re-created definitions collapsed to the latest.
func (l *linker) tableMatches(schema, name string) []string {
	var exact, folded []string
	for _, k := range l.tables[strings.ToLower(name)] {
		n := l.node(k)
		if schema != "" {
			s, _, _ := strings.Cut(n.QualifiedName, ".")
			if !strings.EqualFold(s, schema) {
				continue
			}
		}
		if n.Name == name {
			exact = append(exact, k)
		} else {
			folded = append(folded, k)
		}
	}
	if len(exact) > 0 {
		return l.latest(exact)
	}
	return l.latest(folded)
}

func (l *linker) node(key string) codegraph.Node {
	for _, n := range l.files[l.keyFile[key]].Nodes {
		if n.Key == key {
			return n
		}
	}
	return codegraph.Node{}
}

var (
	snakeUpper = regexp.MustCompile(`([A-Z]+)([A-Z][a-z])`)
	snakeLower = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

// SnakeCase is CamelCase in snake_case, acronyms kept together:
// "OrderItem" is "order_item", "HTMLLayout" "html_layout", "UserID"
// "user_id".
func SnakeCase(s string) string {
	s = snakeUpper.ReplaceAllString(s, "${1}_${2}")
	return strings.ToLower(snakeLower.ReplaceAllString(s, "${1}_${2}"))
}

// Plural is an English noun's plural as jinzhu/inflection (GORM's) gives
// it: "Category" is "Categories", "Person" "People".
func Plural(s string) string { return inflection.Plural(s) }

// ModelAttrs records an ORM model's mapping on its node: orm, table and,
// when stated, schema.
func ModelAttrs(orm, schema, table string) map[string]any {
	a := map[string]any{"orm": orm, "table": table}
	if schema != "" {
		a["schema"] = schema
	}
	return a
}

// MarkModels adds attrs (by node key) to files' nodes.
func MarkModels(files []codegraph.File, attrs map[string]map[string]any) {
	if len(attrs) == 0 {
		return
	}
	for i := range files {
		for j := range files[i].Nodes {
			n := &files[i].Nodes[j]
			a, ok := attrs[n.Key]
			if !ok {
				continue
			}
			if n.Attrs == nil {
				n.Attrs = map[string]any{}
			}
			for k, v := range a {
				n.Attrs[k] = v
			}
		}
	}
}
