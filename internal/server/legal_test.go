package server_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/purge"
)

func TestLegalHolds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)

	for _, c := range []struct {
		who, token string
		want       int
	}{{"a member", fixture.TokenDave, 403}, {"an agent", fixture.TokenAgentBob, 403}, {"another enterprise", fixture.TokenCarol, 404}} {
		r, err := h.as(c.token).CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeEnterprise, Reason: "x"})
		want(t, c.who+" places a hold", r, err, c.want)
		l, err := h.as(c.token).ListLegalHoldsWithResponse(ctx, "acme", nil)
		want(t, c.who+" lists holds", l, err, c.want)
	}
	for _, c := range []struct {
		what string
		body client.CreateLegalHold
		want int
	}{
		{"no reason", client.CreateLegalHold{Scope: client.LegalHoldScopeEnterprise}, 400},
		{"an enterprise hold naming an org", client.CreateLegalHold{Scope: client.LegalHoldScopeEnterprise, Org: ptr("acme"), Reason: "x"}, 400},
		{"an org hold with no org", client.CreateLegalHold{Scope: client.LegalHoldScopeOrg, Reason: "x"}, 400},
		{"a repo hold with no repo", client.CreateLegalHold{Scope: client.LegalHoldScopeRepo, Org: ptr("acme"), Reason: "x"}, 400},
		{"an unknown org", client.CreateLegalHold{Scope: client.LegalHoldScopeOrg, Org: ptr("nope"), Reason: "x"}, 404},
		{"a repo the org never had", client.CreateLegalHold{Scope: client.LegalHoldScopeRepo, Org: ptr("acme"), Repo: ptr("nope"), Reason: "x"}, 404},
	} {
		r, err := alice.CreateLegalHoldWithResponse(ctx, "acme", c.body)
		want(t, c.what, r, err, c.want)
	}

	r, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeRepo, Org: ptr("acme"),
		Repo: ptr("Widgets"), Reason: "Matter 2026-17"})
	want(t, "hold acme/widgets", r, err, 201)
	hold := r.JSON201
	if hold.Scope != client.LegalHoldScopeRepo || hold.Org == nil || *hold.Org != "acme" || hold.CreatedBy != "alice" || hold.ReleasedAt != nil {
		t.Fatalf("hold %+v", hold)
	}
	if a := h.srv.Last(t); a.Event != "legal.hold.placed" || a.Resource != "legal_hold:"+hold.Id.String() {
		t.Fatalf("audit %+v", a)
	}
	r, err = alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeOrg, Org: ptr("acme"), Reason: "Matter 2026-18"})
	want(t, "hold acme", r, err, 201)

	rel, err := alice.ReleaseLegalHoldWithResponse(ctx, "acme", hold.Id)
	want(t, "release", rel, err, 200)
	if rel.JSON200.ReleasedAt == nil || rel.JSON200.ReleasedBy == nil || *rel.JSON200.ReleasedBy != "alice" {
		t.Fatalf("released %+v", rel.JSON200)
	}
	rel, err = alice.ReleaseLegalHoldWithResponse(ctx, "acme", hold.Id)
	want(t, "release again", rel, err, 409)
	rel, err = h.as(fixture.TokenDave).ReleaseLegalHoldWithResponse(ctx, "acme", hold.Id)
	want(t, "a member releases", rel, err, 403)
	g, err := alice.GetLegalHoldWithResponse(ctx, "acme", uuid.New())
	want(t, "an unknown hold", g, err, 404)

	active := client.ListLegalHoldsParamsStateActive
	l, err := alice.ListLegalHoldsWithResponse(ctx, "acme", &client.ListLegalHoldsParams{State: &active})
	want(t, "active holds", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Scope != client.LegalHoldScopeOrg {
		t.Fatalf("active %+v", l.JSON200.Items)
	}
	l, err = alice.ListLegalHoldsWithResponse(ctx, "acme", nil)
	want(t, "all holds", l, err, 200)
	if len(l.JSON200.Items) != 2 {
		t.Fatalf("all %+v", l.JSON200.Items)
	}

	// Nothing changes or deletes a hold, not even the database's owner.
	if _, err := h.srv.DB.Super.Exec(ctx, `DELETE FROM legal_holds`); err == nil {
		t.Fatal("deleted a hold")
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE legal_holds SET reason = 'x'`); err == nil {
		t.Fatal("changed a hold")
	}
}

func TestRetention(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	g, err := alice.GetRetentionWithResponse(ctx, "acme")
	want(t, "get", g, err, 200)
	if g.JSON200.DeletedRetentionDays != 90 {
		t.Fatalf("retention %+v", g.JSON200)
	}
	u, err := alice.UpdateRetentionWithResponse(ctx, "acme", client.UpdateRetention{DeletedRetentionDays: 6})
	want(t, "too short", u, err, 400)
	u, err = h.as(fixture.TokenDave).UpdateRetentionWithResponse(ctx, "acme", client.UpdateRetention{DeletedRetentionDays: 30})
	want(t, "a member sets it", u, err, 403)
	u, err = alice.UpdateRetentionWithResponse(ctx, "acme", client.UpdateRetention{DeletedRetentionDays: 30})
	want(t, "set", u, err, 200)
	if a := h.srv.Last(t); a.Event != "retention.updated" {
		t.Fatalf("audit %+v", a)
	}
}

// gitPurges records what the purge worker erased from gitdb.
type gitPurges struct {
	mu         sync.Mutex
	ids, users []int64
	orgs       []string
}

func (g *gitPurges) PurgeRepo(_ context.Context, id int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ids = append(g.ids, id)
	return nil
}

func (g *gitPurges) EraseUser(_ context.Context, id int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.users = append(g.users, id)
	return nil
}

func (g *gitPurges) EraseOrg(_ context.Context, org string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.orgs = append(g.orgs, org)
	return nil
}

func TestPurge(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	super := h.srv.DB.Super
	if _, err := super.Exec(ctx, `UPDATE repos SET gitdb_id = 41 WHERE name = 'widgets'; UPDATE repos SET gitdb_id = 42 WHERE name = 'site'`); err != nil {
		t.Fatal(err)
	}
	clock := fixture.Now
	git := &gitPurges{}
	w := purge.New(h.srv.DB.App, git, func() time.Time { return clock })
	run := func(what string, want int) {
		t.Helper()
		n, err := w.Purge(ctx)
		if err != nil || n != want {
			t.Fatalf("%s: purged %d (%v), want %d", what, n, err, want)
		}
	}

	// A deleted branch's restore point goes with retention too.
	cb, err := alice.CreateBranchWithResponse(ctx, "acme", "handbook", client.CreateBranch{Name: "draft", From: "main"})
	want(t, "create a branch", cb, err, 201)
	db, err := alice.DeleteBranchWithResponse(ctx, "acme", "handbook", "draft", &client.DeleteBranchParams{})
	want(t, "delete it", db, err, 204)
	restorePoints := func() (n int) {
		t.Helper()
		if err := super.QueryRow(ctx, `SELECT count(*) FROM deleted_branches`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// widgets is held by name, then renamed and deleted; site is deleted.
	r, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeRepo, Org: ptr("acme"),
		Repo: ptr("widgets"), Reason: "Matter"})
	want(t, "hold widgets", r, err, 201)
	hold := r.JSON201.Id
	u, err := alice.UpdateRepositoryWithResponse(ctx, "acme", "widgets", &client.UpdateRepositoryParams{IfMatch: ptr(client.IfMatchParam(`"v1"`))},
		client.UpdateRepository{Name: ptr("gadgets")})
	want(t, "rename widgets", u, err, 200)
	for _, n := range []string{"gadgets", "site"} {
		d, err := alice.DeleteRepositoryWithResponse(ctx, "acme", n)
		want(t, "delete "+n, d, err, 204)
	}
	run("within retention", 0)

	clock = fixture.Now.Add(91 * 24 * time.Hour)
	// An enterprise hold keeps both.
	e, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeEnterprise, Reason: "Audit"})
	want(t, "hold the enterprise", e, err, 201)
	run("under an enterprise hold", 0)
	rel, err := alice.ReleaseLegalHoldWithResponse(ctx, "acme", e.JSON201.Id)
	want(t, "release it", rel, err, 200)

	if restorePoints() != 1 {
		t.Fatal("a branch restore point went within retention")
	}
	run("past retention", 1)
	if restorePoints() != 0 {
		t.Fatal("a branch restore point outlived retention")
	}
	if !slices.Equal(git.ids, []int64{42}) {
		t.Fatalf("gitdb purged %v", git.ids)
	}
	res, err := alice.RestoreRepositoryWithResponse(ctx, "acme", "site")
	want(t, "restore a purged repo", res, err, 404)
	if a := h.srv.Last(t); a.Event != "repo.purged" || a.Resource != "repo:acme/site" || a.ActorKind != "system" {
		t.Fatalf("audit %+v", a)
	}

	rel, err = alice.ReleaseLegalHoldWithResponse(ctx, "acme", hold)
	want(t, "release widgets", rel, err, 200)
	run("released", 1)
	if !slices.Equal(git.ids, []int64{42, 41}) {
		t.Fatalf("gitdb purged %v", git.ids)
	}

	// An org's hold follows a repo it transferred away.
	other := uuid.NewString()
	if _, err := super.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org) VALUES ($1, $2, 'acme-labs', '', 'acme-labs')`,
		other, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `UPDATE repos SET org_id = $1, deleted_at = $3 WHERE id = $2`, other, fixture.RepoHandbook, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `INSERT INTO repo_transfers (enterprise_id, repo_id, repo_name, from_org, to_org, offered_by, state, created_at, expires_at)
		VALUES ($1, $2, 'handbook', $3, $4, $5, 'completed', $6, $6)`,
		fixture.EnterpriseAcme, fixture.RepoHandbook, fixture.OrgAcme, other, fixture.Alice, fixture.Now); err != nil {
		t.Fatal(err)
	}
	o, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeOrg, Org: ptr("acme"), Reason: "Matter"})
	want(t, "hold acme", o, err, 201)
	run("a transferred repo under its old org's hold", 0)
	rel, err = alice.ReleaseLegalHoldWithResponse(ctx, "acme", o.JSON201.Id)
	want(t, "release acme", rel, err, 200)
	run("its hold released", 1)
}
