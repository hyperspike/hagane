package extract_test

import (
	"fmt"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/java"
	"github.com/hyperspike/hagane/internal/codeboard/extract/python"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
)

// TestFixturesAndSetup: pytest fixtures resolve by pytest's rules, and
// setup hooks reach the tests they wrap.
func TestFixturesAndSetup(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/fixtures", python.Extractor{}, typescript.Extractor{}, java.Extractor{}, golang.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	ex := codegraph.ProvenanceExtracted
	const o, c, w = "tests/api/test_orders.py::", "tests/conftest.py::", "web/cart.test.ts::"
	g.WantEdges(t, map[string]string{
		// The nearest conftest.py, then the module, then the class.
		o + "test_create -references-> tests/api/conftest.py::client":        ex,
		o + "test_create -references-> " + o + "order":                       ex,
		o + "TestRefund.test_refund -references-> " + o + "TestRefund.order": ex,
		o + "test_outside -references-> " + o + "order":                      ex,
		// A fixture overriding the one it requests gets the next one out.
		"tests/api/conftest.py::client -references-> " + c + "client": ex,
		c + "client -references-> " + c + "db":                        ex,
		// usefixtures, and a test in the outer directory.
		o + "test_list -references-> " + c + "db":               ex,
		"tests/test_misc.py::test_db -references-> " + c + "db": ex,
		// Autouse: a conftest.py's tree, and a class.
		o + "test_create -references-> " + c + "clean":                       ex,
		"tests/test_misc.py::test_db -references-> " + c + "clean":           ex,
		o + "TestRefund.test_refund -references-> " + o + "TestRefund.login": ex,
		// Setup: a class's setup_method.
		o + "TestRefund.test_refund -references-> " + o + "TestRefund.setup_method": ex,
		// TypeScript: a file-level hook, a suite's, nested suites.
		w + "Cart.adds -references-> " + w + "beforeEach":                ex,
		w + "Other.runs -references-> " + w + "beforeEach":               ex,
		w + "Cart.adds -references-> " + w + "Cart.beforeEach":           ex,
		w + "Cart.empty.is empty -references-> " + w + "Cart.beforeEach": ex,
		w + "Other.runs -references-> " + w + "Other.afterAll":           ex,
		// Java: @BeforeEach covers @Nested classes.
		"com.shop.CartTest.adds -references-> com.shop.CartTest.setUp":          ex,
		"com.shop.CartTest.Empty.isEmpty -references-> com.shop.CartTest.setUp": ex,
		// Go: TestMain covers the package.
		"calc::TestA -references-> calc::TestMain":      ex,
		"calc::BenchmarkA -references-> calc::TestMain": ex,
	})
	g.NoEdges(t,
		o+"test_create -references-> "+c+"client",           // shadowed by the nearer one
		o+"test_create -references-> "+o+"TestRefund.order", // another class's
		o+"test_create -references-> "+o+"TestRefund.login", // a class's autouse
		o+"test_outside -references-> "+o+"TestRefund.setup_method",
		w+"Other.runs -references-> "+w+"Cart.beforeEach",
		"tests/api/conftest.py::client -references-> tests/api/conftest.py::client",
	)
	if fx := fmt.Sprint(g.Nodes[o+"test_create"].Attrs["test_fixtures"]); fx != "[client order tmp_path]" {
		t.Errorf("test_create requests %s", fx)
	}
}
