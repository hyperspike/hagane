package licence_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/licence"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

// Installing and reading the licence against a real database: same,
// older and force; a row changed by hand counts as none; the trial; and
// a clock turned back.
func TestInstallLoad(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := pgtest.Shared(t).NewDB(t)
	q := db.New(d.App)
	if _, err := d.Super.Exec(ctx, `INSERT INTO enterprises (id, slug, name) VALUES (gen_random_uuid(), 'acme', 'Acme')`); err != nil {
		t.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	keys := licence.Keyring{"t": pub}
	now := time.Now().UTC().Truncate(time.Second)
	sign := func(issued time.Time, seats int) []byte {
		f, err := licence.Sign(licence.Payload{ID: uuid.New(), Customer: "Acme", Issued: issued, Starts: now.Add(-time.Hour),
			Expires: now.AddDate(1, 0, 0), Seats: seats}, "t", priv)
		if err != nil {
			t.Fatal(err)
		}
		return []byte(f)
	}

	// Enforcement is off by default: no trial, nothing limited.
	cur, err := licence.Load(ctx, q, keys, now)
	if err != nil || cur.State != licence.StateOff || cur.Enforced || cur.ReadOnly || cur.Seats != 0 || cur.Licence != nil {
		t.Fatalf("a new cell: %+v %v", cur, err)
	}
	// Turned on, the trial starts then, not at the first migration.
	if _, err := d.Super.Exec(ctx, `UPDATE licence_state SET trial_started = $1`, now.AddDate(-1, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if was, err := licence.Enforce(ctx, q, true, now); err != nil || was {
		t.Fatalf("enforce: %v %v", was, err)
	}
	cur, err = licence.Load(ctx, q, keys, now)
	if err != nil || cur.State != licence.StateTrial || !cur.Enforced || cur.Seats != 0 || cur.Licence != nil || !cur.Ends.Equal(now.Add(licence.Trial)) {
		t.Fatalf("enforced: %+v %v", cur, err)
	}
	newer, older := sign(now, 10), sign(now.Add(-24*time.Hour), 20)
	for _, c := range []struct {
		raw   []byte
		force bool
		want  string
	}{{newer, false, "installed"}, {newer, false, "same"}, {older, false, "older"}, {older, true, "installed"}, {newer, false, "installed"}} {
		if res, _, err := licence.Install(ctx, q, c.raw, keys, "test", c.force, now); err != nil || res != c.want {
			t.Fatalf("install: %q %v, want %q", res, err, c.want)
		}
	}
	if _, _, err := licence.Install(ctx, q, newer, licence.Keys, "test", false, now); err == nil {
		t.Fatal("installed a licence this build's keys don't know")
	}
	cur, err = licence.Load(ctx, q, keys, now)
	if err != nil || cur.State != licence.StateValid || cur.Seats != 10 || cur.InstalledBy != "test" || cur.Tampered {
		t.Fatalf("installed: %+v %v", cur, err)
	}
	var n int
	if err := d.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'licence.installed'`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("audit: %d %v", n, err)
	}

	// The clock: having seen a later time, an earlier one judges as it.
	if _, err := q.LicenceSeen(ctx, now.AddDate(2, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if cur, _ = licence.Load(ctx, q, keys, now); cur.State != licence.StateExpired || !cur.ReadOnly {
		t.Fatalf("a clock turned back: %+v", cur)
	}
	if _, err := d.Super.Exec(ctx, `UPDATE licence_state SET seen_until = $1`, now); err != nil {
		t.Fatal(err)
	}
	// More seats written by hand: the licence counts as none.
	if _, err := d.Super.Exec(ctx, `UPDATE licence SET seats = 1000`); err != nil {
		t.Fatal(err)
	}
	if cur, _ = licence.Load(ctx, q, keys, now); !cur.Tampered || cur.Licence != nil || cur.State != licence.StateTrial {
		t.Fatalf("changed by hand: %+v", cur)
	}
	if _, err := d.Super.Exec(ctx, `UPDATE licence_state SET trial_started = $1`, now.AddDate(0, -2, 0)); err != nil {
		t.Fatal(err)
	}
	if cur, _ = licence.Load(ctx, q, keys, now); cur.State != licence.StateExpired || !cur.ReadOnly {
		t.Fatalf("changed by hand, past the trial: %+v", cur)
	}
	// Turned off again, nothing is limited, however it stood.
	if was, err := licence.Enforce(ctx, q, false, now); err != nil || !was {
		t.Fatalf("enforcement off: %v %v", was, err)
	}
	if cur, _ = licence.Load(ctx, q, keys, now); cur.State != licence.StateOff || cur.ReadOnly || cur.Enforced {
		t.Fatalf("not enforced: %+v", cur)
	}
}
