package kms_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/kms"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

var (
	acme = uuid.MustParse(fixture.EnterpriseAcme)
	org  = uuid.MustParse(fixture.OrgAcme)
)

const arn = "arn:aws:kms:eu-west-1:111122223333:key/acme"

type rig struct {
	t     *testing.T
	super *pgxpool.Pool
	app   *pgxpool.Pool
	fake  *kms.FakeKMS
	base  *secrets.KeyFile
	k     *kms.Keyring
}

// newRig is the fixture, with acme's KEK a fake AWS key when withKey.
func newRig(t *testing.T, withKey bool) *rig {
	t.Helper()
	ctx := context.Background()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, super: d.Super, app: d.App, fake: &kms.FakeKMS{}, base: secrets.RandomKey()}
	r.k = r.keyring()
	if withKey {
		r.exec(`INSERT INTO tenant_keys (enterprise_id, provider, key, state_changed_at, created_at, updated_at)
			VALUES ($1, 'aws', $2, now(), now(), now())`, acme, arn)
	}
	return r
}

// keyring is another process's keyring on the same database.
func (r *rig) keyring() *kms.Keyring {
	return kms.NewKeyring(r.base, db.New(r.app), &kms.Providers{Instance: r.base, Fake: r.fake.Open})
}

func (r *rig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.super.Exec(context.Background(), sql, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) count(sql string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.super.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// An enterprise with no key of its own seals with the instance's store,
// scope or no scope.
func TestKeyringWithoutKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t, false)
	for _, c := range []context.Context{ctx, secrets.ForOrg(ctx, org), secrets.ForEnterprise(ctx, acme), secrets.ForOrg(ctx, uuid.New())} {
		v, err := r.k.Seal(c, "s3cret", "a")
		if err != nil || !strings.HasPrefix(v, "hgs1:file:") {
			t.Fatalf("%q %v", v, err)
		}
		if got, err := r.k.Open(c, v, "a"); err != nil || got != "s3cret" {
			t.Fatalf("open: %q %v", got, err)
		}
	}
	if n := r.count(`SELECT count(*) FROM tenant_deks`); n != 0 {
		t.Fatalf("%d DEKs", n)
	}
}

// With a key, each scope gets a DEK on first use, wrapped by the KEK; a
// value names its DEK, so it opens with no scope, in another process, and
// only under its own associated data.
func TestKeyringSealsUnderTheScopesDEK(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t, true)
	ov, err := r.k.Seal(secrets.ForOrg(ctx, org), "org secret", "aad-1")
	if err != nil {
		t.Fatal(err)
	}
	ev, err := r.k.Seal(secrets.ForEnterprise(ctx, acme), "enterprise secret", "aad-2")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ov, "hgs1:dek:") || strings.Contains(ov, "org secret") {
		t.Fatalf("sealed: %q", ov)
	}
	if n := r.count(`SELECT count(*) FROM tenant_deks WHERE enterprise_id = $1 AND current`, acme); n != 2 {
		t.Fatalf("%d DEKs, want the org's and the enterprise's", n)
	}
	// Sealing again reuses the DEK, and asks the KMS nothing.
	calls := r.fake.Key(arn).Calls()
	if _, err := r.k.Seal(secrets.ForOrg(ctx, org), "again", "aad-1"); err != nil {
		t.Fatal(err)
	}
	if got := r.fake.Key(arn).Calls(); got != calls {
		t.Fatalf("the cached DEK asked the KMS %d times", got-calls)
	}
	other := r.keyring()
	for v, want := range map[string]string{ov: "org secret", ev: "enterprise secret"} {
		aad := "aad-1"
		if want == "enterprise secret" {
			aad = "aad-2"
		}
		if got, err := other.Open(ctx, v, aad); err != nil || got != want {
			t.Fatalf("open: %q %v", got, err)
		}
	}
	if _, err := other.Open(ctx, ov, "aad-2"); err == nil {
		t.Fatal("opened under another row's associated data")
	}
	// The instance's own values still open through it.
	iv, _ := r.base.Seal(ctx, "old", "aad-3")
	if got, err := r.k.Open(ctx, iv, "aad-3"); err != nil || got != "old" {
		t.Fatalf("instance value: %q %v", got, err)
	}
	// A DEK moved to another scope doesn't unwrap.
	r.exec(`UPDATE tenant_deks SET scope_id = $1 WHERE scope = 'org'`, uuid.New())
	if _, err := r.keyring().Open(ctx, ov, "aad-1"); err == nil {
		t.Fatal("a DEK moved to another scope unwrapped")
	}
}

// Disabling the KEK fails closed: opening is refused, the enterprise turns
// unavailable (audited, in the owner's inbox), and sealing never falls
// back to the instance's store. The worker's check brings it back once the
// key works.
func TestKeyringFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t, true)
	v, err := r.k.Seal(secrets.ForOrg(ctx, org), "s3cret", "a")
	if err != nil {
		t.Fatal(err)
	}
	r.fake.Key(arn).SetDisabled(true)
	r.k.Reset() // as the TTL would
	if _, err := r.k.Open(ctx, v, "a"); !errors.Is(err, secrets.ErrTenantKeyUnavailable) {
		t.Fatalf("open: %v", err)
	}
	if n := r.count(`SELECT count(*) FROM tenant_keys WHERE state = 'unavailable' AND state_reason = 'refused'`); n != 1 {
		t.Fatal("not unavailable")
	}
	if n := r.count(`SELECT count(*) FROM audit_log WHERE event = 'tenantkey.unavailable' AND actor_kind = 'system'`); n != 1 {
		t.Fatalf("%d audit records", n)
	}
	if n := r.count(`SELECT count(*) FROM notifications WHERE principal_id = $1 AND tenant_key_enterprise_id = $2
		AND event = 'access.tenant_key.unavailable' AND state = 'unread'`, fixture.Alice, acme); n != 1 {
		t.Fatal("the owner wasn't told")
	}
	if n := r.count(`SELECT count(*) FROM notifications WHERE principal_id = $1 AND tenant_key_enterprise_id IS NOT NULL`, fixture.Bob); n != 0 {
		t.Fatal("a member who can't change the key was told")
	}
	// Every process now refuses, without asking the KMS.
	other := r.keyring()
	calls := r.fake.Key(arn).Calls()
	for _, c := range []context.Context{secrets.ForOrg(ctx, org), secrets.ForEnterprise(ctx, acme)} {
		if _, err := other.Seal(c, "new", "b"); !errors.Is(err, secrets.ErrTenantKeyUnavailable) {
			t.Fatalf("seal: %v", err)
		}
	}
	if _, err := other.Open(ctx, v, "a"); !errors.Is(err, secrets.ErrTenantKeyUnavailable) {
		t.Fatalf("open elsewhere: %v", err)
	}
	if got := r.fake.Key(arn).Calls(); got != calls {
		t.Fatal("an unavailable enterprise's key was asked")
	}
	if u, err := other.Unavailable(ctx, acme); err != nil || !u {
		t.Fatalf("unavailable: %v %v", u, err)
	}

	// The key works again: the worker's check makes the enterprise
	// available, which is audited too.
	r.fake.Key(arn).SetDisabled(false)
	if ok, err := r.k.CheckAll(ctx, r.app); err != nil || !ok {
		t.Fatalf("check: %v %v", ok, err)
	}
	if n := r.count(`SELECT count(*) FROM tenant_keys WHERE state = 'available'`); n != 1 {
		t.Fatal("still unavailable")
	}
	if n := r.count(`SELECT count(*) FROM audit_log WHERE event = 'tenantkey.available'`); n != 1 {
		t.Fatal("not audited")
	}
	other.Reset()
	if got, err := other.Open(ctx, v, "a"); err != nil || got != "s3cret" {
		t.Fatalf("open again: %q %v", got, err)
	}
}

// A KMS that doesn't answer isn't a refusal: the enterprise turns
// unavailable after three checks in a row, not at the first.
func TestKeyringUnreachable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t, true)
	if _, err := r.k.Seal(secrets.ForEnterprise(ctx, acme), "x", "a"); err != nil {
		t.Fatal(err)
	}
	r.fake.Key(arn).SetUnreachable(true)
	for i := 1; i <= 3; i++ {
		if _, err := r.k.CheckAll(ctx, r.app); err != nil {
			t.Fatal(err)
		}
		want := "available"
		if i == 3 {
			want = "unavailable"
		}
		var st, reason string
		var failures int
		if err := r.super.QueryRow(ctx, `SELECT state, state_reason, failures FROM tenant_keys`).Scan(&st, &reason, &failures); err != nil {
			t.Fatal(err)
		}
		if st != want || failures != i {
			t.Fatalf("check %d: %s %d", i, st, failures)
		}
		if i == 3 && reason != "unreachable" {
			t.Fatalf("reason %q", reason)
		}
	}
}

// After the org's DEK is retired, values under it still open, and the
// worker seals them again under the new one; values the instance's store
// sealed before the enterprise had a key are brought under it too.
func TestKeyringReseal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t, false)
	aad := func(name string) string { return secrets.AAD("actions_secrets", "sealed", org.String()+"/"+name) }
	before, _ := r.base.Seal(ctx, "from before", aad("BEFORE"))
	r.exec(`INSERT INTO actions_secrets (enterprise_id, org_id, name, sealed, created_at, updated_at) VALUES ($1, $2, 'BEFORE', $3, now(), now())`,
		acme, org, before)
	if n, err := r.k.Reseal(ctx); err != nil || n != 0 {
		t.Fatalf("with no key: %d %v", n, err)
	}
	r.exec(`INSERT INTO tenant_keys (enterprise_id, provider, key, state_changed_at, created_at, updated_at)
		VALUES ($1, 'aws', $2, now(), now(), now())`, acme, arn)
	old, err := r.k.Seal(secrets.ForOrg(ctx, org), "under the old DEK", aad("OLD"))
	if err != nil {
		t.Fatal(err)
	}
	r.exec(`INSERT INTO actions_secrets (enterprise_id, org_id, name, sealed, created_at, updated_at) VALUES ($1, $2, 'OLD', $3, now(), now())`,
		acme, org, old)
	oldDEK, _ := kms.SealedDEK(old)
	r.exec(`UPDATE tenant_deks SET current = false, retired_at = now() WHERE id = $1`, oldDEK)
	r.k.Reset()
	if n, err := r.k.Reseal(ctx); err != nil || n != 2 {
		t.Fatalf("resealed %d: %v", n, err)
	}
	if n, err := r.k.Reseal(ctx); err != nil || n != 0 {
		t.Fatalf("again: %d %v", n, err)
	}
	rows, err := r.super.Query(ctx, `SELECT name, sealed FROM actions_secrets ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := map[string]string{"BEFORE": "from before", "OLD": "under the old DEK"}
	for rows.Next() {
		var name, v string
		if err := rows.Scan(&name, &v); err != nil {
			t.Fatal(err)
		}
		id, ok := kms.SealedDEK(v)
		if !ok || id == oldDEK {
			t.Fatalf("%s: %q", name, v)
		}
		if got, err := r.keyring().Open(ctx, v, aad(name)); err != nil || got != want[name] {
			t.Fatalf("%s: %q %v", name, got, err)
		}
	}
}

// Drop forgets an enterprise's DEKs, as a hagane_auth notice does: the
// next open asks the KMS again.
func TestKeyringDrop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t, true)
	now := time.Now()
	r.k.SetClock(func() time.Time { return now })
	v, err := r.k.Seal(secrets.ForOrg(ctx, org), "x", "a")
	if err != nil {
		t.Fatal(err)
	}
	calls := r.fake.Key(arn).Calls()
	if _, err := r.k.Open(ctx, v, "a"); err != nil || r.fake.Key(arn).Calls() != calls {
		t.Fatalf("cached: %v", err)
	}
	r.k.Drop(uuid.New())
	if _, err := r.k.Open(ctx, v, "a"); err != nil || r.fake.Key(arn).Calls() != calls {
		t.Fatalf("another enterprise's drop: %v", err)
	}
	r.k.Drop(acme)
	if _, err := r.k.Open(ctx, v, "a"); err != nil || r.fake.Key(arn).Calls() != calls+1 {
		t.Fatalf("dropped: %v", err)
	}
	// And the TTL ends it too.
	now = now.Add(kms.TTL + time.Second)
	if _, err := r.k.Open(ctx, v, "a"); err != nil || r.fake.Key(arn).Calls() != calls+2 {
		t.Fatalf("expired: %v", err)
	}
}
