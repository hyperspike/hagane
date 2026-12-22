package extract_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/markdown"
)

// TestMCPTools: tools registered with either Go SDK are nodes with their
// handlers, and documents naming them link to them.
func TestMCPTools(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/mcptools", golang.Extractor{}, markdown.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const search, path, ping = "server::tool:note_search", "server::tool:graph_path", "server::tool:ping"
	const local, weather, forecast = "proxy::tool:local_status", "legacy::tool:get_weather", "legacy::tool:get_forecast"
	g.WantNodes(t, map[string]string{search: extract.ToolKind, path: extract.ToolKind, ping: extract.ToolKind,
		local: extract.ToolKind, weather: extract.ToolKind, forecast: extract.ToolKind})
	// Constant expressions are read: a named constant, concatenated.
	if n := g.Nodes[search]; n.Name != "note_search" || n.Summary != "Search the notes." {
		t.Errorf("note_search node: %+v", n)
	}
	if n := g.Nodes[path]; n.Summary != "Find the shortest path." {
		t.Errorf("graph_path from the helper: %+v", n)
	}
	if n := g.Nodes[weather]; n.Summary != "Current weather for a city." {
		t.Errorf("get_weather: %+v", n)
	}
	for _, k := range []string{"proxy::tool:note_search", "server::tool:test_only"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("%s: a forwarded copy or a test's tool is not a tool node", k)
		}
	}
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"server/server.go -contains-> " + search:          ex,
		search + " -references-> server::tools.search":    ex,
		path + " -references-> server::tools.path":        ex,
		ping + " -references-> server::Register":          ex, // a function literal: the declaration holding it
		forecast + " -references-> legacy::handleWeather": ex,
		"README.md::tools -references-> " + search:        inf,
		"README.md::tools -references-> " + path:          inf,
		"README.md::tools -references-> " + weather:       inf,
	})
}
