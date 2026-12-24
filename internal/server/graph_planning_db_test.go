package server_test

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/graphsvc"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// TestGraphPlanning is PL5's exit (planning.md §6): issues_touching finds
// the issue whose merged pull request changed a function, never a
// confidential one, and a repo reader who can't read a private project
// sees nothing of it, by any read.
func TestGraphPlanning(t *testing.T) {
	cg, fs := servertest.GraphDB(t)
	var svc *graphsvc.Service
	s := servertest.NewWithGraph(t, func(git server.Git) server.Graph { svc = graphsvc.New(cg, fs, git); return svc })
	ts := httptest.NewServer(newConformance(t).wrap(server.New(s.Server)))
	t.Cleanup(ts.Close)
	h := &harness{t: t, srv: s, ts: ts}
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	W := fixture.RepoWidgets
	// settle builds and rewrites what has happened, as the workers would.
	settle := func() {
		t.Helper()
		for {
			if err := s.Pushes(ctx); err != nil {
				t.Fatal(err)
			}
			n, err := s.QueueGraphBuilds(ctx)
			if err != nil {
				t.Fatal(err)
			}
			worked := false
			for {
				ok, err := s.BuildGraph(ctx, svc)
				if err != nil {
					t.Fatal(err)
				}
				if !ok {
					break
				}
				worked = true
			}
			for {
				ok, err := s.WriteGraphPlanning(ctx, svc)
				if err != nil {
					t.Fatal(err)
				}
				if !ok {
					break
				}
				worked = true
			}
			if n == 0 && !worked {
				return
			}
		}
	}
	s.Git.Push(W, "main", "lib", map[string]string{"go.mod": "module example.com/w\n\ngo 1.22\n",
		"lib/lib.go":  "package lib\n\nfunc Run() {\n\tTidy()\n}\n\nfunc Tidy() {}\n",
		"lib/more.go": "package lib\n\nfunc Sweep() { Tidy() }\n"})
	settle()

	fix := openIssue(t, bob, "widgets", "Make Run faster")
	blocker := openIssue(t, bob, "widgets", "Pick a cache")
	sec, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Secret bug", Confidential: ptr(true)})
	want(t, "confidential", sec, err, 201)
	// The fix is part of an epic that a choice blocks: the merge closes
	// the fix, and the epic stays open, blocked, near the code.
	epic := openIssue(t, bob, "widgets", "Speed epic")
	sub, err := bob.AddSubIssueWithResponse(ctx, "acme", "widgets", epic.Number, client.AddSubIssue{Number: &fix.Number})
	want(t, "sub-issue", sub, err, 201)
	b, err := bob.AddIssueBlockedByWithResponse(ctx, "acme", "widgets", epic.Number, client.LinkIssue{Number: &blocker.Number})
	want(t, "blocked by", b, err, 201)

	// A public project, and a private one bob can't read.
	pub, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Open roadmap", Public: ptr(true)})
	want(t, "public project", pub, err, 201)
	priv, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Covert plan"})
	want(t, "private project", priv, err, 201)
	u, err := alice.UpdateProjectWithResponse(ctx, "acme", priv.JSON201.Number, client.UpdateProject{BaseRole: ptr(client.ProjectBaseNone)})
	want(t, "base role none", u, err, 200)
	addIssue(t, alice, pub.JSON201.Number, "widgets", fix.Number, 201)
	addIssue(t, alice, priv.JSON201.Number, "widgets", fix.Number, 201)
	addIssue(t, alice, priv.JSON201.Number, "widgets", blocker.Number, 201)

	// A pull request that changes Run closes the issue, and the
	// confidential one.
	if err := s.Git.UpdateRefs(ctx, server.RepoKey{ID: W}, server.RefUpdate{Name: "feature/run", New: s.Git.Tip(W, "main")}); err != nil {
		t.Fatal(err)
	}
	s.Git.Push(W, "feature/run", "faster", map[string]string{"lib/lib.go": "package lib\n\nfunc Run() {\n\tTidy()\n\tTidy()\n}\n\nfunc Tidy() {}\n"})
	pr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Run faster", Head: "feature/run", Base: "main",
		Body: ptr(fmt.Sprintf("Closes #%d. Closes #%d.", fix.Number, sec.JSON201.Number))})
	want(t, "pull", pr, err, 201)
	mg, err := bob.MergePullWithResponse(ctx, "acme", "widgets", pr.JSON201.Number, nil, client.MergePull{})
	want(t, "merge", mg, err, 200)
	settle()

	touching := func(c *client.ClientWithResponses, key string) map[int64]client.GraphIssueTouch {
		t.Helper()
		r, err := c.ListGraphIssuesTouchingWithResponse(ctx, "acme", "widgets", key, &client.ListGraphIssuesTouchingParams{State: ptr("all")})
		want(t, "touching "+key, r, err, 200)
		out := map[int64]client.GraphIssueTouch{}
		for _, it := range r.JSON200.Issues {
			out[it.Issue.Number] = it
		}
		return out
	}
	projects := func(it client.GraphIssueTouch) []string {
		var out []string
		for _, p := range val(it.Issue.Projects) {
			out = append(out, p.Title)
		}
		slices.Sort(out)
		return out
	}
	got := touching(bob, "lib::Run")
	it, ok := got[fix.Number]
	if !ok || len(got) != 2 || val(got[epic.Number].Via) != fix.Number {
		t.Fatalf("bob: touching Run %+v", got)
	}
	if ps := projects(it); !slices.Equal(ps, []string{"Open roadmap"}) {
		t.Errorf("bob sees projects %v", ps)
	}
	if len(it.Code) == 0 || it.Code[0].Confidence < 80 {
		t.Errorf("code %+v", it.Code)
	}
	if e := got[epic.Number]; len(val(e.Blockers)) != 1 || val(val(e.Blockers)[0].Number) != blocker.Number {
		t.Errorf("blockers %+v", e.Blockers)
	}
	if ps := projects(touching(alice, "lib::Run")[fix.Number]); !slices.Equal(ps, []string{"Covert plan", "Open roadmap"}) {
		t.Errorf("alice sees projects %v", ps)
	}
	// The file holds Run: the issue touches it too. More was untouched.
	if _, ok := touching(bob, "lib/lib.go")[fix.Number]; !ok {
		t.Error("the file isn't touched")
	}
	if got := touching(bob, "lib::Sweep"); len(got) != 0 {
		t.Errorf("Sweep touched by %+v", got)
	}

	code, err := bob.GetGraphIssueCodeWithResponse(ctx, "acme", "widgets", fix.Number, nil)
	want(t, "code of", code, err, 200)
	if !slices.ContainsFunc(code.JSON200.Code, func(c client.GraphCodeTouch) bool { return c.Node.Key == "lib::Run" }) {
		t.Errorf("code of %s", code.Body)
	}
	if r, _ := bob.GetGraphIssueCodeWithResponse(ctx, "acme", "widgets", sec.JSON201.Number, nil); r.StatusCode() != 404 {
		t.Errorf("code of the confidential issue: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.GetGraphIssueCodeWithResponse(ctx, "acme", "widgets", sec.JSON201.Number, nil); r.StatusCode() != 404 {
		t.Errorf("code of the confidential issue, for alice: %d %s", r.StatusCode(), r.Body)
	}

	bn, err := bob.ListGraphBlockedNearWithResponse(ctx, "acme", "widgets", &client.ListGraphBlockedNearParams{Path: []string{"lib/lib.go"}})
	want(t, "blocked near", bn, err, 200)
	if len(bn.JSON200.Issues) != 1 || bn.JSON200.Issues[0].Issue.Number != epic.Number {
		t.Errorf("blocked near %s", bn.Body)
	}

	// Nothing of the private project or the confidential issue, by name or
	// by neighbours, for bob.
	for _, body := range []string{string(code.Body), string(bn.Body)} {
		if strings.Contains(body, "Covert") || strings.Contains(body, "Secret") {
			t.Errorf("leak: %s", body)
		}
	}
	for _, q := range []string{"Covert", "Secret bug"} {
		f, err := bob.FindGraphNodesWithResponse(ctx, "acme", "widgets", &client.FindGraphNodesParams{Q: q})
		want(t, "find "+q, f, err, 200)
		for _, n := range f.JSON200.Nodes {
			if strings.Contains(n.Name, "Covert") || strings.Contains(n.Name, "Secret") {
				t.Errorf("bob finds %s", n.Name)
			}
		}
	}
	if f, _ := alice.FindGraphNodesWithResponse(ctx, "acme", "widgets", &client.FindGraphNodesParams{Q: "Covert"}); f.JSON200 == nil ||
		!slices.ContainsFunc(f.JSON200.Nodes, func(n client.GraphNode) bool { return n.Name == "Covert plan" }) {
		t.Errorf("alice doesn't find the private project: %s", f.Body)
	}
	key := fmt.Sprintf("issue:%d", fix.Number)
	nb, err := bob.ListGraphNeighborsWithResponse(ctx, "acme", "widgets", key, nil)
	want(t, "neighbours", nb, err, 200)
	if strings.Contains(string(nb.Body), "Covert") || !strings.Contains(string(nb.Body), "Open roadmap") {
		t.Errorf("bob's neighbours of the issue: %s", nb.Body)
	}
	rep, err := bob.GetGraphReportWithResponse(ctx, "acme", "widgets", nil)
	want(t, "report", rep, err, 200)
	if strings.Contains(string(rep.Body), "Covert") || strings.Contains(string(rep.Body), "Secret") {
		t.Errorf("report: %s", rep.Body)
	}

	// An issue made confidential leaves with the next rewrite.
	up, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", fix.Number, client.UpdateIssue{Confidential: ptr(true)})
	want(t, "make confidential", up, err, 200)
	// It is a rewrite of the planning file alone, not a build.
	if _, err := s.QueueGraphBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := s.DB.Super.QueryRow(ctx, `SELECT count(*) FROM graph_planning WHERE repo_id = $1 AND leased_until IS NULL`, W).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("planning rewrites queued: %d %v", queued, err)
	}
	if ok, err := s.BuildGraph(ctx, svc); err != nil || ok {
		t.Fatalf("a build: %v %v", ok, err)
	}
	if ok, err := s.WriteGraphPlanning(ctx, svc); err != nil || !ok {
		t.Fatalf("the rewrite: %v %v", ok, err)
	}
	settle()
	if got := touching(alice, "lib::Run"); len(got) != 0 {
		t.Errorf("after confidential: %+v", got)
	}
	if r, _ := alice.GetGraphIssueCodeWithResponse(ctx, "acme", "widgets", fix.Number, nil); r.StatusCode() != 404 {
		t.Errorf("code of the issue made confidential: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.ListGraphBlockedNearWithResponse(ctx, "acme", "widgets", &client.ListGraphBlockedNearParams{Path: []string{"lib/lib.go"}}); r.JSON200 == nil ||
		len(r.JSON200.Issues) != 0 {
		t.Errorf("blocked near after confidential: %s", r.Body)
	}
}
