package server_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/importer/githubtest"
)

// TestImportPulls brings pull requests with their reviews, is stopped on
// the way, and syncs. Then one from a fork is reviewed and merged here,
// where an approval from there counts for nothing.
func TestImportPulls(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	at := func(day int) time.Time { return time.Date(2019, 3, day, 12, 0, 0, 0, time.UTC) }
	ann, zoe, bot := githubtest.Account{ID: 501, Login: "alice"}, githubtest.Account{ID: 502, Login: "zoe"}, githubtest.Account{ID: 503, Login: "helper[bot]"}
	merged := at(6)
	old := "00000000000000000000000000000000000000aa" // a commit since pushed away
	fork := &githubtest.Pull{HeadRef: "main", BaseRef: "main", HeadSHA: "f0", BaseSHA: "b0", HeadRepo: "zoe/kit", Reviewers: []githubtest.Account{bot},
		Reviews: []*githubtest.Review{
			{ID: "R1", State: "APPROVED", Body: "Good, as #1 says", Commit: "f0", By: ann, At: at(3), Reactions: 1},
			{ID: "R2", State: "COMMENTED", Commit: "f0", By: zoe, At: at(4)}, // only holds a reply
			{ID: "R3", State: "DISMISSED", Was: "CHANGES_REQUESTED", Commit: old, By: bot, At: at(4), DismissedBy: ann, Why: "done"},
			{ID: "R4", State: "PENDING", Body: "a secret draft", By: ann, At: at(5)},
			{ID: "R5", State: "COMMENTED", Commit: "f0", By: ann, At: at(5)}},
		Threads: []*githubtest.Thread{
			{ID: "T1", Path: "a.go", Hunk: "@@ -1,2 +1,3 @@\n a\n-b\n+c", OriginalLine: 3, OriginalAt: 2, OriginalCommit: old, Resolved: true, ResolvedBy: zoe,
				Comments: []*githubtest.LineComment{{ID: "L1", Body: "@alice why? see #1", Review: "R1", By: ann, At: at(3)}, {ID: "L2", Body: "because", Review: "R2", By: zoe, At: at(4)}, {ID: "L3", Body: "ok", Review: "R5", By: ann, At: at(5)}}},
			{ID: "T2", Path: "b.go", File: true, OriginalCommit: "f0", Comments: []*githubtest.LineComment{{ID: "L4", Body: "rename it", Review: "R5", By: ann, At: at(5)}}},
			{ID: "T3", Path: "c.go", Comments: []*githubtest.LineComment{{ID: "L5", Body: "unsent", Review: "R4", By: ann, At: at(5), Pending: true}}}}}
	repo := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main", "topic"}, NoIssues: true,
		Issues: []*githubtest.Issue{
			{ID: 101, Number: 1, Title: "Merged one", By: ann, Closed: true, At: at(1), Updated: at(6),
				Pull: &githubtest.Pull{HeadRef: "gone", BaseRef: "main", HeadSHA: "h1", BaseSHA: "b1", MergedAt: &merged, MergedBy: zoe, MergeCommit: "m1"},
				Events: []githubtest.Event{{Type: "LabeledEvent", At: at(2), By: zoe, Fields: map[string]any{"label": map[string]any{"name": "bug", "color": "D73A4A"}}},
					{Type: "AssignedEvent", At: at(3), By: zoe, Fields: map[string]any{"assignee": ann}},
					{Type: "ReviewRequestedEvent", At: at(4), By: zoe, Fields: map[string]any{"requestedReviewer": map[string]any{"__typename": "Team"}}},
					{Type: "ReviewRequestedEvent", At: at(4), By: zoe, Fields: map[string]any{"requestedReviewer": bot}},
					{Type: "ClosedEvent", At: at(6), By: zoe}}},
			{ID: 102, Number: 2, Title: "From a fork", Body: "Fixes #3", By: zoe, At: at(2), Updated: at(5), Pull: fork,
				Comments: []*githubtest.Comment{{ID: 21, Body: "hello", By: zoe, At: at(2)}},
				Events: []githubtest.Event{{Type: "RenamedTitleEvent", At: at(3), By: zoe, Fields: map[string]any{"previousTitle": "WIP", "currentTitle": "From a fork"}},
					{Type: "ReviewDismissedEvent", At: at(5), By: ann, Fields: map[string]any{"dismissalMessage": "done", "review": map[string]any{"id": "R3"}}}}},
			{ID: 103, Number: 3, Title: "Same repo", By: ann, At: at(3), Updated: at(3), Pull: &githubtest.Pull{Draft: true, HeadRef: "topic", BaseRef: "main", HeadSHA: "t0", BaseSHA: "b0"}},
			{ID: 104, Number: 4, Title: "Its fork is gone", By: githubtest.Account{}, At: at(4), Updated: at(4), Pull: &githubtest.Pull{HeadRef: "feature", BaseRef: "main", HeadSHA: "g0", BaseSHA: "b0", ForkGone: true}},
			{ID: 105, Number: 5, Title: "Deleted meanwhile", By: zoe, At: at(5), Updated: at(5), Deleted: true, Pull: &githubtest.Pull{HeadRef: "x", BaseRef: "main"}}}}
	gh := h.github(repo)
	gh.With(func() { gh.Heavy = 1 }) // so that no two are answered for at once
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n", "refs/heads/topic": "# topic\n",
		"refs/pull/1/head": "one", "refs/pull/2/head": "two", "refs/pull/2/merge": "never this", "refs/pull/3/head": "three"}}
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
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	events := count(`SELECT count(*) FROM events`)
	get := func() client.ImportRepo {
		t.Helper()
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		return (*g.JSON200.Repos)[0]
	}
	// A worker is killed once in each phase.
	if _, err := h.srv.DB.Super.Exec(ctx, `
		CREATE TABLE stopped (phase text PRIMARY KEY);
		CREATE FUNCTION stop_once() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$ BEGIN
		  IF NEW.cursor <> '' AND NEW.state = 'importing' AND NOT EXISTS (SELECT 1 FROM stopped WHERE phase = NEW.phase) THEN
		    INSERT INTO stopped VALUES (NEW.phase); NEW.lease := gen_random_uuid(); NEW.leased_until := NULL;
		  END IF; RETURN NEW; END $$;
		CREATE TRIGGER stop_once BEFORE UPDATE OF cursor ON import_repos FOR EACH ROW EXECUTE FUNCTION stop_once()`); err != nil {
		t.Fatal(err)
	}
	s, err := alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)
	h.work()
	r := get()
	if r.State != client.ImportRepoStateImported {
		t.Fatalf("%s in %s: %s", r.State, r.Phase, r.Problem)
	}
	if n := count(`SELECT count(*) FROM stopped WHERE phase IN ('issues', 'pulls', 'events')`); n != 3 {
		t.Errorf("stopped in %d phases of 3", n)
	}
	rep := r.Report
	if rep.Pulls.Source != 5 || rep.Reviews.Source != 4 || rep.Reviews.Arrived != 4 || rep.LineComments.Source != 4 || rep.LineComments.Arrived != 4 {
		t.Errorf("report %+v %+v %+v", rep.Pulls, rep.Reviews, rep.LineComments)
	}
	// 4's commits aren't there, and the report says so.
	if p := rep.PullHeads; p.Source != 3 || p.Arrived != 2 || !slices.Equal(p.Missing, []string{"4"}) {
		t.Errorf("heads %+v", p)
	}
	if n := count(`SELECT count(*) FROM events`); n != events {
		t.Errorf("%d events before the end", n-events)
	}

	pull := func(n int64) *client.Pull {
		t.Helper()
		p, err := alice.GetPullWithResponse(ctx, "acme", "kit", n)
		want(t, fmt.Sprint("pull ", n), p, err, 200)
		return p.JSON200
	}
	if p := pull(1); !p.Merged || p.MergedBy == nil || p.MergedBy.Imported == nil || p.MergedBy.Imported.Login != "zoe" || p.MergedBy.Login != "ghost" || p.Issue.State != "closed" {
		t.Errorf("1: %+v", p)
	}
	two := pull(2)
	if h := two.Head; h.CrossRepo == nil || !*h.CrossRepo || h.ImportedRepo == nil || *h.ImportedRepo != "zoe/kit" || h.Sha == "" || h.Sha == "f0" {
		t.Errorf("2's head: %+v", h)
	}
	if two.ReviewDecision != "none" || two.ViewerCan.UpdateBranch || two.ImportedReviewers == nil || (*two.ImportedReviewers)[0].Login != "helper[bot]" || len(two.RequestedReviewers) != 0 {
		t.Errorf("2: %+v", two)
	}
	if two.Closes != nil && len(*two.Closes) != 0 { // 3 is no issue
		t.Errorf("2 closes %+v", two.Closes)
	}
	if p := pull(3); !p.Draft || p.Head.Sha == "" || (p.Head.CrossRepo != nil && *p.Head.CrossRepo) {
		t.Errorf("3: %+v", p)
	}
	if p := pull(4); p.Head.Sha != "" || p.ViewerCan.Merge && p.Mergeable != nil {
		t.Errorf("4: %+v", p)
	}
	if g, _ := alice.GetPullWithResponse(ctx, "acme", "kit", 5); g.StatusCode() != 404 {
		t.Errorf("5, which was deleted: %d", g.StatusCode())
	}

	rs, err := alice.ListPullReviewsWithResponse(ctx, "acme", "kit", 2, nil)
	want(t, "reviews", rs, err, 200)
	if b := string(rs.Body); len(rs.JSON200.Items) != 4 || strings.Contains(b, "secret draft") {
		t.Fatalf("reviews %s", b)
	}
	first := rs.JSON200.Items[0]
	if first.State != "approved" || first.Imported == nil || !*first.Imported || first.Author.Login != "ghost" || first.Author.Imported.Login != "alice" || !strings.Contains(first.Body, "#1") {
		t.Errorf("the approval: %+v", first)
	}
	if i := slices.IndexFunc(rs.JSON200.Items, func(r client.PullReview) bool { return r.State == "dismissed" }); i < 0 || rs.JSON200.Items[i].DismissedBy.Imported.Login != "alice" ||
		rs.JSON200.Items[i].Author.Imported.Login != "helper[bot]" {
		t.Errorf("no dismissed one: %s", rs.Body)
	}
	cs, err := alice.ListPullReviewCommentsWithResponse(ctx, "acme", "kit", 2, nil)
	want(t, "line comments", cs, err, 200)
	if len(cs.JSON200.Items) != 4 || strings.Contains(string(cs.Body), "unsent") {
		t.Fatalf("line comments %s", cs.Body)
	}
	root, reply, file := cs.JSON200.Items[0], cs.JSON200.Items[1], cs.JSON200.Items[3]
	if root.Line != 3 || root.StartLine == nil || *root.StartLine != 2 || !root.Outdated || !root.Resolved || root.ResolvedBy.Imported.Login != "zoe" ||
		root.DiffHunk == nil || !strings.HasSuffix(*root.DiffHunk, "+c") || !strings.Contains(root.Body, "](") {
		t.Errorf("the thread: %+v", root)
	}
	if reply.InReplyTo == nil || *reply.InReplyTo != root.Id || reply.DiffHunk != nil && *reply.DiffHunk != "" {
		t.Errorf("the reply: %+v", reply)
	}
	if file.Line != 1 || !strings.HasPrefix(file.Body, "*On the whole file:*") {
		t.Errorf("on a file: %+v", file)
	}

	kinds := func(n int64) (out []string, body string) {
		t.Helper()
		tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "kit", n, nil)
		want(t, "timeline", tl, err, 200)
		for _, i := range tl.JSON200.Items {
			out = append(out, string(i.Kind))
		}
		return out, string(tl.Body)
	}
	// The merge and the close are one; a team that was asked can't be named.
	if ks, b := kinds(1); !slices.Equal(ks, []string{"labeled", "assigned", "referenced", "review_requested", "merged"}) ||
		!strings.Contains(b, `"imported_assignee":"alice"`) || strings.Contains(b, `"assignee"`) || !strings.Contains(b, `"imported_reviewer":"helper[bot]"`) {
		t.Errorf("1's timeline: %v %s", ks, b)
	}
	// The review that only held a reply has no entry of its own.
	if ks, _ := kinds(2); !slices.Equal(ks, []string{"comment", "renamed", "reviewed", "reviewed", "review_dismissed", "reviewed"}) &&
		!slices.Equal(ks, []string{"comment", "renamed", "reviewed", "reviewed", "reviewed", "review_dismissed"}) && !slices.Equal(ks, []string{"comment", "reviewed", "renamed", "reviewed", "reviewed", "review_dismissed"}) &&
		!slices.Equal(ks, []string{"comment", "reviewed", "renamed", "reviewed", "review_dismissed", "reviewed"}) {
		t.Errorf("2's timeline: %v", ks)
	}

	// A sync: 3 merged there, 2 lost a thread's first comment and a
	// review, was edited, and 4's commits can be had.
	rootID := root.Id
	gh.With(func() {
		three := repo.Issues[2]
		three.Closed, three.Updated, three.Pull.Draft, three.Pull.MergedAt, three.Pull.MergeCommit, three.Pull.MergedBy = true, at(20), false, ptr(at(20)), "m3", ann
		fork.Reviews = fork.Reviews[1:]
		fork.Threads[0].Comments = fork.Threads[0].Comments[1:]
		fork.Threads[0].Comments[0].Body, fork.Threads[0].Comments[0].At = "because of #1", at(21)
	})
	h.srv.Git.Remotes[gh.URL+"/old-acme/kit.git"]["refs/pull/4/head"] = "four"
	y, err := alice.SyncImportWithResponse(ctx, "acme", id)
	want(t, "sync", y, err, 200)
	h.work()
	if r = get(); r.State != client.ImportRepoStateImported || r.Report.PullHeads.Arrived != 2 || len(r.Report.PullHeads.Missing) != 0 || r.Report.Reviews.Arrived != 3 || r.Report.LineComments.Arrived != 3 {
		t.Fatalf("after a sync: %s %s %+v", r.State, r.Problem, r.Report)
	}
	cs, err = alice.ListPullReviewCommentsWithResponse(ctx, "acme", "kit", 2, nil)
	want(t, "line comments", cs, err, 200)
	for _, x := range cs.JSON200.Items {
		if x.Id == rootID || x.Id == reply.Id && (x.InReplyTo != nil || x.Body != "because of #1") {
			t.Errorf("after a sync: %+v", x)
		}
	}
	if p := pull(3); !p.Merged {
		t.Errorf("3 after a sync: %+v", p)
	}
	if n := count(`SELECT count(*) FROM pull_restacks`); n != 0 {
		t.Errorf("%d restacks for a merge made elsewhere", n)
	}
	// The approval is back, so that there is one to not count.
	gh.With(func() {
		fork.Reviews = append([]*githubtest.Review{{ID: "R1", State: "APPROVED", Body: "Good", Commit: "f0", By: ann, At: at(3)}}, fork.Reviews...)
	})
	y, err = alice.SyncImportWithResponse(ctx, "acme", id)
	want(t, "sync again", y, err, 200)
	h.work()
	f, err := alice.FinishImportWithResponse(ctx, "acme", id)
	want(t, "finish", f, err, 200)

	// Here it needs an approval. The one from there isn't one, even were
	// its author someone who may merge.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE pull_reviews SET author_id = (SELECT id FROM principals WHERE login = 'alice') WHERE imported AND state = 'approved'`); err != nil {
		t.Fatal(err)
	}
	rl, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "kit", client.CreateRuleset{Name: "reviewed",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules:      []client.RulesetRule{{Type: client.PullRequest, Parameters: &client.PullRequestRuleParameters{RequiredApprovingReviewCount: ptr(1)}}}})
	want(t, "ruleset", rl, err, 201)
	two = pull(2)
	if two.Mergeable == nil || !*two.Mergeable || two.ViewerCan.Merge || two.ReviewDecision != "none" || len(*two.MergeBlockers) == 0 {
		t.Fatalf("2 with an imported approval: %+v", two)
	}
	if m, _ := alice.MergePullWithResponse(ctx, "acme", "kit", 2, nil, client.MergePull{}); m.StatusCode() != 409 || !strings.Contains(string(m.Body), "merge_blocked") {
		t.Fatalf("merged on an imported approval: %d %s", m.StatusCode(), m.Body)
	}
	if u, _ := alice.UpdatePullBranchWithResponse(ctx, "acme", "kit", 2, client.UpdatePullBranch{}); u.StatusCode() != 409 || !strings.Contains(string(u.Body), "head_imported") {
		t.Errorf("its head was written: %d %s", u.StatusCode(), u.Body)
	}
	a, err := alice.CreatePullReviewWithResponse(ctx, "acme", "kit", 2, client.CreatePullReview{Event: "approve"})
	if err != nil || a.StatusCode() != 201 {
		t.Fatalf("approve here: %v %d %s", err, a.StatusCode(), a.Body)
	}
	m, err := alice.MergePullWithResponse(ctx, "acme", "kit", 2, nil, client.MergePull{})
	want(t, "merge", m, err, 200)
	if !m.JSON200.Merged {
		t.Errorf("not merged: %+v", m.JSON200)
	}

	// 4 is from another repo's feature, so the one here may have its own.
	b, err := alice.CreateBranchWithResponse(ctx, "acme", "kit", client.CreateBranch{Name: "feature", From: "main"})
	want(t, "a branch", b, err, 201)
	var rid string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT id FROM repos WHERE name = 'kit' AND deleted_at IS NULL`).Scan(&rid); err != nil {
		t.Fatal(err)
	}
	h.srv.Git.Push(rid, "feature", "ours", map[string]string{"ours.txt": "x"})
	n, err := alice.CreatePullWithResponse(ctx, "acme", "kit", client.CreatePull{Title: "Ours", Head: "feature", Base: "main"})
	want(t, "a new pull request", n, err, 201)
	if n.JSON201.Number != 6 {
		t.Errorf("its number is %d", n.JSON201.Number)
	}
}
