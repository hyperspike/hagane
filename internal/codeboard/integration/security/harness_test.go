// Package security holds the adversarial test suite: each test tries to
// break tenant isolation between Hagane repos and orgs against real
// PostgreSQL, running code under test as the production database roles.
// Set TEST_DATABASE_URL (see internal/testdb).
package security

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// world is the adversarial fixture, testdb's repos:
//
//	acme (org)                      globex (org, another tenant)
//	├── platform                    └── vault
//	│   ├── payments
//	│   └── billing
//	└── data
//	    └── warehouse
//
// Principals hold the narrowest grants that make each attack meaningful,
// as Hagane would grant them.
type world struct {
	t  *testing.T
	db *testdb.DB

	owner          access.Caller // maintainer, cascading on acme
	orgOnly        access.Caller // reader on acme, not cascading
	teamReader     access.Caller // reader on platform, not cascading
	teamMaintainer access.Caller // maintainer on platform, not cascading
	paymentsReader access.Caller
	paymentsWriter access.Caller
	paymentsMaint  access.Caller // maintainer on payments only
	billingWriter  access.Caller
	dataCascade    access.Caller // writer on data, cascading
	globexOwner    access.Caller // maintainer on globex, cascading
	agent          access.Caller // agent principal, maintainer on payments
	nobody         access.Caller // no grants
	// scopes are the fixture's repos by path.
	scopes map[string]access.Repo
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, db: testdb.NewDB(t), scopes: map[string]access.Repo{}}
	for _, path := range []string{"acme", "acme/platform", "acme/platform/payments", "acme/platform/billing",
		"acme/data", "acme/data/warehouse", "globex", "globex/vault"} {
		w.scopes[path] = testdb.Repo(path)
	}
	w.owner = testdb.Member("Owner", "acme", testdb.Maintainer, true)
	w.globexOwner = testdb.Member("Globex owner", "globex", testdb.Maintainer, true)
	w.orgOnly = testdb.Member("Org-only reader", "acme", testdb.Reader, false)
	w.teamReader = testdb.Member("Team reader", "acme/platform", testdb.Reader, false)
	w.teamMaintainer = testdb.Member("Team maintainer", "acme/platform", testdb.Maintainer, false)
	w.paymentsReader = testdb.Member("Payments reader", "acme/platform/payments", testdb.Reader, false)
	w.paymentsWriter = testdb.Member("Payments writer", "acme/platform/payments", testdb.Writer, false)
	w.paymentsMaint = testdb.Member("Payments maintainer", "acme/platform/payments", testdb.Maintainer, false)
	w.billingWriter = testdb.Member("Billing writer", "acme/platform/billing", testdb.Writer, false)
	w.dataCascade = testdb.Member("Data writer", "acme/data", testdb.Writer, true)
	w.agent = testdb.Grant(testdb.Caller("CI agent", "agent"), "acme/platform/payments", testdb.Maintainer, false)
	w.nobody = testdb.Caller("Nobody", "human")
	return w
}

// member is a principal with one grant.
func (w *world) member(name, scope string, role testdb.Role, cascade bool) access.Caller {
	return testdb.Member(name, scope, role, cascade)
}

func is(err, target error) bool { return errors.Is(err, target) }

func errorsAs[T error](err error, target *T) bool { return errors.As(err, target) }

// asApp runs fn as raw SQL on the app role with p's identity and grants
// set as Hagane sets them, then rolls back: an attacker who can run
// arbitrary SQL under a fixed identity.
func (w *world) asApp(p access.Caller, fn func(tx pgx.Tx) error) error {
	ctx := context.Background()
	var out error
	err := postgres.WithActorTx(ctx, w.db.App, p.Actor(), func(tx postgres.Tx) error {
		out = fn(tx.Tx)
		return errRollback
	})
	if err != nil && !errors.Is(err, errRollback) {
		w.t.Fatal(err)
	}
	return out
}

var errRollback = errors.New("rolled back")

// count runs a count query as the app role with p's identity.
func (w *world) count(p access.Caller, sql string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.asApp(p, func(tx pgx.Tx) error { return tx.QueryRow(context.Background(), sql, args...).Scan(&n) }); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
	return n
}
