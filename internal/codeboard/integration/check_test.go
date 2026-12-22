package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
)

// TestCheckRatchet: the Check RPC fails a branch only on what it adds
// against its base (new rule violations, findings and, when asked,
// hotspots), and graph_findings marks the findings a baseline has.
func TestCheckRatchet(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	ctx := context.Background()
	g.write("go.mod", "module example.com/shop\n\ngo 1.22\n")
	g.write(".codeboard/rules", "forbid api -> db   # go through svc\n")
	g.write("db/db.go", "package db\n\nfunc Open() int { return 1 }\n")
	g.write("api/api.go", "package api\n\nfunc Serve() int { return 1 }\n")
	// Hotspots need 100 commits of history (TestCodeGraphHotspotDiff
	// covers them): here, svc.Run becomes complex but is no hotspot.
	var master string
	for i := range 4 {
		g.write("svc/s.go", fmt.Sprintf("package svc\n\n// v%d\nfunc Run(n int) int { return n }\n", i))
		master = g.commit(fmt.Sprintf("svc %d", i))
	}
	s := e.syncer(t, g, t.TempDir())
	mustSync(t, s, "ingested")
	f := func(path string, line int, rule, level, cat string) findings.Finding {
		return findings.Finding{RuleID: rule, Level: level, Category: cat, Path: path, StartLine: line, Message: "flagged " + rule}
	}
	old := f("db/db.go", 3, "G101", findings.LevelError, findings.Security)
	if _, err := s.UploadFindings(ctx, "master", master, []findings.Run{{Tool: "gosec", Findings: []findings.Finding{old}}}); err != nil {
		t.Fatal(err)
	}

	wt, err := g.repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName("feature"), Create: true}); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("package svc\n\n// v4\nfunc Run(n int) int {\n")
	for i := range 12 {
		fmt.Fprintf(&b, "\tif n == %d {\n\t\treturn %d\n\t}\n", i, i*2)
	}
	b.WriteString("\treturn n\n}\n")
	g.write("svc/s.go", b.String())
	g.write("api/api.go", "package api\n\nimport \"example.com/shop/db\"\n\nfunc Serve() int { return db.Open() }\n")
	feature := g.commit("feature")
	mustSync(t, s, "ingested")
	upload := func(fs ...findings.Finding) {
		t.Helper()
		if _, err := s.UploadFindings(ctx, "feature", feature, []findings.Run{{Tool: "gosec", Findings: fs}}); err != nil {
			t.Fatal(err)
		}
	}
	upload(old, f("api/api.go", 5, "G304", findings.LevelWarn, findings.Correctness))

	check := func(req *codeboardv1.CheckRequest) *codeboardv1.CheckResponse {
		t.Helper()
		req.Scope, req.Repo, req.Head = "acme/platform/payments", "shop", "feature"
		res, err := s.API.Check(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	kinds := func(res *codeboardv1.CheckResponse) map[string]bool {
		m := map[string]bool{}
		for _, p := range res.GetProblems() {
			m[p.GetKind()+":"+p.GetKey()+fmt.Sprint(p.GetBlocking())] = true
		}
		return m
	}
	res := check(&codeboardv1.CheckRequest{})
	got := kinds(res)
	if res.GetPassed() || res.GetBaseRef() != "master" || res.GetProblemsTotal() != 2 || got["hotspot:svc::Runfalse"] {
		t.Fatalf("check: %+v", res)
	}
	var rule, finding bool
	for _, p := range res.GetProblems() {
		switch {
		case p.GetKind() == "rule" && p.GetBlocking() && p.GetPath() == "api/api.go":
			rule = true
		case p.GetKind() == "finding" && p.GetBlocking() && p.GetPath() == "api/api.go":
			finding = true // the old db finding is in the baseline
		}
	}
	if !rule || !finding {
		t.Fatalf("problems: %+v", res.GetProblems())
	}
	// A reader sees the rule, never the findings: they map the code's
	// weaknesses, and reading them needs writer.
	readerAPI := &client.API{Base: e.url, Token: e.reader, UserAgent: "codeboard-client/test"}
	rr, err := readerAPI.Check(ctx, &codeboardv1.CheckRequest{Scope: "acme/platform/payments", Repo: "shop", Head: "feature"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range rr.GetProblems() {
		if p.GetKind() == "finding" {
			t.Fatalf("a reader got a finding: %+v", p)
		}
	}
	if rr.GetPassed() || len(rr.GetNotes()) == 0 || !strings.Contains(rr.GetNotes()[0], "needs writer") {
		t.Fatalf("reader: %+v", rr)
	}
	// Errors only: the warning no longer blocks, the rule still does.
	if res := check(&codeboardv1.CheckRequest{MinLevel: "error"}); res.GetPassed() {
		t.Fatalf("errors only: %+v", res)
	}
	// Fix the import on the branch and drop the warning: nothing new is
	// left, though the base's finding stays.
	g.write("api/api.go", "package api\n\nfunc Serve() int { return 1 }\n")
	feature = g.commit("fix")
	mustSync(t, s, "ingested")
	upload(old)
	if res := check(&codeboardv1.CheckRequest{HotspotsBlock: true}); !res.GetPassed() || res.GetProblemsTotal() != 0 {
		t.Fatalf("after the fix: %+v", res)
	}

	// graph_findings with a baseline: the branch's finding is the base's.
	env := &mcpEnv{url: e.url + "/mcp", tr: e.tree}
	cs, err := env.connect(t, e.writer, "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "graph_findings", Arguments: map[string]any{
		"scope": "acme/platform/payments", "repo": "shop", "ref": "feature", "baseline": ""}})
	if err != nil || r.IsError {
		t.Fatalf("graph_findings: %v %v", err, r)
	}
	text := r.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, `"in_baseline": true`) || !strings.Contains(text, `"new": 0`) {
		t.Fatalf("graph_findings with baseline: %s", text)
	}
}
