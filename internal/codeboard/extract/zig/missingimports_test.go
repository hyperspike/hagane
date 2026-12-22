package zig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// An @import of a .zig file that is not in the repository is counted;
// std, packages and found files are not.
func TestMissingImports(t *testing.T) {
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
	write("src/item.zig", "pub const Item = struct {};\n")
	write("src/main.zig", "const std = @import(\"std\");\nconst item = @import(\"item.zig\");\nconst gone = @import(\"gone.zig\");\nconst dep = @import(\"somepkg\");\nconst up = @import(\"../../outside.zig\");\npub fn main() void { _ = @import(\"gone2.zig\").x; }\n")
	g := extracttest.Run(t, Extractor{}, root)
	if got := g.Nodes["src/main.zig"].Attrs[codegraph.AttrUnresolvedImports]; got != 2 {
		t.Errorf("src/main.zig unresolved_imports = %v, want 2 (gone.zig, gone2.zig)", got)
	}
	if got, ok := g.Nodes["src/item.zig"].Attrs[codegraph.AttrUnresolvedImports]; ok {
		t.Errorf("src/item.zig unresolved_imports = %v, want none", got)
	}
}
