package python

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// A relative import that matches no file is counted on the file node;
// absolute imports (dependencies) and resolved relative ones are not.
func TestMissingRelativeImports(t *testing.T) {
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
	write("pkg/__init__.py", "")
	write("pkg/util.py", "def helper():\n    return 1\n")
	write("pkg/main.py", `import requests
from . import util
from .util import helper
from .gone import thing, other
from .. import nowhere
from . import missing_mod
`)
	write("pkg/clean.py", "from .util import helper\nimport os\n")
	g := extracttest.Run(t, Extractor{}, root)
	// .gone (one statement, two names) and .. nowhere. from . import
	// missing_mod is not counted: pkg/__init__.py may define the name.
	if got := g.Nodes["pkg/main.py"].Attrs[codegraph.AttrUnresolvedImports]; got != 2 {
		t.Errorf("pkg/main.py unresolved_imports = %v, want 2", got)
	}
	if got, ok := g.Nodes["pkg/clean.py"].Attrs[codegraph.AttrUnresolvedImports]; ok {
		t.Errorf("pkg/clean.py unresolved_imports = %v, want none", got)
	}
}
