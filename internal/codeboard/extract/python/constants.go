package python

import (
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Constants in entry points' topics, queues, task names and schedule
// specs. A module-level NAME = "literal" (or a concatenation or f-string
// of literals and other constants), and a module-level class's attribute
// (Topics.ORDERS, and an enum member's .value), resolves wherever it is
// named: in its module, imported from another (from .config import
// ORDERS_TOPIC, config.ORDERS_TOPIC), through re-exports and star
// imports, and as self.ORDERS in the class. A name bound more than once
// at module level is not a constant. A value that does not resolve is
// kept as written; a function's parameters and local variables are not
// constants at all.
//
// The file records each value as a placeholder ("\x00<index>\x00") in the
// entry's text, substituted by resolveEntrypoints once every file's
// constants are known.

// pyVal is a value written with constants, and as written.
type pyVal struct {
	text  string
	parts []pyPart
}

// pyPart is a literal, or a reference to a constant: its file and name
// ("ORDERS_TOPIC", "Topics.ORDERS"). A reference with no file names
// something outside the corpus, and does not resolve.
type pyPart struct {
	lit string
	ref [2]string
	is  bool // a reference
}

// literal is the value when it has no references.
func (v pyVal) literal() (string, bool) {
	var b strings.Builder
	for _, p := range v.parts {
		if p.is {
			return "", false
		}
		b.WriteString(p.lit)
	}
	return b.String(), true
}

// constants records the file's module-level constants and its star
// imports.
func (f *file) constants(root ts.Node) {
	e := &f.entry
	e.consts = map[string]pyVal{}
	seen := map[string]int{}
	add := func(name string, right ts.Node) {
		seen[name]++
		if v, ok := f.constExpr(right); ok && seen[name] == 1 {
			e.consts[name] = v
		} else {
			delete(e.consts, name)
		}
	}
	assigned := func(st ts.Node, prefix string) {
		a := st.NamedChildren()
		if len(a) == 0 || a[0].Kind() != "assignment" {
			return
		}
		left, right := a[0].ChildByField("left"), a[0].ChildByField("right")
		if left.Kind() == "identifier" && !right.IsNull() {
			add(prefix+left.Text(), right)
		}
	}
	for _, st := range root.NamedChildren() {
		if st.Kind() == "decorated_definition" {
			st = st.ChildByField("definition")
		}
		switch st.Kind() {
		case "expression_statement":
			assigned(st, "")
		case "class_definition":
			prefix := st.ChildByField("name").Text() + "."
			for _, c := range st.ChildByField("body").NamedChildren() {
				if c.Kind() == "expression_statement" {
					assigned(c, prefix)
				}
			}
		}
	}
	for _, imp := range f.mod.Imports {
		if imp.Star && imp.File != "" {
			e.stars = append(e.stars, imp.File)
		}
	}
}

// str is n's value as a string when n is a literal or written with
// constants: the literal itself, or a placeholder.
func (f *file) str(n ts.Node) (string, bool) {
	if n.IsNull() {
		return "", false
	}
	v, ok := f.constExpr(n)
	if !ok {
		return "", false
	}
	if s, lit := v.literal(); lit {
		return s, s != ""
	}
	f.entry.vals = append(f.entry.vals, v)
	return "\x00" + strconv.Itoa(len(f.entry.vals)-1) + "\x00", true
}

// strKw is str of call's keyword argument name.
func (f *file) strKw(call ts.Node, name string) string {
	s, _ := f.str(kwArg(call, name))
	return s
}

// text is n's value through str, else as written.
func (f *file) text(n ts.Node) string {
	if s, ok := f.str(n); ok {
		return s
	}
	return resolve.Flatten(n.Text())
}

// constExpr is n as literals and references.
func (f *file) constExpr(n ts.Node) (pyVal, bool) {
	v := pyVal{text: resolve.Flatten(n.Text())}
	if s, ok := plainString(n); ok {
		v.text = s
	}
	return v, f.constParts(n, &v.parts, 0)
}

func (f *file) constParts(n ts.Node, out *[]pyPart, depth int) bool {
	if depth > 16 {
		return false
	}
	switch n.Kind() {
	case "string":
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "string_content":
				*out = append(*out, pyPart{lit: c.Text()})
			case "interpolation":
				x := c.ChildByField("expression")
				if !c.ChildByField("type_conversion").IsNull() || !c.ChildByField("format_specifier").IsNull() ||
					!f.constParts(x, out, depth+1) || x.Kind() != "identifier" && x.Kind() != "attribute" {
					return false
				}
			}
		}
		return true
	case "concatenated_string":
		for _, c := range n.NamedChildren() {
			if !f.constParts(c, out, depth+1) {
				return false
			}
		}
		return true
	case "integer", "float":
		*out = append(*out, pyPart{lit: n.Text()})
		return true
	case "parenthesized_expression":
		c := n.NamedChildren()
		return len(c) == 1 && f.constParts(c[0], out, depth+1)
	case "binary_operator":
		return n.ChildByField("operator").Text() == "+" && f.constParts(n.ChildByField("left"), out, depth+1) &&
			f.constParts(n.ChildByField("right"), out, depth+1)
	case "identifier", "attribute":
		ref, ok := f.constRef(n)
		if ok {
			*out = append(*out, pyPart{ref: ref, is: true})
		}
		return ok
	}
	return false
}

// constRef is the constant a name or attribute chain names: a file and a
// dotted name in it. A function's own names are not constants.
func (f *file) constRef(n ts.Node) ([2]string, bool) {
	p := chain(n)
	if p == nil {
		return [2]string{}, false
	}
	if p[0] == resolve.Self {
		class := f.classAt(n.StartLine())
		if class == nil || len(p) < 2 {
			return [2]string{}, false
		}
		return [2]string{f.rel, strings.Join(append(f.member(class), p[1:]...), ".")}, true
	}
	if f.local(n, p[0]) {
		return [2]string{}, false
	}
	if _, ok := f.ext[p[0]]; ok {
		return [2]string{}, true
	}
	dotted := strings.Join(p, ".")
	best := -1
	for i, imp := range f.mod.Imports {
		if imp.Local != "" && (dotted == imp.Local || strings.HasPrefix(dotted, imp.Local+".")) &&
			(best < 0 || len(imp.Local) > len(f.mod.Imports[best].Local)) {
			best = i
		}
	}
	if best >= 0 {
		imp := f.mod.Imports[best]
		rest := strings.TrimPrefix(strings.TrimPrefix(dotted, imp.Local), ".")
		switch {
		case imp.File == "":
			return [2]string{}, true
		case len(imp.Names) == 0:
			return [2]string{imp.File, rest}, rest != ""
		default:
			name := strings.Join(imp.Names, ".")
			if rest != "" {
				name += "." + rest
			}
			return [2]string{imp.File, name}, true
		}
	}
	return [2]string{f.rel, dotted}, true
}

// classAt is the class whose method spans line.
func (f *file) classAt(line int) *resolve.Def {
	var in *resolve.Def
	for _, d := range f.mod.Defs {
		if d.StartLine <= line && line <= d.EndLine && (d.Kind == "function" || d.Kind == "method") &&
			(in == nil || d.EndLine-d.StartLine < in.EndLine-in.StartLine) {
			in = d
		}
	}
	if in == nil || in.Parent == nil || in.Parent.Kind != "class" {
		return nil
	}
	return in.Parent
}

// local reports whether name is a parameter or local variable of a
// function enclosing n.
func (f *file) local(n ts.Node, name string) bool {
	for p := n.Parent(); !p.IsNull(); p = p.Parent() {
		if p.Kind() != "function_definition" && p.Kind() != "lambda" {
			continue
		}
		found := false
		p.ChildByField("parameters").Walk(func(x ts.Node) bool {
			if x.Kind() == "type" || x.Field() == "value" {
				return false
			}
			found = found || x.Kind() == "identifier" && x.Text() == name
			return !found
		})
		if found {
			return true
		}
		if p.Kind() == "lambda" {
			continue
		}
		global := false
		p.ChildByField("body").Walk(func(x ts.Node) bool {
			switch x.Kind() {
			case "function_definition", "class_definition", "lambda":
				return false
			case "global_statement", "nonlocal_statement":
				for _, c := range x.NamedChildren() {
					global = global || c.Text() == name
				}
			case "assignment", "augmented_assignment", "for_statement", "for_in_clause", "as_pattern", "with_item", "named_expression":
				target := x.ChildByField("left")
				switch x.Kind() {
				case "as_pattern":
					target = x.ChildByField("alias")
				case "with_item":
					target = ts.Node{}
				case "named_expression":
					target = x.ChildByField("name")
				}
				if target.Kind() == "identifier" && target.Text() == name {
					found = true
				}
				target.Walk(func(y ts.Node) bool {
					if y.Kind() == "attribute" || y.Kind() == "subscript" {
						return false
					}
					found = found || y.Kind() == "identifier" && y.Text() == name
					return true
				})
			}
			return true
		})
		if found && !global {
			return true
		}
	}
	return false
}

// pyConsts resolves the placeholders of every file's entries.
type pyConsts struct {
	ents    map[string]entries
	consts  map[[2]string]pyVal
	aliases map[[2]string][2]string
}

func newConsts(ents map[string]entries, aliases map[[2]string][2]string) *pyConsts {
	c := &pyConsts{ents: ents, consts: map[[2]string]pyVal{}, aliases: aliases}
	for rel, e := range ents {
		for name, v := range e.consts {
			c.consts[[2]string{rel, name}] = v
		}
	}
	return c
}

func (c *pyConsts) lookup(id [2]string, depth int) (pyVal, bool) {
	if depth > 12 || id[0] == "" {
		return pyVal{}, false
	}
	if v, ok := c.consts[id]; ok {
		return v, true
	}
	head, rest, dotted := strings.Cut(id[1], ".")
	if a, ok := c.aliases[[2]string{id[0], head}]; ok {
		name := a[1]
		if dotted {
			name += "." + rest
		}
		return c.lookup([2]string{a[0], name}, depth+1)
	}
	if m, ok := strings.CutSuffix(id[1], ".value"); ok {
		return c.lookup([2]string{id[0], m}, depth+1)
	}
	for _, s := range c.ents[id[0]].stars {
		if v, ok := c.lookup([2]string{s, id[1]}, depth+1); ok {
			return v, true
		}
	}
	return pyVal{}, false
}

func (c *pyConsts) eval(v pyVal, depth int) (string, bool) {
	var b strings.Builder
	for _, p := range v.parts {
		if !p.is {
			b.WriteString(p.lit)
			continue
		}
		x, ok := c.lookup(p.ref, depth+1)
		if !ok {
			return "", false
		}
		s, ok := c.eval(x, depth+1)
		if !ok {
			return "", false
		}
		b.WriteString(s)
	}
	return b.String(), depth < 12
}

// sub replaces the placeholders of file rel's text s.
func (c *pyConsts) sub(rel, s string) string {
	if !strings.Contains(s, "\x00") {
		return s
	}
	parts := strings.Split(s, "\x00")
	vals := c.ents[rel].vals
	for i := 1; i < len(parts); i += 2 {
		k, err := strconv.Atoi(parts[i])
		if err != nil || k >= len(vals) {
			continue
		}
		if r, ok := c.eval(vals[k], 0); ok && r != "" {
			parts[i] = r
		} else {
			parts[i] = vals[k].text
		}
	}
	return strings.Join(parts, "")
}
