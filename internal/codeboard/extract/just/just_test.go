package just

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

const ex = codegraph.ProvenanceExtracted

func TestJust(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"justfile::build":     "recipe",
		"justfile::test":      "recipe",
		"justfile::cleanup":   "recipe",
		"common.just::shared": "recipe",
		"sub/mod.just::x":     "recipe",
	})
	for k, want := range map[string]string{
		"justfile::build": "Build everything.", // the comment above
		"justfile::test":  "Run the tests",     // [doc]
	} {
		if got := g.Nodes[k].Summary; got != want {
			t.Errorf("%s summary %q, want %q", k, got, want)
		}
	}
	if s := g.Nodes["justfile::test"].Signature; s != `test kind="all" *flags` {
		t.Errorf("signature %q", s)
	}
	for _, k := range []string{"justfile::_helper", "justfile::cleanup"} {
		if g.Nodes[k].Attrs["private"] != true {
			t.Errorf("%s not private", k)
		}
	}
	g.WantEdges(t, map[string]string{
		// Dependencies, with arguments and after &&, and `just x` lines.
		"justfile::build -calls-> justfile::lint":    ex,
		"justfile::build -calls-> justfile::test":    ex,
		"justfile::build -calls-> justfile::cleanup": ex,
		"justfile::lint -calls-> justfile::fmt":      ex,
		// import and mod.
		"justfile -imports-> common.just":  ex,
		"justfile -imports-> sub/mod.just": ex,
		// What recipes run, including a shebang recipe and a Dockerfile.
		"justfile::test -references-> scripts/prep.sh":    ex,
		"justfile::shebang -references-> scripts/prep.sh": ex,
		"justfile::image -references-> deploy/Dockerfile": ex,
		// Environment: export, set export, env() and $NAME in a recipe.
		"justfile -configures-> env:TOKEN":          ex,
		"justfile -configures-> env:VERSION":        ex,
		"justfile -references-> env:API_TOKEN":      ex,
		"justfile::test -references-> env:HOME_DIR": ex,
	})
}
