package web_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/web"
)

func TestSCSS(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/scss", web.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex     = codegraph.ProvenanceExtracted
		app    = "styles/app.scss"
		tokens = "styles/_tokens.scss"
		base   = "styles/base/_index.scss"
	)
	g.WantNodes(t, map[string]string{
		app + "::.card":         "selector",
		app + "::.card__title":  "selector",
		app + "::.card--wide":   "selector",
		app + "::.grid":         "selector",
		app + "::.icon":         "selector",
		app + "::#main":         "selector",
		app + "::--accent":      "variable",
		tokens + "::$gap":       "variable",
		tokens + "::$brand":     "variable",
		tokens + "::mixin:card": "mixin",
		base + "::.page":        "selector",
	})
	if n := g.Nodes[app+"::.card__title"]; n.Signature != ".card__title" || n.StartLine != 11 {
		t.Errorf(".card__title: %q at %d", n.Signature, n.StartLine)
	}
	if n := g.Nodes[app+"::.card--wide"]; n.Signature != ".card--wide, .grid .card" {
		t.Errorf(".card--wide signature %q", n.Signature)
	}
	g.WantEdges(t, map[string]string{
		// @use through a partial and an index; sass: modules are built in.
		app + " -imports-> " + tokens:  ex,
		app + " -imports-> " + base:    ex,
		base + " -imports-> " + tokens: ex,
		// Mixins and variables of a loaded sheet, and a url().
		app + "::.card -references-> " + tokens + "::mixin:card":   ex,
		app + "::.card -references-> " + tokens + "::$brand":       ex,
		app + "::.card -references-> img/bg.png":                   ex,
		tokens + "::mixin:card -references-> " + tokens + "::$gap": ex,
		// var() of a custom property.
		app + "::.card -references-> " + app + "::--accent": ex,
		// A page's classes reach the stylesheet it links.
		"components/page.html -references-> " + app + "::.card__title": ex,
		"components/page.html -references-> " + app + "::.icon":        ex,
		// Through app.scss's @use of base, so extracted.
		"components/page.html -references-> " + base + "::.page": ex,
	})
}
