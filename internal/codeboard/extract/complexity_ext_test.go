package extract_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/bash"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cfamily"
	"github.com/hyperspike/hagane/internal/codeboard/extract/csharp"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/java"
	"github.com/hyperspike/hagane/internal/codeboard/extract/lua"
	"github.com/hyperspike/hagane/internal/codeboard/extract/python"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rust"
	"github.com/hyperspike/hagane/internal/codeboard/extract/swift"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
	"github.com/hyperspike/hagane/internal/codeboard/extract/zig"
)

// TestComplexityAttrs: every language's extractor records complexity and
// nesting on its functions and methods (docs/decisions/code-complexity.md),
// and leaves straight-line ones bare.
func TestComplexityAttrs(t *testing.T) {
	cases := []struct {
		file, src      string
		branchy, plain string
		want           [2]int // complexity, nesting
	}{
		{"m.go", "package m\n\nfunc Branchy(a, b bool) int {\n\tif a && b {\n\t\tfor {\n\t\t\treturn 1\n\t\t}\n\t}\n\treturn 0\n}\n\n" +
			"func Plain() int { return 1 }\n",
			".::Branchy", ".::Plain", [2]int{4, 2}}, // if, &&, for; for inside if
		{"m.py", "def branchy(a):\n    if a:\n        for x in a:\n            pass\n\ndef plain():\n    return 1\n",
			"m.py::branchy", "m.py::plain", [2]int{3, 2}},
		{"m.ts", "export function branchy(a: number) {\n  if (a > 0 || a < -1) {\n    while (a) {}\n  }\n}\n\nexport function plain() { return 1 }\n",
			"m.ts::branchy", "m.ts::plain", [2]int{4, 2}}, // if, ||, while
		{"M.java", "class M {\n  int branchy(int a) {\n    if (a > 0) { for (;;) {} }\n    return a;\n  }\n  int plain() { return 1; }\n}\n",
			"M.java::M.branchy", "M.java::M.plain", [2]int{3, 2}},
		{"m.rs", "pub fn branchy(a: i32) -> i32 {\n    match a {\n        1 => { if a > 0 { 1 } else { 2 } }\n        _ => 0,\n    }\n}\n\npub fn plain() -> i32 { 1 }\n",
			"m.rs::branchy", "m.rs::plain", [2]int{3, 2}}, // one arm besides _, if; if inside match
		{"k.kt", "fun branchy(a: Int): Int {\n  if (a > 0) {\n    for (i in 1..a) {}\n  }\n  return a\n}\n\nfun plain(): Int = 1\n",
			"k.kt::branchy", "k.kt::plain", [2]int{3, 2}},
		{"K.cs", "class K {\n  int Branchy(int a) {\n    if (a > 0) { while (a > 0) {} }\n    return a;\n  }\n  int Plain() { return 1; }\n}\n",
			"K.cs::K.Branchy", "K.cs::K.Plain", [2]int{3, 2}},
		{"s.swift", "func branchy(a: Int) -> Int {\n  if a > 0 {\n    for _ in 0..<a {}\n  }\n  return a\n}\n\nfunc plain() -> Int { return 1 }\n",
			"s.swift::branchy", "s.swift::plain", [2]int{3, 2}},
		{"c.c", "int branchy(int a) {\n  if (a > 0) { while (a) {} }\n  return a;\n}\n\nint plain(void) { return 1; }\n",
			"c.c::branchy", "c.c::plain", [2]int{3, 2}},
		{"z.zig", "pub fn branchy(a: i32) i32 {\n    if (a > 0) {\n        while (true) {}\n    }\n    return a;\n}\n\npub fn plain() i32 {\n    return 1;\n}\n",
			"z.zig::branchy", "z.zig::plain", [2]int{3, 2}},
		{"l.lua", "function branchy(a)\n  if a then\n    for i = 1, 3 do end\n  end\nend\n\nfunction plain()\n  return 1\nend\n",
			"l.lua::branchy", "l.lua::plain", [2]int{3, 2}},
		{"b.sh", "#!/bin/sh\nbranchy() {\n  if [ \"$1\" ]; then\n    while true; do :; done\n  fi\n}\n\nplain() {\n  echo 1\n}\n",
			"b.sh::branchy", "b.sh::plain", [2]int{3, 2}},
	}
	root := t.TempDir()
	files := map[string]string{"go.mod": "module example.com/m\n\ngo 1.21\n"}
	for _, c := range cases {
		files[c.file] = c.src
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g := extracttest.RunAll(t, root, golang.Extractor{}, python.Extractor{}, typescript.Extractor{}, java.Extractor{},
		rust.Extractor{}, csharp.Extractor{}, swift.Extractor{}, cfamily.Extractor{}, zig.Extractor{}, lua.Extractor{},
		bash.Extractor{})
	for _, c := range cases {
		n, ok := g.Nodes[c.branchy]
		if !ok {
			g.Dump(t)
			t.Fatalf("no node %s", c.branchy)
		}
		if n.Attrs[codegraph.AttrComplexity] != c.want[0] || n.Attrs[codegraph.AttrNesting] != c.want[1] {
			t.Errorf("%s attrs = %v, want complexity %d, nesting %d", c.branchy, n.Attrs, c.want[0], c.want[1])
		}
		p, ok := g.Nodes[c.plain]
		if !ok {
			t.Fatalf("no node %s", c.plain)
		}
		if _, set := p.Attrs[codegraph.AttrComplexity]; set {
			t.Errorf("%s attrs = %v, want no complexity on straight-line code", c.plain, p.Attrs)
		}
	}
}
