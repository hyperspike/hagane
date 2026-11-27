package codegraph

import (
	"cmp"
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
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
			cases = append(cases, TestCase{Key: n.Key, Name: n.Name, File: n.File, TestInfo: *n.Test})
		}
	}
	slices.SortFunc(cases, func(a, b TestCase) int {
		return cmp.Or(strings.Compare(a.File, b.File), strings.Compare(a.Key, b.Key))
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
// Go a package, for JavaScript runners a file.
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
		case "vitest", "jest", "mocha", "playwright", "node":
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
	case "gtest":
		return "<test binary> --gtest_filter=" + shellQuote(strings.Join(ids, ":"))
	case "catch2":
		return "<test binary> " + quoteAll(ids)
	}
	return ""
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
