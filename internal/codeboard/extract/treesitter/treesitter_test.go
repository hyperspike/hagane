package treesitter

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

func parse(t *testing.T, lang *Language, src string) *Tree {
	t.Helper()
	ctx := context.Background()
	p, err := NewParser(ctx, lang)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close(ctx)
	tree, err := p.Parse(ctx, []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestGrammars(t *testing.T) {
	for _, tc := range []struct {
		lang *Language
		src  string
		want string
	}{
		{Python, "def f(x):\n    return g(x)\n",
			"(module (function_definition name: (identifier) parameters: (parameters (identifier)) body: (block (return_statement (call function: (identifier) arguments: (argument_list (identifier)))))))"},
		{TypeScript, "export function f(x: number): T { return g(x) }",
			"(program (export_statement declaration: (function_declaration name: (identifier) parameters: (formal_parameters (required_parameter pattern: (identifier) type: (type_annotation (predefined_type)))) return_type: (type_annotation (type_identifier)) body: (statement_block (return_statement (call_expression function: (identifier) arguments: (arguments (identifier))))))))"},
		{TSX, "const a = <A b={c} />;",
			"(program (lexical_declaration (variable_declarator name: (identifier) value: (jsx_self_closing_element name: (identifier) attribute: (jsx_attribute (property_identifier) (jsx_expression (identifier)))))))"},
		{Rust, "fn f(x: u8) -> u8 { g(x) }",
			"(source_file (function_item name: (identifier) parameters: (parameters (parameter pattern: (identifier) type: (primitive_type))) return_type: (primitive_type) body: (block (call_expression function: (identifier) arguments: (arguments (identifier))))))"},
		{HTML, `<a href="x.html" class=b>t</a><style>.c{}</style>`,
			"(document (element (start_tag (tag_name) (attribute (attribute_name) (quoted_attribute_value (attribute_value))) (attribute (attribute_name) (attribute_value))) (text) (end_tag (tag_name))) (style_element (start_tag (tag_name)) (raw_text) (end_tag (tag_name))))"},
		{CSS, ".a:hover{color:var(--x)}",
			"(stylesheet (rule_set (selectors (pseudo_class_selector (class_selector (class_name (identifier))) (class_name (identifier)))) (block (declaration (property_name) (call_expression (function_name) (arguments (plain_value)))))))"},
		{C, "int f(int x) { return g(x); }",
			"(translation_unit (function_definition type: (primitive_type) declarator: (function_declarator declarator: (identifier) parameters: (parameter_list (parameter_declaration type: (primitive_type) declarator: (identifier)))) body: (compound_statement (return_statement (call_expression function: (identifier) arguments: (argument_list (identifier)))))))"},
		{CPP, "namespace n { int A::f() { return g(); } }",
			"(translation_unit (namespace_definition name: (namespace_identifier) body: (declaration_list (function_definition type: (primitive_type) declarator: (function_declarator declarator: (qualified_identifier scope: (namespace_identifier) name: (identifier)) parameters: (parameter_list)) body: (compound_statement (return_statement (call_expression function: (identifier) arguments: (argument_list))))))))"},
		{Bash, "f() { g \"$1\"; }",
			"(program (function_definition name: (word) body: (compound_statement (command name: (command_name (word)) argument: (string (simple_expansion (variable_name)))))))"},
		{Java, "class A { int f(int x) { return g(x); } }",
			"(program (class_declaration name: (identifier) body: (class_body (method_declaration type: (integral_type) name: (identifier) parameters: (formal_parameters (formal_parameter type: (integral_type) name: (identifier))) body: (block (return_statement (method_invocation name: (identifier) arguments: (argument_list (identifier)))))))))"},
		{CSharp, "class A { int F(int x) => G(x); }",
			"(compilation_unit (class_declaration name: (identifier) body: (declaration_list (method_declaration returns: (predefined_type) name: (identifier) parameters: (parameter_list (parameter type: (predefined_type) name: (identifier))) body: (arrow_expression_clause (invocation_expression function: (identifier) arguments: (argument_list (argument (identifier)))))))))"},
		{Zig, "fn f(x: u8) u8 { return g(x); }",
			"(source_file (function_declaration name: (identifier) (parameters (parameter name: (identifier) type: (builtin_type))) type: (builtin_type) body: (block (expression_statement (return_expression (call_expression function: (identifier) (identifier)))))))"},
		{Lua, "function f(x) return g(x) end",
			"(chunk (function_declaration name: (identifier) parameters: (parameters name: (identifier)) body: (block (return_statement (expression_list (function_call name: (identifier) arguments: (arguments (identifier))))))))"},
		{Swift, "func f(x: Int) -> Int { g(x) }",
			"(source_file (function_declaration name: (simple_identifier) (parameter name: (simple_identifier) name: (user_type (type_identifier))) name: (user_type (type_identifier)) body: (function_body (statements (call_expression (simple_identifier) (call_suffix (value_arguments (value_argument value: (simple_identifier)))))))))"},
	} {
		t.Run(tc.lang.Name(), func(t *testing.T) {
			if got := parse(t, tc.lang, tc.src).Root().Sexp(); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// TestPythonLazyImports: the vendored grammar accepts PEP 810 lazy imports
// (Python 3.15) and still treats `lazy` as an ordinary name elsewhere.
func TestPythonLazyImports(t *testing.T) {
	src := "lazy import os\nlazy from a.b import c as d\nlazy = 1\nlazy(x)\nlazy.foo()\ndef lazy(): pass\nt = t\"hi {x}\"\n"
	root := parse(t, Python, src).Root()
	var kinds []string
	for _, c := range root.NamedChildren() {
		if c.IsError() || c.Missing() {
			t.Fatalf("parse error at line %d: %s", c.StartLine(), root.Sexp())
		}
		kinds = append(kinds, c.Kind())
	}
	want := "import_statement import_from_statement expression_statement expression_statement expression_statement function_definition expression_statement"
	if got := strings.Join(kinds, " "); got != want {
		t.Fatalf("statements:\n got %s\nwant %s", got, want)
	}
	for i, c := range root.NamedChildren()[:2] {
		if !c.HasChild("lazy") {
			t.Errorf("statement %d has no lazy token", i)
		}
	}
	if root.NamedChildren()[2].HasChild("lazy") {
		t.Error("assignment to lazy parsed as a lazy import")
	}
}

func TestNodeAPI(t *testing.T) {
	tree := parse(t, Python, "class A(B):\n    def m(self):\n        pass\n")
	cls := tree.Root().NamedChildren()[0]
	if got := cls.ChildByField("name").Text(); got != "A" {
		t.Errorf("name = %q", got)
	}
	m := cls.ChildByField("body").NamedChildren()[0]
	if m.Kind() != "function_definition" || m.StartLine() != 2 || m.EndLine() != 3 {
		t.Errorf("method: %s lines %d-%d", m.Kind(), m.StartLine(), m.EndLine())
	}
	if m.Parent().Parent().Kind() != "class_definition" {
		t.Errorf("parent chain broken")
	}
	if !m.HasChild("def") || m.ChildOfKind("def").Named() {
		t.Error("anonymous def token missing")
	}
	var null Node
	if null.ChildByField("x").Parent().Text() != "" || !null.IsNull() {
		t.Error("null node chaining")
	}
}

// TestDeepNesting: deeply nested input neither overflows the module's stack
// nor loses parent links.
func TestDeepNesting(t *testing.T) {
	const depth = 20000
	src := "x = " + strings.Repeat("[", depth) + strings.Repeat("]", depth) + "\n"
	tree := parse(t, Python, src)
	// Preorder visits parents first, so each depth is its parent's plus one.
	depths := map[Node]int{}
	deepest, max := Node{}, 0
	tree.Root().Walk(func(n Node) bool {
		d := 0
		if p := n.Parent(); !p.IsNull() {
			d = depths[p] + 1
		}
		depths[n] = d
		if d > max {
			deepest, max = n, d
		}
		return true
	})
	if max < depth {
		t.Fatalf("max depth %d < %d (%s)", max, depth, deepest.Kind())
	}
}

func TestParserReuseAndConcurrency(t *testing.T) {
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := NewParser(ctx, Rust)
			if err != nil {
				errs <- err
				return
			}
			defer p.Close(ctx)
			for i := range 50 {
				src := strings.Repeat("fn f() {}\n", i+1)
				tree, err := p.Parse(ctx, []byte(src))
				if err != nil {
					errs <- err
					return
				}
				if n := len(tree.Root().NamedChildren()); n != i+1 {
					t.Errorf("got %d items, want %d", n, i+1)
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestTooLarge(t *testing.T) {
	ctx := context.Background()
	p, err := NewParser(ctx, Python)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close(ctx)
	if _, err := p.Parse(ctx, make([]byte, MaxSource+1)); err != ErrTooLarge {
		t.Fatalf("err = %v", err)
	}
	if _, err := p.Parse(ctx, []byte("x = 1\n")); err != nil {
		t.Fatalf("parser unusable after rejecting a large file: %v", err)
	}
}

// TestParseFiles: results keep input order across workers, oversized files
// are skipped with a warning, and a large file (which retires its
// instance) does not disturb the files after it.
func TestParseFiles(t *testing.T) {
	fsys := fstest.MapFS{}
	var paths []string
	for i := range 40 {
		p := fmt.Sprintf("m%02d.py", i)
		body := strings.Repeat(fmt.Sprintf("def f%d(): pass\n", i), i+1)
		switch i {
		case 7:
			body = strings.Repeat("x = [1, 2, 3]\n", 60000) // ~840 KB: parsed alone
		case 9:
			body = strings.Repeat("#", MaxSource+1)
		}
		fsys[p] = &fstest.MapFile{Data: []byte(body)}
		paths = append(paths, p)
	}
	got, ok, warnings, err := ParseFiles(context.Background(), fsys, paths, func(string) *Language { return Python },
		func(p string, tree *Tree) string { return fmt.Sprintf("%s:%d", p, len(tree.Root().NamedChildren())) })
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "m09.py: skipped") {
		t.Errorf("warnings = %v", warnings)
	}
	for i, p := range paths {
		want := fmt.Sprintf("%s:%d", p, i+1)
		switch i {
		case 7:
			want = p + ":60000"
		case 9:
			if ok[i] {
				t.Errorf("%s parsed", p)
			}
			continue
		}
		if !ok[i] || got[i] != want {
			t.Errorf("result %d = %q (ok %v), want %q", i, got[i], ok[i], want)
		}
	}
}
