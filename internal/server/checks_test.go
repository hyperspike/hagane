package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestCheckRuns: a check run's life through the API, its annotations, its
// rendered output, and its commit status, which a required check reads.
func TestCheckRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, outsider, reader := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenCarol), h.as(fixture.TokenDave)
	if r, err := alice.SetCollaboratorWithResponse(ctx, "acme", "widgets", "dave", client.SetCollaborator{Role: "read"}); err != nil ||
		r.StatusCode() != 200 {
		t.Fatalf("dave reads: %v %d %s", err, r.StatusCode(), r.Body)
	}
	cond := client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}}
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "ci", Conditions: cond,
		Rules: []client.RulesetRule{{Type: client.RequiredStatusChecks, Parameters: &client.PullRequestRuleParameters{
			RequiredStatusChecks: &[]client.RequiredStatusCheck{{Context: "lint"}}}}}})
	want(t, "the ruleset", rs, err, 201)
	// Anyone who reads the code sees which checks main requires.
	rf, err := reader.GetRulesForRefWithResponse(ctx, "acme", "widgets", &client.GetRulesForRefParams{Ref: "main"})
	want(t, "main's rules", rf, err, 200)
	if len(rf.JSON200.Rules) != 1 || rf.JSON200.Rules[0].Parameters == nil || rf.JSON200.Rules[0].Parameters.RequiredStatusChecks == nil ||
		len(*rf.JSON200.Rules[0].Parameters.RequiredStatusChecks) != 1 || (*rf.JSON200.Rules[0].Parameters.RequiredStatusChecks)[0].Context != "lint" {
		t.Fatalf("main's rules: %s", rf.Body)
	}
	pr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", pr, err, 201)
	head := pr.JSON201.Head.Sha
	blocked := func() string {
		t.Helper()
		r, err := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
		want(t, "get", r, err, 200)
		var msgs []string
		if r.JSON200.MergeBlockers != nil {
			for _, b := range *r.JSON200.MergeBlockers {
				msgs = append(msgs, b.Message)
			}
		}
		return strings.Join(msgs, " ")
	}

	create := func(as *client.ClientWithResponses, b client.CreateCheckRun, code int) *client.CreateCheckRunResponse {
		t.Helper()
		r, err := as.CreateCheckRunWithResponse(ctx, "acme", "widgets", b)
		want(t, "create "+b.Name, r, err, code)
		return r
	}
	ann := func(path string, from, to int, level client.AnnotationLevel, msg string) client.NewCheckAnnotation {
		return client.NewCheckAnnotation{Path: path, StartLine: from, EndLine: to, AnnotationLevel: level, Message: msg}
	}
	create(outsider, client.CreateCheckRun{Name: "lint", HeadSha: head}, 404)
	create(reader, client.CreateCheckRun{Name: "lint", HeadSha: head}, 403) // reads, can't write
	create(bob, client.CreateCheckRun{Name: "lint", HeadSha: strings.Repeat("0", 40)}, 404)
	create(bob, client.CreateCheckRun{Name: "lint", HeadSha: head, Status: ptr(client.CheckCompleted)}, 400)
	create(bob, client.CreateCheckRun{Name: "lint", HeadSha: head, DetailsUrl: ptr("javascript:alert(1)")}, 400)
	create(bob, client.CreateCheckRun{Name: "lint", HeadSha: head, Output: &client.CheckOutput{
		Annotations: &[]client.NewCheckAnnotation{ann("/etc/passwd", 1, 1, client.AnnotationFailure, "x")}}}, 400)
	multi := ann("a.go", 1, 2, client.AnnotationFailure, "x")
	multi.StartColumn = ptr(3)
	create(bob, client.CreateCheckRun{Name: "lint", HeadSha: head, Output: &client.CheckOutput{
		Annotations: &[]client.NewCheckAnnotation{multi}}}, 400)

	c := create(bob, client.CreateCheckRun{Name: "lint", HeadSha: head, Status: ptr(client.CheckInProgress), ExternalId: ptr("ext-1")}, 201).JSON201
	if c.Status != client.CheckInProgress || c.StartedAt == nil || c.Creator == nil || c.Creator.Login != "bob" || c.ExternalId != "ext-1" {
		t.Fatalf("created %+v", c)
	}
	if m := blocked(); !strings.Contains(m, "lint is pending") {
		t.Fatalf("in progress: %s", m)
	}
	up := func(as *client.ClientWithResponses, b client.UpdateCheckRun, code int) *client.UpdateCheckRunResponse {
		t.Helper()
		r, err := as.UpdateCheckRunWithResponse(ctx, "acme", "widgets", c.Id, b)
		want(t, "update", r, err, code)
		return r
	}
	up(alice, client.UpdateCheckRun{Conclusion: ptr(client.ConclusionSuccess)}, 403) // not hers
	as := []client.NewCheckAnnotation{ann("a.go", 3, 3, client.AnnotationFailure, "unused x"), ann("b.go", 1, 4, client.AnnotationWarning, "long")}
	as[0].StartColumn, as[0].EndColumn, as[0].Title = ptr(2), ptr(5), ptr("vet")
	u := up(bob, client.UpdateCheckRun{Conclusion: ptr(client.ConclusionFailure), Output: &client.CheckOutput{Title: ptr("2 problems"),
		Summary: ptr("**Two** problems <script>alert(1)</script>"), Annotations: &as}}, 200).JSON200
	if u.Status != client.CheckCompleted || u.Conclusion == nil || *u.Conclusion != client.ConclusionFailure || u.CompletedAt == nil ||
		u.Annotations.Failure != 1 || u.Annotations.Warning != 1 || u.Title != "2 problems" {
		t.Fatalf("updated %+v", u)
	}
	if m := blocked(); !strings.Contains(m, "lint is failure") {
		t.Fatalf("failed: %s", m)
	}
	up(bob, client.UpdateCheckRun{Status: ptr(client.CheckInProgress)}, 409) // completed doesn't go back
	cs, err := bob.GetCombinedStatusWithResponse(ctx, "acme", "widgets", head)
	want(t, "combined", cs, err, 200)
	if len(cs.JSON200.Statuses) != 1 || cs.JSON200.Statuses[0].Context != "lint" || cs.JSON200.Statuses[0].Description != "2 problems" ||
		cs.JSON200.Statuses[0].CheckRunId == nil || *cs.JSON200.Statuses[0].CheckRunId != c.Id {
		t.Fatalf("combined %s", cs.Body)
	}

	// Read: rendered, and its annotations a page at a time; an outsider can't.
	g, err := reader.GetCheckRunWithResponse(ctx, "acme", "widgets", c.Id, &client.GetCheckRunParams{Render: ptr(client.GetCheckRunParamsRenderRenderHTML)})
	want(t, "dave reads it", g, err, 200)
	if g.JSON200.SummaryHtml == nil || !strings.Contains(*g.JSON200.SummaryHtml, "<strong>Two</strong>") || strings.Contains(*g.JSON200.SummaryHtml, "<script") {
		t.Fatalf("rendered %v", g.JSON200.SummaryHtml)
	}
	dg, err := outsider.GetCheckRunWithResponse(ctx, "acme", "widgets", c.Id, nil)
	want(t, "an outsider reads it", dg, err, 404)
	p1, err := reader.ListCheckRunAnnotationsWithResponse(ctx, "acme", "widgets", c.Id, &client.ListCheckRunAnnotationsParams{Limit: ptr(1)})
	want(t, "a page", p1, err, 200)
	if len(p1.JSON200.Items) != 1 || p1.JSON200.Items[0].Path != "a.go" || p1.JSON200.Items[0].StartColumn == nil ||
		*p1.JSON200.Items[0].StartColumn != 2 || p1.JSON200.NextCursor == nil {
		t.Fatalf("page 1 %s", p1.Body)
	}
	p2, err := reader.ListCheckRunAnnotationsWithResponse(ctx, "acme", "widgets", c.Id, &client.ListCheckRunAnnotationsParams{Cursor: p1.JSON200.NextCursor})
	want(t, "the next", p2, err, 200)
	if len(p2.JSON200.Items) != 1 || p2.JSON200.Items[0].Path != "b.go" || p2.JSON200.NextCursor != nil {
		t.Fatalf("page 2 %s", p2.Body)
	}

	// The commit's annotations, by path and line, from its latest runs.
	ca, err := reader.ListCommitCheckAnnotationsWithResponse(ctx, "acme", "widgets", head)
	want(t, "the commit's annotations", ca, err, 200)
	if it := ca.JSON200.Items; len(it) != 2 || it[0].Path != "a.go" || it[1].Path != "b.go" || it[0].CheckRunName != "lint" ||
		it[0].CheckRunId != c.Id || ca.JSON200.Truncated {
		t.Fatalf("commit annotations %s", ca.Body)
	}
	if r, err := outsider.ListCommitCheckAnnotationsWithResponse(ctx, "acme", "widgets", head); err != nil || r.StatusCode() != 404 {
		t.Fatalf("an outsider's: %v %d", err, r.StatusCode())
	}

	// A new run of the name is the one that counts.
	create(bob, client.CreateCheckRun{Name: "lint", HeadSha: head, Conclusion: ptr(client.ConclusionNeutral)}, 201)
	l, err := reader.ListCommitCheckRunsWithResponse(ctx, "acme", "widgets", head)
	want(t, "the commit's", l, err, 200)
	if len(l.JSON200.CheckRuns) != 1 || l.JSON200.CheckRuns[0].Id == c.Id || *l.JSON200.CheckRuns[0].Conclusion != client.ConclusionNeutral {
		t.Fatalf("runs %s", l.Body)
	}
	if m := blocked(); strings.Contains(m, "lint") {
		t.Fatalf("neutral passes: %s", m)
	}
	if ca, _ := reader.ListCommitCheckAnnotationsWithResponse(ctx, "acme", "widgets", head); len(ca.JSON200.Items) != 0 {
		t.Fatalf("the replaced run's annotations: %s", ca.Body)
	}
	var events []string
	for _, a := range h.srv.Audit(t) {
		if strings.HasPrefix(a.Event, "check.") {
			events = append(events, a.Event)
		}
	}
	if !slices.Equal(events, []string{"check.created", "check.updated", "check.created"}) {
		t.Fatalf("audit %v", events)
	}
}
