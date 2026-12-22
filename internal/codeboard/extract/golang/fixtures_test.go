package golang

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// Tests link to the testdata fixtures they name, which extraction
// otherwise skips, through bare file nodes.
func TestFixtures(t *testing.T) {
	// Fixture refs resolve in extract.Extract, as a client runs it.
	g := extracttest.RunAll(t, "testdata/fixtures", Extractor{})
	const td = "plug/testdata/"
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantNodes(t, map[string]string{td + "golden.json": "file", td + "cases/a.txt": "file", td + "cases/b.txt": "file"})
	g.WantEdges(t, map[string]string{
		"plug::TestFile -references-> " + td + "golden.json":     ex,
		"plug::TestJoin -references-> " + td + "cases/a.txt":     ex,
		"plug::TestDir -references-> " + td + "cases/a.txt":      inf,
		"plug::TestDir -references-> " + td + "cases/b.txt":      inf,
		"plug::TestComputed -references-> " + td + "golden.json": inf, // the "testdata" prefix
		"plug::TestComputed -references-> " + td + "cases/b.txt": inf,
	})
	g.NoEdges(t,
		"plug::Load -references-> "+td+"golden.json", // not a test
		"plug::TestJoin -references-> "+td+"cases/b.txt",
		"plug::TestComputed -references-> "+td+".cache/x", // hidden directories are skipped
	)
	for _, k := range []string{td + "nope.json", td + ".cache/x"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
}
