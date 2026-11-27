package python

import (
	"path"
	"strings"

	"vouchersecurity.com/codeboard/internal/extract/resolve"
)

// Test cases, as pytest and unittest collect them. A test's node gains
// test_kind ("test", "fixture" or "setup"), test_framework ("pytest" or
// "unittest") and test_id, the pytest node id (tests/test_x.py::TestA::test_b),
// which both frameworks' tests run by under pytest.
//
//   - pytest collects test_*.py and *_test.py: test* functions, and test*
//     methods of Test* classes (nested too). setup_method, teardown_method,
//     setup_class and the like are setup.
//   - unittest: test* methods of classes based on a ...TestCase, in any
//     file; setUp, tearDown, setUpClass, asyncSetUp and the like are setup.
//   - Fixtures: functions decorated @pytest.fixture (or fixture, or
//     pytest_asyncio.fixture), in any test file or conftest.py.
//   - @pytest.mark.parametrize adds test_parametrized.

var (
	pytestSetup   = map[string]bool{"setup_method": true, "teardown_method": true, "setup_class": true, "teardown_class": true, "setup_function": true, "teardown_function": true, "setup_module": true, "teardown_module": true}
	unittestSetup = map[string]bool{"setUp": true, "tearDown": true, "setUpClass": true, "tearDownClass": true, "asyncSetUp": true, "asyncTearDown": true}
)

// pytestFile reports a file pytest collects by default.
func pytestFile(rel string) bool {
	b := path.Base(rel)
	return strings.HasSuffix(b, ".py") && (strings.HasPrefix(b, "test_") || strings.HasSuffix(b, "_test.py"))
}

func (f *file) tests() {
	collected := pytestFile(f.rel)
	if !collected && !f.mod.Test && !hasTestCase(f.mod) {
		return
	}
	mark := func(d *resolve.Def, kind, framework string) {
		if d.Attrs == nil {
			d.Attrs = map[string]any{}
		}
		d.Attrs["test_kind"], d.Attrs["test_framework"], d.Attrs["test_id"] = kind, framework, nodeID(f.rel, d)
		for _, dec := range f.decorators[d] {
			if strings.Contains(dec, "mark.parametrize") {
				d.Attrs["test_parametrized"] = true
			}
		}
	}
	for _, d := range f.mod.Defs {
		if d.Kind != "function" && d.Kind != "method" {
			continue
		}
		if f.fixture(d) {
			mark(d, "fixture", "pytest")
			continue
		}
		cls := d.Parent
		switch {
		case cls == nil && d.Kind == "function":
			switch {
			case collected && strings.HasPrefix(d.Name, "test"):
				mark(d, "test", "pytest")
			case collected && pytestSetup[d.Name]:
				mark(d, "setup", "pytest")
			}
		case cls != nil && cls.Kind == "class" && testCase(cls):
			switch {
			case strings.HasPrefix(d.Name, "test"):
				mark(d, "test", "unittest")
			case unittestSetup[d.Name]:
				mark(d, "setup", "unittest")
			}
		case cls != nil && cls.Kind == "class" && collected && pytestClass(cls):
			switch {
			case strings.HasPrefix(d.Name, "test"):
				mark(d, "test", "pytest")
			case pytestSetup[d.Name]:
				mark(d, "setup", "pytest")
			}
		}
	}
}

// fixture reports a pytest fixture.
func (f *file) fixture(d *resolve.Def) bool {
	for _, dec := range f.decorators[d] {
		name, _, _ := strings.Cut(dec, "(")
		switch strings.TrimSpace(name) {
		case "pytest.fixture", "fixture", "pytest_asyncio.fixture":
			return true
		}
	}
	return false
}

// testCase reports a class based on a ...TestCase (unittest.TestCase,
// IsolatedAsyncioTestCase, django.test.TestCase).
func testCase(c *resolve.Def) bool {
	for _, b := range c.Bases {
		if strings.HasSuffix(b.Path[len(b.Path)-1], "TestCase") {
			return true
		}
	}
	return false
}

func hasTestCase(m *resolve.Module) bool {
	for _, d := range m.Defs {
		if d.Kind == "class" && testCase(d) {
			return true
		}
	}
	return false
}

// pytestClass reports a Test* class, and every class enclosing it, as
// pytest collects them.
func pytestClass(c *resolve.Def) bool {
	for ; c != nil; c = c.Parent {
		if c.Kind != "class" || !strings.HasPrefix(c.Name, "Test") {
			return false
		}
	}
	return true
}

// nodeID is d's pytest node id: the file, then each enclosing class.
func nodeID(rel string, d *resolve.Def) string {
	parts := []string{d.Name}
	for c := d.Parent; c != nil; c = c.Parent {
		parts = append([]string{c.Name}, parts...)
	}
	return rel + "::" + strings.Join(parts, "::")
}
