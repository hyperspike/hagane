package java

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// testFunction marks d, function n, when its annotations make it a JUnit
// or TestNG test or setup, as Java's testMethod does. test_id is
// pkg.Class#name, the name without backticks (`adds items`), as Gradle's
// --tests selects it.
func (f *kfile) testFunction(n ts.Node, d *resolve.Def) {
	kind := ""
	for _, a := range ktAnnotationNames(n) {
		switch {
		case javaTests[a]:
			kind = "test"
		case javaSetup[a] && kind == "":
			kind = "setup"
		}
	}
	if kind == "" || d.Parent == nil {
		return
	}
	if d.Attrs == nil {
		d.Attrs = map[string]any{}
	}
	d.Attrs["test_kind"] = kind
	if fw := frameworkOf(f.r.imports); fw != "" {
		d.Attrs["test_framework"] = fw
	}
	if kind == "test" {
		d.Attrs["test_id"] = javaTestID(f.pkg, d)
	}
}

// kotest specs: a class extending FunSpec, StringSpec, DescribeSpec,
// ShouldSpec, BehaviorSpec, WordSpec, FreeSpec, FeatureSpec or ExpectSpec
// declares its tests in the lambda it passes its superclass, or in init
// blocks. Each container and test is a `test` node nested under the spec
// (com.shop.CartSpec.cart.adds items), whose lambda's calls are its own:
//
//   - containers: context, describe, given, when, and, feature (and their
//     x- forms, and BehaviorSpec's capitalised ones); FreeSpec's "x" - { }
//     and WordSpec's "x" should { };
//   - tests: test, it, should, then, scenario and expect, and a string
//     with a lambda ("adds items" { }) in StringSpec, FreeSpec and
//     WordSpec;
//   - hooks: beforeTest, afterEach, beforeSpec and the like are setup.
//
// test_id is the spec's qualified name and the titles, joined by " -- "
// as kotest prints a test's path. AnnotationSpec's @Test functions are
// marked as JUnit's are, with framework kotest.
var (
	kotestSpecs = map[string]bool{"FunSpec": true, "StringSpec": true, "DescribeSpec": true, "ShouldSpec": true,
		"BehaviorSpec": true, "WordSpec": true, "FreeSpec": true, "FeatureSpec": true, "ExpectSpec": true}
	kotestSuites = map[string]bool{"context": true, "xcontext": true, "describe": true, "xdescribe": true,
		"given": true, "Given": true, "xgiven": true, "xGiven": true, "when": true, "When": true, "xwhen": true, "xWhen": true,
		"and": true, "And": true, "feature": true, "xfeature": true}
	kotestTests = map[string]bool{"test": true, "xtest": true, "it": true, "xit": true, "should": true, "xshould": true,
		"then": true, "Then": true, "xthen": true, "xThen": true, "scenario": true, "xscenario": true,
		"expect": true, "xexpect": true}
	kotestHooks = map[string]bool{"beforeTest": true, "afterTest": true, "beforeEach": true, "afterEach": true,
		"beforeSpec": true, "afterSpec": true, "beforeContainer": true, "afterContainer": true, "beforeAny": true,
		"afterAny": true, "beforeInvocation": true, "afterInvocation": true}
)

// kotestSpec reports whether a supertype names a kotest spec style.
func kotestSpec(p []string) bool { return len(p) > 0 && kotestSpecs[p[len(p)-1]] }

// kotestBlock records the containers, tests and hooks among a spec's (or
// a container's) statements; other statements are parent's uses.
// loc are the enclosing blocks' locals, which nested tests see.
func (f *kfile) kotestBlock(body ts.Node, spec, parent *resolve.Def, loc map[string][]string) {
	stmts := body
	if body.Kind() == "lambda_literal" || body.Kind() == "annotated_lambda" || body.Kind() == "anonymous_initializer" {
		stmts = body.ChildOfKind("statements")
		if body.Kind() == "annotated_lambda" {
			stmts = body.ChildOfKind("lambda_literal").ChildOfKind("statements")
		}
	}
	loc = merged(loc, f.ktLocals(stmts))
	for _, st := range stmts.NamedChildren() {
		if !f.kotestStatement(st, spec, parent, loc) {
			f.uses(st, parent, loc, nil)
		}
	}
}

// kotestStatement records st when it declares a container, test or hook,
// and reports whether it did.
func (f *kfile) kotestStatement(st ts.Node, spec, parent *resolve.Def, loc map[string][]string) bool {
	var kind, title string
	var lambda ts.Node
	kids := st.NamedChildren()
	switch st.Kind() {
	case "call_expression":
		callee, args, lam := callParts(st)
		if lam.IsNull() {
			return false
		}
		lambda = lam
		switch callee.Kind() {
		case "string_literal":
			// "adds items" { }
			t, ok := ktString(callee)
			if !ok {
				return false
			}
			kind, title = "test", t
		case "simple_identifier":
			name := ktName(callee)
			switch {
			case kotestHooks[name]:
				kind, title = "setup", name
			case kotestSuites[name] || kotestTests[name]:
				if len(args) == 0 {
					return false
				}
				t, ok := ktString(args[0])
				if !ok {
					return false
				}
				kind, title = "test", t
				if kotestSuites[name] {
					kind = "suite"
				}
			default:
				return false
			}
		default:
			return false
		}
	case "additive_expression", "infix_expression":
		// FreeSpec's "x" - { }, WordSpec's "x" should { }.
		if len(kids) < 2 || kids[len(kids)-1].Kind() != "lambda_literal" {
			return false
		}
		t, ok := ktString(kids[0])
		if !ok {
			return false
		}
		if st.Kind() == "infix_expression" {
			if len(kids) != 3 || kids[1].Kind() != "simple_identifier" {
				return false
			}
			switch ktName(kids[1]) {
			case "should", "When", "when", "Should":
			default:
				return false
			}
		} else if !strings.Contains(st.Text()[kids[0].EndByte()-st.StartByte():kids[1].StartByte()-st.StartByte()], "-") {
			return false
		}
		kind, title, lambda = "suite", t, kids[len(kids)-1]
	default:
		return false
	}
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return false
	}
	if len(title) > 200 {
		title = title[:200]
	}
	d := &resolve.Def{Key: parent.Key + "." + title, Kind: "test", Name: title, Qualified: title,
		StartLine: st.StartLine(), EndLine: st.EndLine(), Parent: parent, SpanStart: st.StartByte(), SpanEnd: st.EndByte()}
	if lambda.StartByte() > st.StartByte() {
		d.Signature = resolve.Flatten(strings.TrimSpace(st.Text()[:lambda.StartByte()-st.StartByte()]))
	}
	d.Attrs = map[string]any{"test_kind": kind, "test_framework": "kotest"}
	if kind != "setup" {
		var path []string
		for p := d; p != nil && p != spec; p = p.Parent {
			path = append([]string{p.Name}, path...)
		}
		d.Attrs["test_id"] = spec.Qualified + " -- " + strings.Join(path, " -- ")
	}
	f.r.mod.Defs = append(f.r.mod.Defs, d)
	if kind == "suite" {
		f.kotestBlock(lambda, spec, d, loc)
	} else {
		f.uses(lambda, d, merged(loc, f.ktLocals(lambda)), nil)
	}
	return true
}

// merged is outer's locals with inner's over them, copied.
func merged(outer, inner map[string][]string) map[string][]string {
	out := make(map[string][]string, len(outer)+len(inner))
	for k, v := range outer {
		out[k] = v
	}
	for k, v := range inner {
		out[k] = v
	}
	return out
}
