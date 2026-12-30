package login_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/licence"
	"github.com/hyperspike/hagane/internal/login/idptest"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A first sign-in that would take a seat the licence hasn't got is turned
// away, and audited; those already active still sign in.
func TestSignInNoSeat(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.db.Super.Exec(ctx, `UPDATE identity_providers SET auto_provision = true`); err != nil {
		t.Fatal(err)
	}
	var used int
	if err := h.db.Super.QueryRow(ctx, `SELECT count(*) FROM principals WHERE kind = 'user' AND deleted_at IS NULL`).Scan(&used); err != nil {
		t.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	file, err := licence.Sign(licence.Payload{ID: uuid.New(), Customer: "Acme", Issued: fixture.Now, Starts: fixture.Now.Add(-time.Hour),
		Expires: fixture.Now.AddDate(1, 0, 0), Seats: used}, "t", priv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := licence.Enforce(ctx, db.New(h.db.App), true, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := licence.Install(ctx, db.New(h.db.App), []byte(file), licence.Keyring{"t": pub}, "test", false, fixture.Now); err != nil {
		t.Fatal(err)
	}
	h.signIn(h.browser(), idptest.User{Subject: "sub-erin", PreferredUsername: "erin"}, "/")
	if ev, _, detail := h.lastAuth(); ev != "auth.login.failed" || !strings.Contains(detail, "no_seat") {
		t.Fatalf("erin: %s %s", ev, detail)
	}
	h.signIn(h.browser(), idptest.User{Subject: "sub-alice", PreferredUsername: "alice"}, "/")
	if ev, who, _ := h.lastAuth(); ev != "auth.login" || who != "alice" {
		t.Fatalf("alice: %s %s", ev, who)
	}
}
