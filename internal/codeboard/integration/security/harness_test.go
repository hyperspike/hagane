// Package security holds the adversarial test suite: each test tries to
// break tenant isolation, the scope hierarchy, the review workflow or the
// authentication boundary against real PostgreSQL, running code under test
// as the production database roles. Set TEST_DATABASE_URL (see
// internal/testdb).
package security

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// world is the adversarial fixture:
//
//	acme (org)                      globex (org, another tenant)
//	├── platform (team)             └── vault (project)
//	│   ├── payments (project)
//	│   └── billing (project)
//	└── data (team)
//	    └── warehouse (project)
//
// Every scope holds one memory; principals hold the narrowest grants that
// make each attack meaningful.
type world struct {
	t     *testing.T
	db    *testdb.DB
	svc   *memory.Service // app role
	admin *memory.Service // operator

	owner          memory.Principal // maintainer, cascading on acme (from init)
	orgOnly        memory.Principal // reader on acme, not cascading
	teamReader     memory.Principal // reader on platform, not cascading
	teamMaintainer memory.Principal // maintainer on platform, not cascading
	paymentsReader memory.Principal
	paymentsWriter memory.Principal
	paymentsMaint  memory.Principal // maintainer on payments only
	billingWriter  memory.Principal
	dataCascade    memory.Principal // writer on data, cascading
	globexOwner    memory.Principal // maintainer on globex, cascading
	agent          memory.Principal // service principal, maintainer on payments
	nobody         memory.Principal // no grants
	mem            map[string]memory.Memory
	scopes         map[string]memory.Scope
}

func newWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	d := testdb.NewDB(t)
	w := &world{t: t, db: d, svc: memory.NewService(d.App), admin: memory.NewService(d.Admin),
		mem: map[string]memory.Memory{}, scopes: map[string]memory.Scope{}}
	w.owner = w.principal("Owner", "human")
	w.globexOwner = w.principal("Globex owner", "human")
	for _, org := range []struct {
		slug  string
		owner memory.Principal
	}{{"acme", w.owner}, {"globex", w.globexOwner}} {
		sc, err := w.admin.CreateOrganization(ctx, org.owner.ID, org.slug, org.slug)
		if err != nil {
			t.Fatal(err)
		}
		w.scopes[org.slug] = sc
		w.grant(org.slug, org.owner, memory.RoleMaintainer, true)
	}
	// Every credential acts in one organization (migration 00049).
	w.owner, w.globexOwner = w.in("acme", w.owner), w.in("globex", w.globexOwner)
	for _, s := range []struct{ parent, level, slug string }{
		{"acme", "team", "platform"}, {"acme/platform", "project", "payments"}, {"acme/platform", "project", "billing"},
		{"acme", "team", "data"}, {"acme/data", "project", "warehouse"}, {"globex", "project", "vault"},
	} {
		sc, err := w.admin.CreateScope(ctx, uuid.Nil, s.parent, s.level, s.slug, "")
		if err != nil {
			t.Fatal(err)
		}
		w.scopes[sc.Path] = sc
	}
	w.orgOnly = w.member("Org-only reader", "acme", memory.RoleReader, false)
	w.teamReader = w.member("Team reader", "acme/platform", memory.RoleReader, false)
	w.teamMaintainer = w.member("Team maintainer", "acme/platform", memory.RoleMaintainer, false)
	w.paymentsReader = w.member("Payments reader", "acme/platform/payments", memory.RoleReader, false)
	w.paymentsWriter = w.member("Payments writer", "acme/platform/payments", memory.RoleWriter, false)
	w.paymentsMaint = w.member("Payments maintainer", "acme/platform/payments", memory.RoleMaintainer, false)
	w.billingWriter = w.member("Billing writer", "acme/platform/billing", memory.RoleWriter, false)
	w.dataCascade = w.member("Data writer", "acme/data", memory.RoleWriter, true)
	w.agent = w.principal("CI agent", "service")
	w.grant("acme/platform/payments", w.agent, memory.RoleMaintainer, false)
	w.agent = w.in("acme", w.agent)
	w.nobody = w.principal("Nobody", "human")

	for path, owner := range map[string]memory.Principal{
		"acme": w.owner, "acme/platform": w.owner, "acme/platform/payments": w.owner,
		"acme/platform/billing": w.owner, "acme/data": w.owner, "acme/data/warehouse": w.owner, "globex/vault": w.globexOwner,
	} {
		m, err := w.svc.Create(ctx, owner, memory.CreateInput{Scope: path, Kind: "decision",
			Title: "decision for " + path, Content: "shared keyword zebracorn; owned by " + path})
		if err != nil {
			t.Fatalf("seed %s: %v", path, err)
		}
		w.mem[path] = m
	}
	return w
}

func (w *world) principal(name, kind string) memory.Principal {
	w.t.Helper()
	p, err := db.New(w.db.Admin).CreatePrincipal(context.Background(), db.CreatePrincipalParams{Kind: kind, DisplayName: name})
	if err != nil {
		w.t.Fatal(err)
	}
	return memory.Principal{ID: p.ID, Kind: p.Kind, DisplayName: p.DisplayName, AuthMethod: memory.AuthPAT}
}

// join makes p an active member of the organization org (operator path),
// as the People page or the operator CLI would.
func (w *world) join(org string, p memory.Principal) {
	w.t.Helper()
	if _, err := w.db.Admin.Exec(context.Background(),
		`INSERT INTO org_members (org_id, principal_id, status, source) SELECT id, $2, 'active', 'manual' FROM scopes WHERE path = $1 AND parent_id IS NULL
		 ON CONFLICT DO NOTHING`,
		org, p.ID); err != nil {
		w.t.Fatal(err)
	}
}

// in returns p acting in the organization org (a root path), as a
// credential bound to that organization would (migration 00049).
func (w *world) in(org string, p memory.Principal) memory.Principal {
	w.t.Helper()
	var id uuid.UUID
	if err := w.db.Admin.QueryRow(context.Background(), "SELECT id FROM scopes WHERE path = $1 AND parent_id IS NULL", org).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	p.OrgID = id
	return p
}

func (w *world) grant(scope string, p memory.Principal, role memory.Role, cascade bool) {
	w.t.Helper()
	if err := w.admin.AddMember(context.Background(), uuid.Nil, scope, p.ID, role, cascade); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) member(name, scope string, role memory.Role, cascade bool) memory.Principal {
	w.t.Helper()
	p := w.principal(name, "human")
	w.grant(scope, p, role, cascade)
	return w.in(strings.SplitN(scope, "/", 2)[0], p)
}

func portal(p memory.Principal) memory.Principal {
	p.AuthMethod = memory.AuthPortal
	return p
}

func is(err, target error) bool { return errors.Is(err, target) }

func errorsAs[T error](err error, target *T) bool { return errors.As(err, target) }

// asApp runs fn as raw SQL on the app role with p as the request identity
// and auth method set as a bearer-token call would set them, then rolls
// back: an attacker who can run arbitrary SQL under a fixed identity.
func (w *world) asApp(p memory.Principal, fn func(tx pgx.Tx) error) error {
	return w.asAppMethod(p, p.AuthMethod, fn)
}

func (w *world) asAppMethod(p memory.Principal, method string, fn func(tx pgx.Tx) error) error {
	ctx := context.Background()
	tx, err := w.db.App.Begin(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	principal := ""
	if p.ID != uuid.Nil {
		principal = p.ID.String()
	}
	org := ""
	if p.OrgID != uuid.Nil {
		org = p.OrgID.String()
	}
	if _, err := tx.Exec(ctx, "SELECT set_config('app.principal_id', $1, true), set_config('app.auth_method', $2, true), set_config('app.org_id', $3, true)",
		principal, method, org); err != nil {
		w.t.Fatal(err)
	}
	return fn(tx)
}

// count runs a count query as the app role with p's identity.
func (w *world) count(p memory.Principal, sql string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.asApp(p, func(tx pgx.Tx) error { return tx.QueryRow(context.Background(), sql, args...).Scan(&n) }); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
	return n
}
