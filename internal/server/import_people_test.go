package server_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/importer/githubtest"
)

// TestImportPeople maps the accounts of an import to people, before it is
// finished and after, and back.
func TestImportPeople(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	at := func(day int) time.Time { return time.Date(2019, 3, day, 12, 0, 0, 0, time.UTC) }
	// The source's alice is bob here, and nobody may think her alice.
	ann, zoe, zed := githubtest.Account{ID: 501, Login: "alice"}, githubtest.Account{ID: 502, Login: "zoe"}, githubtest.Account{ID: 503, Login: "zed"}
	merged := at(4)
	repo := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main"}, Issues: []*githubtest.Issue{
		{ID: 101, Number: 1, Title: "One", By: ann, Closed: true, At: at(1), Updated: at(2), Assignees: []githubtest.Account{zoe, ann},
			Reactions: []githubtest.Reaction{{Content: "HEART", By: ann}, {Content: "HEART", By: zed}, {Content: "ROCKET", By: zoe}},
			Comments:  []*githubtest.Comment{{ID: 11, Body: "hm", By: ann, At: at(2)}, {ID: 12, Body: "see #2", By: zoe, At: at(2)}},
			Events:    []githubtest.Event{{Type: "RenamedTitleEvent", At: at(2), By: ann, Fields: map[string]any{"previousTitle": "0", "currentTitle": "One"}}}},
		{ID: 102, Number: 2, Title: "Two", By: zoe, At: at(2), Updated: at(3), Pull: &githubtest.Pull{HeadRef: "x", BaseRef: "main", HeadSHA: "h", BaseSHA: "b", Reviewers: []githubtest.Account{ann},
			Reviews: []*githubtest.Review{{ID: "R1", State: "APPROVED", Commit: "h", By: ann, At: at(3)}},
			Threads: []*githubtest.Thread{{ID: "T1", Path: "a.go", Hunk: "@@ -1 +1 @@\n+a", Line: 1, OriginalLine: 1, OriginalCommit: "h", Resolved: true, ResolvedBy: ann,
				Comments: []*githubtest.LineComment{{ID: "L1", Body: "why", Review: "R1", By: ann, At: at(3)}}}}}},
		{ID: 103, Number: 3, Title: "Three", By: zoe, Closed: true, At: at(3), Updated: at(4), Pull: &githubtest.Pull{HeadRef: "y", BaseRef: "main", HeadSHA: "h", BaseSHA: "b", MergedAt: &merged, MergedBy: ann, MergeCommit: "m"}}}}
	gh := h.github(repo)
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n", "refs/pull/2/head": "two"}}
	conn := h.connect(gh, "acme")
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := h.srv.DB.Super.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: "old-acme/kit", Visibility: ptr(client.Public)}}})
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	h.work()
	s, err := alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)
	h.work()

	list := func(p *client.ListImportIdentitiesParams) []client.ImportIdentity {
		t.Helper()
		l, err := alice.ListImportIdentitiesWithResponse(ctx, "acme", p)
		want(t, "identities", l, err, 200)
		return l.JSON200.Items
	}
	all := list(nil)
	if len(all) != 3 || all[0].Login != "alice" || all[0].SourceId != "501" || all[0].Wrote != 4 || all[0].Person != nil || all[1].Login != "zed" || all[2].Wrote != 3 {
		t.Fatalf("identities %+v", all)
	}
	annID, zedID, zoeID := all[0].Id, all[1].Id, all[2].Id
	one, err := alice.ListImportIdentitiesWithResponse(ctx, "acme", &client.ListImportIdentitiesParams{Limit: ptr(1)})
	want(t, "a page", one, err, 200)
	if two := list(&client.ListImportIdentitiesParams{Cursor: one.JSON200.NextCursor}); len(two) != 2 || two[0].Id != zedID {
		t.Errorf("the next page %+v", two)
	}
	if x := list(&client.ListImportIdentitiesParams{Q: ptr("ZO")}); len(x) != 1 || x[0].Id != zoeID {
		t.Errorf("searched %+v", x)
	}

	// Only the enterprise's owners.
	change := func(id uuid.UUID, who string) client.MapImportIdentities {
		return client.MapImportIdentities{Changes: []client.ImportIdentityChange{{Id: id, Person: who}}}
	}
	if r, _ := bob.MapImportIdentitiesWithResponse(ctx, "acme", change(annID, "bob")); r.StatusCode() != 404 && r.StatusCode() != 403 {
		t.Errorf("bob maps himself: %d", r.StatusCode())
	}
	if r, _ := bob.ListImportIdentitiesWithResponse(ctx, "acme", nil); r.StatusCode() != 404 && r.StatusCode() != 403 {
		t.Errorf("bob lists: %d", r.StatusCode())
	}

	// One that can't be made stops them all, and a check changes nothing.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id)
		SELECT enterprise_id, 'map-idp', 'https://idp.test', 'x' FROM principals WHERE login = 'alice'`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO external_identities (provider_id, subject, principal_id, email)
		SELECT (SELECT id FROM identity_providers WHERE slug = 'map-idp'), 'map-' || p.login, p.id, 'Shared@acme.test' FROM principals p WHERE p.login IN ('bob', 'dave')
		ON CONFLICT (provider_id, principal_id) DO UPDATE SET email = excluded.email`); err != nil {
		t.Fatal(err)
	}
	mixed := client.MapImportIdentities{Changes: []client.ImportIdentityChange{{Id: annID, Person: "Bob "}, {Id: annID, Person: "dave"}, {Id: zoeID, Person: "nobody-here"},
		{Id: zedID, Person: "shared@acme.test"}, {Id: uuid.New(), Person: "bob"}}}
	k, err := alice.CheckImportIdentitiesWithResponse(ctx, "acme", mixed)
	want(t, "check", k, err, 200)
	var problems []bool
	for _, m := range k.JSON200.Items {
		problems = append(problems, m.Problem != "")
	}
	if !slices.Equal(problems, []bool{false, true, true, true, true}) || k.JSON200.Items[0].Person.Login != "bob" || !strings.Contains(k.JSON200.Items[3].Problem, "More than one") {
		t.Errorf("checked %s", k.Body)
	}
	m, err := alice.MapImportIdentitiesWithResponse(ctx, "acme", mixed)
	want(t, "a bad mapping", m, err, 400)
	if n := count(`SELECT count(*) FROM import_identities WHERE mapped_to IS NOT NULL OR map_due IS NOT NULL`); n != 0 {
		t.Fatalf("%d were mapped all the same", n)
	}

	// Before finishing: ann is bob, and so is zed, whose heart is ann's too.
	m, err = alice.MapImportIdentitiesWithResponse(ctx, "acme", client.MapImportIdentities{Changes: []client.ImportIdentityChange{{Id: annID, Person: "bob"}, {Id: zedID, Person: "bob"}}})
	want(t, "map", m, err, 200)
	if x := list(&client.ListImportIdentitiesParams{Mapped: ptr(client.ImportMappedYes)}); len(x) != 2 || !x[0].Applying || x[0].Person.Login != "bob" || x[0].MappedBy.Login != "alice" {
		t.Errorf("mapped %+v", x)
	}
	h.work()
	if x := list(nil); x[0].Applying {
		t.Error("still applying")
	}
	bobs := `(SELECT id FROM principals WHERE login = 'bob')`
	mine := func() int {
		return count(`SELECT (SELECT count(*) FROM issues WHERE author_id = ` + bobs + ` AND import_author_id IS NOT NULL) + (SELECT count(*) FROM issue_comments WHERE author_id = ` + bobs + ` AND import_author_id IS NOT NULL)
			+ (SELECT count(*) FROM pull_reviews WHERE author_id = ` + bobs + ` AND imported) + (SELECT count(*) FROM pull_review_comments WHERE author_id = ` + bobs + ` AND resolved_by = ` + bobs + ` AND import_author_id IS NOT NULL)
			+ (SELECT count(*) FROM pulls WHERE merged_by = ` + bobs + ` AND imported) + (SELECT count(*) FROM issue_events WHERE actor_id = ` + bobs + ` AND kind = 'renamed' AND import_actor_id IS NOT NULL)
			+ (SELECT count(*) FROM reactions WHERE principal_id = ` + bobs + ` AND import_identity_id IS NOT NULL)`)
	}
	if n := mine(); n != 7 {
		t.Errorf("bob has %d things of 7", n)
	}
	// A sync writes them again, as his.
	gh.With(func() { repo.Issues[0].Title, repo.Issues[0].Updated = "One!", at(20) })
	y, err := alice.SyncImportWithResponse(ctx, "acme", id)
	want(t, "sync", y, err, 200)
	h.work()
	if n := mine(); n != 7 {
		t.Errorf("after a sync bob has %d things of 7", n)
	}
	f, err := alice.FinishImportWithResponse(ctx, "acme", id)
	want(t, "finish", f, err, 200)

	issue := func() *client.Issue {
		t.Helper()
		i, err := alice.GetIssueWithResponse(ctx, "acme", "kit", 1, nil)
		want(t, "issue", i, err, 200)
		return i.JSON200
	}
	i := issue()
	if i.Author.Login != "bob" || i.Author.Imported == nil || i.Author.Imported.Login != "alice" {
		t.Errorf("the author %+v", i.Author)
	}
	// Assigned there, he is here, and is no longer listed as someone there.
	if len(i.Assignees) != 1 || i.Assignees[0].Login != "bob" || i.ImportedAssignees == nil || len(*i.ImportedAssignees) != 1 || (*i.ImportedAssignees)[0].Login != "zoe" {
		t.Errorf("assignees %+v %+v", i.Assignees, i.ImportedAssignees)
	}
	p, err := alice.GetPullWithResponse(ctx, "acme", "kit", 2)
	want(t, "pull", p, err, 200)
	if len(p.JSON200.RequestedReviewers) != 1 || p.JSON200.RequestedReviewers[0].Login != "bob" || p.JSON200.ReviewDecision == "approved" {
		t.Errorf("reviewers %+v, decision %s", p.JSON200.RequestedReviewers, p.JSON200.ReviewDecision)
	}
	// It is his to edit.
	if e, _ := bob.UpdateIssueWithResponse(ctx, "acme", "kit", 1, client.UpdateIssue{Body: ptr("mine")}); e.StatusCode() != 200 {
		t.Errorf("bob edits what he wrote: %d %s", e.StatusCode(), e.Body)
	}

	// After finishing: zoe is dave. Then ann is nobody again.
	m, err = alice.MapImportIdentitiesWithResponse(ctx, "acme", client.MapImportIdentities{Changes: []client.ImportIdentityChange{{Id: zoeID, Person: "dave"}, {Id: annID, Person: ""}}})
	want(t, "map again", m, err, 200)
	h.work()
	if n := mine(); n != 0 {
		t.Errorf("bob still has %d things", n)
	}
	if i := issue(); i.Author.Login != "ghost" || i.Author.Imported.Login != "alice" || i.Reactions.Counts["heart"] != 2 {
		t.Errorf("after undoing it: %+v", i)
	}
	if p, _ = alice.GetPullWithResponse(ctx, "acme", "kit", 2); p.JSON200.Issue.Author.Login != "dave" || p.JSON200.Issue.Author.Imported.Login != "zoe" {
		t.Errorf("zoe's pull request: %+v", p.JSON200.Issue.Author)
	}
	if n := count(`SELECT count(*) FROM audit_log WHERE event = 'import.identities.mapped'`); n != 2 {
		t.Errorf("%d audit records", n)
	}

	// Closed and reopened here, an issue forgets who closed it there.
	for _, st := range []client.IssueState{"open", "closed"} {
		if e, _ := alice.UpdateIssueWithResponse(ctx, "acme", "kit", 1, client.UpdateIssue{State: &st}); e.StatusCode() != 200 {
			t.Fatalf("%s: %d %s", st, e.StatusCode(), e.Body)
		}
	}
	if n := count(`SELECT count(*) FROM issues WHERE number = 1 AND import_author_id IS NOT NULL AND import_closed_by IS NULL AND closed_by = (SELECT id FROM principals WHERE login = 'alice')`); n != 1 {
		t.Error("who closed it here isn't alice alone")
	}
}

// TestImportPeopleMany maps 200 people at once, as a CSV does.
func TestImportPeopleMany(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	at := time.Date(2019, 3, 1, 12, 0, 0, 0, time.UTC)
	repo := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main"}}
	const n = 200
	for i := range int64(n) {
		repo.Issues = append(repo.Issues, &githubtest.Issue{ID: 1000 + i, Number: i + 1, Title: "One", By: githubtest.Account{ID: 5000 + i, Login: fmt.Sprintf("old-%d", i)}, At: at, Updated: at})
		if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO principals (id, enterprise_id, kind, login, display_name) VALUES ($1, $2, 'user', $3, '')`,
			uuid.New(), fixture.EnterpriseAcme, fmt.Sprintf("new-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	gh := h.github(repo)
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n"}}
	c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: h.connect(gh, "acme"), Repos: []client.CreateImportRepo{{Source: "old-acme/kit"}}})
	want(t, "plan", c, err, 201)
	h.work()
	s, err := alice.StartImportWithResponse(ctx, "acme", c.JSON201.Id)
	want(t, "start", s, err, 200)
	h.work()
	var changes []client.ImportIdentityChange
	for p := (&client.ListImportIdentitiesParams{}); ; {
		l, err := alice.ListImportIdentitiesWithResponse(ctx, "acme", p)
		want(t, "list", l, err, 200)
		for _, x := range l.JSON200.Items {
			changes = append(changes, client.ImportIdentityChange{Id: x.Id, Person: strings.Replace(x.Login, "old", "new", 1)})
		}
		if p.Cursor = l.JSON200.NextCursor; p.Cursor == nil {
			break
		}
	}
	m, err := alice.MapImportIdentitiesWithResponse(ctx, "acme", client.MapImportIdentities{Changes: changes})
	want(t, "map", m, err, 200)
	h.work()
	var right int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM issues i JOIN import_identities w ON w.id = i.import_author_id JOIN principals p ON p.id = i.author_id
		WHERE p.login = replace(w.login, 'old', 'new')`).Scan(&right); err != nil || right != n || len(changes) != n {
		t.Errorf("%d people, %d issues are theirs, %v", len(changes), right, err)
	}
}
