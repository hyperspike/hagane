package typescript

import (
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Vue's options API. A component's default export is an options object
// (export default { ... }, or wrapped in defineComponent, Vue.extend or
// defineNuxtComponent). Its members become declarations of the component
// node (vue.go), so this.add() inside them and add() in an options-API
// template resolve to them:
//
//   - methods and computed entries, lifecycle hooks and other function
//     options (mounted, setup) are methods (`CartItem.vue::CartItem.add`);
//   - props, inject and the keys of the object data() returns are fields.
//
// Everything else in the object (components, watch, emits, mixins) stays
// uses of the component.

var componentWrappers = map[string]bool{"defineComponent": true, "Vue.extend": true, "defineNuxtComponent": true}

// vueOptions handles a component's default export when it is an options
// object, and reports whether it was one.
func (f *file) vueOptions(v ts.Node) bool {
	comp := f.compDef
	if comp == nil {
		return false
	}
	obj := v
	if v.Kind() == "call_expression" && componentWrappers[v.ChildByField("function").Text()] {
		args := v.ChildByField("arguments").NamedChildren()
		if len(args) == 0 {
			return false
		}
		obj = args[0]
		for _, a := range args[1:] {
			f.uses(a, comp)
		}
	}
	if obj.Kind() != "object" {
		return false
	}
	for _, e := range obj.NamedChildren() {
		switch e.Kind() {
		case "method_definition":
			if memberName(e.ChildByField("name")) == "data" {
				f.optionData(e, e, comp)
			} else {
				f.optionMethod(e, comp)
			}
		case "pair":
			value := e.ChildByField("value")
			switch memberName(e.ChildByField("key")) {
			case "methods", "computed":
				f.optionMethods(value, comp)
			case "props", "inject":
				f.optionFields(value, comp)
			case "data":
				f.optionData(e, value, comp)
			default:
				if isFunction(value) && memberName(e.ChildByField("key")) != "" {
					f.optionMethod(e, comp)
				} else {
					f.uses(value, comp)
				}
			}
		case "comment":
		default:
			f.uses(e, comp)
		}
	}
	return true
}

func isFunction(n ts.Node) bool {
	switch n.Kind() {
	case "function_expression", "function", "arrow_function", "generator_function":
		return true
	}
	return false
}

// optionMethod records one method: a method_definition (add() {...}) or a
// pair whose value is a function (add: function () {...}, add: () => ...).
// A computed entry with get and set ({ get() {...}, set(v) {...} }) is one
// method too.
func (f *file) optionMethod(n ts.Node, comp *resolve.Def) {
	var name string
	fn := n
	switch n.Kind() {
	case "method_definition":
		name = memberName(n.ChildByField("name"))
	case "pair":
		name = memberName(n.ChildByField("key"))
		fn = n.ChildByField("value")
	}
	d := f.def(n, n, comp, "method", name)
	if d == nil {
		f.uses(fn, comp)
		return
	}
	// Reached through the component only (this, its template), never by
	// a method-name match from another file (wrapper.attributes() in a
	// test must not land on a computed named attributes).
	d.FilePrivate = true
	if isFunction(fn) || fn.Kind() == "method_definition" {
		d.Signature = header(n, fn.ChildByField("body"))
	} else {
		d.Signature = name
	}
	f.uses(fn, d)
	f.optionMembers[name] = true
}

// optionMethods records the entries of a methods or computed object.
func (f *file) optionMethods(obj ts.Node, comp *resolve.Def) {
	if obj.Kind() != "object" {
		f.uses(obj, comp)
		return
	}
	for _, e := range obj.NamedChildren() {
		switch {
		case e.Kind() == "method_definition":
			f.optionMethod(e, comp)
		case e.Kind() == "pair" && memberName(e.ChildByField("key")) != "":
			f.optionMethod(e, comp)
		case e.Kind() == "comment":
		default:
			// ...mapGetters([...]) and the like
			f.uses(e, comp)
		}
	}
}

// optionFields records props or inject: an array of names, or an object
// keyed by them (whose values, types and defaults, are uses).
func (f *file) optionFields(v ts.Node, comp *resolve.Def) {
	switch v.Kind() {
	case "array":
		for _, s := range v.NamedChildren() {
			if name := unquote(s); name != "" {
				f.optionField(s, name, comp)
			}
		}
	case "object":
		for _, e := range v.NamedChildren() {
			switch e.Kind() {
			case "pair":
				if name := memberName(e.ChildByField("key")); name != "" {
					d := f.optionField(e, name, comp)
					if d != nil {
						f.uses(e.ChildByField("value"), d)
					}
				}
			case "shorthand_property_identifier":
				f.optionField(e, e.Text(), comp)
			case "comment":
			default:
				f.uses(e, comp)
			}
		}
	default:
		f.uses(v, comp)
	}
}

func (f *file) optionField(n ts.Node, name string, comp *resolve.Def) *resolve.Def {
	d := f.def(n, n, comp, resolve.FieldKind, name)
	if d != nil {
		d.FilePrivate = true
		f.optionMembers[name] = true
	}
	return d
}

// optionData records the keys of the object data() returns, as fields; the
// function itself is a method, so this.x inside it resolves.
func (f *file) optionData(e, value ts.Node, comp *resolve.Def) {
	fn := value
	if e.Kind() == "method_definition" {
		fn = e
	}
	if !isFunction(fn) && fn.Kind() != "method_definition" {
		f.uses(value, comp)
		return
	}
	f.optionMethod(e, comp)
	body := fn.ChildByField("body")
	var objs []ts.Node
	if body.Kind() == "parenthesized_expression" || body.Kind() == "object" {
		// data: () => ({ ... })
		for x := body; !x.IsNull(); x = x.NamedChildren()[0] {
			if x.Kind() == "object" {
				objs = append(objs, x)
				break
			}
			if x.Kind() != "parenthesized_expression" || len(x.NamedChildren()) == 0 {
				break
			}
		}
	} else {
		body.Walk(func(n ts.Node) bool {
			if isFunction(n) && n.StartByte() != fn.StartByte() {
				return false // a nested function's returns are its own
			}
			if n.Kind() == "return_statement" {
				for _, c := range n.NamedChildren() {
					if c.Kind() == "object" {
						objs = append(objs, c)
					}
				}
			}
			return true
		})
	}
	for _, o := range objs {
		for _, p := range o.NamedChildren() {
			switch p.Kind() {
			case "pair":
				if name := memberName(p.ChildByField("key")); name != "" {
					f.optionField(p, name, comp)
				}
			case "shorthand_property_identifier":
				f.optionField(p, p.Text(), comp)
			}
		}
	}
}
