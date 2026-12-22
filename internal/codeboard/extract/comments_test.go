package extract_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/markdown"
	"github.com/hyperspike/hagane/internal/codeboard/extract/python"
	"github.com/hyperspike/hagane/internal/codeboard/extract/xmldoc"
)

func TestCommentLinks(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/comments", golang.Extractor{}, python.Extractor{}, markdown.Extractor{},
		xmldoc.Extractor{})
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		// A package comment belongs to the file; a doc comment to its
		// declaration.
		"svc/svc.go -references-> docs/arch.md":          ex,
		"svc/svc.go -references-> docs/flow.drawio":      ex,
		"svc::Store -references-> docs/arch.md::storage": ex,
		"svc::Other -references-> svc/README.md":         ex,
		"py/tool.py -references-> docs/arch.md":          ex,
		"py/tool.py::x -references-> svc":                ex, // a package directory, from a trailing comment
		"py/tool.py::run -references-> docs/flow.drawio": ex,
		"svc/README.md -references-> svc":                inf,
		// A full key names its node, not its file.
		"svc::Keys -references-> py/tool.py::run":       ex,
		"svc::Keys -references-> docs/arch.md::storage": ex,
	})
	// A key naming no node falls back to nothing: not to its file, which
	// would join the comment to a file it only used as an example.
	g.NoEdges(t,
		"svc::Keys -references-> py/tool.py",
		"svc::Keys -references-> docs/arch.md",
		"svc::Keys -references-> docs/flow.drawio")
	for k, e := range g.Edges {
		if e.Kind != "references" {
			continue
		}
		switch {
		case e.Src == "svc::Store" && e.Dst == "docs/arch.md":
			t.Errorf("string literal read as a comment: %s", k)
		case e.Dst == "README.md":
			t.Errorf("a file name resolves in the file's directory first: %s", k)
		}
	}
}
