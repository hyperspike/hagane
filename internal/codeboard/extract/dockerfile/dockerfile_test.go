package dockerfile

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/makefile"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
)

func TestDockerfile(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", golang.Extractor{}, Extractor{}, makefile.Extractor{}, yaml.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"deploy/Dockerfile::builder": "stage",
		"deploy/Dockerfile::test":    "stage",
		"deploy/Dockerfile::stage2":  "stage", // unnamed: by index
		"tools/Dockerfile::stage0":   "stage",
		"web/Dockerfile.ci::stage0":  "stage",
	})
	b := g.Nodes["deploy/Dockerfile::builder"]
	if b.Signature != "golang:1.25" || b.Summary != "Builds the binary." || b.StartLine != 4 || b.EndLine != 10 {
		t.Errorf("builder: %+v", b)
	}
	g.WantEdges(t, map[string]string{
		// Stages: FROM a stage and COPY --from a stage.
		"deploy/Dockerfile::test -imports-> deploy/Dockerfile::builder":   ex,
		"deploy/Dockerfile::stage2 -imports-> deploy/Dockerfile::builder": ex,
		// COPY sources in the context a Makefile and Compose declare (the
		// repository root), and what RUN runs.
		"deploy/Dockerfile::builder -references-> go.mod":          ex,
		"deploy/Dockerfile::builder -references-> scripts/prep.sh": ex,
		"deploy/Dockerfile::builder -references-> cmd/app":         ex,
		// A context a Makefile names that is not the Dockerfile's directory.
		"web/Dockerfile.ci::stage0 -references-> web/package.json": ex,
		// No declared context: the Dockerfile's directory, inferred.
		"tools/Dockerfile::stage0 -references-> tools/build.sh": inf,
		// ENV configures.
		"deploy/Dockerfile::stage2 -configures-> env:APP_MODE":  ex,
		"deploy/Dockerfile::stage2 -configures-> env:LOG_LEVEL": ex,
		// Compose build.target names a stage; Make builds the Dockerfile.
		"compose.yaml::services.app -references-> deploy/Dockerfile::builder": ex,
		"Makefile::image -references-> deploy/Dockerfile":                     ex,
	})
	g.NoEdges(t,
		// An external image is not an edge, nor are URLs and globs.
		"deploy/Dockerfile::stage2 -imports-> deploy/Dockerfile::nginx:latest",
		"deploy/Dockerfile::builder -references-> deploy/go.mod",
	)
}
