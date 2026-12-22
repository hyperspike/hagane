package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// TestReportTool: codeboard_report through the local proxy syncs and writes
// the checked-out branch's report into the working tree without any
// opt-in, rewrites it once analytics are done, leaves it alone when
// unchanged, takes another path inside the repository, and refuses paths
// outside it and files that are not graph reports.
func TestReportTool(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx := context.Background()
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return helper() }\n\nfunc helper() int { return 1 }\n")
	c1 := g.commit("first")
	s := e.syncer(t, g, t.TempDir())

	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	serverT, clientT := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- client.ServeMCP(pctx, client.ProxyOptions{Server: e.url, Token: e.writer, Version: "test", Syncer: s,
			RepoRoot: g.dir, Transport: serverT,
			OpenSyncer: func(string, string, string) (*client.Syncer, error) { return nil, errors.New("only this worktree") }})
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "0"}, nil).Connect(pctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	call := func(args map[string]any) (client.ReportToolResult, string, bool) {
		t.Helper()
		res, err := cs.CallTool(pctx, &mcp.CallToolParams{Name: "codeboard_report", Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		var rep client.ReportToolResult
		_ = json.Unmarshal([]byte(text), &rep)
		return rep, text, res.IsError
	}
	report := filepath.Join(g.dir, client.DefaultReportFile)
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }

	// First call: syncs (nothing was synced yet) and writes the pending report.
	rep, text, isErr := call(map[string]any{"wait_seconds": 0})
	if isErr || !rep.Report.Written || rep.Report.Commit != c1 || !rep.Report.AnalyticsPending || rep.Report.File != "GRAPH_REPORT.md" {
		t.Fatalf("first call: %s", text)
	}
	if got := read(report); !strings.Contains(got, pendingNote) || !strings.Contains(got, "Commit `"+c1[:12]) {
		t.Fatalf("pending report:\n%s", got)
	}

	// After the worker, the report is rewritten with analytics; then unchanged.
	if _, err := codegraph.NewMaintainer(e.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if rep, text, isErr = call(map[string]any{}); isErr || !rep.Report.Written || rep.Report.AnalyticsPending {
		t.Fatalf("after the worker: %s", text)
	}
	if got := read(report); strings.Contains(got, pendingNote) || !strings.Contains(got, "## Hubs") {
		t.Fatalf("report after the worker:\n%s", got)
	}
	if rep, text, isErr = call(map[string]any{}); isErr || rep.Report.Written {
		t.Fatalf("unchanged: %s", text)
	}

	// Another path inside the repository.
	if rep, text, isErr = call(map[string]any{"file": "docs/graph/REPORT.md"}); isErr || !rep.Report.Written {
		t.Fatalf("file: %s", text)
	}
	if got := read(filepath.Join(g.dir, "docs", "graph", "REPORT.md")); !strings.Contains(got, "## Hubs") {
		t.Fatalf("report at file:\n%s", got)
	}

	// Paths outside the repository, in .git, or not Markdown are refused.
	for _, bad := range []string{"../escape.md", "/tmp/abs.md", ".git/REPORT.md", "REPORT.txt"} {
		if _, text, isErr = call(map[string]any{"file": bad}); !isErr {
			t.Errorf("file %q accepted: %s", bad, text)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(g.dir), "escape.md")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a report was written outside the repository")
	}

	// A file that is not a graph report is kept.
	if err := os.WriteFile(report, []byte("# Our own notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, text, isErr = call(map[string]any{}); !isErr || !strings.Contains(text, "not a graph report") {
		t.Fatalf("overwrote a file that is not a report: %s", text)
	}
	if got := read(report); got != "# Our own notes\n" {
		t.Fatalf("file changed:\n%s", got)
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("proxy: %v", err)
	}
}
