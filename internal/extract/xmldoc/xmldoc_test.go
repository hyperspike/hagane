package xmldoc

import (
	"strings"
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/golang"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
)

func TestXML(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", golang.Extractor{}, Extractor{})
	if len(g.Warnings) != 1 || !strings.Contains(g.Warnings[0], "bomb.drawio: page Bomb") {
		t.Errorf("want one warning, for the bomb page: %v", g.Warnings)
	}
	g.WantEdges(t, map[string]string{
		"pom.xml -imports-> core/pom.xml":                       ex,
		"pom.xml -imports-> web/pom.xml":                        ex,
		"src/App/App.csproj -imports-> src/Lib/Lib.csproj":      ex,
		"src/App/App.csproj -imports-> src/Shared/common.props": ex,
		"schema/order.xsd -imports-> schema/types.xsd":          ex,
		"xslt/main.xsl -imports-> xslt/common.xsl":              ex,
		"config/app.xml -imports-> config/db.xml":               ex,
	})
	if _, ok := g.Nodes["config/db.xml"]; !ok {
		t.Error("plain XML has no file node")
	}
}

func TestSVG(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", Extractor{})
	logo := g.Nodes["assets/logo.svg"]
	if logo.Summary != "Logo of the shop" || logo.Attrs["format"] != "svg" || logo.Attrs["width"] != 120 || logo.Attrs["height"] != 80 {
		t.Errorf("logo: %+v", logo)
	}
	g.WantEdges(t, map[string]string{
		"assets/logo.svg -references-> README.md":       ex,
		"assets/logo.svg -references-> assets/icon.png": ex,
	})
	for _, f := range g.Files {
		if want := map[string]string{"assets/logo.svg": "svg", "docs/arch.drawio": "drawio", "docs/flow.drawio.svg": "drawio",
			"pom.xml": "xml"}[f.Path]; want != "" && f.Language != want {
			t.Errorf("%s: language %q, want %q", f.Path, f.Language, want)
		}
	}
}

func TestDrawio(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", golang.Extractor{}, Extractor{})
	const f = "docs/arch.drawio"
	g.WantNodes(t, map[string]string{
		f + "::Overview":               "diagram",
		f + "::Details":                "diagram",
		f + "::Overview/api":           "shape",
		f + "::Overview/db":            "shape", // wrapped in an <object>
		f + "::Overview/grp":           "shape",
		f + "::Overview/w1":            "shape",
		f + "::Details/a":              "shape",
		"docs/flow.drawio.svg::Flow":   "diagram",
		"docs/flow.drawio.svg::Flow/x": "shape",
		"docs/flow.drawio.png::Flow/y": "shape",
		"docs/bomb.drawio::Ok/k":       "shape", // the page that decodes
		"docs/saved.xml::Saved/n":      "shape", // a diagram saved as .xml
	})
	if n := g.Nodes[f+"::Overview/api"]; n.Name != "API server" {
		t.Errorf("label with HTML: %q", n.Name)
	}
	if n := g.Nodes[f+"::Overview/db"]; n.Summary != "The database layer" {
		t.Errorf("tooltip: %q", n.Summary)
	}
	for _, k := range []string{f + "::Overview/e1", f + "::Overview/1"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("%s: edges and unlabelled cells are not shapes", k)
		}
	}
	png := g.Nodes["docs/flow.drawio.png"]
	if png.Attrs["format"] != "png" || png.Attrs["width"] != 64 || png.Attrs["height"] != 32 {
		t.Errorf("png: %+v", png)
	}
	g.WantEdges(t, map[string]string{
		f + " -contains-> " + f + "::Overview":                  ex,
		f + "::Overview -contains-> " + f + "::Overview/api":    ex,
		f + "::Overview/grp -contains-> " + f + "::Overview/w1": ex, // a container
		f + "::Overview/api -connects-> " + f + "::Overview/db": ex,
		f + "::Overview/w1 -connects-> " + f + "::Overview/db":  ex,
		f + "::Details/a -connects-> " + f + "::Details/b":      ex, // an uncompressed page
		f + "::Overview/db -references-> docs/store.md":         ex, // link
		f + "::Overview/next -references-> " + f + "::Details":  ex, // data:page/id link
		// Labels that name a corpus path or symbol.
		f + "::Overview/db -references-> internal/store":                        ex,
		f + "::Overview/w1 -references-> internal/extract::Extract":             inf,
		"docs/flow.drawio.svg::Flow/x -connects-> docs/flow.drawio.svg::Flow/y": ex,
		"docs/flow.drawio.png::Flow/x -connects-> docs/flow.drawio.png::Flow/y": ex,
	})
	if g.Nodes[f+"::Overview/api"].StartLine != 0 && g.Nodes[f+"::Details/a"].StartLine == 0 {
		t.Log("compressed pages have no lines; inline ones do")
	}
}
