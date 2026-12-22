package jsondoc

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

const ex = codegraph.ProvenanceExtracted

func TestJSON(t *testing.T) {
	// With the YAML extractor, which claims the OpenAPI document.
	g := extracttest.RunAll(t, "testdata/repo", yaml.Extractor{}, Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	lang := map[string]string{}
	for _, f := range g.Files {
		lang[f.Path] = f.Language
	}
	for p, want := range map[string]string{"data/fixture.json": "json", "data/broken.json": "json",
		"web/package.json": "json", "api/openapi.json": "openapi"} {
		if lang[p] != want {
			t.Errorf("%s: language %q, want %q", p, lang[p], want)
		}
	}
	g.WantNodes(t, map[string]string{
		"schemas/order.json::/$defs/Address":           "schema",
		"schemas/order.json::/$defs/Country":           "schema",
		"schemas/customer.json::/definitions/Customer": "schema",
	})
	if n := g.Nodes["schemas/order.json::/$defs/Address"]; n.Summary != "A postal address." || n.Signature != "object" {
		t.Errorf("Address: %+v", n)
	}
	if g.Nodes["schemas/order.json"].Summary != "An order." {
		t.Errorf("schema summary %q", g.Nodes["schemas/order.json"].Summary)
	}
	g.WantEdges(t, map[string]string{
		// package.json entry points and what scripts run.
		"web/package.json -references-> web/dist/index.js":    ex,
		"web/package.json -references-> web/dist/index.mjs":   ex,
		"web/package.json -references-> web/dist/index.d.ts":  ex,
		"web/package.json -references-> web/bin/webctl.js":    ex,
		"web/package.json -references-> web/scripts/build.js": ex,
		"web/package.json -references-> web/scripts/post.sh":  ex,
		// tsconfig extends (without .json) and project references.
		"web/tsconfig.json -imports-> tsconfig.base.json": ex,
		"web/tsconfig.json -imports-> lib/tsconfig.json":  ex,
		// $refs: in the file, from a definition, and to another file.
		"schemas/order.json -references-> schemas/order.json::/$defs/Address":                 ex,
		"schemas/order.json::/$defs/Address -references-> schemas/order.json::/$defs/Country": ex,
		"schemas/order.json -references-> schemas/customer.json::/$defs/Customer":             ex,
	})
}
