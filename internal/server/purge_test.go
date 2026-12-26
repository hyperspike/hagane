package server_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/purge"
)

func TestPurgeUsers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	super := h.srv.DB.Super
	clock := fixture.Now
	git := &gitPurges{}
	w := purge.New(h.srv.DB.App, git, func() time.Time { return clock })
	run := func(what string, want purge.Counts) {
		t.Helper()
		c, err := w.PurgeAll(ctx)
		if err != nil || c != want {
			t.Fatalf("%s: purged %+v (%v), want %+v", what, c, err, want)
		}
	}

	// dave is deprovisioned, as SCIM does it.
	if _, err := super.Exec(ctx, `UPDATE principals SET deleted_at = $2, gitdb_id = 61 WHERE id = $1`, fixture.Dave, fixture.Now); err != nil {
		t.Fatal(err)
	}
	r, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeUser, User: ptr("dave"), Reason: "Matter"})
	want(t, "hold dave", r, err, 201)
	if r.JSON201.User == nil || *r.JSON201.User != "dave" {
		t.Fatalf("hold %+v", r.JSON201)
	}
	nr, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeUser, User: ptr("nobody"), Reason: "x"})
	want(t, "hold nobody", nr, err, 404)
	nr, err = alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeUser, User: ptr("carol"), Reason: "x"})
	want(t, "hold another enterprise's user", nr, err, 404)

	run("within retention", purge.Counts{})
	clock = fixture.Now.Add(91 * 24 * time.Hour)
	run("held", purge.Counts{})
	rel, err := alice.ReleaseLegalHoldWithResponse(ctx, "acme", r.JSON201.Id)
	want(t, "release", rel, err, 200)
	run("released", purge.Counts{Principals: 1})
	if !slices.Equal(git.users, []int64{61}) {
		t.Fatalf("gitdb erased %v", git.users)
	}

	var login, display string
	var creds, members int
	if err := super.QueryRow(ctx, `SELECT login, display_name,
		(SELECT count(*) FROM credentials WHERE principal_id = $1), (SELECT count(*) FROM org_members WHERE principal_id = $1)
		FROM principals WHERE id = $1`, fixture.Dave).Scan(&login, &display, &creds, &members); err != nil {
		t.Fatal(err)
	}
	if login != "deleted-"+fixture.Dave || display != "" || creds != 0 || members != 0 {
		t.Fatalf("tombstone %q %q creds %d members %d", login, display, creds, members)
	}
	if a := h.srv.Last(t); a.Event != "principal.purged" || a.Resource != "principal:"+fixture.Dave {
		t.Fatalf("audit %+v", a)
	}
	// The released hold still names whom it held.
	g, err := alice.GetLegalHoldWithResponse(ctx, "acme", r.JSON201.Id)
	want(t, "the hold", g, err, 200)
	// The login is free.
	if _, err := super.Exec(ctx, `INSERT INTO principals (id, enterprise_id, login, kind) VALUES ($1, $2, 'dave', 'user')`,
		uuid.NewString(), fixture.EnterpriseAcme); err != nil {
		t.Fatalf("reuse the login: %v", err)
	}
	run("again", purge.Counts{})
}

func TestDeleteAndPurgeOrg(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	super := h.srv.DB.Super
	labs, repo := uuid.NewString(), uuid.NewString()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org) VALUES ($1, $2, 'labs', 'Labs', 'labs')`, []any{labs, fixture.EnterpriseAcme}},
		{`INSERT INTO org_members (org_id, principal_id, role_id) SELECT $1, $2, r.id FROM roles r
			WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'owner'`, []any{labs, fixture.Alice}},
		{`INSERT INTO org_members (org_id, principal_id, role_id) SELECT $1, $2, r.id FROM roles r
			WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'member'`, []any{labs, fixture.Bob}},
		{`INSERT INTO repos (id, enterprise_id, org_id, name, visibility, default_branch, object_format, created_at, updated_at, gitdb_id)
			VALUES ($1, $2, $3, 'lab', 'private', 'main', 'sha1', $4, $4, 51)`, []any{repo, fixture.EnterpriseAcme, labs, fixture.Now}},
	} {
		if _, err := super.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	b, err := alice.CreateBotWithResponse(ctx, "labs", client.CreateBot{Login: "lab-bot"})
	want(t, "a bot in labs", b, err, 201)
	tr, err := alice.CreateBotTokenWithResponse(ctx, "labs", "lab-bot", client.CreateWorkloadToken{})
	want(t, "its token", tr, err, 201)
	bot := tr.JSON201.Token

	for _, c := range []struct {
		who, token string
		want       int
	}{{"a member", fixture.TokenBob, 403}, {"an agent", fixture.TokenAgentBob, 403}, {"another enterprise", fixture.TokenCarol, 403}} {
		d, err := h.as(c.token).DeleteOrganizationWithResponse(ctx, "labs")
		want(t, c.who+" deletes labs", d, err, c.want)
	}
	d, err := alice.DeleteOrganizationWithResponse(ctx, "labs")
	want(t, "delete labs", d, err, 204)
	if a := h.srv.Last(t); a.Event != "org.deleted" {
		t.Fatalf("audit %+v", a)
	}
	if n := auditOrgCount(t, h, "org.deleted", "labs"); n != 1 {
		t.Fatalf("org.deleted records under labs: %d", n)
	}
	gone := func(what string) {
		t.Helper()
		l, err := alice.ListOrgRepositoriesWithResponse(ctx, "labs", nil)
		want(t, what+": list labs' repos", l, err, 404)
		rr, err := alice.RestoreRepositoryWithResponse(ctx, "labs", "lab")
		want(t, what+": restore its repo alone", rr, err, 404)
		m, err := h.as(bot).GetOrgMemberWithResponse(ctx, "acme", "alice")
		want(t, what+": the bot's token", m, err, 401)
	}
	gone("deleted")

	dl, err := h.as(fixture.TokenBob).ListDeletedOrgsWithResponse(ctx, "acme")
	want(t, "a member lists deleted orgs", dl, err, 403)
	dl, err = alice.ListDeletedOrgsWithResponse(ctx, "acme")
	want(t, "list deleted orgs", dl, err, 200)
	if len(dl.JSON200.Items) != 1 || dl.JSON200.Items[0].Login != "labs" || dl.JSON200.Items[0].Repos != 1 ||
		!dl.JSON200.Items[0].PurgeAfter.Equal(fixture.Now.Add(90*24*time.Hour)) {
		t.Fatalf("deleted orgs %+v", dl.JSON200.Items)
	}

	rs, err := alice.RestoreOrganizationWithResponse(ctx, "acme", "labs")
	want(t, "restore labs", rs, err, 204)
	if a := h.srv.Last(t); a.Event != "org.restored" {
		t.Fatalf("audit %+v", a)
	}
	if n := auditOrgCount(t, h, "org.restored", "labs"); n != 1 {
		t.Fatalf("org.restored records under labs: %d", n)
	}
	gr, err := alice.GetRepositoryWithResponse(ctx, "labs", "lab")
	want(t, "its repo is back", gr, err, 200)
	bg, err := alice.GetBotWithResponse(ctx, "labs", "lab-bot")
	want(t, "its bot is back", bg, err, 200)
	m, err := h.as(bot).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "the bot's old token stays revoked", m, err, 401)
	rs, err = alice.RestoreOrganizationWithResponse(ctx, "acme", "labs")
	want(t, "restore a live org", rs, err, 404)

	d, err = alice.DeleteOrganizationWithResponse(ctx, "labs")
	want(t, "delete labs again", d, err, 204)
	h.srv.Advance(91 * 24 * time.Hour)
	rs, err = alice.RestoreOrganizationWithResponse(ctx, "acme", "labs")
	want(t, "restore past retention", rs, err, 409)

	clock := fixture.Now.Add(91 * 24 * time.Hour)
	git := &gitPurges{}
	w := purge.New(h.srv.DB.App, git, func() time.Time { return clock })
	o, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeOrg, Org: ptr("labs"), Reason: "Matter"})
	want(t, "hold labs", o, err, 201)
	if c, err := w.PurgeAll(ctx); err != nil || c != (purge.Counts{}) {
		t.Fatalf("held: %+v %v", c, err)
	}
	rel, err := alice.ReleaseLegalHoldWithResponse(ctx, "acme", o.JSON201.Id)
	want(t, "release labs", rel, err, 200)
	if c, err := w.PurgeAll(ctx); err != nil || c != (purge.Counts{Repos: 1, Principals: 1, Orgs: 1}) {
		t.Fatalf("purge: %+v %v", c, err)
	}
	if !slices.Equal(git.ids, []int64{51}) || !slices.Equal(git.orgs, []string{"labs"}) {
		t.Fatalf("gitdb: repos %v orgs %v", git.ids, git.orgs)
	}
	var login string
	var teams, members int
	if err := super.QueryRow(ctx, `SELECT login, (SELECT count(*) FROM teams WHERE org_id = $1), (SELECT count(*) FROM org_members WHERE org_id = $1)
		FROM orgs WHERE id = $1`, labs).Scan(&login, &teams, &members); err != nil {
		t.Fatal(err)
	}
	if login != "deleted-org-"+labs || teams != 0 || members != 0 {
		t.Fatalf("tombstone %q teams %d members %d", login, teams, members)
	}
	if a := h.srv.Last(t); a.Event != "org.purged" || a.Resource != "org:labs" {
		t.Fatalf("audit %+v", a)
	}
	dl, err = alice.ListDeletedOrgsWithResponse(ctx, "acme")
	want(t, "list deleted orgs", dl, err, 200)
	if len(dl.JSON200.Items) != 0 {
		t.Fatalf("deleted orgs %+v", dl.JSON200.Items)
	}
	// Its name is free.
	if _, err := super.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, gitdb_org) VALUES ($1, $2, 'labs', 'labs')`,
		uuid.NewString(), fixture.EnterpriseAcme); err != nil {
		t.Fatalf("reuse the name: %v", err)
	}
}

// auditOrgCount counts records of event about org (by its org_id), as the
// audit log's org filter finds them.
func auditOrgCount(t *testing.T, h *harness, event, org string) int {
	t.Helper()
	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log a JOIN orgs o ON o.id = a.org_id
		WHERE a.event = $1 AND o.login = $2`, event, org).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
