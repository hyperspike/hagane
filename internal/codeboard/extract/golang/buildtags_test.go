package golang_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
)

// TestProjectBuildTags: test files behind a project's own tags (e2e,
// integration) are extracted; platform constraints, ignore and library
// files behind a tag still follow the fixed linux/amd64 context.
func TestProjectBuildTags(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/buildtags", golang.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	for _, name := range []string{"TestAddE2E", "TestLegacy", "Add", "Mode"} {
		if _, ok := g.Nodes["calc::"+name]; !ok {
			t.Errorf("no node calc::%s", name)
		}
	}
	if _, ok := g.Nodes["calc_test::TestExternal"]; !ok {
		t.Error("no node calc_test::TestExternal")
	}
	for _, name := range []string{"TestWindows", "TestIgnored", "TestE2EWindows", "TestSuffixWindows"} {
		if _, ok := g.Nodes["calc::"+name]; ok {
			t.Errorf("calc::%s extracted", name)
		}
	}
	if f := g.NodeFile["calc::Mode"]; f != "calc/mode_default.go" {
		t.Errorf("calc::Mode from %s, want calc/mode_default.go", f)
	}
	for _, f := range g.Files {
		if f.Path == "calc/mode_integration.go" && len(f.Nodes) > 0 {
			t.Errorf("calc/mode_integration.go extracted: %v", f.Nodes)
		}
	}
	g.WantEdges(t, map[string]string{
		"calc::TestAddE2E -calls-> calc::Add":         "",
		"calc_test::TestExternal -calls-> calc::Mode": "",
	})
	t.Cleanup(func() {
		if t.Failed() {
			g.Dump(t)
		}
	})
}
