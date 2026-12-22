package rust

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// A `mod x;` whose file is missing is counted on the declaring file;
// modules found, inline modules, and ones a cfg_attr path may place are not.
func TestMissingModules(t *testing.T) {
	root := t.TempDir()
	write := func(rel, text string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\n")
	write("src/lib.rs", "mod found;\nmod gone;\nmod inline { pub fn f() {} }\n#[cfg_attr(windows, path = \"win.rs\")]\nmod plat;\nmod also_gone;\n")
	write("src/found.rs", "mod nested_gone;\npub fn g() {}\n")
	g := extracttest.Run(t, Extractor{}, root)
	if got := g.Nodes["src/lib.rs"].Attrs[codegraph.AttrUnresolvedImports]; got != 2 {
		t.Errorf("src/lib.rs unresolved_imports = %v, want 2 (gone, also_gone)", got)
	}
	if got := g.Nodes["src/found.rs"].Attrs[codegraph.AttrUnresolvedImports]; got != 1 {
		t.Errorf("src/found.rs unresolved_imports = %v, want 1", got)
	}
}
