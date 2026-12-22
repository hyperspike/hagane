package xmldoc

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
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

func TestSAML(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", golang.Extractor{}, Extractor{})
	const sp = "sso/sp-metadata.xml::https://shop.example.com/saml/metadata"
	g.WantNodes(t, map[string]string{
		sp:                                      "saml_entity",
		sp + "/AssertionConsumerService/1":      "endpoint",
		sp + "/SingleLogoutService/0":           "endpoint",
		"sso/idps.xml::https://idp.example.com": "saml_entity",
		"sso/idps.xml::https://idp.example.com/SingleSignOnService/1": "endpoint",
	})
	if n := g.Nodes[sp]; n.Signature != "SP" || n.Summary != "Shop" || n.QualifiedName != "https://shop.example.com/saml/metadata" {
		t.Errorf("SP: %+v", n)
	}
	if n := g.Nodes["sso/idps.xml::https://idp.example.com"]; n.Signature != "IdP" || n.Summary != "Example IdP" {
		t.Errorf("IdP: %+v", n)
	}
	if n := g.Nodes[sp+"/AssertionConsumerService/1"]; n.Signature != "HTTP-POST https://shop.example.com/saml/acs" {
		t.Errorf("ACS signature %q", n.Signature)
	}
	for _, f := range g.Files {
		for _, n := range f.Nodes {
			if strings.Contains(n.Summary+n.Signature+n.Name, "SECRETLOOKING") || strings.Contains(n.Summary, "alice") {
				t.Errorf("%s keeps certificate or assertion text", n.Key)
			}
		}
		if f.Path == "sso/sp-metadata.xml" && f.Language != "saml" {
			t.Errorf("language %q", f.Language)
		}
	}
	if len(g.Files) > 0 {
		if _, ok := g.Nodes["sso/response.xml"]; !ok {
			t.Error("a protocol message keeps its file node")
		}
	}
	g.WantEdges(t, map[string]string{
		sp + " -contains-> " + sp + "/AssertionConsumerService/1": ex,
		// Endpoints reach the routes that serve them: HTTP-POST is POST,
		// HTTP-Redirect GET.
		sp + "/AssertionConsumerService/1 -references-> cmd/shop::route:POST /saml/acs": inf,
		sp + "/SingleLogoutService/0 -references-> cmd/shop::route:GET /saml/slo":       inf,
	})
}
