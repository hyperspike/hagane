package auditlog_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

var ctx = context.Background()

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

// mem is an in-memory anchor store.
type mem struct {
	mu   sync.Mutex
	objs map[string][]byte
}

func (m *mem) Put(_ context.Context, key string, body []byte, _ time.Time) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objs[key] = body
	return "mem://" + key, nil
}

func seeded(t *testing.T) *pgtest.DB {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	return d
}

func record(t *testing.T, su *pgxpool.Pool, at time.Time, event string) {
	t.Helper()
	if err := db.New(su).InsertAudit(ctx, db.InsertAuditParams{EnterpriseID: uuid.MustParse(fixture.EnterpriseAcme), At: at,
		Event: event, Operation: "test", ActorLogin: "alice", ActorKind: "user", Resource: "test:1"}); err != nil {
		t.Fatal(err)
	}
}

type verified struct {
	checked, anchors, broken, first int64
}

func verify(t *testing.T, su *pgxpool.Pool) verified {
	t.Helper()
	v, err := db.New(su).VerifyAuditLog(ctx, db.VerifyAuditLogParams{EnterpriseID: uuid.MustParse(fixture.EnterpriseAcme), FromSeq: 1})
	if err != nil {
		t.Fatal(err)
	}
	return verified{v.Checked, v.AnchorsChecked, v.BrokenAt, v.FirstSeq}
}

func TestAnchors(t *testing.T) {
	d := seeded(t)
	for _, e := range []string{"a.one", "a.two", "a.three"} {
		record(t, d.Super, fixture.Now, e)
	}
	store := &mem{objs: map[string][]byte{}}
	w := auditlog.New(d.App, auditlog.Options{Anchors: store, Now: func() time.Time { return fixture.Now.Add(time.Hour) }})
	if n, err := w.Anchor(ctx); err != nil || n != 1 {
		t.Fatalf("anchor: %d %v", n, err)
	}
	if n, err := w.Anchor(ctx); err != nil || n != 0 {
		t.Fatalf("anchor again: %d %v", n, err)
	}
	var obj struct {
		Seq  int64
		Hash string
	}
	for _, b := range store.objs {
		_ = json.Unmarshal(b, &obj)
	}
	if obj.Seq != 3 || len(obj.Hash) != 64 {
		t.Fatalf("anchor object %+v", store.objs)
	}
	if v := verify(t, d.Super); v != (verified{3, 1, 0, 1}) {
		t.Fatalf("verify %+v", v)
	}

	// Rewriting the chain from record 2 on keeps every link; the record's
	// commitment to its actor (00520) shows it, and so would the anchor.
	tx, err := d.Super.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('hagane.audit_maintenance', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DO $$
		DECLARE r audit_log; prev bytea;
		BEGIN
		  SELECT hash INTO prev FROM audit_log WHERE enterprise_id = '`+fixture.EnterpriseAcme+`' AND seq = 1;
		  FOR r IN SELECT * FROM audit_log WHERE enterprise_id = '`+fixture.EnterpriseAcme+`' AND seq >= 2 ORDER BY seq LOOP
		    IF r.seq = 2 THEN r.actor_login := 'mallory'; END IF;
		    r.prev_hash := prev;
		    r.hash := hagane_audit_hash(prev, r);
		    UPDATE audit_log SET actor_login = r.actor_login, prev_hash = r.prev_hash, hash = r.hash WHERE id = r.id;
		    prev := r.hash;
		  END LOOP;
		END $$`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if v := verify(t, d.Super); v.broken != 2 {
		t.Fatalf("verify, rewritten %+v", v)
	}
	// Nor can the anchor be changed to match.
	if _, err := d.Super.Exec(ctx, `UPDATE audit_anchors SET hash = '\x00'`); err == nil {
		t.Fatal("changed an anchor")
	}
}

type sink struct {
	mu      sync.Mutex
	lines   []map[string]any
	headers []http.Header
	status  int
	hits    int
}

func (s *sink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	s.hits++
	if s.status != 0 {
		http.Error(w, "nope", s.status)
		return
	}
	s.headers = append(s.headers, r.Header.Clone())
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		var m map[string]any
		_ = json.Unmarshal(sc.Bytes(), &m)
		s.lines = append(s.lines, m)
	}
	if sig := r.Header.Get("X-Hagane-Signature"); sig != "" && sig != auditlog.Signature("0123456789abcdef", body) {
		s.lines = append(s.lines, map[string]any{"bad_signature": sig})
	}
}

// streamKey seals the test's stream secrets.
var streamKey = secrets.RandomKey()

// stream adds a stream whose secret is 0123456789abcdef: sealed under
// streamKey, or (sealed false) stored in the clear, as before sealing.
func stream(t *testing.T, su *pgxpool.Pool, name, kind, url string, sealed bool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	secret := "0123456789abcdef"
	if sealed {
		var err error
		if secret, err = streamKey.Seal(ctx, secret, secrets.AAD("audit_streams", "secret", id.String())); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := su.Exec(ctx, `INSERT INTO audit_streams (id, enterprise_id, name, kind, url, secret, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $7)`, id, fixture.EnterpriseAcme, name, kind, url, secret, fixture.Now); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestStreamsAndRetention(t *testing.T) {
	d := seeded(t)
	su := d.Super
	for _, e := range []string{"a.one", "a.two", "a.three"} {
		record(t, su, fixture.Now, e)
	}
	hs, hec, down := &sink{}, &sink{}, &sink{status: 503}
	var clients []*httptest.Server
	for _, s := range []*sink{hs, hec, down} {
		ts := httptest.NewTLSServer(s)
		t.Cleanup(ts.Close)
		clients = append(clients, ts)
	}
	stream(t, su, "siem", "https", clients[0].URL, true)
	stream(t, su, "splunk", "splunk_hec", clients[1].URL+"/services/collector", false) // legacy plaintext
	broken := stream(t, su, "broken", "https", clients[2].URL, true)

	now := fixture.Now.Add(time.Hour)
	w := auditlog.New(d.App, auditlog.Options{Anchors: &mem{objs: map[string][]byte{}}, HTTP: clients[0].Client(),
		Batch: 2, Now: func() time.Time { return now }, Secrets: streamKey})
	if n, err := w.Deliver(ctx); err != nil || n != 4 {
		t.Fatalf("deliver: %d %v", n, err) // two records each to siem and splunk; broken fails
	}
	if n, _ := w.Deliver(ctx); n != 2 {
		t.Fatalf("deliver the rest: %d", n)
	}
	if len(hs.lines) != 3 || hs.lines[0]["event"] != "a.one" || hs.lines[2]["seq"] != float64(3) ||
		hs.lines[0]["enterprise"] != "acme" || hs.headers[0].Get("X-Hagane-Seq-Range") != "1-2" {
		t.Fatalf("https stream %+v %v", hs.lines, hs.headers)
	}
	if hec.headers[0].Get("Authorization") != "Splunk 0123456789abcdef" || hec.lines[0]["sourcetype"] != "hagane:audit" {
		t.Fatalf("splunk stream %+v %v", hec.lines, hec.headers)
	}
	var lastErr string
	var delivered int64
	if err := su.QueryRow(ctx, `SELECT last_error, delivered_seq FROM audit_streams WHERE id = $1`, broken).Scan(&lastErr, &delivered); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastErr, "503") || delivered != 0 {
		t.Fatalf("broken stream %q %d", lastErr, delivered)
	}

	// Retention removes only what is anchored and every enabled stream
	// has: the broken stream holds it back until it is disabled.
	if _, err := su.Exec(ctx, `UPDATE enterprises SET audit_retention_days = 30 WHERE id = $1`, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	now = fixture.Now.Add(40 * 24 * time.Hour)
	if rows, err := w.Prune(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("prune, unanchored: %+v %v", rows, err)
	}
	if _, err := w.Anchor(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := w.Prune(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("prune, held back: %+v %v", rows, err)
	}
	if _, err := su.Exec(ctx, `UPDATE audit_streams SET enabled = false WHERE id = $1`, broken); err != nil {
		t.Fatal(err)
	}
	// A legal hold anywhere in the enterprise keeps the whole log (00023).
	var hold string
	if err := su.QueryRow(ctx, `INSERT INTO legal_holds (enterprise_id, scope, reason, created_at) VALUES ($1, 'enterprise', 'Matter', $2)
		RETURNING id`, fixture.EnterpriseAcme, fixture.Now).Scan(&hold); err != nil {
		t.Fatal(err)
	}
	if rows, err := w.Prune(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("prune, under a legal hold: %+v %v", rows, err)
	}
	if _, err := su.Exec(ctx, `UPDATE legal_holds SET released_at = $2, released_by = $3 WHERE id = $1`, hold, fixture.Now, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	rows, err := w.Prune(ctx)
	if err != nil || len(rows) != 1 || rows[0].Through != 3 || rows[0].Removed != 3 {
		t.Fatalf("prune: %+v %v", rows, err)
	}
	var left int
	var event string
	if err := su.QueryRow(ctx, `SELECT count(*), max(event) FROM audit_log WHERE enterprise_id = $1`, fixture.EnterpriseAcme).Scan(&left, &event); err != nil {
		t.Fatal(err)
	}
	if left != 1 || event != "audit.pruned" {
		t.Fatalf("left %d %s", left, event)
	}
	if v := verify(t, su); v != (verified{1, 0, 0, 4}) {
		t.Fatalf("verify after pruning %+v", v)
	}
	if rows, _ := w.Prune(ctx); len(rows) != 0 {
		t.Fatalf("prune again: %+v", rows)
	}
}

func TestStreamClientRefusesPrivate(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(ts.Close)
	_, err := auditlog.StreamClient(false).Get(ts.URL)
	if err == nil || !strings.Contains(err.Error(), "is not a public address") {
		t.Fatalf("loopback: %v", err)
	}
	if r, err := auditlog.StreamClient(true).Get(ts.URL); err != nil {
		t.Fatalf("allowed: %v", err)
	} else {
		_ = r.Body.Close()
	}
}

// A failing stream's backoff is the row's, so a second worker (another
// replica) waits it out too; it doubles; and an owner changing the stream
// ends it.
func TestStreamBackoffShared(t *testing.T) {
	d := seeded(t)
	su := d.Super
	record(t, su, fixture.Now, "a.one")
	down := &sink{status: 503}
	ts := httptest.NewTLSServer(down)
	t.Cleanup(ts.Close)
	broken := stream(t, su, "broken", "https", ts.URL, true)

	now := fixture.Now.Add(time.Hour)
	clock := func() time.Time { return now }
	opts := auditlog.Options{HTTP: ts.Client(), Now: clock, Secrets: streamKey}
	one, two := auditlog.New(d.App, opts), auditlog.New(d.App, opts)
	hits := func() int {
		down.mu.Lock()
		defer down.mu.Unlock()
		return down.hits
	}
	retry := func() (time.Duration, time.Time) {
		var wait *time.Duration
		var after *time.Time
		if err := su.QueryRow(ctx, `SELECT retry_wait, retry_after FROM audit_streams WHERE id = $1`, broken).Scan(&wait, &after); err != nil {
			t.Fatal(err)
		}
		if wait == nil || after == nil {
			return 0, time.Time{}
		}
		return *wait, *after
	}

	if _, err := one.Deliver(ctx); err != nil || hits() != 1 {
		t.Fatalf("first delivery: %d hits, %v", hits(), err)
	}
	if w, a := retry(); w != 10*time.Second || !a.Equal(now.Add(10*time.Second)) {
		t.Fatalf("after one failure: wait %v until %v", w, a)
	}
	now = now.Add(5 * time.Second)
	if _, err := two.Deliver(ctx); err != nil || hits() != 1 {
		t.Fatalf("the other replica tried within the backoff: %d hits, %v", hits(), err)
	}
	now = now.Add(6 * time.Second)
	if _, err := two.Deliver(ctx); err != nil || hits() != 2 {
		t.Fatalf("after the backoff: %d hits, %v", hits(), err)
	}
	if w, a := retry(); w != 20*time.Second || !a.Equal(now.Add(20*time.Second)) {
		t.Fatalf("after two failures: wait %v until %v, want doubled", w, a)
	}
	// Fixed and changed by an owner: tried at once, and the wait is over.
	down.mu.Lock()
	down.status = 0
	down.mu.Unlock()
	if _, err := su.Exec(ctx, `UPDATE audit_streams SET url = $2 WHERE id = $1`, broken, ts.URL+"/"); err != nil {
		t.Fatal(err)
	}
	if w, _ := retry(); w != 0 {
		t.Fatalf("an owner's change left a wait of %v", w)
	}
	if n, err := one.Deliver(ctx); err != nil || n != 1 || hits() != 3 {
		t.Fatalf("after the change: %d delivered, %d hits, %v", n, hits(), err)
	}
}
