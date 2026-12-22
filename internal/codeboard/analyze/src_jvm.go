package analyze

import (
	"fmt"
	"path"
	"slices"
	"strings"

	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Java and Kotlin rules.

func jvmTest(rel string) bool {
	r := "/" + rel
	for _, d := range []string{"/src/test/", "/src/androidTest/", "/src/testFixtures/", "/src/integrationTest/", "/test/",
		"/tests/"} {
		if strings.Contains(r, d) {
			return true
		}
	}
	b := strings.TrimSuffix(strings.TrimSuffix(path.Base(rel), path.Ext(rel)), ".gradle")
	return strings.HasSuffix(b, "Test") || strings.HasSuffix(b, "Tests") || strings.HasSuffix(b, "IT") ||
		strings.HasSuffix(b, "Spec")
}

// jvmSQLMethods take a SQL (or JPQL) statement as their first argument:
// JDBC's Statement and Connection, JPA's EntityManager and Spring's
// JdbcTemplate.
var jvmSQLMethods = map[string]bool{"executeQuery": true, "execute": true, "executeUpdate": true,
	"executeLargeUpdate": true, "addBatch": true, "prepareStatement": true, "prepareCall": true, "createQuery": true,
	"createNativeQuery": true, "query": true, "queryForObject": true, "queryForList": true, "queryForMap": true,
	"update": true, "batchUpdate": true}

// hostnameVerifierSetters take a HostnameVerifier.
var hostnameVerifierSetters = map[string]bool{"setHostnameVerifier": true, "setDefaultHostnameVerifier": true,
	"hostnameVerifier": true, "setSSLHostnameVerifier": true}

const (
	msgTrustEmpty = "checkServerTrusted does nothing, so every server certificate is trusted: anyone on the path can " +
		"impersonate the server"
	msgVerifyTrue = "the HostnameVerifier accepts every host name: a certificate for any host is accepted, so anyone on " +
		"the path can impersonate the server"
)

func onlyComments(nodes []ts.Node) bool {
	return !slices.ContainsFunc(nodes, func(c ts.Node) bool { return !strings.Contains(c.Kind(), "comment") })
}

func checkJava(f *srcFile) {
	f.root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "method_invocation":
			name := n.ChildByField("name").Text()
			args := operands(n.ChildByField("arguments"))
			if len(args) == 0 {
				return true
			}
			obj := n.ChildByField("object")
			switch {
			case name == "exec" && obj.Kind() == "method_invocation" && obj.ChildByField("name").Text() == "getRuntime":
				if javaBuilt(args[0]) {
					f.report(args[0], ruleShell, fmt.Sprintf(msgShell, "Runtime.exec"))
				}
			case jvmSQLMethods[name]:
				if javaBuilt(args[0]) && readsAsSQLText(args[0]) {
					f.report(args[0], ruleSQL, fmt.Sprintf(msgSQL, name))
				}
			case hostnameVerifierSetters[name]:
				if javaTrueLambda(args[0]) {
					f.report(args[0], ruleTLS, msgVerifyTrue)
				}
			}
		case "object_creation_expression":
			typ := lastName(n.ChildByField("type").Text())
			args := operands(n.ChildByField("arguments"))
			switch typ {
			case "NoopHostnameVerifier", "AllowAllHostnameVerifier":
				f.report(n, ruleTLS, msgVerifyTrue)
			case "ProcessBuilder":
				// new ProcessBuilder("sh", "-c", script)
				if len(args) >= 3 && args[0].Kind() == "string_literal" && shellNames[path.Base(javaString(args[0]))] &&
					javaString(args[1]) == "-c" && javaBuilt(args[2]) {
					f.report(args[2], ruleShell, fmt.Sprintf(msgShell, "ProcessBuilder"))
				}
			}
		case "field_access":
			field := n.ChildByField("field").Text()
			if field == "ALLOW_ALL_HOSTNAME_VERIFIER" ||
				field == "INSTANCE" && lastName(n.ChildByField("object").Text()) == "NoopHostnameVerifier" {
				f.report(n, ruleTLS, msgVerifyTrue)
			}
		case "method_declaration":
			name := n.ChildByField("name")
			body := n.ChildByField("body")
			params := n.ChildByField("parameters").NamedChildren()
			if body.IsNull() {
				return true
			}
			switch name.Text() {
			case "checkServerTrusted":
				if len(params) >= 2 && strings.Contains(params[0].Text(), "X509Certificate") && onlyComments(body.NamedChildren()) {
					f.report(name, ruleTLS, msgTrustEmpty)
				}
			case "verify":
				stmts := operands(body)
				if len(params) == 2 && strings.Contains(params[1].Text(), "SSLSession") && len(stmts) == 1 &&
					stmts[0].Kind() == "return_statement" && returnsTrue(stmts[0]) {
					f.report(name, ruleTLS, msgVerifyTrue)
				}
			}
		}
		return true
	})
}

func returnsTrue(ret ts.Node) bool {
	ops := operands(ret)
	return len(ops) == 1 && ops[0].Text() == "true"
}

// javaTrueLambda reports a lambda that returns true whatever its
// arguments: (h, s) -> true.
func javaTrueLambda(n ts.Node) bool {
	if n.Kind() != "lambda_expression" {
		return false
	}
	body := n.ChildByField("body")
	if body.Kind() == "true" {
		return true
	}
	stmts := operands(body)
	return body.Kind() == "block" && len(stmts) == 1 && stmts[0].Kind() == "return_statement" && returnsTrue(stmts[0])
}

func javaString(n ts.Node) string {
	if n.Kind() != "string_literal" {
		return ""
	}
	return strings.Trim(n.Text(), `"`)
}

func javaConst(n ts.Node) bool {
	switch n.Kind() {
	case "string_literal", "character_literal", "decimal_integer_literal", "hex_integer_literal", "decimal_floating_point_literal",
		"true", "false", "null_literal":
		return true
	case "binary_expression":
		return javaConst(n.ChildByField("left")) && javaConst(n.ChildByField("right"))
	case "ternary_expression":
		return javaConst(n.ChildByField("consequence")) && javaConst(n.ChildByField("alternative"))
	case "parenthesized_expression":
		ops := operands(n)
		return len(ops) == 1 && javaConst(ops[0])
	case "identifier":
		return allCaps(n.Text())
	case "field_access":
		return allCaps(n.ChildByField("field").Text())
	}
	return false
}

// javaBuilt reports a string built from non-constant values: +,
// String.format or "...".formatted.
func javaBuilt(n ts.Node) bool {
	if javaConst(n) {
		return false
	}
	switch n.Kind() {
	case "binary_expression":
		return binOp(n) == "+"
	case "parenthesized_expression":
		ops := operands(n)
		return len(ops) == 1 && javaBuilt(ops[0])
	case "method_invocation":
		name, obj := n.ChildByField("name").Text(), n.ChildByField("object")
		args := operands(n.ChildByField("arguments"))
		switch {
		case name == "format" && obj.Text() == "String" && len(args) >= 2:
			return slices.ContainsFunc(args[1:], func(a ts.Node) bool { return !javaConst(a) })
		case name == "formatted" && obj.Kind() == "string_literal":
			return slices.ContainsFunc(args, func(a ts.Node) bool { return !javaConst(a) })
		}
	}
	return false
}

// Kotlin's grammar has no fields: a call is (call_expression callee
// call_suffix), a member (navigation_expression receiver navigation_suffix).

// ktCall is a call's callee name, receiver (or null) and arguments,
// trailing lambdas last.
func ktCall(call ts.Node) (name string, recv ts.Node, args []ts.Node) {
	kids := call.NamedChildren()
	if len(kids) < 2 {
		return "", ts.Node{}, nil
	}
	callee := kids[0]
	switch callee.Kind() {
	case "simple_identifier":
		name = callee.Text()
	case "navigation_expression":
		nk := callee.NamedChildren()
		if len(nk) == 2 && nk[1].Kind() == "navigation_suffix" {
			name = nk[1].ChildOfKind("simple_identifier").Text()
			recv = nk[0]
		}
	}
	for _, c := range kids[1].NamedChildren() {
		switch c.Kind() {
		case "value_arguments":
			for _, a := range c.NamedChildren() {
				if a.Kind() == "value_argument" {
					if ops := operands(a); len(ops) > 0 {
						args = append(args, ops[len(ops)-1])
					}
				}
			}
		case "annotated_lambda":
			args = append(args, c.ChildOfKind("lambda_literal"))
		}
	}
	return name, recv, args
}

func checkKotlin(f *srcFile) {
	f.root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "call_expression":
			name, recv, args := ktCall(n)
			if len(args) == 0 {
				return true
			}
			switch {
			case name == "exec" && recv.Kind() == "call_expression":
				if rn, _, _ := ktCall(recv); rn == "getRuntime" && ktBuilt(args[0]) {
					f.report(args[0], ruleShell, fmt.Sprintf(msgShell, "Runtime.exec"))
				}
			case jvmSQLMethods[name]:
				if ktBuilt(args[0]) && readsAsSQLText(args[0]) {
					f.report(args[0], ruleSQL, fmt.Sprintf(msgSQL, name))
				}
			case hostnameVerifierSetters[name] || name == "HostnameVerifier" && recv.IsNull():
				if ktTrueLambda(args[0]) {
					f.report(args[0], ruleTLS, msgVerifyTrue)
				}
			}
		case "function_declaration":
			name := n.ChildOfKind("simple_identifier")
			params := n.ChildOfKind("function_value_parameters").NamedChildren()
			params = slices.DeleteFunc(params, func(p ts.Node) bool { return p.Kind() != "parameter" })
			body := n.ChildOfKind("function_body")
			if body.IsNull() {
				return true
			}
			switch name.Text() {
			case "checkServerTrusted":
				if len(params) >= 2 && strings.Contains(params[0].Text(), "X509Certificate") && ktEmpty(body) {
					f.report(name, ruleTLS, msgTrustEmpty)
				}
			case "verify":
				if len(params) == 2 && strings.Contains(params[1].Text(), "SSLSession") && ktReturnsTrue(body) {
					f.report(name, ruleTLS, msgVerifyTrue)
				}
			}
		}
		return true
	})
}

func ktEmpty(body ts.Node) bool {
	kids := body.NamedChildren()
	if len(kids) == 1 && kids[0].Kind() == "statements" {
		kids = kids[0].NamedChildren()
	}
	return onlyComments(kids)
}

// ktReturnsTrue reports a function body that is `= true` or
// `{ return true }`.
func ktReturnsTrue(body ts.Node) bool {
	kids := operands(body)
	if len(kids) != 1 {
		return false
	}
	if kids[0].Kind() == "boolean_literal" {
		return kids[0].Text() == "true"
	}
	if kids[0].Kind() != "statements" {
		return false
	}
	st := operands(kids[0])
	return len(st) == 1 && st[0].Kind() == "jump_expression" && compact(st[0].Text()) == "returntrue"
}

// ktTrueLambda reports a lambda whose body is just true.
func ktTrueLambda(n ts.Node) bool {
	if n.Kind() != "lambda_literal" {
		return false
	}
	st := operands(n.ChildOfKind("statements"))
	return len(st) == 1 && st[0].Kind() == "boolean_literal" && st[0].Text() == "true"
}

func ktConst(n ts.Node) bool {
	switch n.Kind() {
	case "string_literal", "multiline_string_literal":
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "interpolated_identifier":
				if !allCaps(c.Text()) {
					return false
				}
			case "interpolated_expression":
				if ops := operands(c); len(ops) != 1 || !ktConst(ops[0]) {
					return false
				}
			}
		}
		return true
	case "integer_literal", "real_literal", "boolean_literal", "character_literal", "null", "long_literal", "hex_literal":
		return true
	case "additive_expression", "parenthesized_expression":
		return !slices.ContainsFunc(operands(n), func(c ts.Node) bool { return !ktConst(c) })
	case "simple_identifier":
		return allCaps(n.Text())
	case "navigation_expression":
		kids := n.NamedChildren()
		return len(kids) == 2 && allCaps(kids[1].ChildOfKind("simple_identifier").Text())
	}
	return false
}

// ktBuilt reports a string built from non-constant values: a template
// with holes, +, String.format or "...".format.
func ktBuilt(n ts.Node) bool {
	if ktConst(n) {
		return false
	}
	switch n.Kind() {
	case "string_literal", "multiline_string_literal":
		return true
	case "additive_expression":
		return binOp(n) == "+"
	case "parenthesized_expression":
		ops := operands(n)
		return len(ops) == 1 && ktBuilt(ops[0])
	case "call_expression":
		name, recv, args := ktCall(n)
		if name != "format" {
			return false
		}
		switch {
		case recv.Kind() == "string_literal":
			return slices.ContainsFunc(args, func(a ts.Node) bool { return !ktConst(a) })
		case recv.Text() == "String" && len(args) >= 2:
			return slices.ContainsFunc(args[1:], func(a ts.Node) bool { return !ktConst(a) })
		}
	}
	return false
}
