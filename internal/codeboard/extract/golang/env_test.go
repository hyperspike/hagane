package golang

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

func TestExtractEnv(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/env")
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		// Literal and named constant names.
		"cfg::Load -references-> env:APP_URL":   ex,
		"cfg::Load -references-> env:APP_TOKEN": ex,
		"cfg::Load -references-> env:APP_DEBUG": ex,
		// Through a function and a method that pass a parameter to os.Getenv.
		"cfg::Load -references-> env:APP_TIMEOUT_DEFAULT": ex,
		"cfg::Ports -references-> env:APP_PORT":           ex,
		// A name computed in a loop: the constants in the function.
		"cfg::Load -references-> env:APP_TIMEOUT": inf,
		// Writes, in code and in tests.
		"cfg::Export -configures-> env:APP_CHILD": ex,
		"cfg::TestLoad -configures-> env:APP_URL": ex,
	})
	g.NoEdges(t,
		"cfg::NotEnv -references-> env:APP_NOT_A_VARIABLE",
		// The wrappers' own reads name no variable.
		"cfg::Duration -references-> env:key",
	)
	if _, ok := g.Nodes[extract.EnvKey("APP_NOT_A_VARIABLE")]; ok {
		t.Error("a string constant outside an environment read became a variable")
	}
	if n, f := g.Nodes["env:APP_URL"], g.NodeFile["env:APP_URL"]; n.Kind != extract.EnvKind || n.Name != "APP_URL" || f != extract.EnvPath {
		t.Errorf("APP_URL node %+v in %s", n, f)
	}
	if e := g.Edges["cfg::Load -references-> env:APP_TIMEOUT"]; e.Confidence != envInferred {
		t.Errorf("computed name confidence %d", e.Confidence)
	}
}
