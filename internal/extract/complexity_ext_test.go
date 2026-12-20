package extract_test

import (
	"os"
	"path/filepath"
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/golang"
	"vouchersecurity.com/codeboard/internal/extract/java"
	"vouchersecurity.com/codeboard/internal/extract/python"
	"vouchersecurity.com/codeboard/internal/extract/rust"
	"vouchersecurity.com/codeboard/internal/extract/typescript"
)

// TestComplexityAttrs: every measured language's extractor records
// complexity and nesting on its functions and methods
// (docs/decisions/code-complexity.md), and leaves straight-line ones bare.
func TestComplexityAttrs(t *testing.T) {
	root := t.TempDir()
	for name, src := range map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.21\n",
		"m.go": "package m\n\nfunc Branchy(a, b bool) int {\n\tif a && b {\n\t\tfor {\n\t\t\treturn 1\n\t\t}\n\t}\n\treturn 0\n}\n\n" +
			"func Plain() int { return 1 }\n",
		"m.py":   "def branchy(a):\n    if a:\n        for x in a:\n            pass\n\ndef plain():\n    return 1\n",
		"m.ts":   "export function branchy(a: number) {\n  if (a > 0 || a < -1) {\n    while (a) {}\n  }\n}\n\nexport function plain() { return 1 }\n",
		"M.java": "class M {\n  int branchy(int a) {\n    if (a > 0) { for (;;) {} }\n    return a;\n  }\n  int plain() { return 1; }\n}\n",
		"m.rs":   "pub fn branchy(a: i32) -> i32 {\n    match a {\n        1 => { if a > 0 { 1 } else { 2 } }\n        _ => 0,\n    }\n}\n\npub fn plain() -> i32 { 1 }\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g := extracttest.RunAll(t, root, golang.Extractor{}, python.Extractor{}, typescript.Extractor{}, java.Extractor{}, rust.Extractor{})
	for key, want := range map[string][2]int{
		".::Branchy":        {4, 2}, // if, &&, for; for inside if
		"m.py::branchy":     {3, 2},
		"m.ts::branchy":     {4, 2}, // if, ||, while
		"M.java::M.branchy": {3, 2},
		"m.rs::branchy":     {3, 2}, // one arm besides _, if; if inside match
	} {
		n, ok := g.Nodes[key]
		if !ok {
			g.Dump(t)
			t.Fatalf("no node %s", key)
		}
		if n.Attrs[codegraph.AttrComplexity] != want[0] || n.Attrs[codegraph.AttrNesting] != want[1] {
			t.Errorf("%s attrs = %v, want complexity %d, nesting %d", key, n.Attrs, want[0], want[1])
		}
	}
	for _, key := range []string{".::Plain", "m.py::plain", "m.ts::plain", "M.java::M.plain", "m.rs::plain"} {
		n, ok := g.Nodes[key]
		if !ok {
			t.Fatalf("no node %s", key)
		}
		if _, set := n.Attrs[codegraph.AttrComplexity]; set {
			t.Errorf("%s attrs = %v, want no complexity on straight-line code", key, n.Attrs)
		}
	}
}
