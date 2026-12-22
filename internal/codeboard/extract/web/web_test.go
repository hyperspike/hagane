package web_test

import (
	"context"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
	"github.com/hyperspike/hagane/internal/codeboard/extract/web"
)

// withJS runs the web and TypeScript/JavaScript extractors together, so
// pages import scripts.
type withJS struct{}

func (withJS) Name() string { return "web+typescript" }

func (withJS) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	res, err := extract.Extract(ctx, opts, typescript.Extractor{}, web.Extractor{})
	if err != nil {
		return nil, nil, err
	}
	return res.Files, res.Warnings, nil
}

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
	amb = codegraph.ProvenanceAmbiguous
)

func TestPagesAndStylesheets(t *testing.T) {
	g := extracttest.Run(t, withJS{}, "testdata/site")
	if len(g.Warnings) != 0 {
		t.Fatalf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"index.html":             "file",
		"index.html::#main":      "anchor",
		"index.html::.hero":      "selector", // from a <style> block
		"docs.html::#install":    "anchor",
		"css/app.css::.btn":      "selector",
		"css/app.css::.active":   "selector", // compound selectors give each class
		"css/base.css::--accent": "variable",
		"css/base.css::@spin":    "keyframes",
		"css/other.css::.card":   "selector",
		"img/bg.png":             "file", // bare link targets
		"img/logo.png":           "file",
		"js/app.js::start":       "function",
	})
	g.WantEdges(t, map[string]string{
		// Pages load scripts and stylesheets; stylesheets import others.
		"index.html -imports-> css/app.css":   ex,
		"index.html -imports-> js/app.js":     ex,
		"css/app.css -imports-> css/base.css": ex,
		// Links, from the enclosing element with an id.
		"index.html::#main -references-> docs.html::#install": ex,
		"index.html::#main -references-> img/logo.png":        ex,
		"index.html -references-> img/logo.png":               ex, // <link rel=icon>
		"index.html -references-> index.html::#main":          ex,
		"docs.html::#install -references-> index.html::#main": ex,
		// Classes: loaded sheets and the page's own <style>, then by name.
		"index.html::#main -references-> css/app.css::.btn":    ex,
		"index.html::#main -references-> index.html::.hero":    ex,
		"index.html::#main -references-> css/app.css::.active": ex, // inside a template action
		"index.html::#main -references-> css/other.css::.card": inf,
		"index.html::#main -references-> css/other.css::.dup":  amb,
		"index.html::#main -references-> css/more.css::.dup":   amb,
		// Variables, keyframes and url() through @import.
		"css/app.css::.btn -references-> css/base.css::--accent": ex,
		"css/app.css::.btn -references-> css/base.css::@spin":    ex,
		"css/app.css::.btn -references-> img/bg.png":             ex,
		"index.html::.hero -references-> css/base.css::--accent": ex,
	})
	for _, k := range []string{"css/app.min.css", "index.html::inline", "index.html::#{{.ID}}"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
	for k := range g.Edges {
		if e := g.Edges[k]; e.Dst == "missing" || e.Dst == "css/app.css::--unknown" {
			t.Errorf("unexpected edge %s", k)
		}
	}
	if s := g.Nodes["index.html"].Summary; s != "Shop &" {
		t.Errorf("page summary %q, want the title without template actions", s)
	}
	btn := g.Nodes["css/app.css::.btn"]
	if btn.Summary != "Primary action button." || btn.StartLine != 4 || btn.EndLine != 8 {
		t.Errorf(".btn: %+v", btn)
	}
	if n := g.Nodes["index.html::#main"]; n.StartLine != 13 || n.EndLine != 18 {
		t.Errorf("#main lines %d-%d, want 13-18", n.StartLine, n.EndLine)
	}
}

func TestLocalLinks(t *testing.T) {
	for _, c := range []struct{ from, dest, target, frag string }{
		{"a/b.html", "c.css", "a/c.css", ""},
		{"a/b.html", "../img/x.png?v=2#top", "img/x.png", "top"},
		{"a/b.html", "/static/app.css", "static/app.css", ""},
		{"a/b.html", "#sec", "a/b.html", "sec"},
		{"a/b.html", "my%20file.html", "a/my file.html", ""},
	} {
		target, frag, ok := extract.LocalLink(c.from, c.dest)
		if !ok || target != c.target || frag != c.frag {
			t.Errorf("LocalLink(%q, %q) = %q %q %v, want %q %q", c.from, c.dest, target, frag, ok, c.target, c.frag)
		}
	}
	for _, dest := range []string{"", "https://x/y", "//cdn/x.js", "mailto:a@b", "data:image/png;base64,AA", "{{.URL}}", "${base}/x", "../../out.html"} {
		if _, _, ok := extract.LocalLink("a/b.html", dest); ok {
			t.Errorf("LocalLink(%q) should not be local", dest)
		}
	}
}

// TestViteAppStylesheets: the stylesheets a Vite app's entry script's
// static import graph imports are global to its components, and a component's own script imports
// load stylesheets for it. Template references come from the component.
func TestViteAppStylesheets(t *testing.T) {
	g := extracttest.Run(t, withJS{}, "testdata/viteapp")
	if len(g.Warnings) != 0 {
		t.Fatalf("warnings: %v", g.Warnings)
	}
	const (
		panel = "app/src/components/Panel.vue::Panel"
		other = "app/src/components/Other.vue::Other"
		app   = "app/src/App.vue::App"
		w     = "multi/src/W.vue::W"
	)
	g.WantNodes(t, map[string]string{panel: "component", other: "component", w: "component"})
	g.WantEdges(t, map[string]string{
		// The component's own scoped rule comes first.
		panel + " -references-> app/src/components/Panel.vue::.card":  ex,
		panel + " -references-> app/src/components/Panel.vue::.local": ex,
		// App-global: through an alias, and through an @import.
		panel + " -references-> app/src/styles/theme.css::.btn":  ex,
		panel + " -references-> app/src/styles/vars.css::.muted": ex,
		// Its own script's import.
		panel + " -references-> app/src/styles/own.css::.own": ex,
		// A ?url import injects nothing: matched by name only.
		panel + " -references-> app/src/styles/skip.css::.skip":   inf,
		other + " -references-> app/src/styles/base.css::.card":   ex,
		other + " -references-> app/src/styles/base.css::.shared": ex,
		// Past the entry: an extensionless import, a .js specifier naming a
		// .ts file, and a re-export of a directory's index.
		other + " -references-> app/src/styles/deep.css::.deep":             ex,
		other + " -references-> app/src/styles/viajs.css::.viajs":           ex,
		other + " -references-> app/src/styles/reexported.css::.reexported": ex,
		// A dynamic import() loads later: matched by name only.
		other + " -references-> app/src/styles/lazy.css::.lazy": inf,
		app + " -references-> app/src/styles/base.css::.shared": ex,
		// The page sees what its entry script imports.
		"app/index.html::#app -references-> app/src/styles/base.css::.shared": ex,
		// App-global stylesheets share a page: one's var() resolves
		// against another's custom property.
		"app/src/styles/theme.css::.btn -references-> app/src/styles/base.css::--accent": ex,
		// With two entry pages, only what both load is global.
		w + " -references-> multi/src/common.css::.common": ex,
		w + " -references-> multi/src/only-a.css::.onlya":  inf,
	})
	g.NoEdges(t,
		panel+" -references-> app/src/styles/base.css::.card",
		"app/src/components/Panel.vue -references-> app/src/styles/theme.css::.btn",
	)
}
