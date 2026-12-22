package typescript

import (
	"strconv"
	"strings"

	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Constants in entry point specs (entrypoints.go): a topic, queue,
// subject, pattern or schedule written as a name (TOPIC, Topics.Orders,
// topics.ORDERS, `${PREFIX}.orders`, PREFIX + '.orders') is resolved after
// parsing to the string it holds, through the file's module-level
// constants and its imports of corpus files. A name declared in an
// enclosing function is followed there when it is a const, and is no
// constant when it is a parameter, a let or a var. A spec whose names do
// not all resolve keeps its text as written.
//
// A module's constants are its top-level const declarations (exported or
// not), its enums (string members, and numbers counted as TypeScript
// does), exports.X = ... and module.exports.X = ..., the members of a
// module.exports = { ... } object, and an export default of a value.

// cval is a constant's value as written: a string or number literal, a
// reference to a module-level name path, a concatenation, or an object's
// or enum's members.
type cval struct {
	s     string
	lit   bool
	ref   []string
	parts []*cval
	obj   map[string]*cval
}

const (
	maxConstDepth = 24
	// maxConstMembers and maxConstLen bound what a module's constants
	// keep: a larger object or enum, or a longer string, is no constant.
	maxConstMembers = 256
	maxConstLen     = 512
)

func litVal(s string) *cval { return &cval{s: s, lit: true} }

// constOf is the value an expression holds, or nil when it is no
// constant.
func constOf(n ts.Node, depth int) *cval {
	if depth > maxConstDepth {
		return nil
	}
	n = unwrapExpr(n)
	switch n.Kind() {
	case "string":
		if len(n.Text()) > maxConstLen {
			return nil
		}
		return litVal(unquote(n))
	case "number":
		return litVal(n.Text())
	case "template_string":
		if len(n.Text()) > maxConstLen {
			return nil
		}
		var parts []*cval
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "string_fragment", "escape_sequence":
				parts = append(parts, litVal(c.Text()))
			case "template_substitution":
				k := c.NamedChildren()
				if len(k) != 1 {
					return nil
				}
				p := constOf(k[0], depth+1)
				if p == nil {
					return nil
				}
				parts = append(parts, p)
			default:
				return nil
			}
		}
		return &cval{parts: parts}
	case "binary_expression":
		if n.ChildByField("operator").Text() != "+" {
			return nil
		}
		l, r := constOf(n.ChildByField("left"), depth+1), constOf(n.ChildByField("right"), depth+1)
		if l == nil || r == nil {
			return nil
		}
		return &cval{parts: []*cval{l, r}}
	case "identifier", "shorthand_property_identifier":
		return scopedConst(n, []string{n.Text()}, depth)
	case "member_expression", "subscript_expression":
		p := constPath(n)
		if p == nil {
			return nil
		}
		return scopedConst(n, p, depth)
	case "object":
		kids := n.NamedChildren()
		if len(kids) > maxConstMembers {
			return nil
		}
		obj := map[string]*cval{}
		for _, c := range kids {
			switch c.Kind() {
			case "pair":
				k := c.ChildByField("key")
				if k.Kind() != "property_identifier" && k.Kind() != "string" && k.Kind() != "number" {
					continue
				}
				if v := constOf(c.ChildByField("value"), depth+1); v != nil {
					obj[memberName(k)] = v
				}
			case "shorthand_property_identifier":
				if v := constOf(c, depth+1); v != nil {
					obj[c.Text()] = v
				}
			}
		}
		return &cval{obj: obj}
	}
	return nil
}

// constPath is the name path of a.b.c or a['b'], nil for anything else.
func constPath(n ts.Node) []string {
	n = unwrapExpr(n)
	switch n.Kind() {
	case "identifier":
		return []string{n.Text()}
	case "member_expression":
		p := constPath(n.ChildByField("object"))
		prop := n.ChildByField("property")
		if p == nil || prop.Kind() != "property_identifier" {
			return nil
		}
		return append(p, prop.Text())
	case "subscript_expression":
		p := constPath(n.ChildByField("object"))
		idx := unwrapExpr(n.ChildByField("index"))
		if p == nil || idx.Kind() != "string" {
			return nil
		}
		return append(p, unquote(idx))
	}
	return nil
}

// scopedConst is the value of the name path p used at n: a const of an
// enclosing function, nil for another local name, else a reference to
// the module-level name.
func scopedConst(n ts.Node, p []string, depth int) *cval {
	name := p[0]
	if name == "undefined" || name == "this" {
		return nil
	}
	for a := n.Parent(); !a.IsNull(); a = a.Parent() {
		switch a.Kind() {
		case "program":
			return &cval{ref: p}
		case "statement_block", "switch_case", "switch_default", "class_static_block":
			for _, st := range a.NamedChildren() {
				v, found := declares(st, name, depth)
				if !found {
					continue
				}
				if v == nil {
					return nil
				}
				return selectConst(v, p[1:])
			}
		case "arrow_function", "function_expression", "function", "function_declaration", "generator_function",
			"generator_function_declaration", "method_definition":
			if prm := a.ChildByField("parameter"); prm.Text() == name {
				return nil
			}
			if patternBinds(a.ChildByField("parameters"), name) {
				return nil
			}
		case "for_in_statement", "for_statement", "catch_clause":
			for _, f := range []string{"left", "initializer", "parameter"} {
				if patternBinds(a.ChildByField(f), name) {
					return nil
				}
			}
		}
	}
	return nil
}

// declares reports whether a block-level statement declares name, and
// the value when it is a const holding a constant.
func declares(st ts.Node, name string, depth int) (*cval, bool) {
	switch st.Kind() {
	case "lexical_declaration", "variable_declaration":
		isConst := st.HasChild("const")
		for _, d := range st.NamedChildren() {
			if d.Kind() != "variable_declarator" {
				continue
			}
			pat := d.ChildByField("name")
			if pat.Kind() == "identifier" && pat.Text() == name {
				if !isConst {
					return nil, true
				}
				return constOf(d.ChildByField("value"), depth+1), true
			}
			if pat.Kind() != "identifier" && patternBinds(pat, name) {
				return nil, true
			}
		}
	case "function_declaration", "class_declaration", "generator_function_declaration":
		if st.ChildByField("name").Text() == name {
			return nil, true
		}
	}
	return nil, false
}

// patternBinds reports whether a parameter list or binding pattern
// declares name.
func patternBinds(n ts.Node, name string) bool {
	if n.IsNull() {
		return false
	}
	found := false
	n.Walk(func(x ts.Node) bool {
		if found {
			return false
		}
		switch x.Kind() {
		case "identifier", "shorthand_property_identifier_pattern":
			if x.Text() == name {
				found = true
			}
		case "type_annotation":
			return false
		}
		return true
	})
	return found
}

// selectConst is member rest of v, as far as it is known before
// resolution.
func selectConst(v *cval, rest []string) *cval {
	for len(rest) > 0 {
		switch {
		case v.ref != nil:
			return &cval{ref: append(append([]string{}, v.ref...), rest...)}
		case v.obj != nil:
			if v = v.obj[rest[0]]; v == nil {
				return nil
			}
			rest = rest[1:]
		default:
			return nil
		}
	}
	return v
}

// moduleConsts are the constants a module declares at its top level.
func moduleConsts(root ts.Node) map[string]*cval {
	out := map[string]*cval{}
	set := func(name string, v *cval) {
		if name != "" && v != nil {
			out[name] = v
		}
	}
	var stmt func(st ts.Node)
	stmt = func(st ts.Node) {
		switch st.Kind() {
		case "export_statement":
			if d := st.ChildByField("declaration"); !d.IsNull() {
				stmt(d)
			} else if v := st.ChildByField("value"); !v.IsNull() && v.Kind() != "identifier" {
				set("default", constOf(v, 0))
			}
		case "lexical_declaration":
			if !st.HasChild("const") {
				return
			}
			for _, d := range st.NamedChildren() {
				if d.Kind() == "variable_declarator" && d.ChildByField("name").Kind() == "identifier" {
					set(d.ChildByField("name").Text(), constOf(d.ChildByField("value"), 0))
				}
			}
		case "enum_declaration":
			set(st.ChildByField("name").Text(), enumConst(st.ChildByField("body")))
		case "expression_statement":
			a := unwrapExpr(st.NamedChildren()[0])
			if a.Kind() != "assignment_expression" {
				return
			}
			left := compact(a.ChildByField("left").Text())
			right := a.ChildByField("right")
			switch {
			case left == "module.exports":
				v := constOf(right, 0)
				if v != nil && v.obj != nil {
					for k, m := range v.obj {
						set(k, m)
					}
					set("default", v)
				}
			case strings.HasPrefix(left, "exports.") && strings.Count(left, ".") == 1:
				set(strings.TrimPrefix(left, "exports."), constOf(right, 0))
			case strings.HasPrefix(left, "module.exports.") && strings.Count(left, ".") == 2:
				set(strings.TrimPrefix(left, "module.exports."), constOf(right, 0))
			}
		}
	}
	for _, st := range root.NamedChildren() {
		stmt(st)
	}
	return out
}

// enumConst is an enum's members: initialised ones as written, others
// counting up from the last number (from 0).
func enumConst(body ts.Node) *cval {
	kids := body.NamedChildren()
	if len(kids) > maxConstMembers {
		return nil
	}
	obj := map[string]*cval{}
	next, counting := 0, true
	for _, m := range kids {
		switch m.Kind() {
		case "enum_assignment":
			v := constOf(m.ChildByField("value"), 0)
			counting = false
			if v != nil {
				obj[memberName(m.ChildByField("name"))] = v
				if v.lit {
					if i, err := strconv.Atoi(v.s); err == nil && m.ChildByField("value").Kind() == "number" {
						next, counting = i+1, true
					}
				}
			}
		case "property_identifier", "string":
			if counting {
				obj[memberName(m)] = litVal(strconv.Itoa(next))
				next++
			}
		}
	}
	return &cval{obj: obj}
}

// constTable is what resolving names needs of one file.
type constTable struct {
	consts  map[string]*cval
	imports map[string]localImport
	stars   []string
}

// constResolver resolves names across the corpus's files.
type constResolver map[string]*constTable

// str is v's string in file, with the members rest selected.
func (cr constResolver) str(file string, v *cval, rest []string, depth int) (string, bool) {
	if v == nil || depth > maxConstDepth {
		return "", false
	}
	switch {
	case v.ref != nil:
		return cr.path(file, append(append([]string{}, v.ref...), rest...), depth+1)
	case v.obj != nil:
		if len(rest) == 0 {
			return "", false
		}
		return cr.str(file, v.obj[rest[0]], rest[1:], depth+1)
	case len(rest) > 0:
		return "", false
	case v.lit:
		return v.s, true
	}
	var b strings.Builder
	for _, p := range v.parts {
		s, ok := cr.str(file, p, nil, depth+1)
		if !ok {
			return "", false
		}
		b.WriteString(s)
	}
	return b.String(), true
}

// path is the string a module-level name path holds in file: its own
// constant, or through an import or an export * of another file.
func (cr constResolver) path(file string, p []string, depth int) (string, bool) {
	t := cr[file]
	if t == nil || len(p) == 0 || depth > maxConstDepth {
		return "", false
	}
	if v, ok := t.consts[p[0]]; ok {
		return cr.str(file, v, p[1:], depth+1)
	}
	if li, ok := t.imports[p[0]]; ok {
		return cr.path(li.target, append(append([]string{}, li.names...), p[1:]...), depth+1)
	}
	for _, s := range t.stars {
		if s != file {
			if v, ok := cr.path(s, p, depth+1); ok {
				return v, true
			}
		}
	}
	return "", false
}
