package complexity

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

func TestGo(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       Measures
	}{
		{"straight", `x := 1; _ = x`, Measures{1, 0}},
		// if, else if: two branches; the else-if chain stays at depth 1.
		{"elseif", `if a { } else if b { } else { }`, Measures{3, 1}},
		{"loops", `for i := 0; i < 3; i++ { for range s { if a && b || c { } } }`, Measures{6, 3}},
		// Two cases and a default: the default adds nothing.
		{"switch", `switch a { case 1: case 2, 3: default: }`, Measures{3, 1}},
		{"select", `select { case <-c: default: }`, Measures{2, 1}},
		{"typeswitch", `switch a.(type) { case int: case string: }`, Measures{3, 1}},
		// A closure is not counted toward the function around it.
		{"closure", `f := func() { if a { if b { } } }; f()`, Measures{1, 0}},
		{"init", `if err := g(); err != nil { return }`, Measures{2, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := "package p\nfunc f() {\n" + tc.body + "\n}\n"
			f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0)
			if err != nil {
				t.Fatal(err)
			}
			body := f.Decls[0].(*ast.FuncDecl).Body
			if got := Go(body); got != tc.want {
				t.Fatalf("Go = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func parse(t *testing.T, l *ts.Language, src string) *ts.Tree {
	t.Helper()
	p, err := ts.NewParser(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close(context.Background()) })
	tree, err := p.Parse(context.Background(), []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// firstFunction measures the first function node in src.
func firstFunction(t *testing.T, l *ts.Language, r *Rules, src string) Measures {
	t.Helper()
	var got *Measures
	parse(t, l, src).Root().Walk(func(n ts.Node) bool {
		if got == nil && r.Functions[n.Kind()] {
			m := r.Of(n)
			got = &m
		}
		return got == nil
	})
	if got == nil {
		t.Fatal("no function")
	}
	return *got
}

func TestLanguages(t *testing.T) {
	for _, tc := range []struct {
		name string
		l    *ts.Language
		r    *Rules
		src  string
		want Measures
	}{
		{"python", ts.Python, Python, `def f(a):
    if a and b or c:
        pass
    elif x:
        pass
    else:
        pass
    for i in y:
        while z:
            try:
                pass
            except E:
                pass
    q = 1 if a else 2
    r = [i for i in y if i]
    match a:
        case 1:
            pass
        case _:
            pass
    g = lambda: 1 if a else 2
`,
			// if, and, or, elif, for, while, except, conditional, for_in,
			// if_clause, one non-wildcard case: 11 + 1. Deepest: for >
			// while > try.
			Measures{12, 3}},
		{"typescript", ts.TypeScript, TypeScript, `function f(a) {
  if (a && b || c ?? d) {} else if (x) {} else {}
  for (;;) { for (const k of y) { while (z) {} } }
  do {} while (z);
  switch (a) { case 1: break; case 2: break; default: }
  try {} catch (e) {}
  const q = a ? 1 : 2;
  const g = () => { if (a) {} };
}`,
			// if, &&, ||, ??, else if, for, for-of, while, do, 2 cases,
			// catch, ternary: 13 + 1; the arrow function is its own.
			Measures{14, 3}},
		{"java", ts.Java, Java, `class C { int m(int a) {
  if (a > 0 && b || c) {} else if (x) {}
  for (int i=0;;) { for (int k : y) {} }
  while (z) {} do {} while (z);
  switch (a) { case 1: break; default: }
  switch (a) { case 1 -> {} case 2 -> {} default -> {} }
  try {} catch (E e) {}
  int q = a ? 1 : 2;
  Runnable r = () -> { if (a) {} };
  return 0;
} }`,
			// if, &&, ||, else if, for, for-each, while, do, 3 labels,
			// catch, ternary: 13 + 1.
			Measures{14, 2}},
		{"rust", ts.Rust, Rust, `fn f(a: i32) -> i32 {
  if a > 0 && b || c {} else if x {}
  for i in y { loop { if q { break; } } }
  while z {}
  match a { 1 => {}, 2 => {}, _ => {} }
  if let Some(v) = o {}
  let g = |x| if x { 1 } else { 2 };
  let r = h()?;
  0
}`,
			// if, &&, ||, else if, for, if, while, 2 arms, if let: 10 + 1.
			// Deepest: for > loop > if.
			Measures{11, 3}},
		{"kotlin", ts.Kotlin, Kotlin, `fun f(a: Int): Int {
  if (a > 0 && b || c) {
  } else if (x) {
  }
  for (i in y) {
    while (z) {}
  }
  do {} while (z)
  when (a) {
    1 -> {}
    2, 3 -> {}
    else -> {}
  }
  try {} catch (e: E) {}
  val q = a ?: 2
  val g = { x: Int -> if (x > 0) 1 else 2 }
  return 0
}
`,
			// if, &&, ||, else if, for, while, do, 2 entries, catch, ?:: 11 + 1.
			Measures{12, 2}},
		{"csharp", ts.CSharp, CSharp, `class C { int M(int a) {
  if (a > 0 && b || c) {} else if (x) {}
  for (;;) { foreach (var k in y) { while (z) {} } }
  do {} while (z);
  switch (a) { case 1: case 2: break; case int v when v > 0: break; default: break; }
  var s = a switch { 1 => 1, _ => 2 };
  try {} catch (E e) {}
  var q = a ? 1 : 2;
  var n = a ?? b;
  Func<int> g = () => a ? 1 : 2;
  return 0;
} }`,
			// if, &&, ||, else if, for, foreach, while, do, 3 sections, when,
			// 1 arm, catch, ?:, ??: 16 + 1.
			Measures{17, 3}},
		{"swift", ts.Swift, Swift, `func f(a: Int) -> Int {
  if a > 0 && b || c {
  } else if x {
  }
  for i in y {
    while z {}
  }
  repeat {} while z
  guard a else { return 0 }
  switch a {
  case 1: break
  case 2, 3: break
  default: break
  }
  do { try g() } catch { }
  let q = a ? 1 : 2
  let n = a ?? b
  let g = { (x: Int) in x > 0 ? 1 : 2 }
  return 0
}
`,
			// if, &&, ||, else if, for, while, repeat, guard, 2 entries,
			// catch, ?:, ??: 13 + 1.
			Measures{14, 2}},
		{"c", ts.C, CFamily, `int f(int a) {
  if (a > 0 && b || c) {} else if (x) {}
  for (;;) { while (z) { do {} while (y); } }
  switch (a) { case 1: break; case 2: break; default: break; }
  int q = a ? 1 : 2;
  return 0;
}`,
			// if, &&, ||, else if, for, while, do, 2 cases, ?:: 10 + 1.
			Measures{11, 3}},
		{"cpp", ts.CPP, CFamily, `int f(int a) {
  for (auto k : y) { try { g(); } catch (E e) { if (a) {} } }
  auto g = [](int x) { return x ? 1 : 2; };
  return 0;
}`,
			// for, catch, if: 3 + 1; the if is in a catch of a try in a for.
			Measures{4, 3}},
		{"zig", ts.Zig, Zig, `fn f(a: i32) i32 {
    if (a > 0 and b or c) {} else if (x) {}
    for (y) |i| { while (z) {} }
    switch (a) { 1 => {}, 2, 3 => {}, else => {} }
    const q = g() catch 0;
    const r = o orelse 1;
    const s = if (a) 1 else 2;
    return 0;
}
`,
			// if, and, or, else if, for, while, 2 prongs, catch, orelse, if: 11 + 1.
			Measures{12, 2}},
		{"lua", ts.Lua, Lua, `function f(a)
  if a and b or c then
  elseif x then
  else
  end
  for i = 1, 3 do
    while z do
      repeat until w
    end
  end
  local g = function() if a then end end
  return 0
end
`,
			// if, and, or, elseif, for, while, repeat: 7 + 1.
			Measures{8, 3}},
		{"bash", ts.Bash, Bash, `f() {
  if [ a ] && b || c; then :; elif x; then :; else :; fi
  for i in y; do while z; do :; done; done
  case $a in 1) :;; 2|3) :;; *) :;; esac
  for ((i=0;i<3;i++)); do :; done
}
`,
			// if, &&, ||, elif, for, while, 2 items, for ((...)): 9 + 1.
			Measures{10, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := firstFunction(t, tc.l, tc.r, tc.src); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestMeasure: measures land on the innermost declaration around each
// function, a closure without a declaration of its own is recorded
// nowhere, and straight-line functions get no attributes.
func TestMeasure(t *testing.T) {
	src := "class C:\n    def m(self):\n        if a:\n            g = lambda: 1 if b else 2\n\n    def n(self):\n        return 1\n"
	tree := parse(t, ts.Python, src)
	span := func(from, to string) (int, int) {
		s := strings.Index(src, from)
		e := strings.Index(src, to) + len(to)
		return s, e
	}
	cs, ce := span("class C:", "return 1")
	ms, me := span("def m(self):", "else 2")
	ns, ne := span("def n(self):", "return 1")
	class := &resolve.Def{Kind: "class", SpanStart: cs, SpanEnd: ce}
	m := &resolve.Def{Kind: "method", SpanStart: ms, SpanEnd: me, Attrs: map[string]any{"test": true}}
	n := &resolve.Def{Kind: "method", SpanStart: ns, SpanEnd: ne}
	shared := m.Attrs
	Measure(tree, Python, []*resolve.Def{class, m, n})
	if class.Attrs != nil || n.Attrs != nil {
		t.Fatalf("class %v, n %v: want no attributes", class.Attrs, n.Attrs)
	}
	if m.Attrs[codegraph.AttrComplexity] != 2 || m.Attrs[codegraph.AttrNesting] != 1 || m.Attrs["test"] != true {
		t.Fatalf("m attrs = %v, want complexity 2, nesting 1, test kept", m.Attrs)
	}
	if len(shared) != 1 {
		t.Fatalf("the def's original attribute map was written: %v", shared)
	}
}
