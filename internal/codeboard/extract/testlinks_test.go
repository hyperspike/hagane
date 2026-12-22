package extract_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cfamily"
	"github.com/hyperspike/hagane/internal/codeboard/extract/csharp"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/java"
	"github.com/hyperspike/hagane/internal/codeboard/extract/lua"
	"github.com/hyperspike/hagane/internal/codeboard/extract/python"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rust"
	"github.com/hyperspike/hagane/internal/codeboard/extract/swift"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
	"github.com/hyperspike/hagane/internal/codeboard/extract/zig"
)

// TestTestLinks: test files test the files their names strip to, and tests
// the declarations their names name.
func TestTestLinks(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/testlinks", golang.Extractor{}, python.Extractor{}, typescript.Extractor{}, java.Extractor{},
		csharp.Extractor{}, rust.Extractor{}, swift.Extractor{}, cfamily.Extractor{}, zig.Extractor{}, lua.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	inf := codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		// File to file.
		"calc/calc_test.go -tests-> calc/calc.go":           inf,
		"py/tests/test_cart.py -tests-> py/shop/cart.py":    inf,
		"py/legacy/test_cart.py -tests-> py/legacy/cart.py": inf, // the same directory wins
		"src/__tests__/cart.test.ts -tests-> src/cart.ts":   inf,
		// Go.
		"calc::TestAdd -tests-> calc::Add":           inf,
		"calc::TestCart_Add -tests-> calc::Cart.Add": inf,
		"calc::BenchmarkAdd -tests-> calc::Add":      inf,
		"calc::ExampleCart -tests-> calc::Cart":      inf,
		// Python: trimmed names, and a Test class's subject.
		"py/tests/test_cart.py::test_total_empty -tests-> py/shop/cart.py::total":     inf,
		"py/tests/test_cart.py::TestCart.test_add -tests-> py/shop/cart.py::Cart.add": inf,
		"py/legacy/test_cart.py::test_total -tests-> py/legacy/cart.py::total":        inf,
		// TypeScript: identifier titles, under an identifier suite.
		"src/__tests__/cart.test.ts::Cart -tests-> src/cart.ts::Cart":         inf,
		"src/__tests__/cart.test.ts::Cart.add -tests-> src/cart.ts::Cart.add": inf,
		"src/__tests__/cart.test.ts::total() -tests-> src/cart.ts::total":     inf,
		// Java: mirrored source trees, and testX naming.
		"src/test/java/com/shop/CartTest.java -tests-> src/main/java/com/shop/Cart.java": inf,
		"com.shop.CartTest.add -tests-> com.shop.Cart.add":                               inf,
		"com.shop.CartTest.testTotal -tests-> com.shop.Cart.total":                       inf,
		// Zig: a test file beside the sources, a title's first word, and an
		// inline decltest.
		"zig/tests/cart_test.zig -tests-> zig/src/cart.zig":                                 inf,
		"zig/tests/cart_test.zig::test.add sums two numbers -tests-> zig/src/cart.zig::add": inf,
		"zig/src/cart.zig::test.total -tests-> zig/src/cart.zig::total":                     inf,
		// Lua: a busted spec in spec/ beside lua/, a suite naming a class and
		// a method title inside it.
		"luashop/spec/shop/cart_spec.lua -tests-> luashop/lua/shop/cart.lua":                      inf,
		"luashop/spec/shop/cart_spec.lua::Cart -tests-> luashop/lua/shop/cart.lua::Cart":          inf,
		"luashop/spec/shop/cart_spec.lua::Cart.:add -tests-> luashop/lua/shop/cart.lua::Cart.add": inf,
	})
	for key, w := range map[string][3]string{
		"com.shop.CartTest.add":                                            {"test", "junit5", "com.shop.CartTest#add"},
		"com.shop.CartTest.setUp":                                          {"setup", "junit5", ""},
		"com.shop.CartTest.WhenEmpty.isEmpty":                              {"test", "junit5", "com.shop.CartTest$WhenEmpty#isEmpty"},
		"com.shop.CartTest.helper":                                         {},
		"Shop.Tests/CartTests.cs::Shop.Tests.CartTests.Add_IncreasesCount": {"test", "xunit", "Shop.Tests.CartTests.Add_IncreasesCount"},
		"Shop.Tests/CartTests.cs::Shop.Tests.CartTests.Helper":             {},
		"crate/src/lib.rs::tests.fetches":                                  {"test", "rust", "tests::fetches"},
		"crate/src/lib.rs::tests.helper":                                   {},
		"Tests/ShopTests/CartTests.swift::CartTests.testAdd":               {"test", "xctest", "CartTests/testAdd"},
		"Tests/ShopTests/CartTests.swift::CartTests.setUp":                 {"setup", "xctest", ""},
		"Tests/ShopTests/CartTests.swift::TotalTests.zero":                 {"test", "swift-testing", "TotalTests/zero"},
		"Tests/ShopTests/CartTests.swift::TotalTests":                      {"suite", "swift-testing", "TotalTests"},
		"cpp/test/cart_test.cc::TEST(CartTest, Add)":                       {"test", "gtest", "CartTest.Add"},
		"cpp/test/cart_test.cc::cart is empty at first":                    {"test", "catch2", "cart is empty at first"},
		"zig/tests/cart_test.zig::test.add sums two numbers":               {"test", "zig", "add sums two numbers"},
		"luashop/spec/shop/cart_spec.lua::Cart.:add":                       {"test", "busted", "Cart :add"},
		"luashop/spec/shop/cart_spec.lua::Cart":                            {"suite", "busted", "Cart"},
	} {
		n := g.Nodes[key]
		kind, _ := n.Attrs["test_kind"].(string)
		fw, _ := n.Attrs["test_framework"].(string)
		id, _ := n.Attrs["test_id"].(string)
		if [3]string{kind, fw, id} != w {
			t.Errorf("%s: %q %q %q, want %q", key, kind, fw, id, w)
		}
	}
	g.NoEdges(t,
		"py/tests/test_cart.py -tests-> py/legacy/cart.py",
		"py/tests/test_cart.py::test_total_empty -tests-> py/legacy/cart.py::total",
		"py/legacy/test_cart.py -tests-> py/shop/cart.py",
	)
	for k, e := range g.Edges {
		if e.Kind == "tests" && (e.Src == "calc::TestNothing" || e.Src == "src/__tests__/cart.test.ts::Cart.does not crash on empty input" ||
			e.Src == "luashop/spec/shop/cart_spec.lua::Cart.keeps working when empty") {
			t.Errorf("unexpected %s", k)
		}
	}
}
