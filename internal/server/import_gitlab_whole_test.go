package server_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/importer/gitlabtest"
	"github.com/hyperspike/hagane/internal/server"
)

func (h *harness) gitlab(ps ...*gitlabtest.Project) *gitlabtest.Server {
	h.t.Helper()
	return gitlabtest.New(h.t, func() time.Time { return h.now() }, ps...)
}

func (h *harness) connectGitlab(gl *gitlabtest.Server, orgs ...string) uuid.UUID {
	h.t.Helper()
	c, err := h.as(fixture.TokenAlice).CreateImportConnectionWithResponse(ctx, "acme", client.CreateImportConnection{Name: "Old GitLab",
		Kind: ptr(client.ImportSourceGitlab), Host: &gl.URL, Auth: client.ImportAuthToken, Token: ptr(gitlabtest.Token), Orgs: &orgs})
	want(h.t, "connect GitLab", c, err, 201)
	return c.JSON201.Id
}

// TestImportGitlabConnections: a GitLab connection is a token with the
// scopes importing needs, and lists the projects it is a member of.
func TestImportGitlabConnections(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	gl := h.gitlab(&gitlabtest.Project{ID: 7, FullPath: "old-grp/sub/kit", Branches: []string{"main"}}, &gitlabtest.Project{ID: 8, FullPath: "old-grp/site", Visibility: "public"})
	for what, b := range map[string]client.CreateImportConnection{
		"an App":      {Name: "x", Kind: ptr(client.ImportSourceGitlab), Host: &gl.URL, Auth: client.ImportAuthApp, AppId: ptr(int64(1)), PrivateKey: ptr("k")},
		"a bad token": {Name: "x", Kind: ptr(client.ImportSourceGitlab), Host: &gl.URL, Auth: client.ImportAuthToken, Token: ptr("nope")},
		"a path":      {Name: "x", Kind: ptr(client.ImportSourceGitlab), Host: ptr(gl.URL + "/x"), Auth: client.ImportAuthToken, Token: ptr(gitlabtest.Token)},
	} {
		c, err := alice.CreateImportConnectionWithResponse(ctx, "acme", b)
		want(t, what, c, err, 400)
	}
	gl.With(func() { gl.Scopes = []string{"read_api"} })
	c, err := alice.CreateImportConnectionWithResponse(ctx, "acme", client.CreateImportConnection{Name: "x", Kind: ptr(client.ImportSourceGitlab), Host: &gl.URL,
		Auth: client.ImportAuthToken, Token: ptr(gitlabtest.Token)})
	want(t, "without read_repository", c, err, 400)
	if !strings.Contains(string(c.Body), "read_repository") {
		t.Errorf("why: %s", c.Body)
	}
	gl.With(func() { gl.Scopes = []string{"read_api", "read_repository"} })
	id := h.connectGitlab(gl, "acme")
	g, err := alice.GetImportConnectionWithResponse(ctx, "acme", id)
	want(t, "get", g, err, 200)
	if g.JSON200.Kind != client.ImportSourceGitlab || g.JSON200.Account != gitlabtest.Login || g.JSON200.ExpiresAt == nil {
		t.Errorf("connection %s", g.Body)
	}
	tr, err := alice.TestImportConnectionWithResponse(ctx, "acme", id)
	want(t, "test", tr, err, 200)
	if tr.JSON200.Problem != "" || tr.JSON200.Account != gitlabtest.Login {
		t.Errorf("test %s", tr.Body)
	}
	ls, err := alice.ListImportSourcesWithResponse(ctx, "acme", id, nil)
	want(t, "sources", ls, err, 200)
	var names []string
	for _, s := range ls.JSON200.Items {
		names = append(names, s.Source+" as "+s.Name)
	}
	if !slices.Equal(names, []string{"old-grp/sub/kit as sub-kit", "old-grp/site as site"}) {
		t.Errorf("sources %q", names)
	}
}

// TestImportGitlab brings a project from a subgroup: its issues and merge
// requests numbered in one sequence by date, the references in their text
// rewritten, a merge request's head under its new number, a confidential
// issue as one, and internal notes as confidential comments.
func TestImportGitlab(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	at := func(day int) time.Time { return time.Date(2021, 5, day, 12, 0, 0, 0, time.UTC) }
	kit := &gitlabtest.Project{ID: 7, FullPath: "old-grp/sub/kit", Branches: []string{"main", "feature"}, Tags: []string{"v1"},
		Labels:     []*gitlabtest.Label{{ID: 1, Name: "bug", Color: "#d73a4a"}, {ID: 2, Name: "priority::high", Color: "#ff0000"}},
		Milestones: []*gitlabtest.Milestone{{ID: 1, Title: "v1"}},
		Issues: []*gitlabtest.Item{
			{IID: 1, Title: "First", Body: "See !1 and #2.", Author: "olga", Created: at(1), Updated: at(1), Labels: []string{"bug", "priority::high"}, Milestone: "v1",
				Notes: []gitlabtest.Note{{Body: "Plainly, #2", Author: "olga", At: at(4)}, {Body: "Between us: walrus", Author: "olga", At: at(5), Internal: true}}},
			{IID: 2, Title: "Secret", Body: "hush", Author: "olga", Created: at(3), Updated: at(3), Confidential: true},
		},
		Merges: []*gitlabtest.Item{
			{IID: 1, Title: "A merge", Body: "Closes #1", Author: "olga", Created: at(2), Updated: at(2), Source: "feature", Target: "main", SHA: "abc", Base: "def"},
		},
	}
	gl := h.gitlab(kit)
	h.srv.Git.Remotes = map[string]map[string]string{gl.URL + "/old-grp/sub/kit.git": {
		"refs/heads/main": "# kit\n", "refs/heads/feature": "# feature\n", "refs/tags/v1": "# v1\n", "refs/merge-requests/1/head": "the change"}}
	conn := h.connectGitlab(gl, "acme")

	// Below Planner, the plan refuses: GitLab would hide what is confidential.
	gl.With(func() { gl.Role = gitlabtest.Guest })
	c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: "old-grp/sub/kit"}}})
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	h.work()
	get := func() client.ImportRepo {
		t.Helper()
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		return (*g.JSON200.Repos)[0]
	}
	codes := func(r client.ImportRepo) []string {
		var out []string
		for _, n := range r.Plan {
			out = append(out, n.Code)
		}
		return out
	}
	if r := get(); r.Name != "sub-kit" || !slices.Contains(codes(r), "role") {
		t.Errorf("as a Guest: %s, %q", r.Name, codes(r))
	}
	cancel, err := alice.CancelImportWithResponse(ctx, "acme", id)
	want(t, "cancel", cancel, err, 200)

	gl.With(func() { gl.Role = gitlabtest.Developer })
	c, err = alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: "old-grp/sub/kit", Name: ptr("kit")}}})
	want(t, "plan again", c, err, 201)
	id = c.JSON201.Id
	h.work()
	r := get()
	if cs := codes(r); slices.Contains(cs, "role") || !slices.Contains(cs, "numbers") || !slices.Contains(cs, "subgroup") {
		t.Fatalf("plan %q", cs)
	}
	s, err := alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)
	h.work()
	if r = get(); r.State != client.ImportRepoStateImported {
		t.Fatalf("%s in %s: %s", r.State, r.Phase, r.Problem)
	}
	if x := r.Report.Issues; x == nil || x.Source != 2 || x.Arrived != 2 {
		t.Errorf("issues %+v", x)
	}
	if x := r.Report.Pulls; x == nil || x.Source != 1 || x.Arrived != 1 {
		t.Errorf("merge requests %+v", x)
	}
	if x := r.Report.PullHeads; x == nil || x.Arrived != 1 {
		t.Errorf("heads %+v", x)
	}

	// By date: issue 1 is #1, merge request 1 #2, issue 2 #3.
	issue := func(n int64) *client.Issue {
		t.Helper()
		i, err := alice.GetIssueWithResponse(ctx, "acme", "kit", n, nil)
		want(t, "issue", i, err, 200)
		return i.JSON200
	}
	one, three := issue(1), issue(3)
	if one.Title != "First" || one.Body != "See #2 and #3." || three.Title != "Secret" || !three.Confidential {
		t.Errorf("#1 %q %q, #3 %q %v", one.Title, one.Body, three.Title, three.Confidential)
	}
	var labels []string
	for _, l := range one.Labels {
		labels = append(labels, l.Name)
	}
	if !slices.Equal(labels, []string{"bug", "priority/high"}) {
		t.Errorf("labels %q", labels)
	}
	pr, err := alice.GetPullWithResponse(ctx, "acme", "kit", 2)
	want(t, "the merge request", pr, err, 200)
	if issue(2).Title != "A merge" || pr.JSON200.Head.Ref != "feature" {
		t.Errorf("pull %s", pr.Body)
	}
	var rid string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT id::text FROM repos WHERE name = 'kit' AND deleted_at IS NULL`).Scan(&rid); err != nil {
		t.Fatal(err)
	}
	key := server.RepoKey{ID: rid}
	if _, ok, err := h.srv.Git.Ref(ctx, key, "refs/pull/2/head"); err != nil || !ok {
		t.Errorf("the head isn't at its number here: %v %v", ok, err)
	}
	if _, ok, _ := h.srv.Git.Ref(ctx, key, "refs/import/mr/1/head"); ok {
		t.Error("the head is still where it was fetched to")
	}
	cs, err := alice.ListIssueCommentsWithResponse(ctx, "acme", "kit", 1, nil)
	want(t, "comments", cs, err, 200)
	var said []string
	for _, x := range cs.JSON200.Items {
		said = append(said, x.Body+map[bool]string{true: " (confidential)"}[x.Confidential])
	}
	if !slices.Equal(said, []string{"Plainly, #3", "Between us: walrus (confidential)"}) {
		t.Errorf("comments %q", said)
	}
	if one.Comments != 1 {
		t.Errorf("#1 counts %d comments", one.Comments)
	}

	f, err := alice.FinishImportWithResponse(ctx, "acme", id)
	want(t, "finish", f, err, 200)
	// dave, a member, reads the repo now, but not what is confidential.
	dave := h.as(fixture.TokenDave)
	if d, _ := dave.GetIssueWithResponse(ctx, "acme", "kit", 3, nil); d.StatusCode() != 404 {
		t.Errorf("dave reads the confidential issue: %d", d.StatusCode())
	}
	dc, err := dave.ListIssueCommentsWithResponse(ctx, "acme", "kit", 1, nil)
	if err == nil && dc.StatusCode() == 200 && strings.Contains(string(dc.Body), "walrus") {
		t.Error("dave reads the internal note")
	}
}
