package golang_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
)

// TestTestCases: go test's functions and testify suite methods carry
// test_kind, test_framework and test_id; look-alikes do not.
func TestTestCases(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/tests", golang.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	want := map[string][2]string{
		"TestMain":            {"setup", "go"},
		"TestAdd":             {"test", "go"},
		"Test":                {"test", "go"},
		"Test_underscore":     {"test", "go"},
		"BenchmarkAdd":        {"benchmark", "go"},
		"FuzzAdd":             {"fuzz", "go"},
		"ExampleAdd":          {"example", "go"},
		"CalcSuite.TestSum":   {"test", "testify"},
		"Testify":             {},
		"TestWrongParam":      {},
		"helper":              {},
		"CalcSuite.SetupTest": {},
	}
	for name, w := range want {
		n, ok := g.Nodes["calc::"+name]
		if !ok {
			t.Errorf("no node calc::%s", name)
			continue
		}
		kind, _ := n.Attrs["test_kind"].(string)
		fw, _ := n.Attrs["test_framework"].(string)
		if kind != w[0] || fw != w[1] {
			t.Errorf("%s: kind %q framework %q, want %q %q", name, kind, fw, w[0], w[1])
		}
		if id, _ := n.Attrs["test_id"].(string); w[0] != "" && id != name[len(name)-len(n.Name):] {
			t.Errorf("%s: test_id %q", name, id)
		}
	}
	if n := g.Nodes["calc::Add"]; n.Attrs["test_kind"] != nil {
		t.Errorf("Add is no test: %v", n.Attrs)
	}
}
