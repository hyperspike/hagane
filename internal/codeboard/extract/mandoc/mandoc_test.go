package mandoc_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cfamily"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/mandoc"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
)

// TestPagesLinkToCode: mdoc pages link to each other, to the commands,
// C functions, headers and environment variables they document, and to
// their own sections.
func TestPagesLinkToCode(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", golang.Extractor{}, cfamily.Extractor{}, mandoc.Extractor{})
	if len(g.Warnings) != 0 {
		t.Fatalf("warnings: %v", g.Warnings)
	}
	const w1, w3 = "man/man1/widget.1", "man/man3/widget_open.3"
	g.WantNodes(t, map[string]string{
		w1:                        "file",
		w1 + "::synopsis":         "section",
		w1 + "::see-also":         "section",
		w3 + "::errors":           "section",
		"man/man3/widget_close.3": "file", // a .so stub
		"man/man5/widget.conf.5":  "file", // man(7): a bare file, by .Xr
	})
	g.WantEdges(t, map[string]string{
		w1 + " -contains-> " + w1 + "::synopsis":                        ex,
		w3 + "::description -contains-> " + w3 + "::errors":             ex,
		w1 + " -references-> cmd/widget::command:widget":                inf,
		w1 + "::synopsis -references-> cmd/widget::command:widget sync": inf, // .Nm, then .Cm on the next line
		w1 + "::examples -references-> cmd/widget::command:widget sync": inf, // .Dl and a literal display
		w1 + "::description -references-> " + w3:                        ex,  // .Xr widget_open 3
		w1 + "::see-also -references-> " + w3:                           ex,  // .Xr widget_close 3, by .Nm
		w1 + "::see-also -references-> man/man5/widget.conf.5":          ex,
		w1 + "::description -references-> " + w1 + "::environment":      ex, // .Sx
		w1 + "::environment -references-> env:WIDGET_HOME":              inf,
		w3 + "::synopsis -references-> src/widget.h":                    inf,
		w3 + "::synopsis -references-> src/widget.c::widget_open":       inf,
		w3 + "::synopsis -references-> src/widget.c::widget_close":      inf, // .Fo
		w3 + "::description -references-> src/widget.c::widget_open":    inf,
		w3 + "::see-also -references-> " + w1:                           ex,
		"man/man3/widget_close.3 -imports-> " + w3:                      ex,
	})
	if _, ok := g.Nodes["docs/release.1"]; ok {
		t.Error("a text file with a section extension is a page")
	}
	if n := g.Nodes[w1]; n.Summary != "widget — manage widgets" || n.Attrs["section"] != "1" {
		t.Errorf("page node: %+v", n)
	}
	if n := g.Nodes[w3]; n.Summary != "widget_open, widget_close — open and close widgets" {
		t.Errorf("page node: %+v", n)
	}
	if s := g.Nodes[w1+"::description"].Summary; s != "The widget utility keeps widgets in step— see widget_open(3) and ENVIRONMENT." {
		t.Errorf("description summary: %q", s)
	}
}
