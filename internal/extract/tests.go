package extract

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"vouchersecurity.com/codeboard/internal/codegraph"
)

// Test links: `tests` edges from tests to what they test, by the naming
// conventions of each language's test frameworks. Calls from tests are
// already edges; these add what naming says even where a test reaches its
// subject indirectly, and they let impact analysis find the tests of a
// changed declaration. All are inferred.
//
//   - File to file: a test file tests the file its name strips to
//     (cart_test.go, test_cart.py, cart.spec.ts, CartTest.java,
//     CartTests.cs, CartTests.swift, cart_unittest.cc → cart.*), the
//     nearest one: the same directory, else the most matching trailing
//     directories (src/test/java/com/x ↔ src/main/java/com/x), else the
//     longest common prefix. A tie is no edge.
//   - Test to declaration: a test whose name names a declaration
//     (TestCart_Add → Cart.Add, test_total → total, TestCart.test_add →
//     Cart.add, describe("Cart") → Cart, CartTest.testAdd → Cart.add) tests
//     it, when the declaration is in the test's own file, its subject file,
//     a file it imports, or, for Go, its package. One match is unique, two
//     or three ambiguous.

// TestsKind is the edge kind from a test to what it tests.
const TestsKind = "tests"

// testStems are the file-name forms of test files, longest first, each
// with the stem's capture group.
var testStems = []*regexp.Regexp{
	regexp.MustCompile(`^(.+)_test\.go$`),
	regexp.MustCompile(`^test_(.+)\.py$`),
	regexp.MustCompile(`^(.+)_test\.py$`),
	regexp.MustCompile(`^(.+)\.(?:test|spec)\.[cm]?[jt]sx?$`),
	regexp.MustCompile(`^(.+)_(?:test|spec)\.[cm]?[jt]sx?$`),
	regexp.MustCompile(`^(.+?)(?:Tests?|IT|Spec)\.(?:java|kt|cs|swift|scala|groovy)$`),
	regexp.MustCompile(`^Test(.+)\.(?:java|kt|cs|swift)$`),
	regexp.MustCompile(`^(.+)_(?:unit)?tests?\.(?:c|cc|cpp|cxx)$`),
	regexp.MustCompile(`^test_(.+)\.(?:c|cc|cpp|cxx|rs)$`),
	regexp.MustCompile(`^(.+)_tests?\.rs$`),
}

// subjectExts are the extensions a subject may have, by test extension.
var subjectExts = map[string][]string{
	".go": {".go"}, ".py": {".py"},
	".ts": {".ts", ".tsx", ".js", ".jsx", ".mts", ".cts", ".vue"}, ".tsx": {".tsx", ".ts", ".jsx", ".js"},
	".js": {".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".vue"}, ".jsx": {".jsx", ".js", ".tsx", ".ts"},
	".mjs": {".mjs", ".js"}, ".cjs": {".cjs", ".js"}, ".mts": {".mts", ".ts"}, ".cts": {".cts", ".ts"},
	".java": {".java", ".kt"}, ".kt": {".kt", ".java"}, ".cs": {".cs"}, ".swift": {".swift"}, ".scala": {".scala"},
	".groovy": {".groovy", ".java"},
	".c":      {".c", ".h"}, ".cc": {".cc", ".cpp", ".cxx", ".h", ".hpp"}, ".cpp": {".cpp", ".cc", ".cxx", ".h", ".hpp"},
	".cxx": {".cxx", ".cpp", ".cc", ".h", ".hpp"}, ".rs": {".rs"},
}

// testDirNames are directory names that hold tests, ignored when comparing a
// test's directory with a candidate subject's.
var testDirNames = map[string]bool{"test": true, "tests": true, "__tests__": true, "spec": true, "specs": true, "testing": true}

// testStem is the subject's base name without extension, and the
// extensions it may have, for a test file's base name.
func testStem(base string) (string, []string) {
	for _, re := range testStems {
		if m := re.FindStringSubmatch(base); m != nil && m[1] != "" {
			return m[1], subjectExts[path.Ext(base)]
		}
	}
	return "", nil
}

// LinkTests adds `tests` edges to files: see above.
func LinkTests(files []codegraph.File) []codegraph.File {
	t := newTestLinker(files)
	if len(t.testFiles) == 0 {
		return files
	}
	for _, i := range t.testFiles {
		t.link(i)
	}
	for i := range t.touched {
		sortFile(&files[i])
	}
	return files
}

type testLinker struct {
	files     []codegraph.File
	byPath    map[string]int
	keyFile   map[string]int
	nodes     map[string]codegraph.Node
	stems     map[string][]int // base name without extension -> non-test files
	testFiles []int
	touched   map[int]bool
}

func isTestNode(n codegraph.Node) bool { t, _ := n.Attrs["test"].(bool); return t }

func testKind(n codegraph.Node) string { k, _ := n.Attrs["test_kind"].(string); return k }

func newTestLinker(files []codegraph.File) *testLinker {
	t := &testLinker{files: files, byPath: map[string]int{}, keyFile: map[string]int{}, nodes: map[string]codegraph.Node{},
		stems: map[string][]int{}, touched: map[int]bool{}}
	for i, f := range files {
		t.byPath[f.Path] = i
		test := false
		for _, n := range f.Nodes {
			t.keyFile[n.Key] = i
			t.nodes[n.Key] = n
			if n.Key == f.Path && isTestNode(n) || testKind(n) != "" {
				test = true
			}
		}
		if test {
			t.testFiles = append(t.testFiles, i)
		} else {
			b := path.Base(f.Path)
			stem := strings.TrimSuffix(b, path.Ext(b))
			t.stems[stem] = append(t.stems[stem], i)
		}
	}
	return t
}

func (t *testLinker) edge(fi int, src, dst string, conf int, prov string, line int) {
	f := &t.files[fi]
	for _, e := range f.Edges {
		if e.Src == src && e.Dst == dst && e.Kind == TestsKind {
			return
		}
	}
	f.Edges = append(f.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: TestsKind, Provenance: prov, Confidence: conf, Line: line})
	t.touched[fi] = true
}

func (t *testLinker) link(fi int) {
	f := t.files[fi]
	subject := t.subjectFile(f.Path)
	if subject >= 0 {
		t.edge(fi, f.Path, t.files[subject].Path, linkUnique, codegraph.ProvenanceInferred, 1)
	}
	scope := t.scope(fi, subject)
	for _, n := range f.Nodes {
		switch testKind(n) {
		case "test", "benchmark", "fuzz", "example", "suite":
		default:
			continue
		}
		for _, name := range subjectNames(f.Language, n, t.nodes) {
			cands := t.match(name, scope)
			switch {
			case len(cands) == 0:
				continue
			case len(cands) == 1:
				t.edge(fi, n.Key, cands[0], linkUnique, codegraph.ProvenanceInferred, n.StartLine)
			case len(cands) <= maxSpanCandidates:
				for _, c := range cands {
					t.edge(fi, n.Key, c, linkAmbiguous, codegraph.ProvenanceAmbiguous, n.StartLine)
				}
			}
			break
		}
	}
}

// subjectFile is the file a test file tests, or -1.
func (t *testLinker) subjectFile(rel string) int {
	stem, exts := testStem(path.Base(rel))
	if stem == "" {
		return -1
	}
	imported := t.imports(t.byPath[rel])
	var cands []int
	for _, i := range t.stems[stem] {
		if slices.Contains(exts, path.Ext(t.files[i].Path)) {
			cands = append(cands, i)
		}
	}
	// A candidate the test file imports beats any it does not.
	if in := slices.DeleteFunc(slices.Clone(cands), func(i int) bool { return !imported[i] }); len(in) > 0 {
		cands = in
	}
	best, bestScore, tie := -1, [2]int{-1, -1}, false
	for _, i := range cands {
		p := t.files[i].Path
		s := dirScore(path.Dir(rel), path.Dir(p))
		switch {
		case s[0] > bestScore[0] || s[0] == bestScore[0] && s[1] > bestScore[1]:
			best, bestScore, tie = i, s, false
		case s == bestScore:
			tie = true
		}
	}
	if tie {
		return -1
	}
	return best
}

// dirScore ranks a candidate subject directory for a test directory: how
// many trailing directories match (test directories ignored), then how
// many leading ones. The same directory ranks first.
func dirScore(testDir, dir string) [2]int {
	if testDir == dir {
		return [2]int{1 << 20, 0}
	}
	strip := func(d string) []string {
		var out []string
		for _, s := range strings.Split(d, "/") {
			if !testDirNames[s] && s != "." {
				out = append(out, s)
			}
		}
		return out
	}
	a, b := strip(testDir), strip(dir)
	trail := 0
	for trail < len(a) && trail < len(b) && a[len(a)-1-trail] == b[len(b)-1-trail] {
		trail++
	}
	x, y := strings.Split(testDir, "/"), strings.Split(dir, "/")
	lead := 0
	for lead < len(x) && lead < len(y) && x[lead] == y[lead] {
		lead++
	}
	if len(a) == len(b) && trail == len(a) {
		trail += 1 << 10 // tests/ beside the package: tests/x.py and x.py
	}
	return [2]int{trail, lead}
}

// scope are the files whose declarations a test's name may name.
func (t *testLinker) scope(fi, subject int) []int {
	out := []int{fi}
	add := func(i int) {
		if i >= 0 && !slices.Contains(out, i) {
			out = append(out, i)
		}
	}
	add(subject)
	f := t.files[fi]
	for i := range t.imports(fi) {
		add(i)
	}
	slices.Sort(out[1:])
	if f.Language == "go" {
		dir := path.Dir(f.Path)
		for i, o := range t.files {
			if o.Language == "go" && path.Dir(o.Path) == dir && !strings.HasSuffix(o.Path, "_test.go") {
				add(i)
			}
		}
	}
	return out
}

// testOnly reports a file whose path marks it a test file (a Rust source
// with a tests module is not).
func (t *testLinker) testOnly(i int) bool {
	f := t.files[i]
	for _, n := range f.Nodes {
		if n.Key == f.Path {
			return isTestNode(n)
		}
	}
	return false
}

// imports are the files file fi imports.
func (t *testLinker) imports(fi int) map[int]bool {
	out := map[int]bool{}
	for _, e := range t.files[fi].Edges {
		switch e.Kind {
		case "imports", "imports_from", "imports_deferred":
			if i, ok := t.keyFile[e.Dst]; ok && i != fi {
				out[i] = true
			}
		}
	}
	return out
}

// match are the non-test declarations in scope named name: its last
// segment, and the rest as a qualifying suffix ("Cart.add"). An
// unqualified name prefers top-level declarations (Add over Cart.Add).
func (t *testLinker) match(name string, scope []int) []string {
	segs := strings.Split(name, ".")
	last := segs[len(segs)-1]
	var out []string
	for _, i := range scope {
		if t.testOnly(i) {
			continue // fixtures and helpers, not subjects
		}
		for _, n := range t.files[i].Nodes {
			if n.Name != last || !subjectKinds[n.Kind] || testKind(n) != "" {
				continue
			}
			if len(segs) > 1 {
				q := strings.ReplaceAll(n.QualifiedName, "::", ".")
				k := strings.ReplaceAll(n.Key, "::", ".")
				if !strings.HasSuffix("."+q, "."+name) && !strings.HasSuffix(k, "."+name) {
					continue
				}
			}
			out = append(out, n.Key)
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(segs) == 1 {
		if top := slices.DeleteFunc(slices.Clone(out), func(k string) bool { return !t.topLevel(k) }); len(top) > 0 {
			return top
		}
		// Only members: one is a match, several are a guess.
		if len(out) > 1 {
			return nil
		}
	}
	return out
}

// subjectKinds are the declarations a test can be named after: code and
// types, never fields, variables or constants, which short names collide
// with.
var subjectKinds = map[string]bool{"function": true, "method": true, "class": true, "struct": true, "interface": true,
	"type": true, "type_alias": true, "enum": true, "trait": true, "component": true, "protocol": true, "record": true,
	"object": true, "macro": true, "actor": true, "module": true}

var jsIdent = regexp.MustCompile(`^[A-Za-z_$][\w$]*(?:[.#][A-Za-z_$][\w$]*)*(?:\(\))?$`)

// subjectNames are the declaration names a test's name points at, most
// specific first.
func subjectNames(lang string, n codegraph.Node, nodes map[string]codegraph.Node) []string {
	name := n.Name
	switch lang {
	case "go":
		for _, p := range []string{"Benchmark", "Example", "Fuzz", "Test"} {
			if r, ok := strings.CutPrefix(name, p); ok {
				return goSubjects(strings.TrimPrefix(r, "_"))
			}
		}
	case "python":
		r, ok := strings.CutPrefix(name, "test_")
		if !ok {
			r, ok = strings.CutPrefix(name, "test")
		}
		if !ok || r == "" {
			return nil
		}
		subjects := trimmed(r, "_")
		if cls := classOf(n, nodes); cls != "" {
			var out []string
			for _, s := range subjects {
				out = append(out, cls+"."+s)
			}
			return append(append(out, subjects...), cls)
		}
		return subjects
	case "cpp", "c":
		// GoogleTest's test_id is Suite.Name; CartTest.Add names Cart.Add.
		id, _ := n.Attrs["test_id"].(string)
		suite, test, ok := strings.Cut(id, ".")
		if !ok || n.Attrs["test_framework"] != "gtest" {
			return nil
		}
		for _, suf := range []string{"Tests", "Test"} {
			if s, ok := strings.CutSuffix(suite, suf); ok && s != "" {
				suite = s
				break
			}
		}
		return []string{suite + "." + test, suite + "." + lowerFirstRune(test), suite}
	case "rust":
		// Unit tests sit beside the code: test_parse_url, parse_url_works.
		r := strings.TrimPrefix(name, "test_")
		for _, suf := range []string{"_works", "_test", "_ok"} {
			r = strings.TrimSuffix(r, suf)
		}
		return trimmed(r, "_")
	case "typescript", "javascript", "tsx", "jsx":
		title := strings.TrimSuffix(n.Name, "()")
		if !jsIdent.MatchString(n.Name) {
			return nil
		}
		title = strings.ReplaceAll(title, "#", ".")
		var out []string
		if p, ok := nodes[parentKey(n.Key)]; ok && p.Kind == "test" && jsIdent.MatchString(p.Name) && !strings.Contains(title, ".") {
			out = append(out, strings.TrimSuffix(strings.ReplaceAll(p.Name, "#", "."), "()")+"."+title)
		}
		return append(out, title)
	case "java", "kotlin", "csharp", "swift":
		cls := classOf(n, nodes)
		subjectCls := ""
		for _, re := range []string{"Tests", "Test", "IT", "Spec"} {
			if s, ok := strings.CutSuffix(cls, re); ok && s != "" {
				subjectCls = s
				break
			}
		}
		if subjectCls == "" {
			if s, ok := strings.CutPrefix(cls, "Test"); ok && s != "" {
				subjectCls = s
			}
		}
		m := strings.TrimPrefix(strings.TrimPrefix(name, "test"), "Test")
		m, _, _ = strings.Cut(m, "_") // Add_ReturnsSum
		var out []string
		if m != "" && subjectCls != "" {
			out = append(out, subjectCls+"."+lowerFirstRune(m), subjectCls+"."+m)
		}
		if subjectCls != "" {
			out = append(out, subjectCls)
		}
		return out
	}
	return nil
}

// goSubjects: Cart_Add is Cart.Add, then Cart; Parse is Parse.
func goSubjects(r string) []string {
	if r == "" {
		return nil
	}
	parts := strings.Split(r, "_")
	if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
		return []string{parts[0] + "." + parts[1], parts[0]}
	}
	return []string{parts[0]}
}

// trimmed: total_empty_cart, total_empty, total.
func trimmed(s, sep string) []string {
	var out []string
	for s != "" {
		out = append(out, s)
		i := strings.LastIndex(s, sep)
		if i <= 0 {
			break
		}
		s = s[:i]
	}
	return out
}

// classOf is the name of the class a test method is in, without a Test
// prefix or Test, Tests or TestCase suffix for Python, as written for the
// other languages.
func classOf(n codegraph.Node, nodes map[string]codegraph.Node) string {
	p, ok := nodes[parentKey(n.Key)]
	if !ok || p.Kind != "class" {
		return ""
	}
	name := p.Name
	if strings.HasSuffix(n.Key, ".py::"+n.Name) || !strings.Contains(n.Key, ".py::") {
		return name
	}
	for _, s := range []string{"TestCase", "Tests", "Test"} {
		if c, ok := strings.CutSuffix(name, s); ok && c != "" {
			return c
		}
	}
	if c, ok := strings.CutPrefix(name, "Test"); ok && c != "" {
		return c
	}
	return name
}

// parentKey is the key of the declaration enclosing key's: one member
// segment less.
func parentKey(key string) string {
	file, member, ok := strings.Cut(key, "::")
	if !ok {
		// Package-qualified keys (Java: com.shop.Cart.add).
		if i := strings.LastIndexByte(key, '.'); i > 0 {
			return key[:i]
		}
		return ""
	}
	i := strings.LastIndexByte(member, '.')
	if i < 0 {
		return ""
	}
	return file + "::" + member[:i]
}

// topLevel reports a declaration not inside a type: its parent is no node,
// or a file, package, namespace or module.
func (t *testLinker) topLevel(key string) bool {
	p, ok := t.nodes[parentKey(key)]
	if !ok {
		return true
	}
	switch p.Kind {
	case "file", "package", "namespace", "module":
		return true
	}
	return false
}

func lowerFirstRune(s string) string {
	for i, r := range s {
		return string(unicode.ToLower(r)) + s[i+len(string(r)):]
	}
	return s
}
