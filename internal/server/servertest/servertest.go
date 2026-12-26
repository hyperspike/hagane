// Package servertest builds a Hagane server for tests: a fresh PostgreSQL
// database with the fixture seeded, the fake gitdb, and the fixture clock.
package servertest

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/mail"
	"github.com/hyperspike/hagane/internal/search"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/signals/signalstest"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/spiffe"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
	"github.com/hyperspike/hagane/internal/wag"
)

// BaseURL is the test server's own URL, as references are written with it.
const BaseURL = "https://hagane.test"

// SPIFFEAudience is the aud the test server's JWT-SVIDs must name.
const SPIFFEAudience = "https://hagane.test"

// Fixture is a seeded server.
type Fixture struct {
	*server.Server
	Git *server.FakeGit
	// Graph is the fake code graph: no branch has a graph until a test
	// puts one.
	Graph *server.FakeGraph
	DB    *pgtest.DB
	// SPIFFEClient fetches SPIFFE bundles: set its Transport to reach a
	// test's bundle endpoint.
	SPIFFEClient *http.Client
	// SPIFFE is the server's verifier, for refreshing bundles.
	SPIFFE *spiffe.Verifier
	// WAG is the server's grant verifier, which fetches issuers' keys
	// with SPIFFEClient too; its audience is BaseURL.
	WAG *wag.Verifier
	// Secrets is the server's secret store: a key of the test's own.
	Secrets *secrets.KeyFile
	// Blobs keeps artifacts: a directory of the test's own.
	Blobs *blobstore.Dir
	// Mail is where its email goes.
	Mail *Mailbox
	// Handoff is where it lends gitdb credentials to import with, a
	// directory of the test's own. It may import from this machine.
	Handoff secrets.FileHandoff
	// Signals is its signals database (NewWithSignals); nil for none.
	Signals *signals.Store
	// SignalsSuper is the signals database as its owner, to tamper with.
	SignalsSuper *pgxpool.Pool
	// Results is the server's results cache, in memory, so that every test
	// reads through it (Results.Keys is what it holds).
	Results *cache.Results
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
	return newWith(t, git, now, nil, nil, nil)
}

// NewWithSignals is New with a signals database of its own, f.Signals.
func NewWithSignals(t testing.TB) *Fixture {
	t.Helper()
	git := server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite, fixture.RepoHandbook)
	sig, super := signalstest.New(t)
	f := newWith(t, git, func() time.Time { return fixture.Now }, nil, nil, sig)
	f.Git, f.Signals, f.SignalsSuper = git, sig, super
	return f
}

// NewWithIssueIndex is New with mk's index answering issue searches, made
// on the seeded database.
func NewWithIssueIndex(t testing.TB, mk func(*pgtest.DB) search.IssueIndex) *Fixture {
	t.Helper()
	git := server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite, fixture.RepoHandbook)
	f := newWith(t, git, func() time.Time { return fixture.Now }, nil, nil, nil, mk)
	f.Git = git
	return f
}

// NewWithIssueSemantic is New with sem finding issues by meaning.
func NewWithIssueSemantic(t testing.TB, sem server.IssueSemantic) *Fixture {
	t.Helper()
	git := server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite, fixture.RepoHandbook)
	f := newWith(t, git, func() time.Time { return fixture.Now }, nil, sem, nil)
	f.Git = git
	return f
}

// NewWithGraph is New with mk's code graph in place of the fake one, such
// as graphsvc over a graph database (GraphDB). f.Graph is then nil.
func NewWithGraph(t testing.TB, mk func(server.Git) server.Graph) *Fixture {
	t.Helper()
	git := server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite, fixture.RepoHandbook)
	f := newWith(t, git, func() time.Time { return fixture.Now }, mk(git), nil, nil)
	f.Git = git
	return f
}

func newWith(t testing.TB, git server.Git, now func() time.Time, graph server.Graph, sem server.IssueSemantic, sig *signals.Store,
	index ...func(*pgtest.DB) search.IssueIndex) *Fixture {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(context.Background(), d.Super, specmeta.Scopes); err != nil {
		t.Fatalf("servertest: seed: %v", err)
	}
	hc := &http.Client{Timeout: 10 * time.Second}
	v := spiffe.New(d.App, spiffe.Options{Audience: SPIFFEAudience, HTTP: hc, Now: now})
	wv := wag.New(d.App, wag.Options{Audience: BaseURL, HTTP: hc, Now: now})
	sk := secrets.RandomKey()
	bs, err := blobstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatalf("servertest: blobs: %v", err)
	}
	var fake *server.FakeGraph
	if graph == nil {
		fake = server.NewFakeGraph()
		graph = fake
	}
	var ix search.IssueIndex
	for _, mk := range index {
		ix = mk(d)
	}
	mb := &Mailbox{}
	ho := secrets.FileHandoff{Dir: t.TempDir(), Prefix: "mirrors"}
	imports := server.ImportOptions{HTTP: egress.Client(true, 10*time.Second), Handoff: ho, Insecure: true}
	rc := cache.NewMemoryResults(10000, 0)
	s := server.NewServer(&store.Store{Pool: d.App}, git, server.Options{Import: imports, Now: now, BaseURL: BaseURL, SPIFFE: v, WAG: wv, Secrets: sk, Blobs: bs, Graph: graph, Mail: mb,
		IssueSemantic: sem, IssueIndex: ix, Signals: sig, Results: rc})
	// HAGANE_TEST_AUTH_CACHE=on runs every test with the credential and
	// repo caches (C8), as a server runs by default.
	if os.Getenv("HAGANE_TEST_AUTH_CACHE") == "on" {
		actx, stop := context.WithCancel(context.Background())
		t.Cleanup(stop)
		go s.RunAuthCache(actx)
		for deadline := time.Now().Add(10 * time.Second); !s.AuthCacheLive(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("servertest: the auth cache's listener didn't connect")
			}
		}
	}
	return &Fixture{Server: s, DB: d, SPIFFEClient: hc, SPIFFE: v, WAG: wv, Secrets: sk, Blobs: bs, Graph: fake, Mail: mb, Handoff: ho, Results: rc}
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
		if len(r.Detail) > 0 {
			if err := json.Unmarshal(r.Detail, &out[i].Detail); err != nil {
				t.Fatalf("servertest: audit detail: %v", err)
			}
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

// Mailbox is a mail server that keeps what it's sent.
type Mailbox struct {
	Sent []mail.Message
	// Err, when set, is what sending answers instead.
	Err error
}

func (m *Mailbox) Send(_ context.Context, x mail.Message) error {
	if m.Err != nil {
		return m.Err
	}
	m.Sent = append(m.Sent, x)
	return nil
}

func (m *Mailbox) Close() {}

// Take is what was sent since the last Take.
func (m *Mailbox) Take() []mail.Message {
	out := m.Sent
	m.Sent = nil
	return out
}
