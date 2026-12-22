package lua

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// busted test blocks in test files (*_spec.lua, spec/, test/, tests/):
// describe, context, insulate and expose are suites; it, test and spec
// are tests; before_each, after_each, setup, teardown and their lazy_ and
// strict_ forms are setup. Each is a `test` node nested under its suite
// (`spec/cart_spec.lua::Cart.adds items`), whose callback's calls are its
// own. test_id is the titles joined by spaces, the full name busted's
// --filter matches. Plenary's test harness (Neovim) runs the same blocks.
var (
	suiteCalls = map[string]bool{"describe": true, "context": true, "insulate": true, "expose": true}
	testCalls  = map[string]bool{"it": true, "test": true, "spec": true}
	hookCalls  = map[string]bool{"before_each": true, "after_each": true, "setup": true, "teardown": true,
		"lazy_setup": true, "lazy_teardown": true, "strict_setup": true, "strict_teardown": true}
)

// testStatement records st as a test block when it is one, and reports
// whether it was. Its body is walked later, with the other bodies.
func (f *file) testStatement(st ts.Node, parent *resolve.Def, sc *scope) bool {
	if st.Kind() != "function_call" {
		return false
	}
	fn := st.ChildByField("name")
	if fn.Kind() != "identifier" || f.known(fn.Text(), sc) {
		return false
	}
	call := fn.Text()
	var kind string
	switch {
	case suiteCalls[call]:
		kind = "suite"
	case testCalls[call]:
		kind = "test"
	case hookCalls[call]:
		kind = "setup"
	default:
		return false
	}
	args := callArgs(st)
	if len(args) == 0 {
		return false
	}
	body := args[len(args)-1]
	if body.Kind() != "function_definition" {
		return false
	}
	title := call
	if kind != "setup" {
		t, ok := stringLit(args[0])
		if !ok || len(args) < 2 || strings.TrimSpace(t) == "" {
			return false
		}
		title = clipTitle(t)
	}
	member := title
	if parent != nil {
		member = strings.TrimPrefix(parent.Key, f.rel+"::") + "." + title
	}
	d := &resolve.Def{Key: f.rel + "::" + member, Kind: "test", Name: title, Qualified: title, StartLine: st.StartLine(),
		EndLine: st.EndLine(), Signature: resolve.Flatten(st.Text()[:max(0, body.StartByte()-st.StartByte())]),
		Parent: parent, SpanStart: st.StartByte(), SpanEnd: st.EndByte()}
	d.Signature = strings.TrimSuffix(strings.TrimSpace(d.Signature), ",")
	d.Attrs = map[string]any{"test_kind": kind, "test_framework": "busted"}
	if kind != "setup" {
		d.Attrs["test_id"] = testPath(d)
	}
	f.mod.Defs = append(f.mod.Defs, d)
	inner := sc.clone()
	for _, pn := range body.ChildByField("parameters").ChildrenByField("name") {
		inner.loc[pn.Text()] = nil
	}
	block := body.ChildByField("body")
	if block.IsNull() {
		return true
	}
	if kind != "suite" {
		f.later = append(f.later, func() {
			f.locals(block, inner)
			f.uses(block, d, inner)
		})
		return true
	}
	// A suite: nested blocks, hooks, and its own statements, whose locals
	// (local cart = require("cart")) its tests see.
	f.locals(block, inner)
	for _, c := range statements(block) {
		if f.testStatement(c, d, inner) {
			continue
		}
		f.later = append(f.later, func() { f.uses(c, d, inner) })
	}
	return true
}

// testPath is the titles from the outermost suite to d, joined by spaces.
func testPath(d *resolve.Def) string {
	parts := []string{d.Qualified}
	for p := d.Parent; p != nil && p.Kind == "test"; p = p.Parent {
		parts = append([]string{p.Qualified}, parts...)
	}
	return strings.Join(parts, " ")
}

// clipTitle keeps a title to one line of at most 200 characters.
func clipTitle(t string) string {
	t = strings.Join(strings.Fields(t), " ")
	if len(t) > 200 {
		t = t[:200]
	}
	return t
}
