package scim_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/licence"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The licence's seats are enforced on SCIM's paths: a new person, and one
// reactivated, are refused at the count, with a reason the IdP admin sees,
// and audited. Bots and agents take no seat.
func TestLicenceSeats(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var used int
	if err := h.db.Super.QueryRow(ctx, `SELECT count(*) FROM principals WHERE kind = 'user' AND deleted_at IS NULL`).Scan(&used); err != nil {
		t.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	keys := licence.Keyring{"t": pub}
	file, err := licence.Sign(licence.Payload{ID: uuid.New(), Customer: "Acme", Issued: fixture.Now, Starts: fixture.Now.Add(-time.Hour),
		Expires: fixture.Now.AddDate(1, 0, 0), Seats: used + 1}, "t", priv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := licence.Enforce(ctx, db.New(h.db.App), true, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if res, _, err := licence.Install(ctx, db.New(h.db.App), []byte(file), keys, "test", false, fixture.Now); err != nil || res != "installed" {
		t.Fatalf("install: %q %v", res, err)
	}
	user := func(name string) map[string]any {
		return map[string]any{"userName": name + "@acme.test", "externalId": "ext-" + name, "active": true}
	}
	h.want(h.do(h.tok, "POST", "/Users", user("carla")), 201, "the last seat")
	r := h.do(h.tok, "POST", "/Users", user("gina"))
	h.want(r, 403, "past the seats")
	if d, _ := r.body["detail"].(string); !strings.Contains(d, "seats are taken") {
		t.Fatalf("detail: %v", r.body)
	}
	var n int
	if err := h.db.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'licence.seat.refused' AND detail->>'login' = 'gina'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audited: %d %v", n, err)
	}
	// Deactivating frees a seat; reactivating takes one, and is refused
	// when there's none.
	r = h.do(h.tok, "POST", "/Users", map[string]any{"userName": "bob@acme.test", "externalId": "sub-bob"})
	h.want(r, 201, "adopt bob")
	h.want(h.do(h.tok, "PATCH", "/Users/"+fixture.Bob, patch(map[string]any{"op": "Replace", "path": "active", "value": "False"})), 200, "deactivate bob")
	h.want(h.do(h.tok, "POST", "/Users", user("gina")), 201, "bob's seat")
	h.want(h.do(h.tok, "PATCH", "/Users/"+fixture.Bob, patch(map[string]any{"op": "Replace", "path": "active", "value": "True"})), 403, "bob back")
	// Bots and agents never count.
	if _, err := h.db.Super.Exec(ctx, `INSERT INTO principals (id, enterprise_id, login, kind) SELECT gen_random_uuid(), enterprise_id, 'seatless-bot', 'bot' FROM principals WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatalf("a bot: %v", err)
	}
	// With enforcement off (the default), the licence's seats limit no one.
	if _, err := licence.Enforce(ctx, db.New(h.db.App), false, fixture.Now); err != nil {
		t.Fatal(err)
	}
	h.want(h.do(h.tok, "PATCH", "/Users/"+fixture.Bob, patch(map[string]any{"op": "Replace", "path": "active", "value": "True"})), 200, "bob back, not enforced")
}
