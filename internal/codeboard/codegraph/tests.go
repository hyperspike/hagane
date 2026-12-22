package codegraph

import (
	"cmp"
	"context"
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Tests in query results. Extractors mark test declarations with
// test_kind, test_framework and test_id attributes
// (docs/decisions/extraction-coverage.md, "Test frameworks"); NodeView
// carries them as Test, and impact queries list the affected test cases
// with the commands that run just those.

// TestInfo is what a node's test attributes say.
type TestInfo struct {
	Kind      string `json:"kind"`
	Framework string `json:"framework,omitempty"`
	ID        string `json:"id,omitempty"`
}

// TestCase is an affected test.
type TestCase struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	File string `json:"file"`
	TestInfo
	// Depth is how many dependency hops the test is from the change, when
	// known; nearer tests are listed first.
	Depth *int `json:"depth,omitempty"`
}

// TestRun is a command that runs a group of affected tests.
type TestRun struct {
	Framework string `json:"framework"`
	Tests     int    `json:"tests"`
	Command   string `json:"command"`
}

// maxTestsListed bounds the test cases a result lists; commands cover all
// of them, up to maxTestsPerRun per command.
const (
	maxTestsListed = 200
	maxTestsPerRun = 500
)

// Tests sit at the far end of dependency chains: in layered code a test is
// five or six hops from the function it exercises (a helper, the method an
// interface dispatches to, the test that hands the implementation over),
// beyond the few hops worth listing as dependents. So the affected queries
// look for tests further than they list dependents, up to testDepth hops
// and maxTestReach nodes.
const (
	testDepth    = 8
	maxTestReach = 5000
)

// reachTests walks dependency edges backwards from seeds, up to testDepth
// hops, and returns the tests it reaches (test declarations and test
// files) with their distance. capped means the walk stopped at
// maxTestReach nodes, so tests further out may be missing.
func reachTests(ctx context.Context, q *db.Queries, graph uuid.UUID, seeds []uuid.UUID) (tests []NodeView, capped bool, err error) {
	seen := make(map[uuid.UUID]bool, len(seeds))
	frontier := make([]uuid.UUID, 0, len(seeds))
	for _, id := range seeds {
		if !seen[id] {
			seen[id] = true
			frontier = append(frontier, id)
		}
	}
	depth := map[uuid.UUID]int{}
	var reached []uuid.UUID
	for level := 1; level <= testDepth && len(frontier) > 0 && !capped; level++ {
		ids, err := q.CodeDependentIDs(ctx, db.CodeDependentIDsParams{GraphID: graph, Ids: frontier, Kinds: DependencyKinds})
		if err != nil {
			return nil, false, err
		}
		frontier = frontier[:0]
		for _, id := range ids {
			if seen[id] {
				continue
			}
			if len(seen) >= maxTestReach {
				capped = true
				break
			}
			seen[id] = true
			depth[id] = level
			frontier = append(frontier, id)
			reached = append(reached, id)
		}
	}
	rows, err := q.CodeNodesByID(ctx, reached)
	if err != nil {
		return nil, false, err
	}
	for _, n := range rows {
		if testInfo(n.Attrs) == nil && !isTest(n.Attrs) {
			continue
		}
		v := nodeView(n, true)
		d := depth[n.ID]
		v.Depth = &d
		tests = append(tests, v)
	}
	return tests, capped, nil
}

// withTests is nodes and the tests reached beyond them, each node once at
// its nearest depth.
func withTests(nodes, tests []NodeView) []NodeView {
	at := make(map[string]int, len(nodes)+len(tests))
	out := make([]NodeView, 0, len(nodes)+len(tests))
	for _, v := range slices.Concat(nodes, tests) {
		i, dup := at[v.Key]
		if !dup {
			at[v.Key] = len(out)
			out = append(out, v)
			continue
		}
		if v.Depth != nil && (out[i].Depth == nil || *v.Depth < *out[i].Depth) {
			out[i].Depth = v.Depth
		}
	}
	return out
}

// testInfo decodes a node's test attributes, or nil.
func testInfo(attrs []byte) *TestInfo {
	if len(attrs) == 0 || !strings.Contains(string(attrs), `"test_kind"`) {
		return nil
	}
	var a struct {
		Kind      string `json:"test_kind"`
		Framework string `json:"test_framework"`
		ID        string `json:"test_id"`
	}
	if json.Unmarshal(attrs, &a) != nil || a.Kind == "" {
		return nil
	}
	return &TestInfo{Kind: a.Kind, Framework: a.Framework, ID: a.ID}
}

// runnable reports a test that runs on its own: not a suite, fixture or
// hook.
func runnable(t *TestInfo) bool {
	switch t.Kind {
	case "test", "benchmark", "fuzz", "example":
		return true
	}
	return false
}

// affectedTests are the runnable tests among nodes, sorted, with the
// commands that run them.
func affectedTests(nodes []NodeView) ([]TestCase, []TestRun) {
	var cases []TestCase
	for _, n := range nodes {
		if n.Test != nil && runnable(n.Test) {
			cases = append(cases, TestCase{Key: n.Key, Name: n.Name, File: n.File, TestInfo: *n.Test, Depth: n.Depth})
		}
	}
	// Nearest first, so the listing's cap keeps the tests most likely to
	// exercise the change; unknown depths last.
	depthOf := func(c TestCase) int {
		if c.Depth == nil {
			return testDepth + 1
		}
		return *c.Depth
	}
	slices.SortFunc(cases, func(a, b TestCase) int {
		return cmp.Or(cmp.Compare(depthOf(a), depthOf(b)), strings.Compare(a.File, b.File), strings.Compare(a.Key, b.Key))
	})
	runs := testRuns(cases)
	if cases == nil {
		cases = []TestCase{}
	}
	if runs == nil {
		runs = []TestRun{}
	}
	return cases[:min(len(cases), maxTestsListed)], runs
}

// testRuns groups cases by what one command can run: a framework, and for
// Go a package, for JavaScript runners, Zig and busted a file.
func testRuns(cases []TestCase) []TestRun {
	type group struct {
		framework, scope string
		ids              []string
		bench            bool
	}
	var order []string
	groups := map[string]*group{}
	for _, c := range cases {
		if c.ID == "" || c.Framework == "" {
			continue
		}
		scope := ""
		switch c.Framework {
		case "go", "testify":
			scope = "./" + path.Dir(c.File)
			if scope == "./." {
				scope = "."
			}
		case "vitest", "jest", "mocha", "playwright", "node", "zig", "busted":
			scope = c.File
		}
		bench := c.Kind == "benchmark"
		k := c.Framework + "\x00" + scope + "\x00" + map[bool]string{true: "b"}[bench]
		g := groups[k]
		if g == nil {
			g = &group{framework: c.Framework, scope: scope, bench: bench}
			groups[k] = g
			order = append(order, k)
		}
		if !slices.Contains(g.ids, c.ID) && len(g.ids) < maxTestsPerRun {
			g.ids = append(g.ids, c.ID)
		}
	}
	var out []TestRun
	for _, k := range order {
		g := groups[k]
		if cmd := testCommand(g.framework, g.scope, g.ids, g.bench); cmd != "" {
			out = append(out, TestRun{Framework: g.framework, Tests: len(g.ids), Command: cmd})
		}
	}
	return out
}

// testCommand is the shell command that runs ids, or "" for a framework
// with no command.
func testCommand(framework, scope string, ids []string, bench bool) string {
	anchored := func(sep string, quote func(string) string) string {
		qs := make([]string, len(ids))
		for i, id := range ids {
			qs[i] = quote(id)
		}
		return "^(?:" + strings.Join(qs, sep) + ")$"
	}
	switch framework {
	case "go":
		if bench {
			return "go test -run '^$' -bench " + shellQuote(anchored("|", regexp.QuoteMeta)) + " " + shellQuote(scope)
		}
		return "go test -run " + shellQuote(anchored("|", regexp.QuoteMeta)) + " " + shellQuote(scope)
	case "testify":
		return "go test " + shellQuote(scope) + " -testify.m " + shellQuote(anchored("|", regexp.QuoteMeta))
	case "pytest", "unittest":
		return "pytest " + quoteAll(ids)
	case "vitest":
		return "npx vitest run " + shellQuote(scope) + " -t " + shellQuote(anchored("|", regexp.QuoteMeta))
	case "jest":
		return "npx jest " + shellQuote(scope) + " -t " + shellQuote(anchored("|", regexp.QuoteMeta))
	case "mocha":
		return "npx mocha " + shellQuote(scope) + " -g " + shellQuote(anchored("|", regexp.QuoteMeta))
	case "playwright":
		return "npx playwright test " + shellQuote(scope) + " -g " + shellQuote(anchored("|", regexp.QuoteMeta))
	case "node":
		return "node --test --test-name-pattern=" + shellQuote(anchored("|", regexp.QuoteMeta)) + " " + shellQuote(scope)
	case "junit4", "junit5", "testng":
		return "mvn test -Dtest=" + shellQuote(strings.Join(ids, ","))
	case "kotest":
		// Gradle selects specs; a test's id is its spec, then its path
		// (com.shop.CartSpec -- cart -- adds items). The whole spec runs.
		var specs []string
		for _, id := range ids {
			spec, _, _ := strings.Cut(id, " -- ")
			spec, _, _ = strings.Cut(spec, "#")
			if !slices.Contains(specs, spec) {
				specs = append(specs, spec)
			}
		}
		fs := make([]string, len(specs))
		for i, s := range specs {
			fs[i] = "--tests " + shellQuote(s)
		}
		return "./gradlew test " + strings.Join(fs, " ")
	case "xunit", "nunit", "mstest":
		fs := make([]string, len(ids))
		for i, id := range ids {
			fs[i] = "FullyQualifiedName=" + id
		}
		return "dotnet test --filter " + shellQuote(strings.Join(fs, "|"))
	case "rust":
		return "cargo test -- --exact " + quoteAll(ids)
	case "xctest", "swift-testing":
		return "swift test --filter " + shellQuote(anchored("|", regexp.QuoteMeta))
	case "zig":
		// Each filter matches a substring of the test's full name. A file
		// that imports build.zig's named modules runs through its build
		// instead.
		fs := make([]string, len(ids))
		for i, id := range ids {
			fs[i] = "--test-filter " + shellQuote(id)
		}
		return "zig test " + shellQuote(scope) + " " + strings.Join(fs, " ")
	case "busted":
		// Each --filter is a Lua pattern on the full name; a test runs when
		// any matches.
		fs := make([]string, len(ids))
		for i, id := range ids {
			fs[i] = "--filter " + shellQuote("^"+luaPatternQuote(id)+"$")
		}
		return "busted " + shellQuote(scope) + " " + strings.Join(fs, " ")
	case "gtest":
		return "<test binary> --gtest_filter=" + shellQuote(strings.Join(ids, ":"))
	case "catch2":
		return "<test binary> " + quoteAll(ids)
	}
	return ""
}

// luaPatternQuote escapes Lua pattern magic characters.
func luaPatternQuote(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune("^$()%.[]*+-?", r) {
			b.WriteByte('%')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func quoteAll(ids []string) string {
	qs := make([]string, len(ids))
	for i, id := range ids {
		qs[i] = shellQuote(id)
	}
	return strings.Join(qs, " ")
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !shellSafe(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellSafe reports a rune a shell word needs no quoting for.
func shellSafe(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:=@%+,", r)
}
