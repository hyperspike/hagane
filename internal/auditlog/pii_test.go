package auditlog_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

var acme = uuid.MustParse(fixture.EnterpriseAcme)

var errRollback = errors.New("rollback")

// person writes a record of alice acting, approved by bob.
func person(t *testing.T, su *pgxpool.Pool, event string) {
	t.Helper()
	alice, bob := uuid.MustParse(fixture.Alice), uuid.MustParse(fixture.Bob)
	if err := db.New(su).InsertAudit(ctx, db.InsertAuditParams{EnterpriseID: acme, At: fixture.Now, Event: event,
		Operation: "test", ActorID: &alice, ActorLogin: "alice", ActorKind: "user", Resource: "test:1",
		ApprovedBy: &bob, ApprovedByLogin: "bob", SourceIp: "192.0.2.7", UserAgent: "curl/8"}); err != nil {
		t.Fatal(err)
	}
}

func rows(t *testing.T, su *pgxpool.Pool) []auditlog.Row {
	t.Helper()
	got, err := db.New(su).ExportAuditLog(ctx, db.ExportAuditLogParams{EnterpriseID: acme, FromSeq: 1, Lim: 1000})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]auditlog.Row, len(got))
	for i, r := range got {
		out[i] = auditlog.Row(r)
	}
	return out
}

func shred(t *testing.T, pool *pgxpool.Pool, subject string) db.ShredAuditSubjectRow {
	t.Helper()
	r, err := db.New(pool).ShredAuditSubject(ctx, db.ShredAuditSubjectParams{EnterpriseID: acme, Subject: uuid.MustParse(subject),
		Reason: "GDPR erasure request", Reference: "DSR-1", Operator: "ops@example.com", At: fixture.Now})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestPIICommitments: a record's people are committed to, not chained in
// the clear, and the commitments are the ones Go computes.
func TestPIICommitments(t *testing.T) {
	t.Parallel()
	d := seeded(t)
	person(t, d.Super, "pii.one")
	var canon string
	var salts, commits [][]byte
	if err := d.Super.QueryRow(ctx, `SELECT convert_from(hagane_audit_canonical(a), 'UTF8'), pii_salts, pii_commits
		FROM audit_log a WHERE event = 'pii.one'`).Scan(&canon, &salts, &commits); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(canon, `["hagane-audit-v1"`) || strings.Contains(canon, "alice") || strings.Contains(canon, "192.0.2.7") {
		t.Fatalf("canonical %s", canon)
	}
	if salts[1] != nil || commits[1] != nil {
		t.Fatalf("on behalf: salt %x commit %x", salts[1], commits[1])
	}
	if got := auditlog.Commitment(salts[0], "actor", "alice", "192.0.2.7", "curl/8"); !bytes.Equal(got, commits[0]) {
		t.Fatalf("actor commitment %x, database %x", got, commits[0])
	}
	if got := auditlog.Commitment(salts[2], "approver", "bob"); !bytes.Equal(got, commits[2]) {
		t.Fatalf("approver commitment %x, database %x", got, commits[2])
	}
	if v := verify(t, d.Super); v.broken != 0 {
		t.Fatalf("verify %+v", v)
	}
}

// TestSealRevealShred: sealing blanks the columns and Reveal reads them
// back; a shred destroys the key and the chain still verifies.
func TestSealRevealShred(t *testing.T) {
	t.Parallel()
	d := seeded(t)
	for _, e := range []string{"pii.one", "pii.two"} {
		person(t, d.Super, e)
	}
	keys := auditlog.NewKeys(auditlog.SealerWrapper(secrets.RandomKey()))
	n, err := keys.Seal(ctx, db.New(d.App), 100, fixture.Now)
	if err != nil || n < 4 {
		t.Fatalf("sealed %d roles: %v", n, err)
	}
	if n, err := keys.Seal(ctx, db.New(d.App), 100, fixture.Now); err != nil || n != 0 {
		t.Fatalf("sealed again %d: %v", n, err)
	}
	var plain int
	if err := d.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE actor_login = 'alice' OR approved_by_login = 'bob'
		OR source_ip <> ''`).Scan(&plain); err != nil || plain != 0 {
		t.Fatalf("%d records still in the clear (%v)", plain, err)
	}
	rs := rows(t, d.Super)
	rv, err := keys.Reveal(ctx, db.New(d.App), acme, rs)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range rs {
		if r.Event != "pii.one" && r.Event != "pii.two" {
			continue
		}
		if r.ActorLogin != "alice" || r.SourceIp != "192.0.2.7" || r.UserAgent != "curl/8" || r.ApprovedByLogin != "bob" {
			t.Fatalf("revealed %+v", r)
		}
		if len(rv[i].Shredded) != 0 || rv[i].Salts[0] == nil {
			t.Fatalf("revealed %+v", rv[i])
		}
	}
	if v := verify(t, d.Super); v.broken != 0 {
		t.Fatalf("verify after sealing %+v", v)
	}

	// The app's role can't shred without enterprise.audit.shred; the
	// worker (the operator) can.
	got := shred(t, d.App, fixture.Alice)
	if got.Status != "shredded" || got.Keys != 1 || got.Envelopes < 2 {
		t.Fatalf("shred %+v", got)
	}
	var wrapped *string
	if err := d.Super.QueryRow(ctx, `SELECT wrapped FROM audit_subject_keys WHERE subject_id = $1`, fixture.Alice).Scan(&wrapped); err != nil || wrapped != nil {
		t.Fatalf("alice's key after the shred: %v %v", wrapped, err)
	}
	rs = rows(t, d.Super)
	rv, err = keys.Reveal(ctx, db.New(d.App), acme, rs)
	if err != nil {
		t.Fatal(err)
	}
	var sawShred bool
	for i, r := range rs {
		switch r.Event {
		case "pii.one", "pii.two":
			if r.ActorLogin != "" || r.SourceIp != "" || r.ApprovedByLogin != "bob" {
				t.Fatalf("after the shred %+v", r)
			}
			if strings.Join(rv[i].Shredded, ",") != "actor" || rv[i].Salts[0] != nil || rv[i].Salts[2] == nil {
				t.Fatalf("after the shred %+v", rv[i])
			}
		case "audit.subject.shredded":
			sawShred = true
			var det map[string]any
			_ = json.Unmarshal(r.Detail, &det)
			if det["subject"] != fixture.Alice || det["reason"] != "GDPR erasure request" || det["operator"] != "ops@example.com" {
				t.Fatalf("shred record %s", r.Detail)
			}
		}
	}
	if !sawShred {
		t.Fatal("no audit.subject.shredded record")
	}
	if v := verify(t, d.Super); v.broken != 0 {
		t.Fatalf("verify after the shred %+v", v)
	}

	// Records about alice afterwards go under a new key.
	person(t, d.Super, "pii.three")
	if _, err := keys.Seal(ctx, db.New(d.App), 100, fixture.Now); err != nil {
		t.Fatal(err)
	}
	rs = rows(t, d.Super)
	if _, err := keys.Reveal(ctx, db.New(d.App), acme, rs); err != nil {
		t.Fatal(err)
	}
	if last := rs[len(rs)-1]; last.Event != "pii.three" || last.ActorLogin != "alice" {
		t.Fatalf("after: %+v", last)
	}
}

// TestShredUnsealed: a shred before the sealer ran blanks the person's
// fields and salts; the sealer then has nothing of theirs to seal.
func TestShredUnsealed(t *testing.T) {
	t.Parallel()
	d := seeded(t)
	person(t, d.Super, "pii.one")
	if got := shred(t, d.App, fixture.Bob); got.Status != "shredded" || got.Unsealed != 1 || got.Keys != 0 {
		t.Fatalf("shred %+v", got)
	}
	var actor, approver string
	var shredded int
	if err := d.Super.QueryRow(ctx, `SELECT actor_login, approved_by_login, pii_shredded FROM audit_log WHERE event = 'pii.one'`).
		Scan(&actor, &approver, &shredded); err != nil || actor != "alice" || approver != "" || shredded != 4 {
		t.Fatalf("%q %q %d %v", actor, approver, shredded, err)
	}
	keys := auditlog.NewKeys(auditlog.SealerWrapper(secrets.RandomKey()))
	if _, err := keys.Seal(ctx, db.New(d.App), 100, fixture.Now); err != nil {
		t.Fatal(err)
	}
	var bobKeys int
	if err := d.Super.QueryRow(ctx, `SELECT count(*) FROM audit_subject_keys WHERE subject_id = $1`, fixture.Bob).Scan(&bobKeys); err != nil || bobKeys != 0 {
		t.Fatalf("bob has %d keys (%v)", bobKeys, err)
	}
	if v := verify(t, d.Super); v.broken != 0 {
		t.Fatalf("verify %+v", v)
	}
}

// TestShredHeld: legal hold beats crypto-shred.
func TestShredHeld(t *testing.T) {
	t.Parallel()
	d := seeded(t)
	person(t, d.Super, "pii.one")
	if _, err := d.Super.Exec(ctx, `INSERT INTO legal_holds (enterprise_id, scope, principal_id, reason, created_at)
		VALUES ($1, 'user', $2, 'litigation', now())`, fixture.EnterpriseAcme, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	if got := shred(t, d.App, fixture.Alice); got.Status != "held" {
		t.Fatalf("shred under a hold: %+v", got)
	}
	if got := shred(t, d.App, fixture.Bob); got.Status != "shredded" {
		t.Fatalf("shred of someone else: %+v", got)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO legal_holds (enterprise_id, scope, reason, created_at) VALUES ($1, 'enterprise', 'all', now())`,
		fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if got := shred(t, d.App, fixture.Bob); got.Status != "held" {
		t.Fatalf("shred under an enterprise hold: %+v", got)
	}
}

// legacy writes records as before 00520: chained over their plaintext.
func legacy(t *testing.T, su *pgxpool.Pool, events ...string) {
	t.Helper()
	err := pgx.BeginFunc(ctx, su, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `ALTER TABLE audit_log DISABLE TRIGGER audit_log_chain`); err != nil {
			return err
		}
		for _, e := range events {
			if _, err := tx.Exec(ctx, `DO $$
				DECLARE r audit_log; last audit_log;
				BEGIN
				  SELECT * INTO last FROM audit_log WHERE enterprise_id = '`+fixture.EnterpriseAcme+`' ORDER BY seq DESC LIMIT 1;
				  r.id := nextval(pg_get_serial_sequence('audit_log', 'id'));
				  r.enterprise_id := '`+fixture.EnterpriseAcme+`'; r.at := now(); r.event := '`+e+`'; r.operation := 'test';
				  r.actor_id := '`+fixture.Alice+`'; r.actor_login := 'alice'; r.actor_kind := 'user'; r.on_behalf_login := '';
				  r.resource := 'test:1'; r.approved_by_login := ''; r.source_ip := '192.0.2.7'; r.user_agent := 'curl/8';
				  r.detail := '{}'; r.run := ''; r.pii_version := 0; r.pii_shredded := 0;
				  r.pii_subjects := ARRAY['`+fixture.Alice+`'::uuid, NULL, NULL]; r.pii_salts := '{NULL,NULL,NULL}';
				  r.pii_commits := '{NULL,NULL,NULL}';
				  r.seq := coalesce(last.seq, 0) + 1;
				  r.prev_hash := coalesce(last.hash, '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea);
				  r.hash := hagane_audit_hash(r.prev_hash, r);
				  INSERT INTO audit_log OVERRIDING SYSTEM VALUE SELECT r.*;
				END $$`); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `ALTER TABLE audit_log ENABLE TRIGGER audit_log_chain`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestShredLegacy: records chained over their plaintext are redacted,
// and the chain verifies through them, by digest and the shred's root.
// Tampering with one shows.
func TestShredLegacy(t *testing.T) {
	t.Parallel()
	d := seeded(t)
	legacy(t, d.Super, "old.one", "old.two")
	person(t, d.Super, "pii.one")
	if v := verify(t, d.Super); v.broken != 0 {
		t.Fatalf("verify before %+v", v)
	}
	got := shred(t, d.App, fixture.Alice)
	if got.Status != "shredded" || got.Redacted != 2 {
		t.Fatalf("shred %+v", got)
	}
	var left int
	if err := d.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE actor_login = 'alice' OR source_ip <> ''`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d records keep alice (%v)", left, err)
	}
	if v := verify(t, d.Super); v.broken != 0 {
		t.Fatalf("verify after %+v", v)
	}

	tamper := func(sql string) int64 {
		t.Helper()
		var broken int64
		err := pgx.BeginFunc(ctx, d.Super, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('hagane.audit_maintenance', 'on', true)`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `ALTER TABLE audit_redactions DISABLE TRIGGER audit_redactions_immutable`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT coalesce(broken_at, 0) FROM hagane_audit_verify($1, 1)`, acme).Scan(&broken); err != nil {
				return err
			}
			return errRollback
		})
		if err != errRollback {
			t.Fatal(err)
		}
		return broken
	}
	if b := tamper(`UPDATE audit_log SET resource = 'test:2' WHERE event = 'old.two'`); b != 2 {
		t.Fatalf("a redacted record changed: broken at %d", b)
	}
	if b := tamper(`UPDATE audit_redactions SET rest_digest = sha256('x') WHERE seq = 1`); b == 0 {
		t.Fatal("a digest changed, and the chain verifies")
	}
	if b := tamper(`DELETE FROM audit_redactions WHERE seq = 1`); b == 0 {
		t.Fatal("a redaction removed, and the chain verifies")
	}
	if b := tamper(`UPDATE audit_log SET pii_shredded = 0 WHERE event = 'old.one'`); b != 1 {
		t.Fatalf("a redaction unmarked: broken at %d", b)
	}
}
