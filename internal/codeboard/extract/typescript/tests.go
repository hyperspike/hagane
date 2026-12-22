package typescript

import (
	"path"
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Test blocks in JavaScript and TypeScript test files, as Jest, Vitest,
// Mocha, Playwright and node:test write them. They are calls, not
// declarations, so each becomes a `test` node:
//
//   - describe/suite/context(title, fn) is a suite (test_kind "suite"),
//     it/test/specify(title, fn) a test, and beforeEach, afterEach,
//     beforeAll, afterAll, before and after setup. Variants count too:
//     .only, .skip, .todo, .concurrent, .each(table)(title, fn), and
//     Playwright's test.describe and test.beforeEach.
//   - A test nests under its suite (`file::Cart.adds items`), and the
//     calls in its callback are its own, so it links to what it exercises.
//   - test_id is the titles joined by spaces, what Jest's and Vitest's -t
//     and Mocha's -g match. test_framework comes from the file's imports
//     (vitest, @playwright/test, @jest/globals, node:test, mocha), or a
//     jest. call; without either it is left out.

var (
	suiteCalls = map[string]bool{"describe": true, "suite": true, "context": true}
	testCalls  = map[string]bool{"it": true, "test": true, "specify": true}
	hookCalls  = map[string]bool{"beforeEach": true, "afterEach": true, "beforeAll": true, "afterAll": true, "before": true, "after": true}
	modifiers  = map[string]bool{"only": true, "skip": true, "todo": true, "concurrent": true, "sequential": true, "fails": true, "serial": true, "parallel": true, "fixme": true}
	frameworks = []struct{ module, name string }{
		{"vitest", "vitest"}, {"@playwright/test", "playwright"}, {"@jest/globals", "jest"}, {"node:test", "node"}, {"mocha", "mocha"},
	}
	jestCall = regexp.MustCompile(`\bjest\.(?:fn|mock|spyOn|useFakeTimers)\b`)
)

// testFramework is the framework a test file's imports or calls name.
func testFramework(src string, imports []string) string {
	for _, fw := range frameworks {
		for _, im := range imports {
			if im == fw.module {
				return fw.name
			}
		}
	}
	if jestCall.MatchString(src) {
		return "jest"
	}
	return ""
}

// testCallKind classifies a call's callee: "suite", "test", "setup" or "".
// The callee may be a chain (describe.only, test.describe.parallel) or,
// for .each, a call itself (describe.each(rows)).
func testCallKind(fn ts.Node) string {
	if fn.Kind() == "call_expression" {
		inner := fn.ChildByField("function")
		if inner.Kind() == "member_expression" && inner.ChildByField("property").Text() == "each" {
			return testCallKind(inner.ChildByField("object"))
		}
		return ""
	}
	p := callee(fn)
	if len(p) == 0 {
		return ""
	}
	// test.describe(...) and test.beforeEach(...) (Playwright): the last
	// non-modifier segment decides.
	for len(p) > 1 && modifiers[p[len(p)-1]] {
		p = p[:len(p)-1]
	}
	if len(p) > 2 || len(p) == 2 && p[0] != "test" {
		return ""
	}
	last := p[len(p)-1]
	switch {
	case suiteCalls[last]:
		return "suite"
	case testCalls[last]:
		return "test"
	case hookCalls[last]:
		return "setup"
	}
	return ""
}

// testTitle is a literal title: a string, or a template literal without
// substitutions; ok is false for anything computed.
func testTitle(n ts.Node) (string, bool) {
	switch n.Kind() {
	case "string":
		return unquote(n), true
	case "template_string":
		for _, c := range n.NamedChildren() {
			if c.Kind() == "template_substitution" {
				return "", false
			}
		}
		return strings.Trim(n.Text(), "`"), true
	}
	return "", false
}

// callback is a call's last function argument.
func callback(args []ts.Node) ts.Node {
	for i := len(args) - 1; i >= 0; i-- {
		switch args[i].Kind() {
		case "arrow_function", "function_expression", "function":
			return args[i]
		}
	}
	return ts.Node{}
}

// testStatement records st as a test block when it is one, and reports
// whether it was.
func (f *file) testStatement(st ts.Node, scope *resolve.Def) bool {
	if !f.mod.Test {
		return false
	}
	xs := st.NamedChildren()
	if len(xs) != 1 {
		return false
	}
	call := xs[0]
	if call.Kind() == "await_expression" && len(call.NamedChildren()) == 1 {
		call = call.NamedChildren()[0]
	}
	if call.Kind() != "call_expression" {
		return false
	}
	kind := testCallKind(call.ChildByField("function"))
	if kind == "" {
		return false
	}
	args := call.ChildByField("arguments").NamedChildren()
	body := callback(args)
	if body.IsNull() {
		return false
	}
	var title string
	if kind == "setup" {
		p := callee(call.ChildByField("function"))
		title = p[len(p)-1]
	} else {
		t, ok := "", false
		if len(args) > 0 {
			t, ok = testTitle(args[0])
		}
		if !ok || strings.TrimSpace(t) == "" {
			return false
		}
		title = clipTitle(t)
	}
	d := f.def(call, st, scope, "test", title)
	if d == nil {
		return false
	}
	d.Qualified = title
	d.Attrs = map[string]any{"test_kind": kind}
	if fw := f.testFramework(); fw != "" {
		d.Attrs["test_framework"] = fw
	}
	if kind != "setup" {
		d.Attrs["test_id"] = testPath(d)
	}
	// The other arguments (titles, tables, options) are the test's uses.
	for _, a := range args {
		if a.StartByte() != body.StartByte() {
			f.uses(a, d)
		}
	}
	if fn := call.ChildByField("function"); fn.Kind() == "call_expression" {
		f.uses(fn.ChildByField("arguments"), d) // .each(table)
	}
	block := body.ChildByField("body")
	f.uses(body.ChildByField("parameters"), d)
	if kind == "suite" && block.Kind() == "statement_block" {
		// A suite's statements: nested blocks, hooks, and its own uses.
		for _, c := range block.NamedChildren() {
			if c.Kind() == "expression_statement" && f.testStatement(c, d) {
				continue
			}
			f.statementIn(c, d)
		}
		return true
	}
	f.uses(block, d)
	return true
}

// statementIn handles a statement inside a suite's callback: declarations
// stay the suite's uses rather than module declarations.
func (f *file) statementIn(st ts.Node, suite *resolve.Def) {
	f.uses(st, suite)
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

// testFramework is this file's test framework, found once.
func (f *file) testFramework() string {
	if f.framework == nil {
		var imports []string
		for _, st := range f.tree.Root().NamedChildren() {
			if st.Kind() == "import_statement" {
				imports = append(imports, unquote(st.ChildByField("source")))
			}
		}
		fw := testFramework(string(f.tree.Source()), imports)
		f.framework = &fw
	}
	return *f.framework
}

// Test runner configuration: jest.config.*, vitest.config.*,
// vitest.workspace.*, vite.config.* (its test block) and playwright.config.*
// reference the files they name as setup: setupFiles,
// setupFilesAfterEach, setupFilesAfterEnv, globalSetup, globalTeardown and
// snapshotSerializers. Paths are relative to the config, with <rootDir>
// the config's directory; module names that resolve (an installed
// package) are left out.

var (
	testConfigName = regexp.MustCompile(`^(?:jest|vitest|vite|playwright)\.(?:config|workspace)\.[cm]?[jt]s$`)
	testConfigKeys = map[string]bool{"setupFiles": true, "setupFilesAfterEach": true, "setupFilesAfterEnv": true,
		"globalSetup": true, "globalTeardown": true, "snapshotSerializers": true}
)

func (f *file) testConfig(root ts.Node) {
	if !testConfigName.MatchString(path.Base(f.rel)) {
		return
	}
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "pair" || !testConfigKeys[memberName(n.ChildByField("key"))] {
			return true
		}
		v := n.ChildByField("value")
		vals := []ts.Node{v}
		if v.Kind() == "array" {
			vals = v.NamedChildren()
		}
		for _, s := range vals {
			spec, ok := testTitle(s)
			if !ok {
				continue
			}
			spec = strings.TrimPrefix(spec, "<rootDir>/")
			if !strings.HasPrefix(spec, ".") && !strings.Contains(spec, "/") {
				continue // a package name
			}
			if !strings.HasPrefix(spec, ".") {
				spec = "./" + spec
			}
			if target := f.r.resolve(f.rel, spec); target != "" {
				f.refs = append(f.refs, extract.Ref{Src: f.rel, Kind: "references", Line: s.StartLine(), Path: target})
			}
		}
		return false
	})
}
