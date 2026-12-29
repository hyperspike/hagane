package server_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/reviewer"
	"github.com/hyperspike/hagane/internal/secrets"
)

// reviewHarness is a harness whose acme/widgets has agent-bob as its
// review agent, named by alice.
func reviewHarness(t *testing.T) *harness {
	t.Helper()
	return reviewing(t, newHarness(t))
}

// reviewing makes h's acme/widgets have agent-bob as its review agent.
func reviewing(t *testing.T, h *harness) *harness {
	t.Helper()
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO agent_task_limits (agent_id, max_running, updated_at) VALUES ($1, 100, now())`,
		fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Pushes(ctx); err != nil { // the ref stream starts from now
		t.Fatal(err)
	}
	h.tasksOf(t) // and the triggers
	ra := "agent-bob"
	st, err := h.as(fixture.TokenAlice).SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{ReviewAgent: &ra})
	want(t, "name the review agent", st, err, 200)
	return h
}

// openPull opens a pull request from a new branch of acme/widgets, as as.
func (h *harness) openPull(t *testing.T, as *client.ClientWithResponses, branch string, draft bool) int64 {
	t.Helper()
	br, err := as.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: branch, From: "main"})
	want(t, "a branch", br, err, 201)
	h.srv.Git.PushAs(fixture.RepoWidgets, branch, "Change "+branch, map[string]string{branch + ".go": "package x\n"}, 43)
	pr, err := as.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Change " + branch, Head: branch, Base: "main", Draft: &draft})
	want(t, "a pull request", pr, err, 201)
	return pr.JSON201.Number
}

// pushed pushes a commit to branch, by someone Hagane doesn't know (as a
// mirror or a deploy key would), and lets the ref stream and the triggers
// see it.
func (h *harness) pushed(t *testing.T, branch, file string) []string {
	t.Helper()
	h.srv.Git.PushAs(fixture.RepoWidgets, branch, "More on "+branch, map[string]string{file: "package x // " + file + "\n"}, 43)
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	return h.tasksOf(t)
}

// With review_on_push (00543), a pull request's new commits start another
// review, unless one is still open; not for drafts, and off by default.
func TestAgentTaskReviewOnPush(t *testing.T) {
	t.Parallel()
	h := reviewHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	set := func(what string, s client.AgentTaskSettings, code int) *client.AgentTaskSettings {
		t.Helper()
		r, err := alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", s)
		want(t, what, r, err, code)
		return r.JSON200
	}
	g, err := alice.GetAgentTaskSettingsWithResponse(ctx, "acme", "widgets")
	want(t, "the settings", g, err, 200)
	if g.JSON200.ReviewOnPush == nil || *g.JSON200.ReviewOnPush {
		t.Fatalf("review_on_push by default: %s", g.Body)
	}
	cancel := func(n int64) {
		t.Helper()
		c, err := alice.CancelRepoAgentTaskWithResponse(ctx, "acme", "widgets", n)
		want(t, fmt.Sprintf("cancel #%d", n), c, err, 200)
	}

	p := h.openPull(t, bob, "fix-a", false)
	same(t, "opened", h.tasksOf(t), fmt.Sprintf("#1 review agent-bob queued issue=%d", p))
	cancel(1)
	// Off by default: a push starts nothing.
	if got := h.pushed(t, "fix-a", "a2.go"); len(got) != 1 {
		t.Fatalf("a push with review_on_push off: %v", got)
	}

	// Only with a review agent; a writer can't turn it on.
	yes, no, none := true, false, ""
	if r, _ := bob.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{ReviewOnPush: &yes}); r.StatusCode() != 403 {
		t.Fatalf("a writer turns it on: %d %s", r.StatusCode(), r.Body)
	}
	if s := set("turn it on", client.AgentTaskSettings{ReviewOnPush: &yes}, 200); *s.ReviewOnPush != true || *s.ReviewAgent != "agent-bob" {
		t.Fatalf("on: %+v", s)
	}
	// A PUT without it keeps it.
	if s := set("the label", client.AgentTaskSettings{Label: "agent", Agent: "agent-bob"}, 200); !*s.ReviewOnPush {
		t.Fatalf("review_on_push wasn't kept: %+v", s)
	}

	// A push now starts a review, as someone Hagane doesn't know: the
	// requester is still alice.
	same(t, "after a push", h.pushed(t, "fix-a", "a3.go")[:1], fmt.Sprintf("#2 review agent-bob queued issue=%d", p))
	if t2, _ := alice.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 2); t2.JSON200.RequestedBy != "alice" {
		t.Fatalf("the requester: %s", t2.Body)
	}
	// While it's open, more commits start nothing: it reads the newest
	// when it starts.
	if got := h.pushed(t, "fix-a", "a4.go"); len(got) != 2 {
		t.Fatalf("a second review while one is open: %v", got)
	}
	// Through the API too (updating the branch is a pull.synchronize).
	cancel(2)
	h.srv.Git.PushAs(fixture.RepoWidgets, "main", "Main moves", map[string]string{"MAIN.go": "package x\n"}, 43)
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	up, err := bob.UpdatePullBranchWithResponse(ctx, "acme", "widgets", p, client.UpdatePullBranch{})
	want(t, "update the branch", up, err, 200)
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	same(t, "after updating the branch", h.tasksOf(t)[:1], fmt.Sprintf("#3 review agent-bob queued issue=%d", p))
	cancel(3)

	// A draft's commits start nothing.
	draft := true
	d, err := bob.UpdatePullWithResponse(ctx, "acme", "widgets", p, client.UpdatePull{Draft: &draft})
	want(t, "to draft", d, err, 200)
	if got := h.pushed(t, "fix-a", "a5.go"); len(got) != 3 {
		t.Fatalf("a draft's push: %v", got)
	}

	// Turned off, pushes start nothing again.
	set("turn it off", client.AgentTaskSettings{Label: "agent", Agent: "agent-bob", ReviewOnPush: &no}, 200)
	q := h.openPull(t, bob, "fix-b", false)
	same(t, "opened", h.tasksOf(t)[:1], fmt.Sprintf("#4 review agent-bob queued issue=%d", q))
	cancel(4)
	if got := h.pushed(t, "fix-b", "b2.go"); len(got) != 4 {
		t.Fatalf("a push with it off: %v", got)
	}

	// Turning the review agent off turns it off; it can't be on without one.
	set("on again", client.AgentTaskSettings{Label: "agent", Agent: "agent-bob", ReviewOnPush: &yes}, 200)
	if s := set("no review agent", client.AgentTaskSettings{Label: "agent", Agent: "agent-bob", ReviewAgent: &none}, 200); *s.ReviewOnPush {
		t.Fatalf("on without a review agent: %+v", s)
	}
	r, err := alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{Label: "agent", Agent: "agent-bob", ReviewOnPush: &yes})
	want(t, "on without a review agent", r, err, 400)
	if !strings.Contains(string(r.Body), "review_on_push") {
		t.Fatalf("the problem: %s", r.Body)
	}
	if got := h.pushed(t, "fix-b", "b3.go"); len(got) != 4 {
		t.Fatalf("a push with no review agent: %v", got)
	}
}

// Pull requests can't be confidential (00104's issues_confidential_kind),
// so the trigger's check on a confidential one can't be reached; what it
// does check is that the requester (whoever named the review agent) still
// sees pull requests there. One who doesn't gets no task; one who does,
// does.
func TestAgentTaskReviewRequesterSees(t *testing.T) {
	t.Parallel()
	h := reviewHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	// Neither the API nor the database makes a pull request confidential.
	p := h.openPull(t, bob, "fix-a", false)
	h.tasksOf(t)
	u, err := alice.UpdateIssueWithResponse(ctx, "acme", "widgets", p, client.UpdateIssue{Confidential: ptr(true)})
	if err != nil || u.StatusCode() < 400 {
		t.Fatalf("a confidential pull request: %v %d %s", err, u.StatusCode(), u.Body)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE issues SET confidential = true WHERE repo_id = $1 AND number = $2`, fixture.RepoWidgets, p); err == nil ||
		!strings.Contains(err.Error(), "issues_confidential_kind") {
		t.Fatalf("the database made a pull request confidential: %v", err)
	}

	// Dave as the requester, with a role that may ask agents for work but
	// not read pull requests (a custom role can be that).
	if _, err := h.srv.DB.Super.Exec(ctx, `WITH x AS (INSERT INTO roles (enterprise_id, level, name) VALUES ($1, 'repo', 'asker') RETURNING id),
		p AS (INSERT INTO role_permissions (role_id, permission) SELECT id, unnest(ARRAY['repo.metadata.read', 'repo.agenttasks.read', 'repo.agenttasks.write']) FROM x)
		INSERT INTO repo_grants (repo_id, principal_id, role_id) SELECT $2, $3, id FROM x`, fixture.EnterpriseAcme, fixture.RepoWidgets, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE agent_task_settings SET review_by = $2 WHERE repo_id = $1`, fixture.RepoWidgets, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	h.openPull(t, bob, "fix-b", false)
	if got := h.tasksOf(t); len(got) != 1 {
		t.Fatalf("a review for a requester who can't read pull requests: %v", got)
	}

	// Given repo.pulls.read, they get one.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO role_permissions (role_id, permission)
		SELECT id, 'repo.pulls.read' FROM roles WHERE enterprise_id = $1 AND name = 'asker'`, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	c := h.openPull(t, bob, "fix-c", false)
	same(t, "a requester who reads them", h.tasksOf(t)[:1], fmt.Sprintf("#2 review agent-bob queued issue=%d", c))
	g, err := alice.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 2)
	want(t, "the task", g, err, 200)
	if g.JSON200.RequestedBy != "dave" {
		t.Fatalf("the requester: %s", g.Body)
	}
}

// fakeModel answers every review with reply, and keeps what it was asked.
type fakeModel struct {
	mu    sync.Mutex
	users []string
	reply string
}

func (m *fakeModel) Ask(_ context.Context, _, user string) (reviewer.Reply, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users = append(m.users, user)
	return reviewer.Reply{Text: m.reply, Usage: reviewer.Usage{Model: "claude-opus-5-5", Input: 10, Output: 5}}, nil
}

// A fork's pull request gets a review task, and the reviewer, run against
// the real server with the task's token and a fake model, reads its
// comparison through the base repo (the fork's head is mirrored there as
// refs/pull/<n>/head) and posts its comment review at the fork's head.
func TestAgentTaskReviewFork(t *testing.T) {
	t.Parallel()
	h := reviewHarness(t)
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org)
		VALUES ('77777777-7777-4777-8777-777777777777', $1, 'bobs', 'Bob''s', 'bobs')`, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO org_members (org_id, principal_id, role_id)
		SELECT '77777777-7777-4777-8777-777777777777', $1, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'owner'`,
		fixture.Bob); err != nil {
		t.Fatal(err)
	}
	fk, err := bob.CreateForkWithResponse(ctx, "acme", "widgets", nil, client.CreateFork{Organization: ptr("bobs")})
	want(t, "fork", fk, err, 202)
	F := fk.JSON202.Id.String()
	br, err := bob.CreateBranchWithResponse(ctx, "bobs", "widgets", client.CreateBranch{Name: "fix", From: "main"})
	want(t, "a branch in the fork", br, err, 201)
	tip := h.srv.Git.Push(F, "fix", "Fix it", map[string]string{"fix.go": "package fix\n\nfunc a() { b() }\n"})
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Fix", Head: "fix", Base: "main", HeadRepo: ptr("bobs/widgets")})
	want(t, "a pull request from the fork", cr, err, 201)
	n := cr.JSON201.Number
	same(t, "the fork's pull request", h.tasksOf(t), fmt.Sprintf("#1 review agent-bob queued issue=%d", n))

	// The agent can't see the fork; it reviews through the base repo.
	if r, _ := agent.GetRepositoryWithResponse(ctx, "bobs", "widgets"); r.StatusCode() != 404 {
		t.Fatalf("the agent sees the fork: %d", r.StatusCode())
	}
	claim, err := agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1, client.ClaimAgentTask{})
	want(t, "claim", claim, err, 200)
	c, err := reviewer.FromEnv(func(k string) (string, bool) {
		v, ok := map[string]string{"HAGANE_URL": h.ts.URL, "HAGANE_AGENT_TOKEN": claim.JSON200.Token, "GITHUB_REPOSITORY": "acme/widgets",
			"REVIEWER_TASK": "1", "REVIEWER_PROVIDER": "anthropic", "REVIEWER_PRICE_INPUT": "1", "REVIEWER_PRICE_OUTPUT": "1"}[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	hg, err := reviewer.NewHagane(c.URL, c.Token, c.Owner, c.Repo, h.ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	m := &fakeModel{reply: `{"summary": "b() isn't defined.", "comments": [{"path": "fix.go", "line": 3, "side": "right", "body": "b() is undefined."}]}`}
	var log strings.Builder
	if err := reviewer.Run(ctx, c, hg, func(context.Context, reviewer.Config) (reviewer.Model, error) { return m, nil }, &log); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if len(m.users) != 1 || !strings.Contains(m.users[0], "=== File: fix.go") || !strings.Contains(m.users[0], "[-|3] +func a() { b() }") {
		t.Fatalf("what the model was asked: %q", m.users)
	}
	rv, err := alice.ListPullReviewsWithResponse(ctx, "acme", "widgets", n, nil)
	want(t, "reviews", rv, err, 200)
	if len(rv.JSON200.Items) != 1 {
		t.Fatalf("reviews: %s", rv.Body)
	}
	got := rv.JSON200.Items[0]
	if got.State != client.ReviewCommented || got.Author.Login != "agent-bob" || got.CommitSha != tip || !strings.Contains(got.Body, "b() isn't defined.") {
		t.Fatalf("the review: %s", rv.Body)
	}
	if task, _ := alice.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1); task.JSON200.State != "succeeded" {
		t.Fatalf("the task: %s", task.Body)
	}
	// Its findings are evidence on the pull request, about the fork's head,
	// by the agent through its task; waiting for a signature here, which
	// has no key.
	ev, err := alice.GetPullArtifactVersionWithResponse(ctx, "acme", "widgets", n, reviewer.DefaultEvidence, 1, nil)
	want(t, "the findings", ev, err, 200)
	if v := ev.JSON200; val(v.CommitOid) != tip || v.Actor.Login != "agent-bob" || !v.Provenance.Agent || val(v.Provenance.AgentTask) != 1 ||
		v.Signature.State != client.SignaturePending || !strings.Contains(val(v.Body), "`fix.go:3` (right): b() is undefined.") {
		t.Fatalf("the findings: %s", ev.Body)
	}
}

// The reviewer's findings, signed as an agent's always are, meet a
// required_evidence rule that asks for them: the merge box shows them
// missing until the reviewer has run, and then nothing.
func TestAgentTaskReviewEvidence(t *testing.T) {
	t.Parallel()
	h := reviewing(t, newSignedHarness(t, secrets.RandomKey()))
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	signed := true
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", evidenceRuleset("review",
		client.RequiredEvidence{Name: reviewer.DefaultEvidence, Signed: &signed, Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterAgent, Name: "agent-bob"}}}))
	want(t, "the ruleset", rs, err, 201)
	n := h.openPull(t, bob, "fix", false)
	same(t, "the review task", h.tasksOf(t), fmt.Sprintf("#1 review agent-bob queued issue=%d", n))
	need, _ := evidenceNeeded(t, bob, "widgets", n)
	sameNeeds(t, "before the review", need, map[string]string{"review/" + reviewer.DefaultEvidence: "missing"})

	claim, err := agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1, client.ClaimAgentTask{})
	want(t, "claim", claim, err, 200)
	c, err := reviewer.FromEnv(func(k string) (string, bool) {
		v, ok := map[string]string{"HAGANE_URL": h.ts.URL, "HAGANE_AGENT_TOKEN": claim.JSON200.Token, "GITHUB_REPOSITORY": "acme/widgets",
			"REVIEWER_TASK": "1", "REVIEWER_PROVIDER": "anthropic", "REVIEWER_PRICE_INPUT": "1", "REVIEWER_PRICE_OUTPUT": "1"}[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	hg, err := reviewer.NewHagane(c.URL, c.Token, c.Owner, c.Repo, h.ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	m := &fakeModel{reply: `{"summary": "Looks right.", "comments": []}`}
	var log strings.Builder
	if err := reviewer.Run(ctx, c, hg, func(context.Context, reviewer.Config) (reviewer.Model, error) { return m, nil }, &log); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	ev, err := bob.GetPullArtifactVersionWithResponse(ctx, "acme", "widgets", n, reviewer.DefaultEvidence, 1, nil)
	want(t, "the findings", ev, err, 200)
	if s := ev.JSON200.Signature; s.State != client.SignatureSigned || !s.Verified {
		t.Fatalf("the findings' signature: %+v", s)
	}
	need, _ = evidenceNeeded(t, bob, "widgets", n)
	sameNeeds(t, "after the review", need, map[string]string{})
}
