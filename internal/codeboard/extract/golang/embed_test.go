package golang_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
	"github.com/hyperspike/hagane/internal/codeboard/extract/web"
)

// TestEmbed: //go:embed variables reference the files they embed, and an
// embed of a Vite project's build output references the project.
func TestEmbed(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/embed", golang.Extractor{}, typescript.Extractor{}, web.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex  = codegraph.ProvenanceExtracted
		inf = codegraph.ProvenanceInferred
		p   = "internal/portal"
	)
	g.WantEdges(t, map[string]string{
		// A glob and a directory.
		p + "::assets -references-> " + p + "/templates/a.html": ex,
		p + "::assets -references-> " + p + "/templates/b.html": ex,
		p + "::assets -references-> " + p + "/static/app.css":   ex,
		// A quoted name with a space.
		p + "::greeting -references-> " + p + "/hello world.txt": ex,
		// Build output that is not in the corpus: the Vite project.
		p + "::ui -references-> web/index.html":     inf,
		p + "::ui -references-> web/vite.config.ts": inf,
	})
	g.NoEdges(t,
		// A directory's _ and . files are not embedded without all:.
		p+"::assets -references-> "+p+"/static/_draft.css",
		p+"::assets -references-> "+p+"/static/.hidden",
	)
	if e := g.Edges[p+"::greeting -references-> "+p+"/hello world.txt"]; e.Line != 11 {
		t.Errorf("greeting embed at line %d, want 11", e.Line)
	}
}
