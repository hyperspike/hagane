package analyze

import (
	"fmt"
	"path"
	"slices"
	"strings"

	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// C#, Rust and Bash rules.

func csTest(rel string) bool {
	for _, s := range strings.Split(path.Dir(rel), "/") {
		if s == "test" || s == "tests" || s == "Tests" || s == "Test" || strings.HasSuffix(s, ".Tests") ||
			strings.HasSuffix(s, ".Test") || strings.HasSuffix(s, ".UnitTests") || strings.HasSuffix(s, ".IntegrationTests") {
			return true
		}
	}
	b := strings.TrimSuffix(path.Base(rel), ".cs")
	return strings.HasSuffix(b, "Tests") || strings.HasSuffix(b, "Test")
}

// csCommands are ADO.NET commands and adapters taking SQL first.
var csCommands = map[string]bool{"SqlCommand": true, "SqliteCommand": true, "NpgsqlCommand": true, "MySqlCommand": true,
	"OracleCommand": true, "OleDbCommand": true, "OdbcCommand": true, "SqlDataAdapter": true, "SqlCeCommand": true}

// csRawSQL are Entity Framework's raw SQL methods; their interpolated
// siblings (FromSqlInterpolated, ExecuteSqlInterpolated, FromSql) make
// parameters of the holes.
var csRawSQL = map[string]bool{"FromSqlRaw": true, "ExecuteSqlRaw": true, "ExecuteSqlRawAsync": true,
	"ExecuteSqlCommand": true, "ExecuteSqlCommandAsync": true, "SqlQueryRaw": true}

var csCallbacks = map[string]bool{"ServerCertificateValidationCallback": true,
	"ServerCertificateCustomValidationCallback": true, "RemoteCertificateValidationCallback": true}

// csArg is an argument's expression.
func csArg(a ts.Node) ts.Node {
	if a.Kind() != "argument" {
		return a
	}
	ops := operands(a)
	if len(ops) == 0 {
		return ts.Node{}
	}
	return ops[len(ops)-1]
}

func checkCSharp(f *srcFile) {
	f.root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "object_creation_expression":
			typ := lastName(n.ChildByField("type").Text())
			if i := strings.IndexByte(typ, '<'); i >= 0 {
				typ = typ[:i]
			}
			args := operands(n.ChildByField("arguments"))
			if len(args) == 0 {
				return true
			}
			a := csArg(args[0])
			switch {
			case csCommands[typ]:
				if csBuilt(a) && readsAsSQLText(a) {
					f.report(a, ruleSQL, fmt.Sprintf(msgSQL, typ))
				}
			case typ == "RemoteCertificateValidationCallback":
				if csTrueLambda(a) {
					f.report(n, ruleTLS, fmt.Sprintf(msgTLSTrust, typ))
				}
			}
		case "invocation_expression":
			fn := n.ChildByField("function")
			if fn.Kind() != "member_access_expression" {
				return true
			}
			name := fn.ChildByField("name").Text()
			if i := strings.IndexByte(name, '<'); i >= 0 {
				name = name[:i]
			}
			args := operands(n.ChildByField("arguments"))
			if csRawSQL[name] && len(args) > 0 {
				if a := csArg(args[0]); csBuilt(a) && readsAsSQLText(a) {
					f.report(a, ruleSQL, fmt.Sprintf(msgSQL, name))
				}
			}
		case "assignment_expression":
			l, r := n.ChildByField("left"), n.ChildByField("right")
			name := lastName(l.Text())
			switch {
			case name == "CommandText":
				if csBuilt(r) && readsAsSQLText(r) {
					f.report(r, ruleSQL, fmt.Sprintf(msgSQL, "CommandText"))
				}
			case csCallbacks[name]:
				if csTrueLambda(r) || lastName(r.Text()) == "DangerousAcceptAnyServerCertificateValidator" {
					f.report(n, ruleTLS, fmt.Sprintf(msgTLSTrust, name))
				}
			}
		}
		return true
	})
}

// csTrueLambda reports a lambda or anonymous method that returns true
// whatever its arguments.
func csTrueLambda(n ts.Node) bool {
	var body ts.Node
	switch n.Kind() {
	case "lambda_expression":
		body = n.ChildByField("body")
	case "anonymous_method_expression":
		body = n.ChildOfKind("block")
	case "parenthesized_expression":
		ops := operands(n)
		return len(ops) == 1 && csTrueLambda(ops[0])
	default:
		return false
	}
	if body.Kind() == "boolean_literal" {
		return body.Text() == "true"
	}
	st := operands(body)
	return body.Kind() == "block" && len(st) == 1 && st[0].Kind() == "return_statement" && returnsTrue(st[0])
}

func csConst(n ts.Node) bool {
	switch n.Kind() {
	case "string_literal", "verbatim_string_literal", "raw_string_literal", "character_literal", "integer_literal",
		"real_literal", "boolean_literal", "null_literal":
		return true
	case "interpolated_string_expression":
		for _, c := range n.NamedChildren() {
			if c.Kind() == "interpolation" && slices.ContainsFunc(operands(c), func(e ts.Node) bool {
				return e.Kind() != "interpolation_brace" && !strings.HasPrefix(e.Kind(), "interpolation_") && !csConst(e)
			}) {
				return false
			}
		}
		return true
	case "binary_expression":
		return csConst(n.ChildByField("left")) && csConst(n.ChildByField("right"))
	case "conditional_expression":
		return csConst(n.ChildByField("consequence")) && csConst(n.ChildByField("alternative"))
	case "parenthesized_expression":
		ops := operands(n)
		return len(ops) == 1 && csConst(ops[0])
	case "identifier":
		return allCaps(n.Text())
	case "member_access_expression":
		return allCaps(n.ChildByField("name").Text())
	}
	return false
}

// csBuilt reports a string built from non-constant values: an
// interpolated string with holes, + or string.Format.
func csBuilt(n ts.Node) bool {
	if n.IsNull() || csConst(n) {
		return false
	}
	switch n.Kind() {
	case "interpolated_string_expression":
		return true
	case "binary_expression":
		return binOp(n) == "+"
	case "parenthesized_expression":
		ops := operands(n)
		return len(ops) == 1 && csBuilt(ops[0])
	case "invocation_expression":
		fn := n.ChildByField("function")
		args := operands(n.ChildByField("arguments"))
		if fn.Kind() == "member_access_expression" && fn.ChildByField("name").Text() == "Format" &&
			strings.EqualFold(fn.ChildByField("expression").Text(), "string") && len(args) >= 2 {
			return slices.ContainsFunc(args[1:], func(a ts.Node) bool { return !csConst(csArg(a)) })
		}
	}
	return false
}

func rustTest(rel string) bool {
	return slices.ContainsFunc(strings.Split(path.Dir(rel), "/"), func(s string) bool { return s == "tests" || s == "benches" }) ||
		path.Base(rel) == "tests.rs"
}

// rustTestAttr reports whether the attributes before n mark it as test
// code: #[cfg(test)] or #[test].
func rustTestAttr(n ts.Node) bool {
	// Attributes are the siblings just before n.
	var attrs []ts.Node
	for c := n.Parent().FirstChild(); !c.IsNull() && c != n; c = c.NextSibling() {
		switch {
		case c.Kind() == "attribute_item":
			attrs = append(attrs, c)
		case strings.Contains(c.Kind(), "comment"):
		default:
			attrs = attrs[:0]
		}
	}
	return slices.ContainsFunc(attrs, func(a ts.Node) bool {
		t := compact(a.Text())
		return t == "#[test]" || strings.HasPrefix(t, "#[cfg(test") || strings.HasSuffix(t, "::test]")
	})
}

func checkRust(f *srcFile) {
	f.root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "mod_item", "function_item":
			return !rustTestAttr(n)
		case "call_expression":
			fn := n.ChildByField("function")
			if fn.Kind() != "field_expression" {
				return true
			}
			field := fn.ChildByField("field").Text()
			args := operands(n.ChildByField("arguments"))
			if (field == "danger_accept_invalid_certs" || field == "danger_accept_invalid_hostnames") && len(args) == 1 &&
				args[0].Text() == "true" {
				f.report(n.ChildByField("function").ChildByField("field"), ruleTLS, field+"(true) turns off TLS "+
					"verification: anyone on the path can impersonate the server")
			}
		}
		return true
	})
}

func bashTest(rel string) bool {
	if slices.ContainsFunc(strings.Split(path.Dir(rel), "/"), func(s string) bool { return s == "test" || s == "tests" }) {
		return true
	}
	b := path.Base(rel)
	return strings.HasSuffix(b, "_test.sh") || strings.HasPrefix(b, "test_") || strings.HasSuffix(b, ".bats")
}

// cmdName is a command's name without its directory, and its arguments.
func cmdName(n ts.Node) (string, []ts.Node) {
	if n.Kind() != "command" {
		return "", nil
	}
	return path.Base(strings.Trim(n.ChildByField("name").Text(), `"'`)), n.ChildrenByField("argument")
}

// runsShell is the shell a command runs, sudo and env stripped: bash in
// `sudo -E bash -`.
func runsShell(n ts.Node) string {
	name, args := cmdName(n)
	for (name == "sudo" || name == "env" || name == "command" || name == "exec") && len(args) > 0 {
		for len(args) > 0 && (strings.HasPrefix(args[0].Text(), "-") || strings.Contains(args[0].Text(), "=")) {
			args = args[1:]
		}
		if len(args) == 0 {
			return ""
		}
		name, args = path.Base(args[0].Text()), args[1:]
	}
	if shellNames[name] {
		return name
	}
	return ""
}

func isDownload(n ts.Node) string {
	name, _ := cmdName(n)
	if name == "curl" || name == "wget" {
		return name
	}
	return ""
}

// downloadIn is the downloader run within n's command or process
// substitutions, or "".
func downloadIn(n ts.Node) string {
	found := ""
	n.Walk(func(c ts.Node) bool {
		if found != "" {
			return false
		}
		if c.Kind() == "command_substitution" || c.Kind() == "process_substitution" {
			c.Walk(func(d ts.Node) bool {
				if found == "" {
					found = isDownload(d)
				}
				return found == ""
			})
			return false
		}
		return true
	})
	return found
}

func checkBash(f *srcFile) {
	f.root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "pipeline":
			// curl -fsSL https://... | sh
			var cmds []ts.Node
			for _, c := range n.NamedChildren() {
				if c.Kind() == "redirected_statement" {
					c = c.ChildByField("body")
				}
				cmds = append(cmds, c)
			}
			for i := 0; i+1 < len(cmds); i++ {
				if dl := isDownload(cmds[i]); dl != "" {
					if sh := runsShell(cmds[i+1]); sh != "" {
						f.report(n, rulePipeShell, fmt.Sprintf(msgPipe, dl, sh))
						break
					}
				}
			}
		case "command":
			name, args := cmdName(n)
			if sh := runsShell(n); sh != "" {
				// bash <(curl ...), sh -c "$(curl ...)"
				for _, a := range args {
					if dl := downloadIn(a); dl != "" {
						f.report(n, rulePipeShell, fmt.Sprintf(msgPipe, dl, sh))
						break
					}
				}
			}
			// eval set -- "$(getopt ...)" is getopt's idiom: getopt quotes.
			if name == "eval" && len(args) > 0 && !strings.HasPrefix(strings.TrimLeft(args[0].Text(), `"'`)+" ", "set ") &&
				slices.ContainsFunc(args, expands) {
				f.report(n, ruleCodeEval, fmt.Sprintf(msgEval, "eval"))
			}
		}
		return true
	})
}

const msgPipe = "a script downloaded with %s runs in %s unchecked: whoever controls the server or the path runs code; " +
	"download it, check its checksum or signature, then run it"

// expands reports a variable expansion in n outside command
// substitutions: eval "$cmd" runs the variable's value as code, while
// eval "$(tool init)" runs a tool's output.
func expands(n ts.Node) bool {
	found := false
	n.Walk(func(c ts.Node) bool {
		switch c.Kind() {
		case "command_substitution", "process_substitution", "arithmetic_expansion":
			return false
		case "simple_expansion", "expansion":
			found = true
		}
		return !found
	})
	return found
}
