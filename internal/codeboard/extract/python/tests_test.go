package python

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// TestTestCases: pytest functions, classes, fixtures and setup, and
// unittest cases carry test attributes with pytest node ids.
func TestTestCases(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/tests", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const c, l = "tests/test_cart.py::", "tests/test_legacy.py::"
	want := map[string][3]string{
		c + "test_total":                    {"test", "pytest", c + "test_total"},
		c + "test_many":                     {"test", "pytest", c + "test_many"},
		c + "setup_module":                  {"setup", "pytest", c + "setup_module"},
		c + "TestCart.setup_method":         {"setup", "pytest", c + "TestCart::setup_method"},
		c + "TestCart.test_add":             {"test", "pytest", c + "TestCart::test_add"},
		c + "TestCart.TestEmpty.test_empty": {"test", "pytest", c + "TestCart::TestEmpty::test_empty"},
		"tests/conftest.py::cart":           {"fixture", "pytest", "tests/conftest.py::cart"},
		"tests/conftest.py::db":             {"fixture", "pytest", "tests/conftest.py::db"},
		l + "TotalTest.setUp":               {"setup", "unittest", l + "TotalTest::setUp"},
		l + "TotalTest.test_zero":           {"test", "unittest", l + "TotalTest::test_zero"},
		c + "helper":                        {},
		c + "TestCart.not_a_test":           {},
		c + "Helper.test_ignored":           {},
		"tests/helpers.py::test_like":       {},
		"shop/cart.py::total":               {},
	}
	for key, w := range want {
		n, ok := g.Nodes[key]
		if !ok {
			t.Errorf("no node %s", key)
			continue
		}
		kind, _ := n.Attrs["test_kind"].(string)
		fw, _ := n.Attrs["test_framework"].(string)
		id, _ := n.Attrs["test_id"].(string)
		if [3]string{kind, fw, id} != w {
			t.Errorf("%s: %q %q %q, want %q", key, kind, fw, id, w)
		}
	}
	if g.Nodes[c+"test_many"].Attrs["test_parametrized"] != true {
		t.Error("test_many is parametrized")
	}
}
