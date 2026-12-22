package swift

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Tests in Swift:
//
//   - XCTest: test* methods of classes based on XCTestCase (or another
//     ...TestCase) are tests, and setUp, tearDown, setUpWithError and
//     tearDownWithError setup. test_id is Class/method, what `swift test
//     --filter` selects.
//   - Swift Testing: @Test functions are tests and @Suite types suites;
//     test_id is Type/function, or the function alone at the top level.

// testAttribute records @Test and @Suite on d.
func testAttribute(a ts.Node, d *resolve.Def) {
	t := strings.TrimPrefix(a.Text(), "@")
	name, _, _ := strings.Cut(t, "(")
	kind := map[string]string{"Test": "test", "Suite": "suite", "Testing.Test": "test", "Testing.Suite": "suite"}[strings.TrimSpace(name)]
	if kind == "" {
		return
	}
	d.Attrs = map[string]any{"test_kind": kind, "test_framework": "swift-testing", "test_id": swiftTestID(d, d.Name)}
}

// swiftTestID is Owner/name for a member, else name.
func swiftTestID(d *resolve.Def, name string) string {
	switch {
	case d.Parent != nil:
		return d.Parent.Name + "/" + name
	case d.ImplOf != nil:
		return d.ImplOf.Path[len(d.ImplOf.Path)-1] + "/" + name
	}
	return name
}

var xcSetup = map[string]bool{"setUp": true, "tearDown": true, "setUpWithError": true, "tearDownWithError": true}

// xctests marks XCTest methods.
func (f *file) xctests() {
	cases := map[string]bool{}
	for _, d := range f.r.mod.Defs {
		if d.Kind != "class" {
			continue
		}
		for _, b := range d.Bases {
			if strings.HasSuffix(b.Path[len(b.Path)-1], "TestCase") {
				cases[d.Name] = true
			}
		}
	}
	if len(cases) == 0 {
		return
	}
	for _, d := range f.r.mod.Defs {
		if d.Kind != "method" || d.Attrs != nil {
			continue
		}
		owner := ""
		switch {
		case d.Parent != nil:
			owner = d.Parent.Name
		case d.ImplOf != nil:
			owner = d.ImplOf.Path[len(d.ImplOf.Path)-1]
		}
		if !cases[owner] {
			continue
		}
		switch {
		case strings.HasPrefix(d.Name, "test"):
			d.Attrs = map[string]any{"test_kind": "test", "test_framework": "xctest", "test_id": owner + "/" + d.Name}
		case xcSetup[d.Name]:
			d.Attrs = map[string]any{"test_kind": "setup", "test_framework": "xctest"}
		}
	}
}
