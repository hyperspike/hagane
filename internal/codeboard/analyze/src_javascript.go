package analyze

import (
	"fmt"
	"path"
	"slices"
	"strings"

	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// JavaScript and TypeScript rules. A template literal passed as an
// argument is untagged; a tagged one (sql`...`) is a call of its tag, which
// builds parameters from the holes, and is never reported.

func jsTest(rel string) bool {
	base := path.Base(rel)
	for _, m := range []string{".test.", ".spec.", "_test.", ".e2e.", ".cy."} {
		if strings.Contains(base, m) {
			return true
		}
	}
	return slices.ContainsFunc(strings.Split(path.Dir(rel), "/"), func(s string) bool {
		return s == "__tests__" || s == "__mocks__" || s == "test" || s == "tests" || s == "e2e" || s == "cypress"
	})
}

type jsFile struct {
	*srcFile
	cpModule map[string]bool // names bound to the child_process module
	cpExec   map[string]bool // names bound to its exec or execSync
}

var jsExecNames = map[string]bool{"exec": true, "execSync": true}

func checkJS(sf *srcFile) {
	f := &jsFile{srcFile: sf, cpModule: map[string]bool{}, cpExec: map[string]bool{}}
	f.childProcess()
	f.root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "call_expression":
			f.call(n)
		case "new_expression":
			if n.ChildByField("constructor").Text() == "Function" {
				args := operands(n.ChildByField("arguments"))
				if slices.ContainsFunc(args, func(a ts.Node) bool { return !jsConst(a, jsQuoted) }) {
					f.report(n, ruleCodeEval, fmt.Sprintf(msgEval, "new Function"))
				}
			}
		case "pair":
			k := strings.Trim(n.ChildByField("key").Text(), `"'`)
			if k == "rejectUnauthorized" && n.ChildByField("value").Kind() == "false" {
				f.report(n, ruleTLS, "rejectUnauthorized: false turns off TLS certificate verification: anyone on the path "+
					"can impersonate the server")
			}
		case "assignment_expression":
			l, r := n.ChildByField("left"), n.ChildByField("right")
			name := ""
			switch l.Kind() {
			case "member_expression":
				name = l.ChildByField("property").Text()
			case "subscript_expression":
				name = strings.Trim(l.ChildByField("index").Text(), "\"'`")
			}
			switch {
			case name == "rejectUnauthorized" && r.Kind() == "false":
				f.report(n, ruleTLS, "rejectUnauthorized = false turns off TLS certificate verification: anyone on the "+
					"path can impersonate the server")
			case name == "NODE_TLS_REJECT_UNAUTHORIZED" && strings.Contains(l.Text(), "env") &&
				(r.Kind() == "string" || r.Kind() == "number") && strings.Trim(r.Text(), "\"'`") == "0":
				f.report(n, ruleTLS, "NODE_TLS_REJECT_UNAUTHORIZED=0 turns off TLS certificate verification for the whole "+
					"process: anyone on the path can impersonate any server")
			}
		}
		return true
	})
}

// moduleName is the module a require or import string names, or "".
func moduleName(n ts.Node) string {
	if n.Kind() != "string" {
		return ""
	}
	return strings.TrimPrefix(strings.Trim(n.Text(), "\"'`"), "node:")
}

func isRequire(n ts.Node, mod string) bool {
	if n.Kind() != "call_expression" || n.ChildByField("function").Text() != "require" {
		return false
	}
	args := operands(n.ChildByField("arguments"))
	return len(args) == 1 && moduleName(args[0]) == mod
}

// childProcess finds the names the file binds to child_process and its
// exec functions.
func (f *jsFile) childProcess() {
	if !strings.Contains(string(f.tree.Source()), "child_process") {
		return
	}
	f.root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "variable_declarator":
			name, v := n.ChildByField("name"), n.ChildByField("value")
			// const exec = require("child_process").exec
			if v.Kind() == "member_expression" && isRequire(v.ChildByField("object"), "child_process") &&
				jsExecNames[v.ChildByField("property").Text()] && name.Kind() == "identifier" {
				f.cpExec[name.Text()] = true
				return true
			}
			if !isRequire(v, "child_process") {
				return true
			}
			switch name.Kind() {
			case "identifier":
				f.cpModule[name.Text()] = true
			case "object_pattern":
				for _, p := range name.NamedChildren() {
					switch p.Kind() {
					case "shorthand_property_identifier_pattern":
						if jsExecNames[p.Text()] {
							f.cpExec[p.Text()] = true
						}
					case "pair_pattern":
						if jsExecNames[p.ChildByField("key").Text()] && p.ChildByField("value").Kind() == "identifier" {
							f.cpExec[p.ChildByField("value").Text()] = true
						}
					}
				}
			}
		case "import_statement":
			if moduleName(n.ChildByField("source")) != "child_process" {
				return false
			}
			n.Walk(func(c ts.Node) bool {
				switch c.Kind() {
				case "import_clause":
					if id := c.ChildOfKind("identifier"); !id.IsNull() {
						f.cpModule[id.Text()] = true
					}
				case "namespace_import":
					f.cpModule[c.ChildOfKind("identifier").Text()] = true
				case "import_specifier":
					if jsExecNames[c.ChildByField("name").Text()] {
						local := c.ChildByField("alias")
						if local.IsNull() {
							local = c.ChildByField("name")
						}
						f.cpExec[local.Text()] = true
					}
				}
				return true
			})
			return false
		}
		return true
	})
}

var jsSQLMethods = map[string]bool{"query": true, "execute": true, "raw": true, "$queryRawUnsafe": true,
	"$executeRawUnsafe": true}

func (f *jsFile) call(call ts.Node) {
	fn := call.ChildByField("function")
	argList := call.ChildByField("arguments")
	if argList.Kind() != "arguments" {
		return // a tagged template
	}
	args := operands(argList)
	if len(args) == 0 {
		return
	}
	switch fn.Kind() {
	case "identifier":
		switch {
		case fn.Text() == "eval":
			if !jsConst(args[0], jsQuoted) {
				f.report(args[0], ruleCodeEval, fmt.Sprintf(msgEval, "eval"))
			}
		case f.cpExec[fn.Text()]:
			if jsBuilt(args[0]) {
				f.report(args[0], ruleShell, fmt.Sprintf(msgShell, fn.Text()))
			}
		}
	case "member_expression":
		prop := fn.ChildByField("property").Text()
		obj := fn.ChildByField("object")
		if jsExecNames[prop] && (obj.Kind() == "identifier" && f.cpModule[obj.Text()] || isRequire(obj, "child_process")) {
			if jsBuilt(args[0]) {
				f.report(args[0], ruleShell, fmt.Sprintf(msgShell, "child_process."+prop))
			}
		}
		if jsSQLMethods[prop] && jsBuilt(args[0]) && readsAsSQLText(args[0]) {
			f.report(args[0], ruleSQL, fmt.Sprintf(msgSQL, prop))
		}
	}
}

// jsConst reports a constant expression: literals, template literals
// whose holes are constants, joined by operators, chosen between by a
// conditional, and ALL_CAPS names. safe, when set, reports other
// expressions as good as constants where it is used.
func jsConst(n ts.Node, safe ...func(ts.Node) bool) bool {
	if len(safe) > 0 && safe[0](n) {
		return true
	}
	c := func(n ts.Node) bool { return jsConst(n, safe...) }
	switch n.Kind() {
	case "string", "number", "true", "false", "null", "undefined", "regex":
		return true
	case "template_string":
		for _, x := range n.NamedChildren() {
			if x.Kind() == "template_substitution" && slices.ContainsFunc(operands(x), func(e ts.Node) bool { return !c(e) }) {
				return false
			}
		}
		return true
	case "binary_expression":
		return c(n.ChildByField("left")) && c(n.ChildByField("right"))
	case "ternary_expression":
		return c(n.ChildByField("consequence")) && c(n.ChildByField("alternative"))
	case "parenthesized_expression":
		ops := operands(n)
		return len(ops) == 1 && c(ops[0])
	case "identifier":
		return allCaps(n.Text())
	case "member_expression":
		return allCaps(n.ChildByField("property").Text())
	}
	return false
}

// jsQuoted reports a value quoted as a JavaScript literal:
// JSON.stringify(x), in code eval runs.
func jsQuoted(n ts.Node) bool {
	return n.Kind() == "call_expression" && compact(n.ChildByField("function").Text()) == "JSON.stringify"
}

// jsBuilt reports a string built from non-constant values: a template
// literal with holes, or +.
func jsBuilt(n ts.Node) bool {
	if jsConst(n) {
		return false
	}
	switch n.Kind() {
	case "template_string":
		return true
	case "binary_expression":
		return binOp(n) == "+"
	case "parenthesized_expression":
		ops := operands(n)
		return len(ops) == 1 && jsBuilt(ops[0])
	}
	return false
}
