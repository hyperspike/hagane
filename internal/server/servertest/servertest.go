// Package servertest builds a Hagane server for tests: a fresh PostgreSQL
// database with the fixture seeded, the fake gitdb, and the fixture clock.
package servertest

import (
	"context"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

// Fixture is a seeded server.
type Fixture struct {
	*server.Server
	Git *server.FakeGit
	DB  *pgtest.DB
}

// New seeds a fresh database and returns a server on it and the fake
// gitdb. It skips t when there is no PostgreSQL (see pgtest).
func New(t testing.TB) *Fixture {
	t.Helper()
	git := server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite, fixture.RepoHandbook)
	f := NewWith(t, git, func() time.Time { return fixture.Now })
	f.Git = git
	return f
}

// NewWith is New on another gitdb (a real one, from gitdbtest) and clock.
// The fixture's own repos exist only in the fake.
func NewWith(t testing.TB, git server.Git, now func() time.Time) *Fixture {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(context.Background(), d.Super, specmeta.Scopes); err != nil {
		t.Fatalf("servertest: seed: %v", err)
	}
	s := server.NewServer(&store.Store{Pool: d.App}, git, server.Options{Now: now})
	return &Fixture{Server: s, DB: d}
}

// Audit is the whole audit log, oldest first, read past RLS.
func (f *Fixture) Audit(t testing.TB) []server.AuditRecord {
	t.Helper()
	rows, err := db.New(f.DB.Super).ListAudit(context.Background(), db.ListAuditParams{After: 0, Lim: 10000})
	if err != nil {
		t.Fatalf("servertest: audit: %v", err)
	}
	out := make([]server.AuditRecord, len(rows))
	for i, r := range rows {
		out[i] = server.AuditRecord{Event: r.Event, Operation: r.Operation, Actor: r.ActorLogin, ActorKind: r.ActorKind,
			OnBehalfOf: r.OnBehalfLogin, Resource: r.Resource, ApprovedBy: r.ApprovedByLogin}
		if r.ApprovalID != nil {
			out[i].ApprovalID = r.ApprovalID.String()
		}
	}
	return out
}

// Last is the newest audit record.
func (f *Fixture) Last(t testing.TB) server.AuditRecord {
	t.Helper()
	a := f.Audit(t)
	if len(a) == 0 {
		t.Fatal("servertest: the audit log is empty")
	}
	return a[len(a)-1]
}
