package ssf_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/ssf"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

var ctx = context.Background()

const (
	pid       = "99999999-9999-4999-8999-999999999999"
	idpIssuer = "https://idp.acme.example"
)

// transmitter is a fake SSF transmitter: its keys, its configuration,
// and SETs signed with them.
type transmitter struct {
	t   *testing.T
	ts  *httptest.Server
	key *rsa.PrivateKey
	n   atomic.Int64
}

func startTransmitter(t *testing.T) *transmitter {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tr := &transmitter{t: t, key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "t1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("GET /.well-known/ssf-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": tr.ts.URL, "jwks_uri": tr.ts.URL + "/jwks",
			"delivery_methods_supported": []string{ssf.DeliveryPush}})
	})
	tr.ts = httptest.NewTLSServer(mux)
	t.Cleanup(tr.ts.Close)
	return tr
}

// sign is a SET of claims, signed with key (the transmitter's if nil) and
// typed typ.
func (tr *transmitter) sign(claims map[string]any, key *rsa.PrivateKey, typ string) string {
	tr.t.Helper()
	if key == nil {
		key = tr.key
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithHeader("kid", "t1").WithType(jose.ContentType(typ)))
	if err != nil {
		tr.t.Fatal(err)
	}
	s, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		tr.t.Fatal(err)
	}
	return s
}

// event is a SET's claims for one event about subject.
func (tr *transmitter) event(typ string, subject map[string]any, body map[string]any) map[string]any {
	if body == nil {
		body = map[string]any{}
	}
	return map[string]any{"iss": tr.ts.URL, "aud": "https://hagane.test/ssf/acme/events", "iat": time.Now().Unix(),
		"jti":    fmt.Sprintf("jti-%d-%d", time.Now().UnixNano(), tr.n.Add(1)),
		"sub_id": subject, "events": map[string]any{typ: body}}
}

type harness struct {
	t  *testing.T
	db *pgtest.DB
	ts *httptest.Server
	tr *transmitter
}

func newHarness(t *testing.T, jwks bool) *harness {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	tr := startTransmitter(t)
	if _, err := d.Super.Exec(ctx, `INSERT INTO identity_providers (id, enterprise_id, slug, issuer, client_id)
		VALUES ($1, $2, 'acme', $3, 'hagane')`, pid, fixture.EnterpriseAcme, idpIssuer); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO external_identities (provider_id, subject, principal_id, email)
		VALUES ($1, 'sub-alice', $2, 'alice@acme.example')`, pid, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	uri := ""
	if jwks {
		uri = tr.ts.URL + "/jwks"
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO ssf_receivers (provider_id, enterprise_id, issuer, jwks_uri, audience, created_at, updated_at)
		VALUES ($1, $2, $3, $4, 'https://hagane.test/ssf/acme/events', now(), now())`, pid, fixture.EnterpriseAcme, tr.ts.URL, uri); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	ssf.New(d.App, ssf.Options{BaseURL: "https://hagane.test", HTTPClient: tr.ts.Client()}).Register(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return &harness{t: t, db: d, ts: ts, tr: tr}
}

// session is a live session of alice's from the provider: its id.
func (h *harness) session() string {
	h.t.Helper()
	var id string
	if err := h.db.Super.QueryRow(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, provider_id)
		VALUES ($1, 'session', sha256(gen_random_uuid()::text::bytea), $2) RETURNING id`, fixture.Alice, pid).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// push sends set and returns the status and RFC 8935 error.
func (h *harness) push(set, contentType string) (int, string) {
	h.t.Helper()
	resp, err := http.Post(h.ts.URL+"/ssf/acme/events", contentType, strings.NewReader(set))
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var e struct {
		Err string `json:"err"`
	}
	_ = json.Unmarshal(b, &e)
	return resp.StatusCode, e.Err
}

func (h *harness) pushClaims(c map[string]any) (int, string) {
	h.t.Helper()
	return h.push(h.tr.sign(c, nil, "secevent+jwt"), "application/secevent+jwt")
}

func (h *harness) revoked(id string) bool {
	h.t.Helper()
	var r bool
	if err := h.db.Super.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM credentials WHERE id = $1`, id).Scan(&r); err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *harness) audits() int {
	h.t.Helper()
	var n int
	_ = h.db.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'ssf.event.received'`).Scan(&n)
	return n
}

var aliceSub = map[string]any{"format": "iss_sub", "iss": idpIssuer, "sub": "sub-alice"}

func TestSessionRevoked(t *testing.T) {
	t.Parallel()
	h := newHarness(t, true)
	sid, other := h.session(), h.session()
	c := h.tr.event(ssf.SessionRevoked, aliceSub, map[string]any{"event_timestamp": time.Now().Unix()})
	if got, e := h.pushClaims(c); got != 202 {
		t.Fatalf("push: %d %s", got, e)
	}
	if !h.revoked(sid) || !h.revoked(other) {
		t.Fatal("alice's sessions from the provider weren't revoked")
	}
	var detail string
	if err := h.db.Super.QueryRow(ctx, `SELECT detail::text FROM audit_log WHERE event = 'ssf.event.received'`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, `"sessions_revoked": 2`) || !strings.Contains(detail, `"principal": "alice"`) || !strings.Contains(detail, "iss_sub") {
		t.Errorf("audit detail %s", detail)
	}
	// The same SET again does nothing more.
	if got, _ := h.pushClaims(c); got != 202 || h.audits() != 1 {
		t.Errorf("replay: %d, %d audit records", got, h.audits())
	}
}

func TestRefusedSETs(t *testing.T) {
	t.Parallel()
	h := newHarness(t, true)
	sid := h.session()
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ev := func(mut func(map[string]any)) map[string]any {
		c := h.tr.event(ssf.SessionRevoked, aliceSub, nil)
		if mut != nil {
			mut(c)
		}
		return c
	}
	for _, c := range []struct {
		name, set, contentType, want string
	}{
		{"another key", h.tr.sign(ev(nil), other, "secevent+jwt"), "application/secevent+jwt", "invalid_key"},
		{"not typed", h.tr.sign(ev(nil), nil, "JWT"), "application/secevent+jwt", "invalid_request"},
		{"not a SET's media type", h.tr.sign(ev(nil), nil, "secevent+jwt"), "application/json", "invalid_request"},
		{"another issuer", h.tr.sign(ev(func(m map[string]any) { m["iss"] = "https://evil.example" }), nil, "secevent+jwt"), "application/secevent+jwt", "invalid_issuer"},
		{"another audience", h.tr.sign(ev(func(m map[string]any) { m["aud"] = []string{"https://other.example"} }), nil, "secevent+jwt"), "application/secevent+jwt", "invalid_audience"},
		{"exp", h.tr.sign(ev(func(m map[string]any) { m["exp"] = time.Now().Add(time.Hour).Unix() }), nil, "secevent+jwt"), "application/secevent+jwt", "invalid_request"},
		{"sub", h.tr.sign(ev(func(m map[string]any) { m["sub"] = "sub-alice" }), nil, "secevent+jwt"), "application/secevent+jwt", "invalid_request"},
		{"old", h.tr.sign(ev(func(m map[string]any) { m["iat"] = time.Now().Add(-8 * 24 * time.Hour).Unix() }), nil, "secevent+jwt"), "application/secevent+jwt", "invalid_request"},
		{"two events", h.tr.sign(ev(func(m map[string]any) {
			m["events"] = map[string]any{ssf.SessionRevoked: map[string]any{}, ssf.CredentialChange: map[string]any{}}
		}), nil, "secevent+jwt"), "application/secevent+jwt", "invalid_request"},
		{"unsigned", "eyJhbGciOiJub25lIn0.eyJpc3MiOiJ4In0.", "application/secevent+jwt", "invalid_request"},
	} {
		if got, e := h.push(c.set, c.contentType); got != 400 || e != c.want {
			t.Errorf("%s: %d %q, want 400 %s", c.name, got, e, c.want)
		}
	}
	if h.revoked(sid) || h.audits() != 0 {
		t.Fatal("a refused SET acted")
	}
	if resp, err := http.Post(h.ts.URL+"/ssf/nobody/events", "application/secevent+jwt", strings.NewReader("x")); err != nil || resp.StatusCode != 404 {
		t.Errorf("no such receiver: %v %v", resp, err)
	}
}

func TestEvents(t *testing.T) {
	t.Parallel()
	h := newHarness(t, false) // keys from the transmitter's SSF configuration
	stepUp := func() bool {
		t.Helper()
		var s bool
		if err := h.db.Super.QueryRow(ctx, `SELECT step_up_after IS NOT NULL FROM principals WHERE id = $1`, fixture.Alice).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	byEmail := map[string]any{"format": "email", "email": "Alice@acme.example"}
	if got, e := h.pushClaims(h.tr.event(ssf.AssuranceLevelChange, byEmail, map[string]any{"change_direction": "increase",
		"namespace": "NIST-AAL", "current_level": "nist-aal3", "previous_level": "nist-aal2"})); got != 202 || stepUp() {
		t.Fatalf("assurance raised: %d %s, step-up %v", got, e, stepUp())
	}
	if got, e := h.pushClaims(h.tr.event(ssf.AssuranceLevelChange, byEmail, map[string]any{"change_direction": "decrease"})); got != 202 || !stepUp() {
		t.Fatalf("assurance lowered: %d %s, step-up %v", got, e, stepUp())
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE principals SET step_up_after = NULL WHERE id = $1`, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	// The older form: the subject in the event.
	c := h.tr.event(ssf.CredentialChange, nil, map[string]any{"credential_type": "password", "change_type": "update",
		"subject": map[string]any{"format": "opaque", "id": "sub-alice"}})
	delete(c, "sub_id")
	if got, e := h.pushClaims(c); got != 202 || !stepUp() {
		t.Fatalf("credential change: %d %s, step-up %v", got, e, stepUp())
	}
	// Nobody Hagane knows: taken, and nothing done.
	before := h.audits()
	if got, _ := h.pushClaims(h.tr.event(ssf.SessionRevoked, map[string]any{"format": "email", "email": "zed@acme.example"}, nil)); got != 202 || h.audits() != before {
		t.Errorf("unknown subject: %d, audited %d", got, h.audits()-before)
	}
	// Another issuer's subject isn't the provider's.
	sid := h.session()
	if got, _ := h.pushClaims(h.tr.event(ssf.SessionRevoked, map[string]any{"format": "iss_sub", "iss": "https://other.example", "sub": "sub-alice"}, nil)); got != 202 || h.revoked(sid) {
		t.Errorf("another issuer's subject revoked alice's session")
	}
	// Verification.
	if got, e := h.pushClaims(h.tr.event(ssf.Verification, map[string]any{"format": "opaque", "id": "stream-1"}, map[string]any{"state": "abc"})); got != 202 {
		t.Fatalf("verification: %d %s", got, e)
	}
	var verified bool
	_ = h.db.Super.QueryRow(ctx, `SELECT last_verified_at IS NOT NULL FROM ssf_receivers`).Scan(&verified)
	if !verified {
		t.Error("verification not recorded")
	}
	// The account disabled at the IdP: frozen, every session ended, and
	// (by default) every API token revoked.
	if h.liveTokens() == 0 {
		t.Fatal("alice has no tokens to begin with")
	}
	complexSub := map[string]any{"format": "complex", "user": aliceSub, "session": map[string]any{"format": "opaque", "id": "s1"}}
	if got, e := h.pushClaims(h.tr.event(ssf.AccountDisabled, complexSub, map[string]any{"reason": "hijacking"})); got != 202 {
		t.Fatalf("account disabled: %d %s", got, e)
	}
	var reason string
	if err := h.db.Super.QueryRow(ctx, `SELECT frozen_reason FROM principals WHERE id = $1 AND frozen_at IS NOT NULL`, fixture.Alice).Scan(&reason); err != nil {
		t.Fatalf("not frozen: %v", err)
	}
	if !strings.Contains(reason, "disabled") || !h.revoked(sid) {
		t.Errorf("frozen %q, session revoked %v", reason, h.revoked(sid))
	}
	if n := h.liveTokens(); n != 0 {
		t.Errorf("%d of alice's tokens left", n)
	}
}

// TestAccountDisabledKeepsTokens: a receiver told not to revoke tokens
// (SCIM deprovisions there) still freezes and ends sessions.
func TestAccountDisabledKeepsTokens(t *testing.T) {
	t.Parallel()
	h := newHarness(t, true)
	if _, err := h.db.Super.Exec(ctx, `UPDATE ssf_receivers SET revoke_tokens = false`); err != nil {
		t.Fatal(err)
	}
	before := h.liveTokens()
	sid := h.session()
	if got, e := h.pushClaims(h.tr.event(ssf.AccountPurged, aliceSub, nil)); got != 202 {
		t.Fatalf("account purged: %d %s", got, e)
	}
	var frozen bool
	_ = h.db.Super.QueryRow(ctx, `SELECT frozen_at IS NOT NULL FROM principals WHERE id = $1`, fixture.Alice).Scan(&frozen)
	if !frozen || !h.revoked(sid) {
		t.Errorf("frozen %v, session revoked %v", frozen, h.revoked(sid))
	}
	if n := h.liveTokens(); before == 0 || n != before {
		t.Errorf("tokens %d before, %d after", before, n)
	}
}

// liveTokens is how many of alice's API tokens aren't revoked.
func (h *harness) liveTokens() int {
	h.t.Helper()
	var n int
	if err := h.db.Super.QueryRow(ctx, `SELECT count(*) FROM credentials WHERE principal_id = $1 AND kind = 'token' AND revoked_at IS NULL`, fixture.Alice).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}
