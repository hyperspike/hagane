package server_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/importer/giteatest"
	"github.com/hyperspike/hagane/internal/server"
)

// TestImportGitea brings a repo from Forgejo, with a connection of a
// person's token: issues and pull requests keep their numbers, with their
// comments, reactions, timelines, reviews and threads, and what blocks
// what.
func TestImportGitea(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	at := func(day int) time.Time { return time.Date(2022, 7, day, 12, 0, 0, 0, time.UTC) }
	kit := &giteatest.Repo{ID: 7, FullName: "old-org/kit", Branches: []string{"main", "feature"}, Tags: []string{"v1"},
		Files:      map[string]string{".forgejo/workflows/ci.yml": "on: push\n"},
		Labels:     []*giteatest.Label{{ID: 1, Name: "bug", Color: "d73a4a"}, {ID: 2, Name: "kind/feature", Color: "00ff00", Exclusive: true}},
		Milestones: []*giteatest.Milestone{{ID: 1, Title: "v1"}},
		Issues: []*giteatest.Issue{
			{Number: 1, Title: "First", Body: "See old-org/kit#2.", Author: "ghislaine", Created: at(1), Updated: at(1), Labels: []string{"bug"}, Milestone: "v1",
				Comments:  []giteatest.Comment{{Body: "Plainly, #3", Author: "ghislaine", At: at(4), Reactions: []giteatest.Reaction{{Content: "rocket", By: "zed"}}}},
				Reactions: []giteatest.Reaction{{Content: "heart", By: "zed"}, {Content: "heart", By: "ghislaine"}},
				Events:    []giteatest.Event{{Type: "label", Body: "1", Label: "bug", By: "ghislaine", At: at(1)}, {Type: "change_title", OldTitle: "Frist", Title: "First", By: "ghislaine", At: at(2)}}},
			{Number: 2, Title: "A change", Body: "Fixes #1", Author: "zed", Created: at(2), Updated: at(3), Pull: true, Head: "feature", Base: "main", SHA: "abc", BaseSHA: "def",
				Reviews: []giteatest.Review{{ID: 9, State: "APPROVED", Body: "Good", By: "ghislaine", Commit: "abc", At: at(3),
					Lines: []giteatest.Line{{ID: 91, Body: "A nit", By: "ghislaine", Path: "README.md", Line: 1, Resolved: "zed", At: at(3)}}}}},
			{Number: 3, Title: "Later", Author: "", Created: at(3), Updated: at(5), Closed: true, BlockedBy: []int64{1}},
		}}
	fg := giteatest.New(t, kit)
	fg.Version = "9.0.0+gitea-1.22.0"
	h.srv.Git.Remotes = map[string]map[string]string{fg.URL + "/old-org/kit.git": {
		"refs/heads/main": "# kit\n", "refs/heads/feature": "# feature\n", "refs/tags/v1": "# v1\n", "refs/pull/2/head": "the change"}}

	for what, b := range map[string]client.CreateImportConnection{
		"no host":     {Name: "x", Kind: ptr(client.ImportSourceForgejo), Auth: client.ImportAuthToken, Token: ptr(giteatest.Token)},
		"an App":      {Name: "x", Kind: ptr(client.ImportSourceForgejo), Host: &fg.URL, Auth: client.ImportAuthApp, AppId: ptr(int64(1)), PrivateKey: ptr("k")},
		"a bad token": {Name: "x", Kind: ptr(client.ImportSourceForgejo), Host: &fg.URL, Auth: client.ImportAuthToken, Token: ptr("nope")},
	} {
		c, err := alice.CreateImportConnectionWithResponse(ctx, "acme", b)
		want(t, what, c, err, 400)
	}
	cc, err := alice.CreateImportConnectionWithResponse(ctx, "acme", client.CreateImportConnection{Name: "Old Forgejo", Kind: ptr(client.ImportSourceForgejo),
		Host: &fg.URL, Auth: client.ImportAuthToken, Token: ptr(giteatest.Token), Orgs: &[]string{"acme"}})
	want(t, "connect", cc, err, 201)
	conn := cc.JSON201
	if conn.Kind != client.ImportSourceForgejo || conn.Account != giteatest.Login {
		t.Errorf("connection %+v", conn)
	}
	tr, err := alice.TestImportConnectionWithResponse(ctx, "acme", conn.Id)
	want(t, "test", tr, err, 200)
	if tr.JSON200.Problem != "" {
		t.Errorf("test %s", tr.Body)
	}
	ls, err := alice.ListImportSourcesWithResponse(ctx, "acme", conn.Id, nil)
	want(t, "sources", ls, err, 200)
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].Source != "old-org/kit" || ls.JSON200.Items[0].Name != "kit" {
		t.Errorf("sources %s", ls.Body)
	}

	c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn.Id, Repos: []client.CreateImportRepo{{Source: "old-org/kit", Visibility: ptr(client.Public)}}})
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	h.work()
	get := func() client.ImportRepo {
		t.Helper()
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		return (*g.JSON200.Repos)[0]
	}
	var said []string
	for _, n := range get().Plan {
		said = append(said, n.Code+": "+n.Message)
	}
	if plan := strings.Join(said, "\n"); !strings.Contains(plan, "workflows: ") || !strings.Contains(plan, ".forgejo/workflows/ci.yml") ||
		!strings.Contains(plan, "1 pull request and 2 issues") || strings.Contains(plan, "error") {
		t.Errorf("plan:\n%s", plan)
	}
	s, err := alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)
	h.work()
	r := get()
	if r.State != client.ImportRepoStateImported {
		t.Fatalf("%s in %s: %s", r.State, r.Phase, r.Problem)
	}
	if x := r.Report.Issues; x == nil || x.Source != 2 || x.Arrived != 2 {
		t.Errorf("issues %+v", x)
	}
	if x := r.Report.Pulls; x == nil || x.Source != 1 || x.Arrived != 1 {
		t.Errorf("pulls %+v", x)
	}

	issue := func(n int64) *client.Issue {
		t.Helper()
		i, err := alice.GetIssueWithResponse(ctx, "acme", "kit", n, nil)
		want(t, "issue", i, err, 200)
		return i.JSON200
	}
	one, three := issue(1), issue(3)
	if one.Title != "First" || one.Body != "See #2." || one.Reactions.Counts["heart"] != 2 || one.Confidential {
		t.Errorf("#1 %q %q %+v", one.Title, one.Body, one.Reactions)
	}
	if one.Milestone == nil || one.Milestone.Title != "v1" || len(one.Labels) != 1 || one.Labels[0].Name != "bug" {
		t.Errorf("#1 labels %+v, milestone %+v", one.Labels, one.Milestone)
	}
	if three.State != "closed" || three.Author.Imported != nil && three.Author.Imported.Login != "" {
		t.Errorf("#3 %s by %+v", three.State, three.Author)
	}
	cs, err := alice.ListIssueCommentsWithResponse(ctx, "acme", "kit", 1, nil)
	want(t, "comments", cs, err, 200)
	if len(cs.JSON200.Items) != 1 || cs.JSON200.Items[0].Body != "Plainly, #3" || cs.JSON200.Items[0].Reactions.Counts["rocket"] != 1 {
		t.Errorf("comments %s", cs.Body)
	}
	tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "kit", 1, nil)
	want(t, "timeline", tl, err, 200)
	if b := string(tl.Body); !strings.Contains(b, `"labeled"`) || !strings.Contains(b, "Frist") {
		t.Errorf("timeline of 1: %s", b)
	}
	pr, err := alice.GetPullWithResponse(ctx, "acme", "kit", 2)
	want(t, "the pull request", pr, err, 200)
	if pr.JSON200.Head.Ref != "feature" || pr.JSON200.Base.Ref != "main" {
		t.Errorf("pull %s", pr.Body)
	}
	rs, err := alice.ListPullReviewsWithResponse(ctx, "acme", "kit", 2, nil)
	want(t, "reviews", rs, err, 200)
	if len(rs.JSON200.Items) != 1 || rs.JSON200.Items[0].State != "approved" || rs.JSON200.Items[0].Body != "Good" {
		t.Errorf("reviews %s", rs.Body)
	}
	lc, err := alice.ListPullReviewCommentsWithResponse(ctx, "acme", "kit", 2, nil)
	want(t, "line comments", lc, err, 200)
	if len(lc.JSON200.Items) != 1 || lc.JSON200.Items[0].Body != "A nit" || lc.JSON200.Items[0].Line != 1 || !lc.JSON200.Items[0].Resolved {
		t.Errorf("line comments %s", lc.Body)
	}
	by, err := alice.ListIssueBlockedByWithResponse(ctx, "acme", "kit", 3)
	want(t, "blocked by", by, err, 200)
	if !strings.Contains(string(by.Body), `"number":1`) {
		t.Errorf("#3 blocked by %s", by.Body)
	}
	var rid string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT id::text FROM repos WHERE name = 'kit' AND deleted_at IS NULL`).Scan(&rid); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := h.srv.Git.Ref(ctx, server.RepoKey{ID: rid}, "refs/pull/2/head"); err != nil || !ok {
		t.Errorf("no head for #2: %v %v", ok, err)
	}
	if n := fg.Asked["GET /api/v1/repos/old-org/kit/issues/1/dependencies"]; n == 0 {
		t.Error("dependencies weren't asked")
	}
}
