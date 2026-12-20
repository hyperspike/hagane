package store_test

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

var ctx = context.Background()

func seeded(t *testing.T) *store.Store {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	return &store.Store{Pool: d.App}
}

// credential finds a fixture credential's id, as authentication would.
func credential(t *testing.T, s *store.Store, secret string) store.Caller {
	t.Helper()
	row, err := s.Queries().Authenticate(ctx, db.AuthenticateParams{SecretHash: fixture.Hash(secret), At: fixture.Now})
	if err != nil {
		t.Fatalf("authenticate %s: %v", secret, err)
	}
	return store.Caller{PrincipalID: row.PrincipalID.String(), CredentialID: row.CredentialID.String()}
}

func visibleRepos(t *testing.T, s *store.Store, c store.Caller) []string {
	t.Helper()
	tx, q, err := s.Tx(ctx, c, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := q.ListOrgRepos(ctx, db.ListOrgReposParams{OrgID: uuid.MustParse(fixture.OrgAcme), Need: "repo.metadata.read", Lim: 100})
	if err != nil {
		t.Fatal(err)
	}
	// RLS alone, without the permission filter, must agree.
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM repos`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(rows) {
		t.Errorf("RLS shows %d repos, the listing %d", n, len(rows))
	}
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	return names
}

func TestRepoVisibilityUnderRLS(t *testing.T) {
	s := seeded(t)
	for _, tc := range []struct {
		who  string
		c    store.Caller
		want []string
	}{
		{"anonymous", store.Caller{}, []string{"site"}},
		{"alice (owner)", credential(t, s, fixture.TokenAlice), []string{"handbook", "site", "widgets"}},
		{"bob (write on widgets)", credential(t, s, fixture.TokenBob), []string{"handbook", "site", "widgets"}},
		{"dave (member, no role)", credential(t, s, fixture.TokenDave), []string{"handbook", "site"}},
		{"carol (other enterprise)", credential(t, s, fixture.TokenCarol), []string{"site"}},
		{"agent-bob", credential(t, s, fixture.TokenAgentBob), []string{"handbook", "site", "widgets"}},
	} {
		if got := visibleRepos(t, s, tc.c); !slices.Equal(got, tc.want) {
			t.Errorf("%s sees %v, want %v", tc.who, got, tc.want)
		}
	}
}

func perms(t *testing.T, s *store.Store, c store.Caller, repo string) (effective, held []string) {
	t.Helper()
	tx, q, err := s.Tx(ctx, c, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	id := uuid.MustParse(repo)
	row, err := q.AuthorizeRepo(ctx, db.AuthorizeRepoParams{ID: &id})
	if err != nil {
		t.Fatal(err)
	}
	return row.Effective, row.Held
}

func TestPermissionFunction(t *testing.T) {
	s := seeded(t)
	has := func(ps []string, p string) bool { return slices.Contains(ps, p) }

	// An agent granted admin, acting for a writer, gets write only.
	eff, _ := perms(t, s, credential(t, s, fixture.TokenAgentBob), fixture.RepoWidgets)
	if !has(eff, "repo.branches.write") || has(eff, "repo.settings.write") {
		t.Errorf("agent-bob on widgets: %v", eff)
	}
	// A read-only token narrows bob; held still shows what bob could do.
	eff, held := perms(t, s, credential(t, s, fixture.TokenBobReadOnly), fixture.RepoWidgets)
	if has(eff, "repo.branches.write") || !has(eff, "repo.contents.read") || !has(held, "repo.branches.write") {
		t.Errorf("bob read-only token: effective %v held %v", eff, held)
	}
	// A widgets-only token has, on handbook, only what visibility gives.
	eff, _ = perms(t, s, credential(t, s, fixture.TokenAliceWidgetsOnly), fixture.RepoHandbook)
	if has(eff, "repo.branches.write") || !has(eff, "repo.contents.read") {
		t.Errorf("alice widgets-only on handbook: %v", eff)
	}
	eff, _ = perms(t, s, credential(t, s, fixture.TokenAliceWidgetsOnly), fixture.RepoWidgets)
	if !has(eff, "repo.branches.write") || has(eff, "repo.delete") {
		t.Errorf("alice widgets-only on widgets: %v", eff)
	}
	// An owner is admin through the org role.
	if eff, _ := perms(t, s, credential(t, s, fixture.TokenAlice), fixture.RepoWidgets); !has(eff, "repo.delete") {
		t.Errorf("alice on widgets: %v", eff)
	}
}

func TestCollaboratorNeedsOrgMembership(t *testing.T) {
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	s := &store.Store{Pool: d.App}
	bob := credential(t, s, fixture.TokenBob)
	if _, err := d.Super.Exec(ctx, `DELETE FROM org_members WHERE principal_id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	// Bob keeps his widgets grant but left the org, so widgets (private) and
	// handbook (internal, still his enterprise) differ.
	if got := visibleRepos(t, s, bob); !slices.Equal(got, []string{"handbook", "site"}) {
		t.Errorf("bob outside the org sees %v", got)
	}
}

func TestAppCannotRewriteAudit(t *testing.T) {
	s := seeded(t)
	tx, q, err := s.Tx(ctx, credential(t, s, fixture.TokenAlice), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := q.InsertAudit(ctx, db.InsertAuditParams{EnterpriseID: uuid.MustParse(fixture.EnterpriseAcme), At: fixture.Now,
		Event: "test.event", Operation: "test"}); err != nil {
		t.Fatal(err)
	}
	// Another enterprise's log is refused by the policy.
	if _, err := tx.Exec(ctx, `SAVEPOINT a`); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertAudit(ctx, db.InsertAuditParams{EnterpriseID: uuid.MustParse(fixture.EnterpriseOther), At: fixture.Now,
		Event: "test.event", Operation: "test"}); err == nil {
		t.Error("inserted an audit record into another enterprise")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT a`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE audit_log SET event = 'x' WHERE true`); err == nil {
		t.Error("hagane_app updated the audit log")
	}
}

// Users and orgs share one namespace, case-insensitively.
func TestOneNamespace(t *testing.T) {
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	_, err := d.Super.Exec(ctx, `INSERT INTO principals (id, enterprise_id, login, kind) VALUES (gen_random_uuid(), $1, 'ACME', 'user')`,
		fixture.EnterpriseAcme)
	if !store.IsUniqueViolation(err, "namespaces_pkey") {
		t.Errorf("a user named like an org: %v", err)
	}
	_, err = d.Super.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, gitdb_org) VALUES (gen_random_uuid(), $1, 'Alice', 'alice')`,
		fixture.EnterpriseAcme)
	if !store.IsUniqueViolation(err, "namespaces_pkey") {
		t.Errorf("an org named like a user: %v", err)
	}
	// A rename frees the old name and claims the new one.
	if _, err := d.Super.Exec(ctx, `UPDATE principals SET login = 'dave2' WHERE login = 'dave'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, gitdb_org) VALUES (gen_random_uuid(), $1, 'dave', 'dave')`,
		fixture.EnterpriseAcme); err != nil {
		t.Errorf("the freed name: %v", err)
	}
}
