package analyze

import (
	"fmt"
	"path"
	"slices"
	"strings"

	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Python rules. Calls are matched by what the file's imports make of the
// callee (subprocess.run after `from subprocess import run`), so a name
// that is not imported, such as a ruamel YAML instance called yaml, is
// not taken for the module.

func pyTest(rel string) bool {
	base := path.Base(rel)
	if strings.HasPrefix(base, "test_") || strings.HasPrefix(base, "_test") || strings.HasSuffix(base, "_test.py") ||
		base == "conftest.py" || base == "tests.py" {
		return true
	}
	return slices.ContainsFunc(strings.Split(path.Dir(rel), "/"), func(s string) bool { return s == "tests" || s == "test" })
}

type pyFile struct {
	*srcFile
	imports map[string]string       // local name -> dotted name it binds
	defined map[string]bool         // names the file defines as functions
	locals  map[int]map[string]bool // function (by start byte) -> names it binds
}

func checkPython(sf *srcFile) {
	f := &pyFile{srcFile: sf, imports: map[string]string{}, defined: map[string]bool{}, locals: map[int]map[string]bool{}}
	rebound := map[string]bool{} // names bound at module level
	bind := func(at ts.Node, name string) {
		if fn := pyScope(at); !fn.IsNull() {
			if f.locals[fn.StartByte()] == nil {
				f.locals[fn.StartByte()] = map[string]bool{}
			}
			f.locals[fn.StartByte()][name] = true
		} else {
			rebound[name] = true
		}
	}
	f.root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "import_statement":
			for _, c := range n.ChildrenByField("name") {
				switch c.Kind() {
				case "dotted_name":
					first, _, _ := strings.Cut(c.Text(), ".")
					f.imports[first] = first
				case "aliased_import":
					f.imports[c.ChildByField("alias").Text()] = compact(c.ChildByField("name").Text())
				}
			}
		case "import_from_statement":
			mod := compact(n.ChildByField("module_name").Text())
			if strings.HasPrefix(mod, ".") {
				return false
			}
			for _, c := range n.ChildrenByField("name") {
				switch c.Kind() {
				case "dotted_name":
					f.imports[c.Text()] = mod + "." + c.Text()
				case "aliased_import":
					f.imports[c.ChildByField("alias").Text()] = mod + "." + compact(c.ChildByField("name").Text())
				}
			}
		case "function_definition", "class_definition":
			f.defined[n.ChildByField("name").Text()] = true
		case "parameters", "lambda_parameters":
			for _, p := range n.NamedChildren() {
				id := p
				if p.Kind() != "identifier" {
					if id = p.ChildByField("name"); id.IsNull() {
						id = p.ChildOfKind("identifier") // typed_parameter
					}
				}
				bind(n, id.Text())
			}
		case "assignment", "for_statement", "as_pattern", "named_expression":
			l := n.ChildByField("left")
			if n.Kind() == "as_pattern" {
				l = n.ChildByField("alias")
			} else if n.Kind() == "named_expression" {
				l = n.ChildByField("name")
			}
			l.Walk(func(c ts.Node) bool {
				if c.Kind() == "identifier" && c.Parent().Kind() != "attribute" && c.Parent().Kind() != "subscript" {
					bind(n, c.Text())
				}
				return true
			})
		}
		return true
	})
	// A module name the file also binds to something else at module level
	// (yaml = None) is not taken for the module anywhere; one a function
	// binds (a parameter called yaml), not within that function.
	for name := range rebound {
		delete(f.imports, name)
	}
	f.root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "call":
			f.call(n)
		case "assignment":
			// ctx.verify_mode = ssl.CERT_NONE
			l, r := n.ChildByField("left"), n.ChildByField("right")
			if l.Kind() == "attribute" && l.ChildByField("attribute").Text() == "verify_mode" &&
				f.resolve(r) == "ssl.CERT_NONE" {
				f.report(n, ruleTLS, fmt.Sprintf(msgTLSTrust, "verify_mode = ssl.CERT_NONE"))
			}
		}
		return true
	})
}

// resolve is the dotted name an identifier or attribute chain names
// through the file's imports, or "" when its first name is not imported.
func (f *pyFile) resolve(n ts.Node) string {
	switch n.Kind() {
	case "identifier":
		for fn := pyScope(n); !fn.IsNull(); fn = pyScope(fn) {
			if f.locals[fn.StartByte()][n.Text()] {
				return ""
			}
		}
		return f.imports[n.Text()]
	case "attribute":
		if obj := f.resolve(n.ChildByField("object")); obj != "" {
			return obj + "." + n.ChildByField("attribute").Text()
		}
	}
	return ""
}

// pyScope is the function or lambda enclosing n, or null at module level.
// A function's parameters are in its scope; its name is not.
func pyScope(n ts.Node) ts.Node {
	for p := n.Parent(); !p.IsNull(); p = p.Parent() {
		if k := p.Kind(); k == "function_definition" || k == "lambda" {
			return p
		}
	}
	return ts.Node{}
}

// shellQuoted reports a value quoted for the shell: shlex.quote(x).
func (f *pyFile) shellQuoted(n ts.Node) bool {
	if n.Kind() != "call" {
		return false
	}
	name := f.resolve(n.ChildByField("function"))
	return name == "shlex.quote" || name == "pipes.quote" || name == "shlex.join"
}

func pyArgs(call ts.Node) (pos []ts.Node, kw map[string]ts.Node) {
	kw = map[string]ts.Node{}
	for _, a := range call.ChildByField("arguments").NamedChildren() {
		switch a.Kind() {
		case "keyword_argument":
			kw[a.ChildByField("name").Text()] = a.ChildByField("value")
		case "comment":
		case "list_splat", "dictionary_splat":
			kw["**"] = a
		default:
			pos = append(pos, a)
		}
	}
	return pos, kw
}

var (
	pySubprocess = map[string]bool{"subprocess.run": true, "subprocess.call": true, "subprocess.check_call": true,
		"subprocess.check_output": true, "subprocess.Popen": true}
	pyAlwaysShell = map[string]bool{"os.system": true, "os.popen": true, "subprocess.getoutput": true,
		"subprocess.getstatusoutput": true, "asyncio.create_subprocess_shell": true, "commands.getoutput": true}
	pyPickle = map[string]bool{"pickle.load": true, "pickle.loads": true, "cPickle.load": true, "cPickle.loads": true,
		"_pickle.load": true, "_pickle.loads": true, "dill.load": true, "dill.loads": true, "cloudpickle.load": true,
		"cloudpickle.loads": true, "pickle.Unpickler": true}
	pyHTTP = map[string]bool{"get": true, "post": true, "put": true, "patch": true, "delete": true, "head": true,
		"options": true, "request": true, "stream": true, "Client": true, "AsyncClient": true}
)

func (f *pyFile) call(call ts.Node) {
	fn := call.ChildByField("function")
	name := f.resolve(fn)
	pos, kw := pyArgs(call)
	switch {
	case pySubprocess[name]:
		if v, ok := kw["shell"]; ok && v.Kind() == "true" && len(pos) > 0 && !pyConst(pos[0], f.shellQuoted) {
			f.report(pos[0], ruleShell, fmt.Sprintf(msgShell, name+"(shell=True)"))
		}
	case pyAlwaysShell[name]:
		if len(pos) > 0 && !pyConst(pos[0], f.shellQuoted) {
			f.report(pos[0], ruleShell, fmt.Sprintf(msgShell, name))
		}
	case fn.Kind() == "identifier" && (fn.Text() == "eval" || fn.Text() == "exec") && name == "" && !f.defined[fn.Text()]:
		if len(pos) > 0 && !pyConst(pos[0]) {
			f.report(pos[0], ruleCodeEval, fmt.Sprintf(msgEval, fn.Text()))
		}
	case name == "yaml.load" || name == "yaml.load_all":
		loader, ok := kw["Loader"]
		if !ok && len(pos) > 1 {
			loader, ok = pos[1], true
		}
		if !ok && kw["**"].IsNull() || ok && (lastName(loader.Text()) == "Loader" || lastName(loader.Text()) == "UnsafeLoader") {
			f.report(call, ruleDeserialize, name+" without a safe Loader can build any Python object, so a document from "+
				"outside can run code: use yaml.safe_load or Loader=yaml.SafeLoader")
		}
	case name == "yaml.unsafe_load" || name == "yaml.unsafe_load_all":
		f.report(call, ruleDeserialize, name+" can build any Python object, so a document from outside can run code: "+
			"use yaml.safe_load")
	case pyPickle[name]:
		f.report(call, ruleDeserialize, name+" runs code while it deserializes: data from outside can run anything; "+
			"use a format such as JSON for data you did not write")
	case name == "ssl._create_unverified_context":
		f.report(call, ruleTLS, fmt.Sprintf(msgTLSTrust, name))
	}
	if fn.Kind() == "attribute" {
		attr := fn.ChildByField("attribute").Text()
		if v, ok := kw["verify"]; ok && v.Kind() == "false" && pyHTTP[attr] {
			f.report(v.Parent(), ruleTLS, "verify=False turns off TLS certificate verification: anyone on the path can "+
				"impersonate the server")
		}
		if (attr == "execute" || attr == "executemany") && len(pos) > 0 && pyBuilt(pos[0]) && readsAsSQLText(pos[0]) {
			f.report(pos[0], ruleSQL, fmt.Sprintf(msgSQL, attr))
		}
	}
}

// pyConst reports a constant expression: literals, with interpolation
// holes only of constants, joined by operators, chosen between by a
// conditional, and ALL_CAPS names. safe, when set, reports other
// expressions that are as good as constants where it is used (a quoted
// shell word).
func pyConst(n ts.Node, safe ...func(ts.Node) bool) bool {
	if len(safe) > 0 && safe[0](n) {
		return true
	}
	c := func(n ts.Node) bool { return pyConst(n, safe...) }
	switch n.Kind() {
	case "string":
		for _, x := range n.NamedChildren() {
			if x.Kind() == "interpolation" && !c(x.ChildByField("expression")) {
				return false
			}
		}
		return true
	case "concatenated_string", "list", "tuple", "parenthesized_expression":
		return !slices.ContainsFunc(operands(n), func(x ts.Node) bool { return !c(x) })
	case "binary_operator":
		return c(n.ChildByField("left")) && c(n.ChildByField("right"))
	case "conditional_expression":
		ops := operands(n) // a if cond else b
		return len(ops) == 3 && c(ops[0]) && c(ops[2])
	case "integer", "float", "true", "false", "none":
		return true
	case "identifier":
		return allCaps(n.Text())
	case "attribute":
		return allCaps(n.ChildByField("attribute").Text())
	}
	return false
}

// pyBuilt reports a string built from non-constant values: an f-string,
// %, .format or +.
func pyBuilt(n ts.Node) bool {
	if pyConst(n) {
		return false
	}
	switch n.Kind() {
	case "string", "concatenated_string":
		return true
	case "parenthesized_expression":
		ops := operands(n)
		return len(ops) == 1 && pyBuilt(ops[0])
	case "binary_operator":
		switch binOp(n) {
		case "+":
			return true
		case "%":
			k := n.ChildByField("left").Kind()
			return k == "string" || k == "concatenated_string"
		}
	case "call":
		fn := n.ChildByField("function")
		if fn.Kind() == "attribute" && fn.ChildByField("attribute").Text() == "format" {
			k := fn.ChildByField("object").Kind()
			return k == "string" || k == "concatenated_string"
		}
	}
	return false
}

func compact(s string) string { return strings.Join(strings.Fields(s), "") }
