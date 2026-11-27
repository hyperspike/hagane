package extract_test

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/golang"
	"vouchersecurity.com/codeboard/internal/extract/markdown"
	"vouchersecurity.com/codeboard/internal/extract/python"
	"vouchersecurity.com/codeboard/internal/extract/xmldoc"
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
	})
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
