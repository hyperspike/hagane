package extract_test

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/golang"
	"vouchersecurity.com/codeboard/internal/extract/python"
	"vouchersecurity.com/codeboard/internal/extract/typescript"
)

// TestTestLinks: test files test the files their names strip to, and tests
// the declarations their names name.
func TestTestLinks(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/testlinks", golang.Extractor{}, python.Extractor{}, typescript.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	inf := codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		// File to file.
		"calc/calc_test.go -tests-> calc/calc.go":         inf,
		"tests/test_cart.py -tests-> shop/cart.py":        inf,
		"legacy/test_cart.py -tests-> legacy/cart.py":     inf, // the same directory wins
		"src/__tests__/cart.test.ts -tests-> src/cart.ts": inf,
		// Go.
		"calc::TestAdd -tests-> calc::Add":           inf,
		"calc::TestCart_Add -tests-> calc::Cart.Add": inf,
		"calc::BenchmarkAdd -tests-> calc::Add":      inf,
		"calc::ExampleCart -tests-> calc::Cart":      inf,
		// Python: trimmed names, and a Test class's subject.
		"tests/test_cart.py::test_total_empty -tests-> shop/cart.py::total":     inf,
		"tests/test_cart.py::TestCart.test_add -tests-> shop/cart.py::Cart.add": inf,
		"legacy/test_cart.py::test_total -tests-> legacy/cart.py::total":        inf,
		// TypeScript: identifier titles, under an identifier suite.
		"src/__tests__/cart.test.ts::Cart -tests-> src/cart.ts::Cart":         inf,
		"src/__tests__/cart.test.ts::Cart.add -tests-> src/cart.ts::Cart.add": inf,
		"src/__tests__/cart.test.ts::total() -tests-> src/cart.ts::total":     inf,
	})
	g.NoEdges(t,
		"tests/test_cart.py -tests-> legacy/cart.py",
		"tests/test_cart.py::test_total_empty -tests-> legacy/cart.py::total",
		"legacy/test_cart.py -tests-> shop/cart.py",
	)
	for k, e := range g.Edges {
		if e.Kind == "tests" && (e.Src == "calc::TestNothing" || e.Src == "src/__tests__/cart.test.ts::Cart.does not crash on empty input") {
			t.Errorf("unexpected %s", k)
		}
	}
}
