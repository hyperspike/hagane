package complexity

import ts "vouchersecurity.com/codeboard/internal/extract/treesitter"

func set(kinds ...string) map[string]bool {
	m := make(map[string]bool, len(kinds))
	for _, k := range kinds {
		m[k] = true
	}
	return m
}

// wildcard reports whether a case's pattern is a default: a case or arm
// whose first named child (its pattern) has nothing in it (`case _:`,
// `_ =>`), or a label with no value (Java's `default:`).
func wildcard(n ts.Node) bool {
	kids := n.NamedChildren()
	if len(kids) == 0 {
		return true
	}
	return len(kids[0].NamedChildren()) == 0 && kids[0].Text() == "_"
}

// inElse reports whether an if continues an else-if chain: it is an
// else clause's (TypeScript, Rust) or directly an if's alternative (Java).
func inElse(n ts.Node) bool {
	p := n.Parent()
	return p.Kind() == "else_clause" || (p.Kind() == n.Kind() && n.Field() == "alternative")
}

// Python's rules. elif is a branch of its if, not nested in it;
// comprehension filters (`if` in a comprehension) are branches.
var Python = &Rules{
	Functions: set("function_definition", "lambda"),
	Branches: set("if_statement", "elif_clause", "for_statement", "while_statement", "except_clause",
		"conditional_expression", "for_in_clause", "if_clause"),
	Cases:     set("case_clause"),
	Default:   wildcard,
	Operators: set("and", "or"),
	Nesting:   set("if_statement", "for_statement", "while_statement", "try_statement", "match_statement"),
}

// TypeScript's and JavaScript's rules (the tsx and typescript grammars
// share these kinds). switch_default is not a case.
var TypeScript = &Rules{
	Functions: set("function_declaration", "function_expression", "function", "arrow_function", "method_definition",
		"generator_function_declaration", "generator_function"),
	Branches: set("if_statement", "for_statement", "for_in_statement", "while_statement", "do_statement",
		"catch_clause", "ternary_expression"),
	Cases:     set("switch_case"),
	Operators: set("&&", "||", "??"),
	Nesting: set("if_statement", "for_statement", "for_in_statement", "while_statement", "do_statement",
		"switch_statement", "try_statement"),
	ElseIf: inElse,
}

// Java's rules. A switch label with no value is `default`; an arrow
// rule's label is counted through the label too.
var Java = &Rules{
	Functions: set("method_declaration", "constructor_declaration", "compact_constructor_declaration", "lambda_expression"),
	Branches: set("if_statement", "for_statement", "enhanced_for_statement", "while_statement", "do_statement",
		"catch_clause", "ternary_expression"),
	Cases:     set("switch_label"),
	Default:   func(n ts.Node) bool { return len(n.NamedChildren()) == 0 },
	Operators: set("&&", "||"),
	Nesting: set("if_statement", "for_statement", "enhanced_for_statement", "while_statement", "do_statement",
		"switch_expression", "switch_statement", "try_statement"),
	ElseIf: inElse,
}

// Rust's rules. Each match arm but a `_` wildcard is a branch; `loop` has
// no condition, so it nests without branching; `?` is an early return,
// not a branch, as return is not.
var Rust = &Rules{
	Functions: set("function_item", "closure_expression"),
	Branches:  set("if_expression", "for_expression", "while_expression"),
	Cases:     set("match_arm"),
	Default:   wildcard,
	Operators: set("&&", "||"),
	Nesting:   set("if_expression", "for_expression", "while_expression", "loop_expression", "match_expression"),
	ElseIf:    inElse,
}
