package integration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
)

// TestImportDecisionsTool: codeboard_import_decisions through the local
// proxy says why it does nothing while imports are off, then imports every
// record of the checked-out commit without a new commit, and a second call
// changes nothing.
func TestImportDecisionsTool(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx := context.Background()
	src := sourcepolicy.New(e.pool, sourcepolicy.Deployment{Default: sourcepolicy.Full, Max: sourcepolicy.Full})
	maint := e.member(t, "Payments maintainer", "acme/platform/payments", memory.RoleMaintainer, false)
	g := newGitRepo(t)
	g.write("docs/decisions/retries.md", record("retries", "accepted", "Retry with backoff."))
	g.write("docs/adr/0001-go.md", record("go", "accepted", "Use Go."))
	g.commit("start")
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
	call := func() (client.DecisionImportReport, bool) {
		t.Helper()
		res, err := cs.CallTool(pctx, &mcp.CallToolParams{Name: "codeboard_import_decisions", Arguments: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		var rep client.DecisionImportReport
		if err := json.Unmarshal([]byte(text), &rep); err != nil {
			t.Fatalf("%v: %s", err, text)
		}
		return rep, res.IsError
	}

	rep, isErr := call()
	if isErr || !strings.Contains(rep.Report.Skipped, "imports are off") || rep.Report.Created != 0 {
		t.Fatalf("while off: %+v", rep)
	}
	if _, err := src.SetDocImports(ctx, maint, "acme/platform/payments", true); err != nil {
		t.Fatal(err)
	}
	// No new commit: the tool imports what is already there.
	rep, isErr = call()
	if isErr || rep.Report.Created != 2 || rep.Report.Skipped != "" || rep.Report.Branch != "master" {
		t.Fatalf("first import: %+v", rep)
	}
	rep, isErr = call()
	if isErr || rep.Report.Sent != 2 || rep.Report.Created+rep.Report.Updated != 0 {
		t.Fatalf("second import: %+v", rep)
	}
	if n := len(e.docLinks(t)); n != 2 {
		t.Fatalf("%d links", n)
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("proxy: %v", err)
	}
}
