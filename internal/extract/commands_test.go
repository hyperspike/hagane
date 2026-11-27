package extract_test

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/bash"
	"vouchersecurity.com/codeboard/internal/extract/dockerfile"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/golang"
	"vouchersecurity.com/codeboard/internal/extract/makefile"
	"vouchersecurity.com/codeboard/internal/extract/markdown"
	"vouchersecurity.com/codeboard/internal/extract/yaml"
)

// TestProgramCommands: cobra commands are nodes by their path, and the
// command lines that run them, wherever they are, link to them.
func TestProgramCommands(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/commands", golang.Extractor{}, yaml.Extractor{}, markdown.Extractor{}, makefile.Extractor{},
		bash.Extractor{}, dockerfile.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const root, admin, rotate, serve = "cmd/voucher::command:voucher", "cmd/voucher::command:voucher admin",
		"cmd/voucher::command:voucher admin rotate", "cmd/voucher::command:voucher serve"
	g.WantNodes(t, map[string]string{root: extract.CommandKind, admin: extract.CommandKind, rotate: extract.CommandKind,
		serve: extract.CommandKind})
	if n := g.Nodes[rotate]; n.Name != "rotate" || n.QualifiedName != "voucher admin rotate" || n.Summary != "Rotate keys" {
		t.Errorf("rotate node: %+v", n)
	}
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		// The tree, and handlers: a named function, and the declaration
		// holding a function literal.
		root + " -contains-> " + admin:                   ex,
		admin + " -contains-> " + rotate:                 ex,
		root + " -contains-> " + serve:                   ex,
		rotate + " -references-> cmd/voucher::runRotate": ex,
		serve + " -references-> cmd/voucher::serveCmd":   ex,
		// Command lines.
		"deploy/job.yaml::Job/rotate -references-> " + rotate: inf,
		"compose.yaml::services.app -references-> " + serve:   inf,
		"operator::RotateJob -references-> " + rotate:         inf,
		"operator::Local -references-> " + serve:              inf,
		"Makefile::run -references-> " + serve:                inf,
		"README.md::voucher -references-> " + rotate:          inf,
		"scripts/rotate.sh -references-> " + rotate:           inf,
		"Dockerfile::stage0 -references-> " + serve:           inf,
	})
	for _, e := range g.Edges {
		if e.Src == "README.md::voucher" && e.Dst == root {
			t.Errorf("a command line reached only the root: %+v", e)
		}
	}
}
