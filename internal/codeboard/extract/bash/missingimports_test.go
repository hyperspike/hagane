package bash

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// A sourced repository path that is no file is counted; found files,
// variables it cannot evaluate, the home directory and hidden paths are
// not.
func TestMissingSources(t *testing.T) {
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
	write("lib/common.sh", "#!/bin/bash\nf() { :; }\n")
	write("lib/data.txt", "x\n")
	write("run.sh", "#!/bin/bash\nsource lib/common.sh\n. lib/gone.sh\nsource \"$UNKNOWN/x.sh\"\nsource ~/.bashrc\nsource .local/env\nsource conf/.env\nsource /etc/os-release\nsource lib/data.txt\n")
	g := extracttest.Run(t, Extractor{}, root)
	if got := g.Nodes["run.sh"].Attrs[codegraph.AttrUnresolvedImports]; got != 1 {
		t.Errorf("run.sh unresolved_imports = %v, want 1 (lib/gone.sh)", got)
	}
}
