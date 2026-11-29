package java

import (
	"vouchersecurity.com/codeboard/internal/extract/resolve"
	ts "vouchersecurity.com/codeboard/internal/extract/treesitter"
)

// testFunction marks d, function n, when its annotations make it a JUnit
// or TestNG test or setup, as Java's testMethod does. test_id is
// pkg.Class#name, the name without backticks (`adds items`), as Gradle's
// --tests selects it.
func (f *kfile) testFunction(n ts.Node, d *resolve.Def) {
	kind := ""
	for _, a := range ktAnnotationNames(n) {
		switch {
		case javaTests[a]:
			kind = "test"
		case javaSetup[a] && kind == "":
			kind = "setup"
		}
	}
	if kind == "" || d.Parent == nil {
		return
	}
	if d.Attrs == nil {
		d.Attrs = map[string]any{}
	}
	d.Attrs["test_kind"] = kind
	if fw := frameworkOf(f.r.imports); fw != "" {
		d.Attrs["test_framework"] = fw
	}
	if kind == "test" {
		d.Attrs["test_id"] = javaTestID(f.pkg, d)
	}
}
