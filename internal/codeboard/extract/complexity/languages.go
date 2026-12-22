package complexity

import (
	"strings"

	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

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

// hasChild reports whether n has a child, named or not, of kind k.
func hasChild(n ts.Node, k string) bool {
	for _, c := range n.Children() {
		if c.Kind() == k {
			return true
		}
	}
	return false
}

// Kotlin's rules. Its grammar gives && and || nodes of their own
// (conjunction_expression, disjunction_expression), one per operator, and
// Elvis (?:) too. A when entry without a condition is `else`. An else-if is
// an if that is the whole else body.
var Kotlin = &Rules{
	Functions: set("function_declaration", "secondary_constructor", "anonymous_initializer", "lambda_literal",
		"anonymous_function", "getter", "setter"),
	Branches: set("if_expression", "for_statement", "while_statement", "do_while_statement", "catch_block",
		"conjunction_expression", "disjunction_expression", "elvis_expression"),
	Cases:   set("when_entry"),
	Default: func(n ts.Node) bool { return !hasChild(n, "when_condition") },
	Nesting: set("if_expression", "for_statement", "while_statement", "do_while_statement", "when_expression",
		"try_expression"),
	ElseIf: func(n ts.Node) bool {
		p := n.Parent()
		return p.Kind() == "control_structure_body" && p.Field() == "alternative" && len(p.NamedChildren()) == 1
	},
}

// C#'s rules. A switch section with no pattern is `default`, an arm whose
// pattern is a discard (`_ =>`) is the wildcard; a `when` guard is a
// branch of its own.
var CSharp = &Rules{
	Functions: set("method_declaration", "constructor_declaration", "destructor_declaration", "operator_declaration",
		"conversion_operator_declaration", "local_function_statement", "accessor_declaration", "lambda_expression",
		"anonymous_method_expression"),
	Branches: set("if_statement", "for_statement", "foreach_statement", "while_statement", "do_statement",
		"catch_clause", "conditional_expression", "when_clause"),
	Cases: set("switch_section", "switch_expression_arm"),
	Default: func(n ts.Node) bool {
		kids := n.NamedChildren()
		if n.Kind() == "switch_expression_arm" {
			return len(kids) == 0 || kids[0].Kind() == "discard"
		}
		for _, c := range kids {
			if strings.HasSuffix(c.Kind(), "pattern") {
				return false
			}
		}
		return true
	},
	Operators: set("&&", "||", "??"),
	Nesting: set("if_statement", "for_statement", "foreach_statement", "while_statement", "do_statement",
		"switch_statement", "switch_expression", "try_statement"),
	ElseIf: inElse,
}

// Swift's rules. && and || are nodes of their own, as in Kotlin, and so is
// ??; guard is a branch. A switch entry with the default keyword is the
// default. An else-if is an if directly inside an if.
var Swift = &Rules{
	Functions: set("function_declaration", "init_declaration", "deinit_declaration", "subscript_declaration",
		"lambda_literal", "computed_getter", "computed_setter", "computed_modify", "willset_clause", "didset_clause"),
	Branches: set("if_statement", "guard_statement", "for_statement", "while_statement", "repeat_while_statement",
		"catch_block", "ternary_expression", "conjunction_expression", "disjunction_expression",
		"nil_coalescing_expression"),
	Cases:   set("switch_entry"),
	Default: func(n ts.Node) bool { return hasChild(n, "default_keyword") },
	Nesting: set("if_statement", "guard_statement", "for_statement", "while_statement", "repeat_while_statement",
		"switch_statement", "do_statement"),
	ElseIf: func(n ts.Node) bool { return n.Parent().Kind() == n.Kind() },
}

// C's and C++'s rules (one table: the C++ grammar extends C's). A case
// without a value is `default`. Preprocessor conditionals are not
// counted: they choose code at build time, not paths at run time.
var CFamily = &Rules{
	Functions: set("function_definition", "lambda_expression"),
	Branches: set("if_statement", "for_statement", "for_range_loop", "while_statement", "do_statement",
		"catch_clause", "conditional_expression"),
	Cases:     set("case_statement"),
	Default:   func(n ts.Node) bool { return n.ChildByField("value").IsNull() },
	Operators: set("&&", "||"),
	Nesting: set("if_statement", "for_statement", "for_range_loop", "while_statement", "do_statement",
		"switch_statement", "try_statement"),
	ElseIf: inElse,
}

// Zig's rules. if, while and for are statements or expressions; catch and
// orelse take the error or null path, so each is a branch. A switch prong
// whose case is `else` is the default.
var Zig = &Rules{
	Functions: set("function_declaration"),
	Branches: set("if_statement", "if_expression", "for_statement", "for_expression", "while_statement",
		"while_expression", "catch_expression"),
	Cases:     set("switch_case"),
	Default:   func(n ts.Node) bool { return hasChild(n, "else") },
	Operators: set("and", "or", "orelse"),
	Nesting: set("if_statement", "if_expression", "for_statement", "for_expression", "while_statement",
		"while_expression", "switch_expression"),
	ElseIf: inElse,
}

// Lua's rules. elseif is a branch of its if, not nested in it.
var Lua = &Rules{
	Functions: set("function_declaration", "function_definition"),
	Branches:  set("if_statement", "elseif_statement", "for_statement", "while_statement", "repeat_statement"),
	Operators: set("and", "or"),
	Nesting:   set("if_statement", "for_statement", "while_statement", "repeat_statement"),
}

// Bash's rules. until loops parse as while_statement. A case item matching
// `*` is the default. && and || join commands in a list, as unnamed tokens.
var Bash = &Rules{
	Functions: set("function_definition"),
	Branches:  set("if_statement", "elif_clause", "for_statement", "c_style_for_statement", "while_statement"),
	Cases:     set("case_item"),
	Default: func(n ts.Node) bool {
		v := n.ChildByField("value")
		return !v.IsNull() && v.Text() == "*"
	},
	Operators:      set("&&", "||"),
	OperatorTokens: set("list"),
	Nesting:        set("if_statement", "for_statement", "c_style_for_statement", "while_statement", "case_statement"),
}
