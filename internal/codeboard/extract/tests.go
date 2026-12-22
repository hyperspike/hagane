package extract

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Test links: `tests` edges from tests to what they test, by the naming
// conventions of each language's test frameworks. Calls from tests are
// already edges; these add what naming says even where a test reaches its
// subject indirectly, and they let impact analysis find the tests of a
// changed declaration. All are inferred.
//
//   - File to file: a test file tests the file its name strips to
//     (cart_test.go, test_cart.py, cart.spec.ts, CartTest.java,
//     CartTests.cs, CartTests.swift, cart_unittest.cc, cart_test.zig,
//     cart_spec.lua → cart.*), the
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
	regexp.MustCompile(`^(.+)_tests?\.zig$`),
	regexp.MustCompile(`^test_(.+)\.zig$`),
	regexp.MustCompile(`^(.+)_(?:spec|tests?)\.lua$`),
	regexp.MustCompile(`^test[_-](.+)\.lua$`),
}

// subjectExts are the extensions a subject may have, by test extension.
var subjectExts = map[string][]string{
	".go": {".go"}, ".py": {".py"},
	".ts": {".ts", ".tsx", ".js", ".jsx", ".mts", ".cts", ".vue", ".svelte", ".astro"}, ".tsx": {".tsx", ".ts", ".jsx", ".js"},
	".js": {".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".vue", ".svelte", ".astro"}, ".jsx": {".jsx", ".js", ".tsx", ".ts"},
	".mjs": {".mjs", ".js"}, ".cjs": {".cjs", ".js"}, ".mts": {".mts", ".ts"}, ".cts": {".cts", ".ts"},
	".java": {".java", ".kt"}, ".kt": {".kt", ".java"}, ".cs": {".cs"}, ".swift": {".swift"}, ".scala": {".scala"},
	".groovy": {".groovy", ".java"},
	".c":      {".c", ".h"}, ".cc": {".cc", ".cpp", ".cxx", ".h", ".hpp"}, ".cpp": {".cpp", ".cc", ".cxx", ".h", ".hpp"},
	".cxx": {".cxx", ".cpp", ".cc", ".h", ".hpp"}, ".rs": {".rs"}, ".zig": {".zig"}, ".lua": {".lua"},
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
	t.fixtures()
	t.setups()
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
		test, testPath := false, false
		for _, n := range f.Nodes {
			t.keyFile[n.Key] = i
			t.nodes[n.Key] = n
			if n.Key == f.Path && isTestNode(n) || testKind(n) != "" {
				test = true
			}
			if n.Key == f.Path && isTestNode(n) {
				testPath = true
			}
		}
		if test {
			t.testFiles = append(t.testFiles, i)
		}
		// Zig tests sit in the code they test: such a file is a subject too.
		if !test || f.Language == "zig" && !testPath {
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
	case "zig":
		// test "Cart.add" or test add (a decltest): the title names the
		// declaration; test "parse rejects empty input": its first word.
		title := strings.ReplaceAll(name, "::", ".")
		if jsIdent.MatchString(title) {
			return []string{strings.TrimSuffix(title, "()")}
		}
		if w, _, _ := strings.Cut(title, " "); w != title && jsIdent.MatchString(w) {
			return []string{strings.TrimSuffix(w, "()")}
		}
		return nil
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
	case "lua":
		// busted: describe("Cart") names Cart; it("add") or it(":add")
		// inside it, Cart.add.
		title := strings.TrimSuffix(strings.ReplaceAll(strings.TrimLeft(n.Name, ":."), ":", "."), "()")
		if !jsIdent.MatchString(title) {
			return nil
		}
		var out []string
		if p, ok := nodes[parentKey(n.Key)]; ok && p.Kind == "test" && !strings.Contains(title, ".") {
			if pt := strings.TrimSuffix(strings.ReplaceAll(p.Name, ":", "."), "()"); jsIdent.MatchString(pt) {
				out = append(out, pt+"."+title)
			}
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

// Fixtures and setup, as the frameworks apply them. Both are references
// from the test, extracted: the rules are the frameworks' own, so a
// changed fixture or hook reaches the tests that run with it.
//
//   - pytest: a test, fixture or setup function requests fixtures by
//     parameter name (and @pytest.mark.usefixtures). A name resolves to
//     the fixture in the requester's class, then its module, then each
//     conftest.py from its directory up to the root, the nearest winning.
//     A fixture requesting its own name gets the next one out. Autouse
//     fixtures apply to every test in their scope: their class, module,
//     or conftest.py's directory tree.
//   - Setup hooks apply to the tests of their container: a suite, class
//     or file (beforeEach, setUp, setup_method, @BeforeEach, [SetUp] and
//     the like, nested suites and classes included), or for Go's TestMain
//     its package.

// strings attribute values, in memory or decoded from JSON.
func attrStrings(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		var out []string
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func (t *testLinker) fixtures() {
	type fixture struct {
		key, file, scope string // scope: class key, or "" for the module
		autouse          bool
	}
	byName := map[string][]fixture{}
	var autouse []fixture
	for _, f := range t.files {
		if f.Language != "python" {
			continue
		}
		for _, n := range f.Nodes {
			if testKind(n) != "fixture" {
				continue
			}
			fx := fixture{key: n.Key, file: f.Path}
			if p, ok := t.nodes[parentKey(n.Key)]; ok && p.Kind == "class" {
				fx.scope = p.Key
			}
			fx.autouse, _ = n.Attrs["test_autouse"].(bool)
			byName[n.Name] = append(byName[n.Name], fx)
			if fx.autouse {
				autouse = append(autouse, fx)
			}
		}
	}
	if len(byName) == 0 {
		return
	}
	// resolve is the fixture name requested from (file, class) resolves to,
	// skipping self (a fixture overriding the one it requests).
	resolve := func(name, file, class, self string) string {
		cands := byName[name]
		pick := func(ok func(fixture) bool) string {
			for _, c := range cands {
				if c.key != self && ok(c) {
					return c.key
				}
			}
			return ""
		}
		if class != "" {
			if k := pick(func(c fixture) bool { return c.scope == class }); k != "" {
				return k
			}
		}
		if k := pick(func(c fixture) bool { return c.file == file && c.scope == "" }); k != "" {
			return k
		}
		for dir := path.Dir(file); ; dir = path.Dir(dir) {
			conf := path.Join(dir, "conftest.py")
			if k := pick(func(c fixture) bool { return c.file == conf && c.scope == "" }); k != "" {
				return k
			}
			if dir == "." || dir == "/" {
				return ""
			}
		}
	}
	for fi, f := range t.files {
		if f.Language != "python" {
			continue
		}
		for _, n := range f.Nodes {
			kind := testKind(n)
			if kind == "" {
				continue
			}
			class := ""
			if p, ok := t.nodes[parentKey(n.Key)]; ok && p.Kind == "class" {
				class = p.Key
			}
			for _, name := range attrStrings(n.Attrs["test_fixtures"]) {
				if k := resolve(name, f.Path, class, n.Key); k != "" {
					t.ref(fi, n.Key, k, n.StartLine)
				}
			}
			if kind != "test" {
				continue
			}
			for _, a := range autouse {
				in := false
				switch {
				case a.scope != "":
					in = class == a.scope
				case path.Base(a.file) == "conftest.py":
					d := path.Dir(a.file)
					in = d == "." || strings.HasPrefix(f.Path, d+"/")
				default:
					in = a.file == f.Path
				}
				if in {
					t.ref(fi, n.Key, a.key, n.StartLine)
				}
			}
		}
	}
}

// ref adds an extracted reference from a test to a fixture or hook.
func (t *testLinker) ref(fi int, src, dst string, line int) {
	if src == dst {
		return
	}
	f := &t.files[fi]
	for _, e := range f.Edges {
		if e.Src == src && e.Dst == dst && e.Kind == "references" {
			return
		}
	}
	f.Edges = append(f.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: "references",
		Provenance: codegraph.ProvenanceExtracted, Confidence: linkCertain, Line: line})
	t.touched[fi] = true
}

// setups links each setup hook's tests to it.
func (t *testLinker) setups() {
	for fi, f := range t.files {
		for _, s := range f.Nodes {
			if testKind(s) != "setup" {
				continue
			}
			// Go's TestMain: every test of its package (the key's prefix).
			if f.Language == "go" {
				pkg, _, _ := strings.Cut(s.Key, "::")
				for gi, g := range t.files {
					if g.Language != "go" {
						continue
					}
					for _, n := range g.Nodes {
						if p, _, _ := strings.Cut(n.Key, "::"); p == pkg && isCase(n) {
							t.ref(gi, n.Key, s.Key, n.StartLine)
						}
					}
				}
				continue
			}
			container := parentKey(s.Key)
			whole := container == "" || t.topLevel(s.Key)
			for _, n := range f.Nodes {
				if !isCase(n) || n.Key == s.Key {
					continue
				}
				if whole || strings.HasPrefix(n.Key, container+".") {
					t.ref(fi, n.Key, s.Key, n.StartLine)
				}
			}
		}
	}
}

// isCase reports a test that runs: a test, benchmark, fuzz target or
// example, not a suite, fixture or hook.
func isCase(n codegraph.Node) bool {
	switch testKind(n) {
	case "test", "benchmark", "fuzz", "example":
		return true
	}
	return false
}
