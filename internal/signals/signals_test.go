package signals_test

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/signals/signalstest"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

var ctx = context.Background()

// fresh is a migrated signals database, migrated a second time to show a
// second migrator finds nothing to do.
func fresh(t *testing.T) (*signals.Store, *pgxpool.Pool) {
	t.Helper()
	st, super := signalstest.New(t)
	var dsn string
	if err := super.QueryRow(ctx, `SELECT current_database()`).Scan(&dsn); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(pgtest.Shared(t).SuperDSN())
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + dsn
	if _, err := signals.Migrate(ctx, u.String()); err != nil {
		t.Fatal(err)
	}
	return st, super
}

func ptr(u uuid.UUID) *uuid.UUID { return &u }

func TestInsertListAndIsolation(t *testing.T) {
	st, _ := fresh(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := st.Maintain(ctx, now, nil, nil); err != nil {
		t.Fatal(err)
	}
	e1, e2, org, who := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	batch := []signals.Signal{
		{At: now.Add(-time.Minute), EnterpriseID: e1, OrgID: ptr(org), Class: signals.GitAccess, PrincipalID: ptr(who),
			PrincipalKind: "user", SourceIP: "203.0.113.7", Detail: map[string]any{"kind": "clone", "repo": "acme/x"}},
		{At: now, EnterpriseID: e1, Class: signals.GitRefused, Outcome: signals.Refused, Detail: map[string]any{"reason": "forbidden"}},
		{At: now, EnterpriseID: e2, Class: signals.GitAccess},
	}
	if err := st.Insert(ctx, batch); err != nil {
		t.Fatal(err)
	}
	got, err := st.List(ctx, signals.Query{EnterpriseID: e1})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Class != signals.GitRefused || got[1].Detail["kind"] != "clone" || got[1].SourceIP != "203.0.113.7" {
		t.Fatalf("enterprise 1: %+v", got)
	}
	if got[1].Outcome != signals.Allowed {
		t.Fatalf("default outcome: %q", got[1].Outcome)
	}
	byOrg, err := st.List(ctx, signals.Query{EnterpriseID: e1, OrgID: ptr(org)})
	if err != nil || len(byOrg) != 1 {
		t.Fatalf("org filter: %v %+v", err, byOrg)
	}
	refused, err := st.List(ctx, signals.Query{EnterpriseID: e1, Outcome: signals.Refused, Classes: []string{signals.GitRefused}})
	if err != nil || len(refused) != 1 {
		t.Fatalf("outcome filter: %v %+v", err, refused)
	}
	// Paging: the cursor is (at, id).
	page, err := st.List(ctx, signals.Query{EnterpriseID: e1, Limit: 1})
	if err != nil || len(page) != 1 {
		t.Fatal(err, page)
	}
	next, err := st.List(ctx, signals.Query{EnterpriseID: e1, Limit: 1, BeforeAt: page[0].At, BeforeID: page[0].ID})
	if err != nil || len(next) != 1 || next[0].ID == page[0].ID {
		t.Fatalf("next page: %v %+v", err, next)
	}

	// Row-level security: a transaction that names no enterprise sees
	// nothing, and hagane_app can't update or delete.
	var n int
	if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM signals`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("unscoped read saw %d rows (%v)", n, err)
	}
	if _, err := st.Pool.Exec(ctx, `DELETE FROM signals`); err == nil {
		t.Fatal("hagane_app deleted signals")
	}
	if _, err := st.Pool.Exec(ctx, `UPDATE signals SET class = 'x.y'`); err == nil {
		t.Fatal("hagane_app updated signals")
	}
}

func TestDigestAndVerify(t *testing.T) {
	st, super := fresh(t)
	hour := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	if err := st.Maintain(ctx, hour, nil, nil); err != nil {
		t.Fatal(err)
	}
	e1, e2 := uuid.New(), uuid.New()
	var batch []signals.Signal
	for i := range 5 {
		batch = append(batch, signals.Signal{At: hour.Add(time.Duration(i) * time.Minute), EnterpriseID: e1, Class: signals.GitAccess})
	}
	// One that happened long ago, recorded now: digests go by when a row
	// was recorded.
	batch = append(batch, signals.Signal{At: hour.AddDate(0, 0, -3), EnterpriseID: e1, Class: signals.LFSDownload},
		signals.Signal{At: hour.Add(2 * time.Minute), EnterpriseID: e2, Class: signals.RegistryPull})
	if err := st.Maintain(ctx, hour.AddDate(0, 0, -3), nil, nil); err != nil {
		t.Fatal(err)
	}
	from := time.Now().Add(-time.Minute)
	if err := st.Insert(ctx, batch); err != nil {
		t.Fatal(err)
	}
	to := time.Now().Add(time.Minute)
	if none, err := st.Digests(ctx, to, to.Add(time.Hour)); err != nil || len(none) != 0 {
		t.Fatalf("a later window: %v %+v", err, none)
	}
	ds, err := st.Digests(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 2 {
		t.Fatalf("digests: %+v", ds)
	}
	var d1 signals.Digest
	for _, d := range ds {
		if d.EnterpriseID == e1 {
			d1 = d
		}
	}
	if d1.Rows != 6 || d1.Classes[signals.GitAccess] != 5 || d1.Classes[signals.LFSDownload] != 1 || len(d1.SHA256) != 64 {
		t.Fatalf("enterprise 1's digest: %+v", d1)
	}
	v, err := st.Verify(ctx, e1, from, to)
	if err != nil || v.SHA256 != d1.SHA256 || v.Rows != 6 {
		t.Fatalf("verify: %v %+v, want %s", err, v, d1.SHA256)
	}
	// Tampering, as the owner could: the digest no longer matches.
	if _, err := super.Exec(ctx, `UPDATE signals SET source_ip = '198.51.100.1'
		WHERE id = (SELECT min(id) FROM signals WHERE enterprise_id = $1)`, e1); err != nil {
		t.Fatal(err)
	}
	v, err = st.Verify(ctx, e1, from, to)
	if err != nil || v.SHA256 == d1.SHA256 {
		t.Fatalf("tampering went unseen: %v %+v", err, v)
	}
}

func TestMaintainRetention(t *testing.T) {
	st, super := fresh(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -40)
	// Partitions for the old days, as the job would have made then.
	if err := st.Maintain(ctx, old, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.Maintain(ctx, now, nil, nil); err != nil {
		t.Fatal(err)
	}
	keep, short, held := uuid.New(), uuid.New(), uuid.New()
	var batch []signals.Signal
	for _, e := range []uuid.UUID{keep, short, held} {
		batch = append(batch, signals.Signal{At: old, EnterpriseID: e, Class: signals.GitAccess},
			signals.Signal{At: now.AddDate(0, 0, -10), EnterpriseID: e, Class: signals.GitAccess},
			signals.Signal{At: now, EnterpriseID: e, Class: signals.GitAccess})
	}
	if err := st.Insert(ctx, batch); err != nil {
		t.Fatal(err)
	}
	count := func(e uuid.UUID) int {
		var n int
		if err := super.QueryRow(ctx, `SELECT count(*) FROM signals WHERE enterprise_id = $1`, e).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// keep: 90 days; short: 30 days; held: under a legal hold. With a hold
	// no partition is dropped, and the others are deleted by enterprise.
	ret := map[uuid.UUID]int{keep: 90, short: 30, held: 30}
	if err := st.Maintain(ctx, now, ret, map[uuid.UUID]bool{held: true}); err != nil {
		t.Fatal(err)
	}
	if count(keep) != 3 || count(short) != 2 || count(held) != 3 {
		t.Fatalf("with a hold: keep %d short %d held %d", count(keep), count(short), count(held))
	}
	// Without the hold, 30 days everywhere drops the old day's partition.
	if err := st.Maintain(ctx, now, map[uuid.UUID]int{keep: 30, short: 30, held: 30}, nil); err != nil {
		t.Fatal(err)
	}
	if count(keep) != 2 || count(held) != 2 {
		t.Fatalf("without: keep %d held %d", count(keep), count(held))
	}
	var parts int
	if err := super.QueryRow(ctx, `SELECT count(*) FROM pg_inherits WHERE inhparent = 'signals'::regclass
		AND inhrelid::regclass::text = 'signals_' || to_char($1::date, 'YYYYMMDD')`, old).Scan(&parts); err != nil || parts != 0 {
		t.Fatalf("the old day's partition is still there (%d, %v)", parts, err)
	}
}

func TestWriterDropsWhenFull(t *testing.T) {
	st, _ := fresh(t)
	if err := st.Maintain(ctx, time.Now(), nil, nil); err != nil {
		t.Fatal(err)
	}
	w := signals.NewWriter(st, 2)
	e := uuid.New()
	for range 5 {
		w.Record(signals.Signal{EnterpriseID: e, Class: signals.GitAccess}) // the queue holds 2
	}
	if err := w.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := st.List(ctx, signals.Query{EnterpriseID: e})
	if err != nil || len(got) != 2 {
		t.Fatalf("got %d (%v), want the 2 the queue held", len(got), err)
	}
	// A nil writer and a writer with no store record nothing, and don't panic.
	var nilw *signals.Writer
	nilw.Record(signals.Signal{})
	signals.NewWriter(nil, 1).Record(signals.Signal{})
}

func TestWriterRun(t *testing.T) {
	st, _ := fresh(t)
	if err := st.Maintain(ctx, time.Now(), nil, nil); err != nil {
		t.Fatal(err)
	}
	w := signals.NewWriter(st, 100)
	w.Flush = 10 * time.Millisecond
	e := uuid.New()
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { w.Run(rctx); close(done) }()
	for range 3 {
		w.Record(signals.Signal{EnterpriseID: e, Class: signals.ArchiveDownload})
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := st.List(ctx, signals.Query{EnterpriseID: e})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after 5s: %d rows", len(got))
		}
		time.Sleep(20 * time.Millisecond)
	}
	// What is queued when ctx ends is still written.
	w.Record(signals.Signal{EnterpriseID: e, Class: signals.ArchiveDownload})
	cancel()
	<-done
	got, err := st.List(ctx, signals.Query{EnterpriseID: e})
	if err != nil || len(got) != 4 {
		t.Fatalf("after Run ended: %d (%v)", len(got), err)
	}
}

// TestSightings: credential.use signals keep the credential's sightings,
// one per (network, ASN, user-agent family), each enterprise's its own;
// retention clears the full address and keeps the network.
func TestSightings(t *testing.T) {
	st, _ := fresh(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	e1, e2, who, cred := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	use := func(at time.Time, eid uuid.UUID, ip, network string, asn int64, ua string) signals.Signal {
		return signals.Signal{At: at, EnterpriseID: eid, Class: signals.CredentialUse, PrincipalID: ptr(who), PrincipalKind: "user",
			CredentialID: ptr(cred), SourceIP: ip, ASN: asn, Country: "NL", UserAgent: ua,
			Detail: map[string]any{"network": network, "ua_family": "git/2"}}
	}
	if err := st.Insert(ctx, []signals.Signal{
		use(now.Add(-3*time.Hour), e1, "203.0.113.7", "203.0.113.0/24", 64500, "git/2.47"),
		use(now.Add(-2*time.Hour), e1, "203.0.113.8", "203.0.113.0/24", 64500, "git/2.48"),
		use(now.Add(-time.Hour), e1, "198.51.100.1", "198.51.100.0/24", 64501, "git/2.47"),
		use(now, e2, "203.0.113.7", "203.0.113.0/24", 64500, "git/2.47"),
		{At: now, EnterpriseID: e1, Class: signals.GitAccess, CredentialID: ptr(cred), Detail: map[string]any{"network": "x"}},
	}); err != nil {
		t.Fatal(err)
	}
	// Again, in a later batch: the same sighting, seen once more.
	if err := st.Insert(ctx, []signals.Signal{use(now, e1, "203.0.113.9", "203.0.113.0/24", 64500, "git/2.49")}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Sightings(ctx, signals.SightingQuery{EnterpriseID: e1, PrincipalID: ptr(who)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("sightings %+v", got)
	}
	home, away := got[0], got[1]
	if home.Network != "203.0.113.0/24" || home.Seen != 3 || home.LastIP != "203.0.113.9" || !home.FirstSeen.Equal(now.Add(-3*time.Hour)) ||
		!home.LastSeen.Equal(now) || home.ASN != 64500 || home.UAFamily != "git/2" || home.Country != "NL" {
		t.Fatalf("home %+v", home)
	}
	if away.Network != "198.51.100.0/24" || away.Seen != 1 {
		t.Fatalf("away %+v", away)
	}
	if other, _ := st.Sightings(ctx, signals.SightingQuery{EnterpriseID: e2}); len(other) != 1 {
		t.Fatalf("e2 %+v", other)
	}

	// Past retention the address goes; under a legal hold it stays.
	if err := st.Maintain(ctx, now.AddDate(0, 0, 31), map[uuid.UUID]int{e1: 30, e2: 30}, map[uuid.UUID]bool{e2: true}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.Sightings(ctx, signals.SightingQuery{EnterpriseID: e1, CredentialID: ptr(cred)})
	if len(got) != 2 || got[0].LastIP != "" || got[0].Network != "203.0.113.0/24" {
		t.Fatalf("after retention %+v", got)
	}
	if other, _ := st.Sightings(ctx, signals.SightingQuery{EnterpriseID: e2}); len(other) != 1 || other[0].LastIP != "203.0.113.7" {
		t.Fatalf("held %+v", other)
	}
}

// TestOrgSightings: org sightings are kept apart from the enterprise's,
// one per org and place, and are never signals; retention clears their
// full address too.
func TestOrgSightings(t *testing.T) {
	t.Parallel()
	st, _ := fresh(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	eid, o1, o2, who, cred := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	org := func(at time.Time, oid uuid.UUID, ip string) signals.Signal {
		return signals.Signal{At: at, EnterpriseID: eid, OrgID: ptr(oid), Class: signals.OrgSighting, PrincipalID: ptr(who),
			PrincipalKind: "user", CredentialID: ptr(cred), SourceIP: ip, ASN: 64500, Country: "NL", City: "Amsterdam",
			Detail: map[string]any{"network": "203.0.113.0/24", "ua_family": "curl", "lat": 52.4, "lon": 4.9}}
	}
	if err := st.Insert(ctx, []signals.Signal{
		org(now.Add(-2*time.Hour), o1, "203.0.113.7"),
		org(now.Add(-time.Hour), o1, "203.0.113.8"),
		org(now, o2, "203.0.113.9"),
		{At: now, EnterpriseID: eid, Class: signals.CredentialUse, PrincipalID: ptr(who), CredentialID: ptr(cred), SourceIP: "203.0.113.9",
			Detail: map[string]any{"network": "203.0.113.0/24", "ua_family": "curl"}},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Sightings(ctx, signals.SightingQuery{EnterpriseID: eid, OrgID: ptr(o1)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Seen != 2 || got[0].LastIP != "203.0.113.8" || got[0].City != "Amsterdam" || got[0].Lat == nil ||
		!got[0].FirstSeen.Equal(now.Add(-2*time.Hour)) || got[0].PrincipalID == nil || *got[0].PrincipalID != who {
		t.Fatalf("o1 %+v", got)
	}
	if got, _ := st.Sightings(ctx, signals.SightingQuery{EnterpriseID: eid, OrgID: ptr(o2), PrincipalID: ptr(who)}); len(got) != 1 || got[0].Seen != 1 {
		t.Fatalf("o2 %+v", got)
	}
	// The enterprise's sighting is the credential.use's alone.
	if got, _ := st.Sightings(ctx, signals.SightingQuery{EnterpriseID: eid}); len(got) != 1 || got[0].Seen != 1 {
		t.Fatalf("enterprise %+v", got)
	}
	// Org sightings are not signals.
	if rows, err := st.List(ctx, signals.Query{EnterpriseID: eid}); err != nil || len(rows) != 1 || rows[0].Class != signals.CredentialUse {
		t.Fatalf("signals %+v (%v)", rows, err)
	}
	// Another enterprise reads none of them.
	if got, _ := st.Sightings(ctx, signals.SightingQuery{EnterpriseID: uuid.New(), OrgID: ptr(o1)}); len(got) != 0 {
		t.Fatalf("elsewhere %+v", got)
	}
	if err := st.Maintain(ctx, now.AddDate(0, 0, 31), map[uuid.UUID]int{eid: 30}, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = st.Sightings(ctx, signals.SightingQuery{EnterpriseID: eid, OrgID: ptr(o1)})
	if len(got) != 1 || got[0].LastIP != "" || got[0].City != "" || got[0].Lat != nil || got[0].Network != "203.0.113.0/24" {
		t.Fatalf("after retention %+v", got)
	}
}
