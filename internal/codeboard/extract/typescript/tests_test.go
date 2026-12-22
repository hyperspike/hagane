package typescript

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// TestTestBlocks: describe/it/test blocks and hooks become test nodes,
// nested by suite, with framework and id; calls in them are theirs.
func TestTestBlocks(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/tests", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const c = "src/cart.test.ts::"
	want := map[string][3]string{ // kind, framework, id
		c + "Cart":                            {"suite", "vitest", "Cart"},
		c + "Cart.beforeEach":                 {"setup", "vitest", ""},
		c + "Cart.sums items":                 {"test", "vitest", "Cart sums items"},
		c + "Cart.with %i":                    {"suite", "vitest", "Cart with %i"},
		c + "Cart.with %i.handles one":        {"test", "vitest", "Cart with %i handles one"},
		c + "Cart.is empty":                   {"test", "vitest", "Cart is empty"},
		c + "top level":                       {"test", "vitest", "top level"},
		"e2e/login.spec.ts::login":            {"suite", "playwright", "login"},
		"e2e/login.spec.ts::login.beforeEach": {"setup", "playwright", ""},
		"e2e/login.spec.ts::login.signs in":   {"test", "playwright", "login signs in"},
		"src/legacy.test.js::legacy":          {"suite", "jest", "legacy"},
		"src/legacy.test.js::legacy.mocks":    {"test", "jest", "legacy mocks"},
	}
	for key, w := range want {
		n, ok := g.Nodes[key]
		if !ok {
			t.Errorf("no node %q", key)
			continue
		}
		kind, _ := n.Attrs["test_kind"].(string)
		fw, _ := n.Attrs["test_framework"].(string)
		id, _ := n.Attrs["test_id"].(string)
		if n.Kind != "test" || [3]string{kind, fw, id} != w {
			t.Errorf("%s: %s %q %q %q, want %q", key, n.Kind, kind, fw, id, w)
		}
	}
	for _, k := range []string{c + "Cart.with %i.counts ${n}", "src/notatest.ts::not a test file"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %q", k)
		}
	}
	ex := codegraph.ProvenanceExtracted
	g.WantEdges(t, map[string]string{
		c + "Cart.sums items -calls-> src/cart.ts::total":              ex,
		c + "Cart.beforeEach -calls-> src/cart.ts::reset":              ex,
		c + "Cart.with %i.handles one -calls-> src/cart.ts::total":     ex,
		c + "Cart -contains-> " + c + "Cart.sums items":                ex,
		"src/legacy.test.js::legacy.mocks -calls-> src/cart.ts::total": ex,
	})
}

// TestTestConfig: runner configs reference the setup files they name.
func TestTestConfig(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/testconfig", Extractor{})
	ex := codegraph.ProvenanceExtracted
	g.WantEdges(t, map[string]string{
		"vitest.config.ts -references-> test/setup.ts":           ex,
		"vitest.config.ts -references-> test/global.ts":          ex,
		"jest.config.js -references-> test/jest.setup.js":        ex,
		"jest.config.js -references-> test/serializer.js":        ex,
		"playwright.config.ts -references-> e2e/global-setup.ts": ex,
	})
}
