package integration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

const pendingNote = "Analytics are still being computed"

// waitFor polls cond for up to 10s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestReportRPC(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return helper() }\n\nfunc helper() int { return 1 }\n")
	c1 := g.commit("first")
	mustSync(t, e.syncer(t, g, t.TempDir()), "ingested")
	ctx := context.Background()

	reader := &client.API{Base: e.url, Token: e.reader, UserAgent: "codeboard-client/test"}
	rep, err := reader.Report(ctx, "acme/platform/payments", "shop", "master")
	if err != nil {
		t.Fatal(err)
	}
	if rep.HeadCommit != c1 || !rep.AnalyticsPending || !strings.HasPrefix(rep.Markdown, "# Graph report: shop@master") ||
		!strings.Contains(rep.Markdown, pendingNote) {
		t.Fatalf("report before the worker: %+v", rep)
	}
	if _, err := codegraph.NewMaintainer(e.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if rep, err = reader.Report(ctx, "acme/platform/payments", "shop", "master"); err != nil || rep.AnalyticsPending ||
		strings.Contains(rep.Markdown, pendingNote) || !strings.Contains(rep.Markdown, "## Hubs") {
		t.Fatalf("report after the worker: %+v %v", rep, err)
	}

	// Another scope's member, and a graph that does not exist, get NOT_FOUND.
	other := &client.API{Base: e.url, Token: e.other, UserAgent: "codeboard-client/test"}
	var ae *client.APIError
	if _, err := other.Report(ctx, "acme/platform/payments", "shop", "master"); !errors.As(err, &ae) || ae.Code != connect.CodeNotFound {
		t.Errorf("another scope's member: %v", err)
	}
	if _, err := reader.Report(ctx, "acme/platform/payments", "shop", "nope"); !errors.As(err, &ae) || ae.Code != connect.CodeNotFound {
		t.Errorf("missing branch: %v", err)
	}
	bad := &client.API{Base: e.url, Token: "cb_pat_invalid", UserAgent: "codeboard-client/test"}
	if _, err := bad.Report(ctx, "acme/platform/payments", "shop", "master"); !errors.As(err, &ae) || ae.Code != connect.CodeUnauthenticated {
		t.Errorf("invalid credential: %v", err)
	}
}

func TestClientSyncWritesReportWhenAsked(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return helper() }\n\nfunc helper() int { return 1 }\n")
	g.commit("first")
	a := e.syncer(t, g, t.TempDir())
	a.ReportPoll, a.ReportWait = 20*time.Millisecond, 20*time.Second
	ctx := context.Background()
	report := filepath.Join(g.dir, "GRAPH_REPORT.md")

	// Off by default: no report in the working tree.
	mustSync(t, a, "ingested")
	a.WaitReport(ctx)
	if _, err := os.Stat(report); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a report was written without being asked for: %v", err)
	}

	// Opted in: the sync writes the report of the commit it sent, at once
	// with the pending note, then again once the worker has run.
	g.write(".codeboard/config", "report = on\n")
	g.write("cart/more.go", "package cart\n\nfunc More() int { return New() }\n")
	c2 := g.commit("more")
	mustSync(t, a, "ingested")
	read := func() string { b, _ := os.ReadFile(report); return string(b) }
	waitFor(t, "the pending report", func() bool { return strings.Contains(read(), pendingNote) })
	if !strings.Contains(read(), "Commit `"+c2[:12]) {
		t.Fatalf("report is not of %s:\n%s", c2, read())
	}
	if _, err := codegraph.NewMaintainer(e.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	a.WaitReport(ctx)
	if got := read(); strings.Contains(got, pendingNote) || !strings.Contains(got, "## Hubs") {
		t.Fatalf("report after the worker:\n%s", got)
	}

	// CODEBOARD_CLIENT_REPORT=off overrides the repository.
	a.NoReport = true
	if err := os.Remove(report); err != nil {
		t.Fatal(err)
	}
	g.write("cart/third.go", "package cart\n\nfunc Third() {}\n")
	g.commit("third")
	mustSync(t, a, "ingested")
	a.WaitReport(ctx)
	if _, err := os.Stat(report); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("report written despite NoReport")
	}
	a.NoReport = false

	// A symlink planted at the report path is never written through.
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, report); err != nil {
		t.Fatal(err)
	}
	g.write("cart/fourth.go", "package cart\n\nfunc Fourth() {}\n")
	g.commit("fourth")
	mustSync(t, a, "ingested")
	a.WaitReport(ctx)
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatal("the report was written through a symlink")
	}
	if fi, err := os.Lstat(report); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the symlink was replaced: %v", err)
	}
}
