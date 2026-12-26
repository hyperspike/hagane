package server_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/specmeta"
)

// TestEmergencyOverride: a person with enterprise.overrides.write bypasses
// every ruleset on one repo for a while, for a reason on a thread; it is on
// the thread's timeline, in the audit log and in the org owners' inboxes,
// and ends on time or when ended.
func TestEmergencyOverride(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	alice, bob, dave, carol, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave),
		h.as(fixture.TokenCarol), h.as(fixture.TokenAgentBob)
	h.unread(alice)

	// A required check nobody can pass blocks bob's merge.
	cond := client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}},
		RepositoryName: &client.PatternCondition{Include: []string{"~ALL"}}}
	rs, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", client.CreateRuleset{Name: "ci", Conditions: cond,
		Rules: []client.RulesetRule{{Type: client.RequiredStatusChecks, Parameters: &client.PullRequestRuleParameters{
			RequiredStatusChecks: &[]client.RequiredStatusCheck{{Context: "ci"}}}}}})
	want(t, "the ruleset", rs, err, 201)
	pr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Hotfix", Head: "feature/x", Base: "main"})
	want(t, "open", pr, err, 201)
	if m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{}); err != nil || m.StatusCode() == 200 {
		t.Fatalf("blocked: %v %d", err, m.StatusCode())
	}

	reason := "The ci runner is down and this fixes the outage"
	start := func(c *client.ClientWithResponses, b client.StartEmergencyOverride, code int) *client.StartEmergencyOverrideResponse {
		t.Helper()
		r, err := c.StartEmergencyOverrideWithResponse(ctx, "acme", b)
		want(t, "start", r, err, code)
		return r
	}
	ok := client.StartEmergencyOverride{Repo: "acme/widgets", IssueNumber: 1, Reason: reason, Minutes: ptr(30)}
	start(dave, ok, 403) // a member without the permission
	start(agent, ok, 403) // never an agent
	start(carol, ok, 404) // another enterprise

	// bob gets it through a role that carries it: the enterprise's owner.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
		SELECT $1, $2, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner'`,
		fixture.EnterpriseAcme, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	short := ok
	short.Reason = "because"
	start(bob, short, 400)
	long := ok
	long.Minutes = ptr(241)
	start(bob, long, 400)
	nowhere := ok
	nowhere.Repo = "acme/nope"
	start(bob, nowhere, 404)
	noIssue := ok
	noIssue.IssueNumber = 99
	start(bob, noIssue, 404)

	o := start(bob, ok, 201).JSON201
	if !o.Active || o.Holder != "bob" || o.Repo != "acme/widgets" || o.Reason != reason ||
		o.EndsAt.Sub(o.StartedAt) != 30*time.Minute {
		t.Fatalf("started %+v", o)
	}
	start(bob, ok, 409) // one at a time

	// Seen on the repo by its readers, and by the enterprise's.
	ro, err := bob.ListRepoEmergencyOverridesWithResponse(ctx, "acme", "widgets")
	want(t, "the repo's", ro, err, 200)
	if len(ro.JSON200.Items) != 1 || ro.JSON200.Items[0].Id != o.Id {
		t.Fatalf("repo's %s", ro.Body)
	}
	if r, err := dave.ListRepoEmergencyOverridesWithResponse(ctx, "acme", "widgets"); err != nil || r.StatusCode() != 404 {
		t.Fatalf("dave can't read widgets: %v %d", err, r.StatusCode())
	}
	if r, err := dave.ListEmergencyOverridesWithResponse(ctx, "acme", nil); err != nil || r.StatusCode() != 403 {
		t.Fatalf("dave lists: %v %d", err, r.StatusCode())
	}
	all, err := alice.ListEmergencyOverridesWithResponse(ctx, "acme", &client.ListEmergencyOverridesParams{Active: ptr(true)})
	want(t, "the enterprise's", all, err, 200)
	if len(all.JSON200.Items) != 1 {
		t.Fatalf("enterprise's %s", all.Body)
	}

	// The thread's timeline, and alice (the org's owner) is told.
	kinds := func() []string {
		t.Helper()
		tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "widgets", 1, nil)
		want(t, "timeline", tl, err, 200)
		var out []string
		for _, it := range tl.JSON200.Items {
			if strings.HasPrefix(string(it.Kind), "override_") {
				out = append(out, string(it.Kind)+" by "+it.Actor.Login)
			}
		}
		return out
	}
	if k := kinds(); len(k) != 1 || k[0] != "override_started by bob" {
		t.Fatalf("timeline %v", k)
	}
	if u := h.unread(alice); !contains(u, "widgets#1 mention override.started by bob") {
		t.Fatalf("alice's inbox %v", u)
	}

	// bob merges past the rule, and the merge's audit record names the override.
	m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{})
	want(t, "merge under the override", m, err, 200)
	var detail string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT coalesce(detail->>'override', '') FROM audit_log
		WHERE operation = 'mergePull' ORDER BY id DESC LIMIT 1`).Scan(&detail); err != nil || detail != o.Id.String() {
		t.Fatalf("the merge's audit record: %q %v", detail, err)
	}
	var events []string
	rows, err := h.srv.DB.Super.Query(ctx, `SELECT event FROM audit_log WHERE event LIKE 'override.%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var e string
		_ = rows.Scan(&e)
		events = append(events, e)
	}
	rows.Close()
	if len(events) != 1 || events[0] != "override.started" {
		t.Fatalf("audit %v", events)
	}
	// A push over git under it would be audited by the pushes worker.
	var used uuid.UUID
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT hagane_override_used($1, $2, NULL, '{"ref":"refs/heads/main"}')`,
		fixture.Bob, fixture.RepoWidgets).Scan(&used); err != nil || used != o.Id {
		t.Fatalf("override.used: %v %v", used, err)
	}

	// Ending it: not dave; bob, then again changes nothing.
	if r, err := dave.EndEmergencyOverrideWithResponse(ctx, "acme", o.Id); err != nil || r.StatusCode() != 403 {
		t.Fatalf("dave ends: %v %d", err, r.StatusCode())
	}
	e, err := bob.EndEmergencyOverrideWithResponse(ctx, "acme", o.Id)
	want(t, "end", e, err, 200)
	if e.JSON200.Active || e.JSON200.EndedBy == nil || *e.JSON200.EndedBy != "bob" || e.JSON200.EndedAt == nil {
		t.Fatalf("ended %s", e.Body)
	}
	e, err = bob.EndEmergencyOverrideWithResponse(ctx, "acme", o.Id)
	want(t, "end again", e, err, 200)
	if k := kinds(); len(k) != 2 || k[1] != "override_ended by bob" {
		t.Fatalf("timeline %v", k)
	}
	ro, _ = bob.ListRepoEmergencyOverridesWithResponse(ctx, "acme", "widgets")
	if len(ro.JSON200.Items) != 0 {
		t.Fatalf("still active: %s", ro.Body)
	}
	var none string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT coalesce(hagane_override_used($1, $2, NULL, '{}')::text, '')`,
		fixture.Bob, fixture.RepoWidgets).Scan(&none); err != nil || none != "" {
		t.Fatalf("after its end: %q %v", none, err)
	}

	// One that runs out on its own: started again, then its time moved back.
	o2 := start(bob, ok, 201).JSON201
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE emergency_overrides SET started_at = started_at - interval '1 hour',
		ends_at = ends_at - interval '1 hour' WHERE id = $1`, o2.Id); err != nil {
		t.Fatal(err)
	}
	ro, _ = bob.ListRepoEmergencyOverridesWithResponse(ctx, "acme", "widgets")
	if len(ro.JSON200.Items) != 0 {
		t.Fatalf("ran out, still active: %s", ro.Body)
	}
	start(bob, ok, 201) // and another may start
}

func contains(xs []string, x string) bool {
	for _, s := range xs {
		if s == x {
			return true
		}
	}
	return false
}

// TestEmergencyOverrideConfidential: an override names only an issue its
// starter sees; one for a confidential issue, and its reason, are seen only
// by who sees that issue (and the enterprise's readers), and its event is
// read as the issue's are. The enterprise's readers list overrides on
// repos they can't read (here, through a token that reads none).
func TestEmergencyOverrideConfidential(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// bob's token reads issues and starts overrides, but no confidential ones.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, permissions) VALUES ($1, 'token', $2, $3)`,
		fixture.Bob, fixture.Hash("bob-narrow"), append(slices.Clone(specmeta.Scopes["issues:write"]), specmeta.Scopes["overrides"]...)); err != nil {
		t.Fatal(err)
	}
	// And this one only issues: as a reader of widgets, not of overrides.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, permissions) VALUES ($1, 'token', $2, $3)`,
		fixture.Bob, fixture.Hash("bob-issues"), specmeta.Scopes["issues:write"]); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, permissions) VALUES ($1, 'token', $2, $3)`,
		fixture.Dave, fixture.Hash("dave-overrides"), specmeta.Scopes["overrides"]); err != nil {
		t.Fatal(err)
	}
	alice, bob, dave := h.as(fixture.TokenAlice), h.as("bob-narrow"), h.as("dave-overrides")
	hole, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "A hole", Confidential: ptr(true)})
	want(t, "a confidential issue", hole, err, 201)
	plain, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "An outage"})
	want(t, "an ordinary one", plain, err, 201)
	g, err := bob.GetIssueWithResponse(ctx, "acme", "widgets", hole.JSON201.Number, nil)
	want(t, "bob can't see the hole", g, err, 404)

	// Both are the enterprise's owners: bob's token keeps him from the
	// hole, and dave's reads overrides and no repo.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
		SELECT $1, p, r.id FROM roles r, unnest($2::uuid[]) p WHERE r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner'
		ON CONFLICT (enterprise_id, principal_id) DO UPDATE SET role_id = excluded.role_id`,
		fixture.EnterpriseAcme, []string{fixture.Bob, fixture.Dave}); err != nil {
		t.Fatal(err)
	}

	reason := "The hole is being exploited right now; patching it"
	body := func(n int64) client.StartEmergencyOverride {
		return client.StartEmergencyOverride{Repo: "acme/widgets", IssueNumber: n, Reason: reason}
	}
	r, err := bob.StartEmergencyOverrideWithResponse(ctx, "acme", body(hole.JSON201.Number))
	want(t, "bob names the hole", r, err, 404)
	r, err = bob.StartEmergencyOverrideWithResponse(ctx, "acme", body(plain.JSON201.Number))
	want(t, "bob names the outage", r, err, 201)
	r, err = alice.StartEmergencyOverrideWithResponse(ctx, "acme", body(hole.JSON201.Number))
	want(t, "alice names the hole", r, err, 201)
	var perm string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT perm FROM events WHERE type = 'override.started' AND actor_id = $1`,
		fixture.Alice).Scan(&perm); err != nil || perm != "repo.issues.confidential.read" {
		t.Fatalf("the event's perm %q %v", perm, err)
	}

	// bob, as a reader of widgets who can't see the hole, sees his own, not alice's.
	ro, err := h.as("bob-issues").ListRepoEmergencyOverridesWithResponse(ctx, "acme", "widgets")
	want(t, "bob lists widgets'", ro, err, 200)
	if len(ro.JSON200.Items) != 1 || ro.JSON200.Items[0].Holder != "bob" {
		t.Fatalf("bob sees %s", ro.Body)
	}
	// dave's token, which reads no repo, lists both.
	all, err := dave.ListEmergencyOverridesWithResponse(ctx, "acme", nil)
	want(t, "dave lists", all, err, 200)
	if len(all.JSON200.Items) != 2 {
		t.Fatalf("dave sees %s", all.Body)
	}
	for _, o := range all.JSON200.Items {
		if o.Repo != "acme/widgets" || o.IssueNumber == 0 {
			t.Fatalf("dave sees %+v", o)
		}
	}
}
