package golang

import (
	"go/ast"
	"maps"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Test cases in _test.go files, as `go test` finds them. A test function's
// node gains test_kind, test_framework and test_id attributes:
//
//   - TestXxx(*testing.T) is a test, BenchmarkXxx(*testing.B) a
//     benchmark, FuzzXxx(*testing.F) a fuzz target, ExampleXxx() with no
//     parameters or results an example, and TestMain(*testing.M) setup.
//     Their framework is "go" and their id the function name, what
//     `go test -run '^Name$'` selects.
//   - testify suites: a TestXxx method of a type embedding suite.Suite is a
//     test of framework "testify", selected with -testify.m.

// goTestPrefixes maps a name prefix to the kind and the testing type its
// one parameter must have.
var goTestPrefixes = []struct{ prefix, kind, param string }{
	{"Test", "test", "T"}, {"Benchmark", "benchmark", "B"}, {"Fuzz", "fuzz", "F"},
}

// testName reports name is prefix followed by nothing or a character that
// is not a lower-case letter, as go test requires.
func testName(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return !unicode.IsLower(r)
}

// fileImportName is the name file f uses for the package at importPath
// (suffix matching, for testify), or "".
func fileImportName(f *ast.File, match func(string) bool) string {
	for _, im := range f.Imports {
		p, err := strconv.Unquote(im.Path.Value)
		if err != nil || !match(p) {
			continue
		}
		if im.Name != nil {
			return im.Name.Name
		}
		return path.Base(p)
	}
	return ""
}

// isSel reports e is pkg.name.
func isSel(e ast.Expr, pkg, name string) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok || pkg == "" {
		return false
	}
	x, ok := s.X.(*ast.Ident)
	return ok && x.Name == pkg && s.Sel.Name == name
}

// testingParam reports the function takes exactly one *testing.<want> and
// returns nothing.
func testingParam(ft *ast.FuncType, testing, want string) bool {
	if ft.Results != nil && len(ft.Results.List) > 0 || ft.Params == nil || len(ft.Params.List) != 1 ||
		len(ft.Params.List[0].Names) > 1 {
		return false
	}
	st, ok := ft.Params.List[0].Type.(*ast.StarExpr)
	return ok && isSel(st.X, testing, want)
}

func noParams(ft *ast.FuncType) bool { return ft.Params == nil || len(ft.Params.List) == 0 }

// goTestAttrs are the test attributes of function d in test file f, merged
// over attrs, or attrs itself when it is no test. suites holds the names
// of the package's types that embed testify's suite.Suite.
func goTestAttrs(f *ast.File, d *ast.FuncDecl, suites map[string]bool, attrs map[string]any) map[string]any {
	testing := fileImportName(f, func(p string) bool { return p == "testing" })
	name, ft := d.Name.Name, d.Type
	kind, framework := "", "go"
	switch {
	case d.Recv != nil:
		if testName(name, "Test") && noParams(ft) && suites[receiverName(d)] {
			kind, framework = "test", "testify"
		}
	case name == "TestMain" && testingParam(ft, testing, "M"):
		kind = "setup"
	case testName(name, "Example") && noParams(ft) && (ft.Results == nil || len(ft.Results.List) == 0):
		kind = "example"
	default:
		for _, p := range goTestPrefixes {
			if testName(name, p.prefix) && testingParam(ft, testing, p.param) {
				kind = p.kind
				break
			}
		}
	}
	if kind == "" {
		return attrs
	}
	out := maps.Clone(attrs)
	if out == nil {
		out = map[string]any{}
	}
	out["test_kind"], out["test_framework"], out["test_id"] = kind, framework, name
	return out
}

// testifySuites are the struct types declared in files that embed
// testify's suite.Suite (directly, or as a pointer).
func testifySuites(files []*ast.File) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		pkg := fileImportName(f, func(p string) bool { return strings.HasSuffix(p, "testify/suite") })
		if pkg == "" {
			continue
		}
		for _, decl := range f.Decls {
			g, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, sp := range g.Specs {
				ts, ok := sp.(*ast.TypeSpec)
				if !ok {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, fld := range st.Fields.List {
					t := fld.Type
					if s, ok := t.(*ast.StarExpr); ok {
						t = s.X
					}
					if len(fld.Names) == 0 && isSel(t, pkg, "Suite") {
						out[ts.Name.Name] = true
					}
				}
			}
		}
	}
	return out
}
