package server_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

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
	t.Parallel()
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
	// And an issue of a public repo of the owner blocks it: named, not an
	// edge.
	outside := openIssue(t, alice, "site", "Site cache")
	ob, err := bob.AddIssueBlockedByWithResponse(ctx, "acme", "widgets", epic.Number,
		client.LinkIssue{Repository: ptr("acme/site"), Number: &outside.Number})
	want(t, "blocked by site", ob, err, 201)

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
	if e := got[epic.Number]; len(val(e.Blockers)) != 2 || !slices.ContainsFunc(val(e.Blockers), func(r client.GraphIssueRef) bool {
		return val(r.Number) == blocker.Number
	}) {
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

	issueOf := func(c *client.ClientWithResponses, ref string, n int64) (client.GraphIssue, int) {
		t.Helper()
		r, err := c.GetGraphIssueCodeWithResponse(ctx, "acme", "widgets", n, &client.GetGraphIssueCodeParams{Ref: &ref})
		if err != nil {
			t.Fatal(err)
		}
		if r.JSON200 == nil {
			return client.GraphIssue{}, r.StatusCode()
		}
		return r.JSON200.Issue, r.StatusCode()
	}
	siteRef := fmt.Sprintf("acme/site#%d", outside.Number)
	names := func(rs *[]client.GraphIssueRef) []string {
		var out []string
		for _, r := range val(rs) {
			out = append(out, val(r.Ref))
		}
		return out
	}

	// Another repo's issue is named while it may be, and its repo's
	// change requeues this one: once it is confidential, it goes.
	if e, _ := issueOf(bob, "main", epic.Number); !slices.Contains(names(e.BlockedBy), siteRef) {
		t.Fatalf("the epic's blockers: %v", names(e.BlockedBy))
	}
	oc, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", outside.Number, client.UpdateIssue{Confidential: ptr(true)})
	want(t, "site issue confidential", oc, err, 200)
	settle()
	if e, _ := issueOf(bob, "main", epic.Number); slices.Contains(names(e.BlockedBy), siteRef) {
		t.Errorf("the confidential site issue is still named: %v", names(e.BlockedBy))
	}

	// A build that runs after a rewrite never puts back what the rewrite
	// took out: builds don't write the planning file at all.
	s.Git.Push(W, "main", "more", map[string]string{"lib/extra.go": "package lib\n\nfunc Extra() { Tidy() }\n"})
	if err := s.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueueGraphBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	bc, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", blocker.Number, client.UpdateIssue{Confidential: ptr(true)})
	want(t, "blocker confidential", bc, err, 200)
	if _, err := s.QueueGraphBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.WriteGraphPlanning(ctx, svc); err != nil || !ok {
		t.Fatalf("the rewrite: %v %v", ok, err)
	}
	if ok, err := s.BuildGraph(ctx, svc); err != nil || !ok {
		t.Fatalf("the build: %v %v", ok, err)
	}
	if _, code := issueOf(alice, "main", blocker.Number); code != 404 {
		t.Errorf("after the build, the confidential blocker: %d", code)
	}
	settle()
	if _, code := issueOf(alice, "main", blocker.Number); code != 404 {
		t.Errorf("after settling, the confidential blocker: %d", code)
	}

	// A rewrite that fails is tried again with backoff, never given up,
	// and recovers.
	et, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", epic.Number, client.UpdateIssue{Title: ptr("Speed epic, again")})
	want(t, "retitle", et, err, 200)
	if _, err := s.QueueGraphBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	// The retitle requeued site too (the epic names its issue): only
	// widgets' row matters here.
	if _, err := s.DB.Super.Exec(ctx, `DELETE FROM graph_planning WHERE repo_id <> $1`, W); err != nil {
		t.Fatal(err)
	}
	failing := failingPlanner{svc}
	if ok, err := s.WriteGraphPlanning(ctx, failing); err != nil || !ok {
		t.Fatalf("the failing rewrite: %v %v", ok, err)
	}
	row := func() (attempts int, last string, wait time.Duration) {
		t.Helper()
		var nb, q time.Time
		if err := s.DB.Super.QueryRow(ctx, `SELECT attempts, last_error, not_before, queued_at FROM graph_planning WHERE repo_id = $1`, W).
			Scan(&attempts, &last, &nb, &q); err != nil {
			t.Fatal(err)
		}
		return attempts, last, nb.Sub(q)
	}
	if a, last, wait := row(); a != 1 || !strings.Contains(last, "no planning today") || wait <= 0 {
		t.Fatalf("after a failure: %d %q %s", a, last, wait)
	}
	if ok, _ := s.WriteGraphPlanning(ctx, failing); ok {
		t.Fatal("a failed rewrite ran again at once")
	}
	if _, err := s.DB.Super.Exec(ctx, `UPDATE graph_planning SET attempts = 30, not_before = queued_at WHERE repo_id = $1`, W); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.WriteGraphPlanning(ctx, failing); err != nil || !ok {
		t.Fatalf("the 31st: %v %v", ok, err)
	}
	if a, _, wait := row(); a != 31 || wait <= 0 || wait > 2*time.Hour {
		t.Fatalf("after 31 failures: %d, waits %s", a, wait)
	}
	if _, err := s.DB.Super.Exec(ctx, `UPDATE graph_planning SET not_before = queued_at WHERE repo_id = $1`, W); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.WriteGraphPlanning(ctx, svc); err != nil || !ok {
		t.Fatalf("the recovery: %v %v", ok, err)
	}
	var left int
	if err := s.DB.Super.QueryRow(ctx, `SELECT count(*) FROM graph_planning WHERE repo_id = $1`, W).Scan(&left); err != nil || left != 0 {
		t.Fatalf("after the recovery: %d rows %v", left, err)
	}
	if e, _ := issueOf(bob, "main", epic.Number); e.Title != "Speed epic, again" {
		t.Errorf("after the recovery: %q", e.Title)
	}

	// A rewrite that can't read the planning takes it out: what it can't
	// read may be what was made confidential.
	s.SetPlanningSource(func(context.Context, uuid.UUID, string) (*server.GraphPlanning, error) {
		return nil, errors.New("the planning is unreadable")
	})
	if _, err := s.DB.Super.Exec(ctx, `INSERT INTO graph_planning (repo_id, queued_at, not_before) VALUES ($1, '2000-01-01', '2000-01-01')`, W); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.WriteGraphPlanning(ctx, svc); err != nil || !ok {
		t.Fatalf("the unreadable rewrite: %v %v", ok, err)
	}
	if _, code := issueOf(bob, "main", epic.Number); code != 404 {
		t.Errorf("after an unreadable rewrite, the epic: %d", code)
	}
	if a, last, _ := row(); a != 1 || !strings.Contains(last, "unreadable") {
		t.Errorf("after an unreadable rewrite: %d %q", a, last)
	}
	s.SetPlanningSource(nil)
	if _, err := s.DB.Super.Exec(ctx, `UPDATE graph_planning SET not_before = queued_at WHERE repo_id = $1`, W); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.WriteGraphPlanning(ctx, svc); err != nil || !ok {
		t.Fatalf("readable again: %v %v", ok, err)
	}
	if e, _ := issueOf(bob, "main", epic.Number); e.Title != "Speed epic, again" {
		t.Errorf("readable again: %q", e.Title)
	}

	// The default branch moves: the old one's graph shows no planning at
	// once, and the rewrite moves the file to the new one's.
	s.Git.Push(W, "dev", "dev", map[string]string{"lib/dev.go": "package lib\n\nfunc Dev() {}\n"})
	settle()
	if _, code := issueOf(alice, "dev", epic.Number); code != 404 {
		t.Errorf("a branch other than the default: %d", code)
	}
	g, err := alice.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "get widgets", g, err, 200)
	tag := g.HTTPResponse.Header.Get("ETag")
	ur, err := alice.UpdateRepositoryWithResponse(ctx, "acme", "widgets", &client.UpdateRepositoryParams{IfMatch: &tag},
		client.UpdateRepository{DefaultBranch: ptr("dev")})
	want(t, "default dev", ur, err, 200)
	if _, code := issueOf(alice, "main", epic.Number); code != 404 {
		t.Errorf("the old default, before the rewrite: %d", code)
	}
	settle()
	if _, code := issueOf(alice, "main", epic.Number); code != 404 {
		t.Errorf("the old default, after the rewrite: %d", code)
	}
	if e, code := issueOf(alice, "dev", epic.Number); code != 200 || e.Title != "Speed epic, again" {
		t.Errorf("the new default: %d %+v", code, e)
	}
}

// failingPlanner is a builder whose rewrites fail.
type failingPlanner struct{ server.GraphBuilder }

func (failingPlanner) WritePlanning(context.Context, server.GraphPlanningBuild) (server.GraphPlanningWritten, error) {
	return server.GraphPlanningWritten{}, errors.New("no planning today")
}
