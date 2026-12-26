package server_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/importer/githubtest"
)

// TestImportIssues brings a repo's issues, is stopped at every page of
// them, and syncs what then changes at the source.
func TestImportIssues(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	at := func(day int) time.Time { return time.Date(2019, 3, day, 12, 0, 0, 0, time.UTC) }
	// The source has an alice and a dave of its own, who are no one here.
	theirs, zoe := githubtest.Account{ID: 501, Login: "alice"}, githubtest.Account{ID: 502, Login: "dave"}
	repo := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main"},
		Labels:     []*githubtest.Label{{ID: 1, Name: "bug", Color: "D73A4A"}, {ID: 2, Name: "Bug ", Color: "nonsense"}, {ID: 3, Name: "docs", Color: "0075ca"}},
		Milestones: []*githubtest.Milestone{{ID: 1, Title: "v1", Closed: true}},
		Issues: []*githubtest.Issue{
			{ID: 101, Number: 1, Title: "First", Body: "@alice see #4, #5, #2 and #7", By: theirs, Labels: []int64{1, 2}, Milestone: 1, Assignees: []githubtest.Account{zoe}, At: at(1), Updated: at(2), Closed: true,
				Reactions: []githubtest.Reaction{{Content: "HEART", By: theirs}, {Content: "HEART", By: zoe}, {Content: "THUMBS_UP"}},
				Comments: []*githubtest.Comment{{ID: 11, Body: "like #4", By: zoe, At: at(3), Reactions: []githubtest.Reaction{{Content: "ROCKET", By: zoe}}},
					{ID: 12, Body: "me too", At: at(4)}, {ID: 13, Body: "", By: zoe, At: at(5)}}},
			{ID: 102, Number: 2, Title: "A pull", Body: "Fixes #4 and see #5", Pull: &githubtest.Pull{HeadRef: "p", BaseRef: "main", HeadSHA: "x", BaseSHA: "y"}, By: zoe, At: at(2), Updated: at(2), Comments: []*githubtest.Comment{{ID: 21, Body: "not this", By: zoe, At: at(2)}}},
			{ID: 104, Number: 4, Title: "Fourth", Body: "unfindable walrus", By: zoe, At: at(4), Updated: at(4)},
			{ID: 105, Number: 5, Title: "Fifth", By: zoe, At: at(5), Updated: at(5), Comments: []*githubtest.Comment{{ID: 51, Body: "bye", By: zoe, At: at(5)}}},
			{ID: 109, Number: 9, Title: "Last pull", Pull: &githubtest.Pull{HeadRef: "p", BaseRef: "main", HeadSHA: "x", BaseSHA: "y"}, By: zoe, At: at(9), Updated: at(9)}}}
	gh := h.github(repo)
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n"}}
	conn := h.connect(gh, "acme")
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := h.srv.DB.Super.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	events := count(`SELECT count(*) FROM events`)
	c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: "old-acme/kit", Visibility: ptr(client.Public)}}})
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	h.work()
	get := func() client.ImportRepo {
		t.Helper()
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		return (*g.JSON200.Repos)[0]
	}
	if p := get().Plan; len(p) == 0 || !strings.Contains(p[0].Message, "3 issues") {
		t.Errorf("plan %+v", p)
	}
	s, err := alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)

	// At each page of issues and comments the worker loses its lease, as
	// one that was killed: another goes on.
	stops := 0
	gh.With(func() {
		gh.Page = func(string) {
			if stops++; stops%2 == 1 && stops < 24 {
				exec(`UPDATE import_repos SET lease = gen_random_uuid(), leased_until = NULL`)
			}
		}
	})
	h.work()
	gh.With(func() { gh.Page = nil })
	r := get()
	if r.State != client.ImportRepoStateImported {
		t.Fatalf("%s in %s: %s", r.State, r.Phase, r.Problem)
	}
	if stops < 6 {
		t.Errorf("only %d pages read", stops)
	}
	for what, x := range map[string][3]int{"labels": {3, r.Report.Labels.Source, r.Report.Labels.Arrived}, "milestones": {1, r.Report.Milestones.Source, r.Report.Milestones.Arrived},
		"issues": {3, r.Report.Issues.Source, r.Report.Issues.Arrived}, "comments": {5, r.Report.Comments.Source, r.Report.Comments.Arrived}} {
		if x[0] != x[1] || x[0] != x[2] {
			t.Errorf("%s: %v", what, x)
		}
	}
	if x := r.Report.Reactions; x.Source != 4 || x.Arrived != 3 { // one is by an account since deleted
		t.Errorf("reactions %+v", x)
	}
	if d, _ := dave.GetIssueWithResponse(ctx, "acme", "kit", 1, nil); d.StatusCode() != 404 {
		t.Errorf("dave reads an issue before the end: %d", d.StatusCode())
	}

	issue := func(n int64) *client.Issue {
		t.Helper()
		i, err := alice.GetIssueWithResponse(ctx, "acme", "kit", n, nil)
		want(t, "issue", i, err, 200)
		return i.JSON200
	}
	pr, err := alice.GetPullWithResponse(ctx, "acme", "kit", 2)
	want(t, "the pull request", pr, err, 200)
	if cl := pr.JSON200.Closes; cl == nil || len(*cl) != 1 || (*cl)[0].Number != 4 {
		t.Errorf("it closes %+v", cl)
	}
	one := issue(1)
	link := func(n string) string { return "[#" + n + "](" + gh.URL + "/old-acme/kit/issues/" + n + ")" }
	if want := "[@alice](" + gh.URL + "/alice) see #4, #5, #2 and " + link("7"); one.Body != want {
		t.Errorf("body %q, want %q", one.Body, want)
	}
	if one.Author.Login != "ghost" || one.Author.Imported == nil || one.Author.Imported.Login != "alice" || one.Author.Imported.Host != gh.URL {
		t.Errorf("the author is taken for someone here: %+v", one.Author)
	}
	if !one.CreatedAt.Equal(at(1)) || one.State != "closed" || one.Milestone == nil || one.Milestone.Title != "v1" || one.Comments != 3 ||
		one.ImportedAssignees == nil || (*one.ImportedAssignees)[0].Login != "dave" || len(one.Assignees) != 0 {
		t.Errorf("issue %+v", one)
	}
	var labels []string
	for _, l := range one.Labels {
		labels = append(labels, l.Name)
	}
	if !slices.Equal(labels, []string{"bug", "Bug (2)"}) || one.Reactions.Counts["heart"] != 2 {
		t.Errorf("labels %q, reactions %+v", labels, one.Reactions)
	}
	tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "kit", 4, nil)
	want(t, "timeline", tl, err, 200)
	if b := string(tl.Body); strings.Count(b, `"referenced"`) != 2 || !strings.Contains(b, `"imported"`) {
		t.Errorf("timeline of 4: %s", b)
	}
	if n := count(`SELECT count(*) FROM issues i JOIN repos r ON r.id = i.repo_id WHERE r.name = 'kit' AND (i.author_id IS NOT NULL OR i.closed_by IS NOT NULL)`); n != 0 {
		t.Errorf("%d imported issues belong to someone here", n)
	}
	// The embedder reads by time written here, not the source's of 2019.
	if n := count(`SELECT count(*) FROM hagane_issues_changed($1, $2, $3, 100)`, h.now().Add(-time.Hour), uuid.Nil, h.now().Add(time.Hour)); n < 3 {
		t.Errorf("the embedder would find %d", n)
	}

	// A sync. 5 is gone; 4 slips past the listing; a comment is deleted
	// and another edited; labels swap names; there is a new issue.
	first := one.Id
	gh.With(func() {
		repo.Labels[0].Name, repo.Labels[2].Name = "docs", "bug"
		is := repo.Issues
		is[0].Comments = is[0].Comments[1:]
		is[0].Comments[0].Body, is[0].Comments[0].At = "me neither", at(20)
		is[2].Skipped = true
		repo.Issues = append([]*githubtest.Issue{is[0], is[1], is[2], is[4]}, &githubtest.Issue{ID: 110, Number: 10, Title: "New", Body: "after #4", By: theirs, At: at(21), Updated: at(21)})
	})
	y, err := alice.SyncImportWithResponse(ctx, "acme", id)
	want(t, "sync", y, err, 200)
	h.work()
	if r = get(); r.State != client.ImportRepoStateImported || r.Report.Issues.Arrived != 3 || r.Report.Comments.Arrived != 3 {
		t.Fatalf("after a sync: %s %s %+v %+v", r.State, r.Problem, r.Report.Issues, r.Report.Comments)
	}
	if one = issue(1); one.Id != first || !strings.HasSuffix(one.Body, "#2 and "+link("7")) || one.Labels[len(one.Labels)-1].Name != "docs" {
		t.Errorf("issue 1 after a sync: %+v", one)
	}
	if issue(4).Body != "unfindable walrus" || issue(10).Title != "New" {
		t.Error("4 or 10 is wrong")
	}
	if g, _ := alice.GetIssueWithResponse(ctx, "acme", "kit", 5, nil); g.StatusCode() != 404 {
		t.Errorf("an issue deleted at the source: %d", g.StatusCode())
	}
	cs, err := alice.ListIssueCommentsWithResponse(ctx, "acme", "kit", 1, nil)
	want(t, "comments", cs, err, 200)
	if b := string(cs.Body); len(cs.JSON200.Items) != 2 || !strings.Contains(b, "me neither") || strings.Contains(b, "me too") || !strings.Contains(b, "No text") {
		t.Errorf("comments %s", b)
	}
	if n := count(`SELECT count(*) FROM events`); n != events {
		t.Errorf("%d events before the end", n-events)
	}

	// Finished: people read, find and add to them, after the last number.
	f, err := alice.FinishImportWithResponse(ctx, "acme", id)
	want(t, "finish", f, err, 200)
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM events`); n != events+1 {
		t.Errorf("%d events, want repo.imported alone", n-events)
	}
	q := "walrus"
	found, err := dave.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: q})
	want(t, "search", found, err, 200)
	if !strings.Contains(string(found.Body), "Fourth") || !strings.Contains(string(found.Body), `"imported"`) {
		t.Errorf("search: %s", found.Body)
	}
	n, err := alice.CreateIssueWithResponse(ctx, "acme", "kit", client.CreateIssue{Title: "Ours"})
	want(t, "a new issue", n, err, 201)
	if n.JSON201.Number != 11 {
		t.Errorf("its number is %d", n.JSON201.Number)
	}
}

// TestImportIssuesWrong: a count that doesn't match stops the import, and
// a repo without issues has none to bring.
func TestImportIssuesWrong(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	at := time.Date(2019, 3, 1, 0, 0, 0, 0, time.UTC)
	who := githubtest.Account{ID: 1, Login: "zoe"}
	odd := &githubtest.Repo{ID: 7, FullName: "old-acme/odd", Issues: []*githubtest.Issue{{ID: 1, Number: 1, Title: "One", By: who, At: at, Updated: at},
		{ID: 2, Number: 2, Title: "Two", By: who, At: at, Updated: at, Skipped: true}}}
	off := &githubtest.Repo{ID: 8, FullName: "old-acme/off", NoIssues: true, Issues: []*githubtest.Issue{{ID: 3, Number: 6, Title: "P", Pull: &githubtest.Pull{HeadRef: "p", BaseRef: "main", HeadSHA: "x", BaseSHA: "y"}, By: who, At: at, Updated: at}}}
	gh := h.github(odd, off)
	conn := h.connect(gh, "acme")
	c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: "old-acme/odd"}, {Source: "old-acme/off"}}})
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	h.work()
	s, err := alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)
	h.work()
	get := func() []client.ImportRepo {
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		return *g.JSON200.Repos
	}
	rs := get()
	if rs[0].State != client.ImportRepoStateFailed || !strings.Contains(rs[0].Problem, "has 2 issues, and listed 1") {
		t.Errorf("odd: %s %q", rs[0].State, rs[0].Problem)
	}
	if rs[1].State != client.ImportRepoStateImported || rs[1].Report.Issues.Source != 0 {
		t.Errorf("off: %s %q", rs[1].State, rs[1].Problem)
	}
	gh.With(func() { odd.Issues[1].Skipped = false })
	s, err = alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "try again", s, err, 200)
	h.work()
	if rs = get(); rs[0].State != client.ImportRepoStateImported || rs[0].Report.Issues.Arrived != 2 {
		t.Errorf("odd, again: %s %q", rs[0].State, rs[0].Problem)
	}

	// A worker that lost its lease writes nothing.
	var held bool
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT hagane_import_issues(id, gen_random_uuid(), '[]', 'x', now()) FROM import_repos LIMIT 1`).Scan(&held); err != nil && !errors.Is(err, ctx.Err()) {
		t.Fatal(err)
	}
	if held {
		t.Error("written without the lease")
	}
}

// TestImportGithubAdvisories: a repo's security advisories come after its
// issues, confidential unless published, and one moves on when GitHub
// gives its number to an issue made before the import is finished.
func TestImportGithubAdvisories(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	at := func(day int) time.Time { return time.Date(2019, 3, day, 12, 0, 0, 0, time.UTC) }
	zoe := githubtest.Account{ID: 502, Login: "zoe"}
	repo := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main"},
		Issues: []*githubtest.Issue{{ID: 101, Number: 1, Title: "First", By: zoe, At: at(1), Updated: at(1)}, {ID: 102, Number: 2, Title: "Second", By: zoe, At: at(2), Updated: at(2)}},
		Advisories: []*githubtest.Advisory{
			{GHSA: "GHSA-aaaa-bbbb-cccc", Summary: "A reported hole", Description: "It leaks.", State: "triage", Severity: "high", Author: zoe, At: at(3)},
			{GHSA: "GHSA-dddd-eeee-ffff", Summary: "An old hole", Description: "Fixed in 1.2.", State: "published", Severity: "low", Author: zoe, At: at(4)}}}
	gh := h.github(repo)
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n"}}
	conn := h.connect(gh, "acme")
	c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: "old-acme/kit", Visibility: ptr(client.Public)}}})
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	h.work()
	get := func() client.ImportRepo {
		t.Helper()
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		return (*g.JSON200.Repos)[0]
	}
	said := ""
	for _, n := range get().Plan {
		if n.Code == "advisories" {
			said = n.Message
		}
	}
	if !strings.Contains(said, "Its 2 security advisories come as issues") || !strings.Contains(said, "the 1 not published") {
		t.Errorf("plan says %q", said)
	}
	s, err := alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)
	h.work()
	if r := get(); r.State != client.ImportRepoStateImported || r.Report.Issues == nil || r.Report.Issues.Arrived != 4 || r.Report.Issues.Source != 4 {
		t.Fatalf("%s in %s: %s; issues %+v", r.State, r.Phase, r.Problem, r.Report.Issues)
	}
	issue := func(n int64) client.Issue {
		t.Helper()
		i, err := alice.GetIssueWithResponse(ctx, "acme", "kit", n, nil)
		want(t, "issue", i, err, 200)
		return *i.JSON200
	}
	if i := issue(3); !strings.HasPrefix(i.Title, "GHSA-aaaa-bbbb-cccc: ") || !i.Confidential || i.State != "open" || !strings.Contains(i.Body, "A private vulnerability report") {
		t.Errorf("#3 %+v", i)
	}
	if i := issue(4); !strings.HasPrefix(i.Title, "GHSA-dddd-eeee-ffff: ") || i.Confidential || i.State != "closed" {
		t.Errorf("#4 %q confidential %v %s", i.Title, i.Confidential, i.State)
	}
	// GitHub numbers its next issue 3: the report moves on.
	gh.With(func() {
		repo.Issues = append(repo.Issues, &githubtest.Issue{ID: 103, Number: 3, Title: "Third", By: zoe, At: at(5), Updated: at(5)})
	})
	sy, err := alice.SyncImportWithResponse(ctx, "acme", id)
	want(t, "sync", sy, err, 200)
	h.work()
	if r := get(); r.State != client.ImportRepoStateImported {
		t.Fatalf("sync: %s in %s: %s", r.State, r.Phase, r.Problem)
	}
	if i := issue(3); i.Title != "Third" {
		t.Errorf("#3 is %q", i.Title)
	}
	if i := issue(5); !strings.HasPrefix(i.Title, "GHSA-aaaa-bbbb-cccc: ") || !i.Confidential {
		t.Errorf("#5 %q %v", i.Title, i.Confidential)
	}
	f, err := alice.FinishImportWithResponse(ctx, "acme", id)
	want(t, "finish", f, err, 200)
	if d, _ := dave.GetIssueWithResponse(ctx, "acme", "kit", 5, nil); d.StatusCode() != 404 {
		t.Errorf("dave reads the private report: %d", d.StatusCode())
	}
	if d, _ := dave.GetIssueWithResponse(ctx, "acme", "kit", 4, nil); d.StatusCode() != 200 {
		t.Errorf("dave can't read the published advisory: %d", d.StatusCode())
	}
}
