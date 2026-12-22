package makefile

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

const ex = codegraph.ProvenanceExtracted

func TestMakefile(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"Makefile::all":       "target",
		"Makefile::build":     "target",
		"Makefile::bin/app":   "target", // through a literal variable
		"Makefile::test":      "target",
		"Makefile::clean":     "target",
		"common.mk::fmt":      "target",
		"sub/Makefile::check": "target",
	})
	for k, want := range map[string]string{
		"Makefile::all":       "Build and test everything", // ## on the rule line
		"Makefile::build":     "Compiles the app.",         // the comment above
		"Makefile::lint":      "Lint the sources",
		"sub/Makefile::check": "Check the sub-project",
	} {
		if got := g.Nodes[k].Summary; got != want {
			t.Errorf("%s summary %q, want %q", k, got, want)
		}
	}
	if g.Nodes["Makefile::test"].Attrs["phony"] != true || g.Nodes["Makefile::bin/app"].Attrs["phony"] != nil {
		t.Error("phony attrs wrong")
	}
	for _, k := range []string{"Makefile::%.o", "Makefile::.PHONY"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
	g.WantEdges(t, map[string]string{
		// Prerequisites that are targets, and sub-makes.
		"Makefile::all -calls-> Makefile::build":      ex,
		"Makefile::all -calls-> Makefile::test":       ex,
		"Makefile::build -calls-> Makefile::bin/app":  ex,
		"Makefile::lint -calls-> Makefile::build":     ex,
		"Makefile::lint -calls-> sub/Makefile::check": ex,
		// A prerequisite file, scripts through variables and interpreters,
		// a Dockerfile; a script beside a sub-Makefile.
		"Makefile::bin/app -references-> go.mod":          ex,
		"Makefile::test -references-> scripts/test.sh":    ex,
		"Makefile::test -references-> scripts/smoke.sh":   ex,
		"Makefile::docs -references-> tools/gen_docs.py":  ex,
		"Makefile::image -references-> deploy/Dockerfile": ex,
		"sub/Makefile::check -references-> sub/check.sh":  ex,
		"Makefile -imports-> common.mk":                   ex,
		// Environment: exports configure, $$NAME in recipes reads.
		"Makefile -configures-> env:DATABASE_URL":       ex,
		"Makefile -configures-> env:GOFLAGS":            ex,
		"Makefile::test -references-> env:DATABASE_URL": ex,
		"Makefile::test -references-> env:API_TOKEN":    ex,
	})
	g.NoEdges(t,
		"Makefile::test -references-> env:f", // a shell variable
	)
}
