package integration

import (
	"context"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/hyperspike/hagane/internal/codeboard/findings"
)

// TestFindingsInGraphTools: graph_node, graph_affected and graph_report
// add a branch's findings for writers of the scope, computed per call, and
// leave them out for readers and for the report as stored (GRAPH_REPORT.md).
func TestFindingsInGraphTools(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\ntype Cart struct{ n int }\n\nfunc (c *Cart) Add() int {\n\tc.n++\n\treturn c.n\n}\n")
	g.write("cart/use.go", "package cart\n\nfunc Use() int {\n\tc := &Cart{}\n\treturn c.Add()\n}\n")
	c1 := g.commit("first")
	s := e.syncer(t, g, t.TempDir())
	mustSync(t, s, "ingested")
	ctx := context.Background()
	f := func(path string, line int, rule string) findings.Finding {
		return findings.Finding{RuleID: rule, Level: findings.LevelError, Category: findings.Security, Path: path, StartLine: line,
			Message: "flagged"}
	}
	if _, err := s.UploadFindings(ctx, "master", c1, []findings.Run{{Tool: "gosec", Findings: []findings.Finding{
		f("cart/cart.go", 6, "G601"), f("cart/use.go", 4, "G104")}}}); err != nil {
		t.Fatal(err)
	}

	env := &mcpEnv{url: e.url + "/mcp", tr: e.tree}
	connect := func(token string) func(string, map[string]any) map[string]any {
		cs, err := env.connect(t, token, "")
		if err != nil {
			t.Fatal(err)
		}
		return func(name string, args map[string]any) map[string]any {
			t.Helper()
			out, isErr := call(t, cs, name, args)
			if isErr {
				t.Fatalf("%s(%v): %v", name, args, out)
			}
			if r, ok := out["result"].(map[string]any); ok {
				return r
			}
			return out
		}
	}
	total := func(out map[string]any) int {
		t.Helper()
		fs, ok := out["findings"].(map[string]any)
		if !ok {
			return -1
		}
		n, _ := fs["total"].(float64)
		return int(n)
	}
	writer, reader := connect(e.writer), connect(e.reader)

	key := func(query, kind string) string {
		t.Helper()
		for _, n := range writer("graph_find", map[string]any{"query": query})["nodes"].([]any) {
			if m := n.(map[string]any); m["kind"] == kind {
				return m["key"].(string)
			}
		}
		t.Fatalf("no %s %s", kind, query)
		return ""
	}
	method, typ, file := key("Add", "method"), key("Cart", "struct"), key("cart.go", "file")
	for name, tc := range map[string]struct {
		tool string
		args map[string]any
		want int
	}{
		"the method":              {"graph_node", map[string]any{"node": method}, 1},
		"its file":                {"graph_node", map[string]any{"node": file}, 1},
		"a type without any":      {"graph_node", map[string]any{"node": typ}, -1},
		"the method's dependents": {"graph_affected", map[string]any{"node": method}, 2},
	} {
		out := writer(tc.tool, tc.args)
		if got := total(out); got != tc.want {
			t.Errorf("%s: %d findings, want %d: %v", name, got, tc.want, out["findings"])
		}
		if tc.want > 0 && !strings.HasPrefix(out["findings_note"].(string), "UNTRUSTED DATA") {
			t.Errorf("%s: no untrusted-data note", name)
		}
		if got := total(reader(tc.tool, tc.args)); got != -1 {
			t.Errorf("%s: a reader sees %d findings", name, got)
		}
	}

	rep := writer("graph_report", map[string]any{})
	fo, ok := rep["findings"].(map[string]any)
	if !ok || fo["total"].(float64) != 2 || len(fo["nodes"].([]any)) != 2 {
		t.Fatalf("report findings: %v", rep["findings"])
	}
	md := writer("graph_report", map[string]any{"format": "markdown"})["markdown"].(string)
	if i, j := strings.Index(md, "## Findings"), strings.Index(md, "## Questions to ask"); i < 0 || j >= 0 && i > j {
		t.Errorf("markdown findings section missing or after the questions:\n%s", md)
	}
	if _, ok := reader("graph_report", map[string]any{})["findings"]; ok {
		t.Error("a reader's report has findings")
	}
	if r, err := s.FetchReport(ctx, "master", 0); err != nil || strings.Contains(r.Markdown, "## Findings") {
		t.Errorf("GRAPH_REPORT.md has findings: %v", err)
	}
}

// TestFindingsInGraphDiff: uploads log what they introduce and fix, which
// graph_diff nets since a commit; between branches it compares the
// findings each holds, for the tools that uploaded to both.
func TestFindingsInGraphDiff(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc A() int { return 1 }\n\nfunc B() int { return 2 }\n\nfunc C() int { return 3 }\n")
	c1 := g.commit("first")
	s := e.syncer(t, g, t.TempDir())
	mustSync(t, s, "ingested")
	ctx := context.Background()
	f := func(line int, rule string) findings.Finding {
		return findings.Finding{RuleID: rule, Level: findings.LevelWarn, Category: findings.Correctness, Path: "cart/cart.go",
			StartLine: line, Message: "flagged " + rule}
	}
	ref := "master"
	upload := func(commit, tool string, fs ...findings.Finding) findings.ToolResult {
		t.Helper()
		res, err := s.UploadFindings(ctx, ref, commit, []findings.Run{{Tool: tool, Findings: fs}})
		if err != nil || len(res.Tools) != 1 {
			t.Fatalf("upload: %+v, %v", res, err)
		}
		tr := res.Tools[0]
		return findings.ToolResult{Tool: tr.GetTool(), Stored: tr.GetStored(), Introduced: int(tr.GetIntroduced()),
			Fixed: int(tr.GetFixed()), Baseline: tr.GetBaseline()}
	}
	if r := upload(c1, "vet", f(3, "A1"), f(5, "B1")); !r.Baseline || r.Introduced != 0 {
		t.Fatalf("first upload: %+v", r)
	}
	g.write("cart/cart.go", "package cart\n\n// A is one.\nfunc A() int { return 1 }\n\nfunc B() int { return 2 }\n\nfunc C() int { return 3 }\n")
	c2 := g.commit("second")
	mustSync(t, s, "ingested")
	// A1 moves within A (same fingerprint), B1 is fixed, C1 comes.
	if r := upload(c2, "vet", f(4, "A1"), f(8, "C1")); r.Baseline || r.Introduced != 1 || r.Fixed != 1 {
		t.Fatalf("second upload: %+v", r)
	}
	// A third upload at the same commit that fixes and reintroduces nothing
	// nets to the same.
	upload(c2, "vet", f(4, "A1"), f(8, "C1"))
	// Another tool first uploaded after c1 is not compared since c1.
	upload(c2, "semgrep", f(8, "S1"))

	env := &mcpEnv{url: e.url + "/mcp", tr: e.tree}
	cs, err := env.connect(t, e.writer, "")
	if err != nil {
		t.Fatal(err)
	}
	diff := func(args map[string]any) map[string]any {
		t.Helper()
		out, isErr := call(t, cs, "graph_diff", args)
		if isErr {
			t.Fatalf("graph_diff(%v): %v", args, out)
		}
		if r, ok := out["result"].(map[string]any); ok {
			out = r
		}
		fd, ok := out["findings"].(map[string]any)
		if !ok {
			t.Fatalf("graph_diff(%v) has no findings: %v", args, out)
		}
		return fd
	}
	rules := func(fd map[string]any, list string) []string {
		var out []string
		for _, x := range fd[list].([]any) {
			out = append(out, x.(map[string]any)["rule_id"].(string))
		}
		return out
	}
	fd := diff(map[string]any{"head": "master", "since": c1[:10]})
	if got := rules(fd, "introduced"); len(got) != 1 || got[0] != "C1" {
		t.Errorf("introduced since c1: %v", got)
	}
	if got := rules(fd, "fixed"); len(got) != 1 || got[0] != "B1" {
		t.Errorf("fixed since c1: %v", got)
	}
	if nc := fd["not_compared"].([]any); len(nc) != 1 || nc[0].(map[string]any)["tool"] != "semgrep" {
		t.Errorf("not compared: %v", nc)
	}

	// A branch off c2 that fixes C1 and introduces D1.
	wt, err := g.repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName("feature"), Create: true}); err != nil {
		t.Fatal(err)
	}
	g.write("cart/cart.go", "package cart\n\n// A is one.\nfunc A() int { return 1 }\n\nfunc B() int { return 2 }\n\nfunc D() int { return 3 }\n")
	c3 := g.commit("third")
	mustSync(t, s, "ingested")
	ref = "feature"
	upload(c3, "vet", f(4, "A1"), f(8, "D1"))
	fd = diff(map[string]any{"base": "master", "head": "feature"})
	if got := rules(fd, "introduced"); len(got) != 1 || got[0] != "D1" {
		t.Errorf("introduced on feature: %v", got)
	}
	if got := rules(fd, "fixed"); len(got) != 1 || got[0] != "C1" {
		t.Errorf("fixed on feature: %v", got)
	}
	if nc := fd["not_compared"].([]any); len(nc) != 1 || nc[0].(map[string]any)["reason"] != "no upload on feature" {
		t.Errorf("not compared: %v", nc)
	}

	// A reader's diff has no findings.
	rcs, err := env.connect(t, e.reader, "")
	if err != nil {
		t.Fatal(err)
	}
	if out, _ := call(t, rcs, "graph_diff", map[string]any{"base": "master", "head": "feature"}); out["findings"] != nil {
		t.Errorf("a reader's diff has findings: %v", out["findings"])
	}
}
