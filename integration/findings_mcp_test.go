package integration

import (
	"context"
	"strings"
	"testing"

	"vouchersecurity.com/codeboard/internal/findings"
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
