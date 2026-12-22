package analyze

import (
	"slices"
	"strings"

	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Function summaries (FileFlow) for the source languages, by name: there
// are no types, so a name stands for one variable throughout a function,
// and a member path (self.query, this.sql) for one value.

// flowSpec is how one language's syntax shows functions, parameters,
// assignments and calls.
type flowSpec struct {
	// funcs are the function-like node kinds.
	funcs map[string]bool
	// params are a function's parameters in order, each the names it
	// binds (a destructuring pattern binds several), the receiver left
	// out.
	params func(fn ts.Node) [][]string
	// names are the kinds of a name used as a value; members the kinds of
	// a member access (a.b), whose text names a value of its own.
	names, members map[string]bool
	// notName reports a name node that names no variable: a member's
	// property, a keyword argument's name.
	notName func(n ts.Node) bool
	// inputs, when set, are the names a file's functions read input from
	// without a parameter: Flask's request.
	inputs func(root ts.Node) []string
	// assign returns an assignment's targets and values.
	assign func(n ts.Node) (to, values []ts.Node, ok bool)
	// call returns a call's callee name, the object a method is called on
	// (null for a function), and its arguments.
	call func(n ts.Node) (callee string, object ts.Node, args []ts.Node, named map[string]ts.Node, ok bool)
}

// srcFlow summarises the functions of f that hold parameters or the
// value of a finding of a reachable rule.
func srcFlow(f *srcFile, spec *flowSpec) FileFlow {
	ff := FileFlow{Path: f.rel}
	if spec == nil {
		return ff
	}
	var inputs []string
	if spec.inputs != nil {
		inputs = spec.inputs(f.root)
	}
	f.root.Walk(func(n ts.Node) bool {
		if spec.funcs[n.Kind()] {
			if fn, ok := spec.summarise(f, n, inputs); ok {
				ff.Funcs = append(ff.Funcs, fn)
			}
		}
		return true
	})
	return ff
}

func (spec *flowSpec) summarise(f *srcFile, fnNode ts.Node, inputs []string) (FuncFlow, bool) {
	fn := FuncFlow{StartLine: fnNode.StartLine(), EndLine: fnNode.EndLine()}
	derived := map[string]paramSet{}
	for i, names := range spec.params(fnNode) {
		fn.Params = append(fn.Params, strings.Join(names, ","))
		for _, n := range names {
			derived[n] |= param(i)
		}
	}
	fn.Arity = len(fn.Params)
	for _, in := range inputs {
		if _, shadowed := derived[in]; !shadowed && strings.Contains(fnNode.Text(), in) {
			derived[in] |= param(len(fn.Params))
			fn.Params = append(fn.Params, in)
		}
	}
	type sink struct {
		line int
		rule string
		at   ts.Node
	}
	var sinks []sink
	for i, o := range f.out {
		at := f.at[i]
		if slices.Contains(reachable, o.RuleID) && fnNode.StartByte() <= at.StartByte() && at.EndByte() <= fnNode.EndByte() {
			sinks = append(sinks, sink{o.StartLine, o.RuleID, at})
		}
	}
	if len(fn.Params) == 0 && len(sinks) == 0 {
		return fn, false
	}

	// keys are the names and member paths n holds, as values.
	var keys func(n ts.Node, out []string) []string
	keys = func(n ts.Node, out []string) []string {
		switch {
		case spec.names[n.Kind()] && !spec.notName(n):
			return append(out, n.Text())
		case spec.members[n.Kind()]:
			out = append(out, memberKey(n))
		}
		for _, c := range n.NamedChildren() {
			out = keys(c, out)
		}
		return out
	}
	from := func(n ts.Node) paramSet {
		var s paramSet
		for _, k := range keys(n, nil) {
			s |= derived[k]
		}
		return s
	}
	// targets are what an assignment's target writes: a name, a member
	// path, or each name a pattern binds.
	var targets func(n ts.Node, out []string) []string
	targets = func(n ts.Node, out []string) []string {
		switch {
		case spec.members[n.Kind()]:
			return append(out, memberKey(n))
		case spec.names[n.Kind()] || strings.HasSuffix(n.Kind(), "_pattern") && len(n.NamedChildren()) == 0:
			if !spec.notName(n) {
				out = append(out, n.Text())
			}
			return out
		}
		for _, c := range n.NamedChildren() {
			out = targets(c, out)
		}
		return out
	}
	type assign struct {
		to     []string
		values []ts.Node
	}
	var assigns []assign
	var calls []ts.Node
	fnNode.Walk(func(n ts.Node) bool {
		if to, values, ok := spec.assign(n); ok {
			var names []string
			for _, t := range to {
				names = targets(t, names)
			}
			if len(names) > 0 {
				assigns = append(assigns, assign{names, values})
			}
		}
		if _, obj, args, named, ok := spec.call(n); ok {
			calls = append(calls, n)
			// A method called with such a value (parts.append(name),
			// sb.append(name)) fills its object.
			callee, _, _, _, _ := spec.call(n)
			if !obj.IsNull() && (spec.names[obj.Kind()] || spec.members[obj.Kind()]) && !receiverKey(memberKey(obj)) &&
				srcFills[callee] {
				values := slices.Clone(args)
				for _, v := range named {
					values = append(values, v)
				}
				assigns = append(assigns, assign{targets(obj, nil), values})
			}
		}
		return true
	})
	for changed := true; changed; {
		changed = false
		for _, a := range assigns {
			var s paramSet
			for _, v := range a.values {
				s |= from(v)
			}
			for _, t := range a.to {
				if derived[t]|s != derived[t] {
					derived[t] |= s
					changed = true
				}
			}
		}
	}
	for _, n := range calls {
		name, _, args, named, _ := spec.call(n)
		if name == "" {
			continue
		}
		c := CallFlow{Callee: name}
		var any paramSet
		for _, a := range args {
			s := from(a)
			c.Args = append(c.Args, s)
			any |= s
		}
		for k, v := range named {
			if s := from(v); s != 0 {
				if c.Named == nil {
					c.Named = map[string]paramSet{}
				}
				c.Named[k] = s
				any |= s
			}
		}
		if any != 0 {
			fn.Calls = append(fn.Calls, c)
		}
	}
	for _, s := range sinks {
		at := s.at
		// A finding reported at a call (pickle.loads(data)) is about its
		// arguments, not the callee.
		if _, _, args, named, ok := spec.call(at); ok {
			var set paramSet
			for _, a := range args {
				set |= from(a)
			}
			for _, v := range named {
				set |= from(v)
			}
			fn.Sinks = append(fn.Sinks, SinkFlow{Line: s.line, Rule: s.rule, From: set})
			continue
		}
		fn.Sinks = append(fn.Sinks, SinkFlow{Line: s.line, Rule: s.rule, From: from(at)})
	}
	return fn, true
}

// srcFills are the methods whose arguments become part of their object:
// a list's, set's or map's additions and a builder's or stream's writes.
// Others (a session's, a client's) leave the object as it was.
var srcFills = map[string]bool{"append": true, "extend": true, "insert": true, "add": true, "addAll": true,
	"update": true, "push": true, "unshift": true, "set": true, "put": true, "putAll": true, "write": true,
	"print": true, "println": true, "printf": true, "format": true}

// receiverKey reports the receiver (self, cls) or a member of it, which
// a call's arguments do not fill: the object's other members would all
// seem to derive from them.
func receiverKey(k string) bool {
	root, _, _ := strings.Cut(k, ".")
	return root == "self" || root == "cls" || root == "this"
}

// memberKey is a member access's text without spaces or line breaks.
func memberKey(n ts.Node) string {
	return strings.Join(strings.Fields(n.Text()), "")
}

// argNodes are an argument list's named children, comments left out.
func argNodes(list ts.Node) []ts.Node {
	if list.IsNull() {
		return nil
	}
	return slices.DeleteFunc(list.NamedChildren(), func(c ts.Node) bool { return strings.Contains(c.Kind(), "comment") })
}

// paramNames are the names a parameter node binds: every name in it, but
// not its type or default value.
func paramNames(n ts.Node, names map[string]bool, skipFields ...string) []string {
	var out []string
	var walk func(n ts.Node)
	walk = func(n ts.Node) {
		if slices.Contains(skipFields, n.Field()) {
			return
		}
		if names[n.Kind()] {
			out = append(out, n.Text())
			return
		}
		for _, c := range n.NamedChildren() {
			walk(c)
		}
	}
	walk(n)
	return out
}

var pyFlow = &flowSpec{
	funcs: map[string]bool{"function_definition": true, "lambda": true},
	params: func(fn ts.Node) [][]string {
		var out [][]string
		list := fn.ChildByField("parameters")
		for _, p := range argNodes(list) {
			if names := paramNames(p, map[string]bool{"identifier": true}, "type", "value"); len(names) > 0 {
				out = append(out, names)
			}
		}
		if fn.Kind() == "function_definition" && pyMethod(fn) && len(out) > 0 {
			out = out[1:] // self or cls
		}
		return out
	},
	inputs:  pyInputs,
	names:   map[string]bool{"identifier": true},
	members: map[string]bool{"attribute": true},
	notName: func(n ts.Node) bool {
		f := n.Field()
		return f == "attribute" || f == "name" && n.Parent().Kind() == "keyword_argument"
	},
	assign: func(n ts.Node) ([]ts.Node, []ts.Node, bool) {
		switch n.Kind() {
		case "assignment", "augmented_assignment":
			if r := n.ChildByField("right"); !r.IsNull() {
				return []ts.Node{n.ChildByField("left")}, []ts.Node{r}, true
			}
		case "for_statement", "for_in_clause":
			return []ts.Node{n.ChildByField("left")}, []ts.Node{n.ChildByField("right")}, true
		case "named_expression":
			return []ts.Node{n.ChildByField("name")}, []ts.Node{n.ChildByField("value")}, true
		case "as_pattern":
			if t := n.ChildByField("alias"); !t.IsNull() {
				return []ts.Node{t}, n.NamedChildren()[:1], true
			}
		}
		return nil, nil, false
	},
	call: func(n ts.Node) (string, ts.Node, []ts.Node, map[string]ts.Node, bool) {
		if n.Kind() != "call" {
			return "", ts.Node{}, nil, nil, false
		}
		var name string
		var obj ts.Node
		switch fn := n.ChildByField("function"); fn.Kind() {
		case "identifier":
			name = fn.Text()
		case "attribute":
			name, obj = fn.ChildByField("attribute").Text(), fn.ChildByField("object")
		}
		var args []ts.Node
		named := map[string]ts.Node{}
		for _, a := range argNodes(n.ChildByField("arguments")) {
			if a.Kind() == "keyword_argument" {
				named[a.ChildByField("name").Text()] = a.ChildByField("value")
				continue
			}
			args = append(args, a)
		}
		return name, obj, args, named, true
	},
}

// pyInputs are the request globals a module imports: request from flask
// or quart, as written or under its alias.
func pyInputs(root ts.Node) []string {
	var out []string
	for _, st := range root.NamedChildren() {
		if st.Kind() != "import_from_statement" {
			continue
		}
		if mod := st.ChildByField("module_name").Text(); mod != "flask" && mod != "quart" {
			continue
		}
		for _, n := range st.ChildrenByField("name") {
			switch {
			case n.Kind() == "dotted_name" && n.Text() == "request":
				out = append(out, "request")
			case n.Kind() == "aliased_import" && n.ChildByField("name").Text() == "request":
				out = append(out, n.ChildByField("alias").Text())
			}
		}
	}
	return out
}

// pyMethod reports a def in a class body that is not a staticmethod.
func pyMethod(fn ts.Node) bool {
	p := fn.Parent()
	if p.Kind() == "decorated_definition" {
		for _, d := range p.NamedChildren() {
			if d.Kind() == "decorator" && strings.Contains(d.Text(), "staticmethod") {
				return false
			}
		}
		p = p.Parent()
	}
	return p.Kind() == "block" && p.Parent().Kind() == "class_definition"
}

var jsNames = map[string]bool{"identifier": true, "shorthand_property_identifier": true,
	"shorthand_property_identifier_pattern": true}

var jsFlow = &flowSpec{
	funcs: map[string]bool{"function_declaration": true, "function_expression": true, "function": true,
		"arrow_function": true, "method_definition": true, "generator_function_declaration": true,
		"generator_function": true},
	params: func(fn ts.Node) [][]string {
		if p := fn.ChildByField("parameter"); !p.IsNull() {
			return [][]string{{p.Text()}}
		}
		var out [][]string
		for _, p := range argNodes(fn.ChildByField("parameters")) {
			if names := paramNames(p, jsNames, "type", "value", "right"); len(names) > 0 {
				out = append(out, names)
			}
		}
		return out
	},
	names:   jsNames,
	members: map[string]bool{"member_expression": true},
	notName: func(n ts.Node) bool { return false },
	assign: func(n ts.Node) ([]ts.Node, []ts.Node, bool) {
		switch n.Kind() {
		case "variable_declarator":
			if v := n.ChildByField("value"); !v.IsNull() {
				return []ts.Node{n.ChildByField("name")}, []ts.Node{v}, true
			}
		case "assignment_expression", "augmented_assignment_expression", "for_in_statement":
			return []ts.Node{n.ChildByField("left")}, []ts.Node{n.ChildByField("right")}, true
		}
		return nil, nil, false
	},
	call: func(n ts.Node) (string, ts.Node, []ts.Node, map[string]ts.Node, bool) {
		if n.Kind() != "call_expression" && n.Kind() != "new_expression" {
			return "", ts.Node{}, nil, nil, false
		}
		var name string
		var obj ts.Node
		fn := n.ChildByField("function")
		if fn.IsNull() {
			fn = n.ChildByField("constructor")
		}
		switch fn.Kind() {
		case "identifier":
			name = fn.Text()
		case "member_expression":
			name, obj = fn.ChildByField("property").Text(), fn.ChildByField("object")
		}
		if n.Kind() == "new_expression" {
			obj = ts.Node{}
		}
		return name, obj, argNodes(n.ChildByField("arguments")), nil, true
	},
}

var javaFlow = &flowSpec{
	funcs: map[string]bool{"method_declaration": true, "constructor_declaration": true, "lambda_expression": true},
	params: func(fn ts.Node) [][]string {
		ps := fn.ChildByField("parameters")
		if ps.Kind() == "identifier" {
			return [][]string{{ps.Text()}}
		}
		var out [][]string
		for _, p := range argNodes(ps) {
			switch p.Kind() {
			case "formal_parameter", "spread_parameter":
				if names := paramNames(p, map[string]bool{"identifier": true}, "type", "dimensions"); len(names) > 0 {
					out = append(out, names[len(names)-1:])
				}
			case "identifier":
				out = append(out, []string{p.Text()})
			}
		}
		return out
	},
	names:   map[string]bool{"identifier": true},
	members: map[string]bool{"field_access": true},
	notName: func(n ts.Node) bool {
		return n.Field() == "field" || n.Field() == "name" && n.Parent().Kind() == "method_invocation"
	},
	assign: func(n ts.Node) ([]ts.Node, []ts.Node, bool) {
		switch n.Kind() {
		case "variable_declarator":
			if v := n.ChildByField("value"); !v.IsNull() {
				return []ts.Node{n.ChildByField("name")}, []ts.Node{v}, true
			}
		case "assignment_expression":
			return []ts.Node{n.ChildByField("left")}, []ts.Node{n.ChildByField("right")}, true
		case "enhanced_for_statement":
			return []ts.Node{n.ChildByField("name")}, []ts.Node{n.ChildByField("value")}, true
		}
		return nil, nil, false
	},
	call: func(n ts.Node) (string, ts.Node, []ts.Node, map[string]ts.Node, bool) {
		if n.Kind() != "method_invocation" {
			return "", ts.Node{}, nil, nil, false
		}
		return n.ChildByField("name").Text(), n.ChildByField("object"), argNodes(n.ChildByField("arguments")), nil, true
	},
}

var kotlinFlow = &flowSpec{
	funcs: map[string]bool{"function_declaration": true, "lambda_literal": true, "anonymous_function": true},
	params: func(fn ts.Node) [][]string {
		var out [][]string
		fn.Walk(func(n ts.Node) bool {
			switch n.Kind() {
			case "function_value_parameters", "lambda_parameters":
				for _, p := range argNodes(n) {
					switch p.Kind() {
					case "parameter", "variable_declaration":
						if id := p.ChildOfKind("simple_identifier"); !id.IsNull() {
							out = append(out, []string{id.Text()})
						}
					case "function_value_parameter":
						if id := p.ChildOfKind("parameter").ChildOfKind("simple_identifier"); !id.IsNull() {
							out = append(out, []string{id.Text()})
						}
					}
				}
				return false
			case "function_body", "statements":
				return false
			}
			return n.StartByte() == fn.StartByte() && n.Kind() == fn.Kind() || !kotlinFlowFuncs[n.Kind()]
		})
		return out
	},
	names:   map[string]bool{"simple_identifier": true},
	members: map[string]bool{"navigation_expression": true},
	notName: func(n ts.Node) bool {
		switch p := n.Parent(); p.Kind() {
		case "navigation_suffix":
			return true
		case "value_argument":
			// f(k = v): the first of two is the argument's name.
			kids := p.NamedChildren()
			return len(kids) >= 2 && kids[0].StartByte() == n.StartByte()
		}
		return false
	},
	assign: func(n ts.Node) ([]ts.Node, []ts.Node, bool) {
		switch n.Kind() {
		case "property_declaration", "for_statement":
			var to, values []ts.Node
			for _, c := range n.NamedChildren() {
				switch c.Kind() {
				case "variable_declaration", "multi_variable_declaration":
					to = append(to, kidsOfKind(c, "simple_identifier")...)
					for _, v := range kidsOfKind(c, "variable_declaration") {
						to = append(to, kidsOfKind(v, "simple_identifier")...)
					}
				case "type_identifier", "user_type", "modifiers", "control_structure_body":
				default:
					values = append(values, c)
				}
			}
			return to, values, len(to) > 0 && len(values) > 0
		case "assignment":
			kids := n.NamedChildren()
			if len(kids) >= 2 {
				return kids[:1], kids[len(kids)-1:], true
			}
		}
		return nil, nil, false
	},
	call: func(n ts.Node) (string, ts.Node, []ts.Node, map[string]ts.Node, bool) {
		if n.Kind() != "call_expression" {
			return "", ts.Node{}, nil, nil, false
		}
		kids := n.NamedChildren()
		if len(kids) < 2 {
			return "", ts.Node{}, nil, nil, false
		}
		var name string
		var obj ts.Node
		switch callee := kids[0]; callee.Kind() {
		case "simple_identifier":
			name = callee.Text()
		case "navigation_expression":
			parts := callee.NamedChildren()
			if suf := parts[len(parts)-1]; suf.Kind() == "navigation_suffix" {
				name = suf.ChildOfKind("simple_identifier").Text()
				obj = parts[0]
			}
		}
		var args []ts.Node
		named := map[string]ts.Node{}
		for _, a := range argNodes(kids[len(kids)-1].ChildOfKind("value_arguments")) {
			vals := slices.DeleteFunc(a.NamedChildren(), func(c ts.Node) bool { return strings.Contains(c.Kind(), "comment") })
			if len(vals) == 0 {
				continue
			}
			if len(vals) >= 2 && vals[0].Kind() == "simple_identifier" {
				named[vals[0].Text()] = vals[len(vals)-1]
				continue
			}
			args = append(args, vals[len(vals)-1])
		}
		return name, obj, args, named, true
	},
}

var kotlinFlowFuncs = map[string]bool{"lambda_literal": true, "anonymous_function": true, "function_declaration": true}

// kidsOfKind are n's named children of kind.
func kidsOfKind(n ts.Node, kind string) []ts.Node {
	return slices.DeleteFunc(n.NamedChildren(), func(c ts.Node) bool { return c.Kind() != kind })
}
