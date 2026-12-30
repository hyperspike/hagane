package ssf_test

import (
	"bytes"
	"context"
	"errors"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/ssf"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

const peer = "77777777-7777-4777-8777-777777777777"

// txHarness is Hagane as a transmitter, and as the receiver of its own
// signals (the acme enterprise's identity provider "peer", whose SSF
// transmitter is Hagane), on one TLS server.
type txHarness struct {
	t    *testing.T
	db   *pgtest.DB
	ts   *httptest.Server
	tx   *ssf.Transmitter
	keys *issuer.Issuer
	// keys384 sign the SETs of receivers that chose ES384.
	keys384 *issuer.Issuer
	token   string
	recv    string // the receiver's id
	now     atomic.Pointer[time.Time]
	// fails is how many pushes /fail has refused; failCode its answer.
	fails    atomic.Int64
	failCode atomic.Int64
}

func newTxHarness(t *testing.T) *txHarness {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	h := &txHarness{t: t, db: d}
	var mux http.Handler
	h.ts = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mux.ServeHTTP(w, r) }))
	t.Cleanup(h.ts.Close)
	m := http.NewServeMux()
	m.HandleFunc("POST /fail", func(w http.ResponseWriter, _ *http.Request) {
		h.fails.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(h.failCode.Load()))
		_, _ = w.Write([]byte(`{"err":"invalid_request","description":"not today"}`))
	})
	ssf.New(d.App, ssf.Options{BaseURL: h.ts.URL, HTTPClient: h.ts.Client()}).Register(m)
	h.keys = issuer.New(d.App, issuer.Options{URL: h.ts.URL, Keys: issuer.NewDBKeysFor(d.App, nil, issuer.PurposeSSF, jose.ES256)})
	if err := h.keys.Init(ctx); err != nil {
		t.Fatal(err)
	}
	h.keys384 = issuer.New(d.App, issuer.Options{URL: h.ts.URL, Keys: issuer.NewDBKeysFor(d.App, nil, issuer.PurposeSSFES384, jose.ES384), Alg: jose.ES384})
	if err := h.keys384.Init(ctx); err != nil {
		t.Fatal(err)
	}
	h.tx = ssf.NewTransmitter(d.App, ssf.TransmitterOptions{BaseURL: h.ts.URL, Keys: h.keys, KeysES384: h.keys384, HTTPClient: h.ts.Client(),
		Now: func() time.Time {
			if p := h.now.Load(); p != nil {
				return *p
			}
			return time.Now()
		}})
	h.tx.Register(m)
	mux = m
	// The receiving side: Hagane's receiver for the provider "peer", whose
	// transmitter is this Hagane; alice is linked to it by her id.
	if _, err := d.Super.Exec(ctx, `INSERT INTO identity_providers (id, enterprise_id, slug, issuer, client_id)
		VALUES ($1, $2, 'peer', 'https://peer.example', 'hagane')`, peer, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO external_identities (provider_id, subject, principal_id, email)
		VALUES ($1, $2, $3, 'alice@acme.example')`, peer, fixture.Alice, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO ssf_receivers (provider_id, enterprise_id, issuer, jwks_uri, audience, created_at, updated_at)
		VALUES ($1, $2, $3, '', $4, now(), now())`, peer, fixture.EnterpriseAcme, h.ts.URL, ssf.PushURL(h.ts.URL, "peer")); err != nil {
		t.Fatal(err)
	}
	// A receiver of acme's signals, as an owner makes one.
	tok, hash, err := ssf.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	h.token, h.recv = tok, uuid.NewString()
	if _, err := d.Super.Exec(ctx, `INSERT INTO ssf_tx_receivers (id, enterprise_id, name, token_hash, created_at)
		VALUES ($1, $2, 'peer', $3, now())`, h.recv, fixture.EnterpriseAcme, hash); err != nil {
		t.Fatal(err)
	}
	return h
}

// call is a stream management API request with the receiver's token (tok
// if given): the status and the decoded answer.
func (h *txHarness) call(method, path string, body any, tok ...string) (int, any) {
	h.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, h.ts.URL+path, r)
	bearer := h.token
	if len(tok) > 0 {
		bearer = tok[0]
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// audit writes an audit record of acme's, as a handler or the detector would.
func (h *txHarness) audit(event, operation, resource string, detail map[string]any) {
	h.t.Helper()
	if detail == nil {
		detail = map[string]any{}
	}
	js, _ := json.Marshal(detail)
	if _, err := h.db.Super.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
		VALUES ($1, now(), $2, $3, 'bob', 'user', $4, $5)`, fixture.EnterpriseAcme, event, operation, resource, js); err != nil {
		h.t.Fatal(err)
	}
}

func (h *txHarness) deliver() int {
	h.t.Helper()
	n, err := h.tx.Deliver(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *txHarness) queued(stream string) int {
	h.t.Helper()
	var n int
	if err := h.db.Super.QueryRow(ctx, `SELECT count(*) FROM ssf_tx_events WHERE stream_id = $1`, stream).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *txHarness) createStream(delivery map[string]any) string {
	h.t.Helper()
	code, out := h.call("POST", "/ssf/stream", map[string]any{"delivery": delivery, "events_requested": ssf.Supported, "description": "test"})
	if code != 201 {
		h.t.Fatalf("create: %d %v", code, out)
	}
	return out.(map[string]any)["stream_id"].(string)
}

func TestTransmitterMetadata(t *testing.T) {
	t.Parallel()
	h := newTxHarness(t)
	resp, err := h.ts.Client().Get(h.ts.URL + "/.well-known/ssf-configuration")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var meta map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&meta)
	if meta["issuer"] != h.ts.URL || meta["jwks_uri"] != h.ts.URL+"/ssf/jwks.json" || meta["configuration_endpoint"] != h.ts.URL+"/ssf/stream" ||
		meta["spec_version"] != "1_0" || meta["default_subjects"] != "ALL" {
		t.Fatalf("metadata %v", meta)
	}
	// The SET keys are their own: none of the issuer's.
	set, err := h.keys.JWKS(ctx)
	if err != nil || len(set.Keys) != 1 {
		t.Fatalf("jwks %v %v", set, err)
	}
	var n int
	_ = h.db.Super.QueryRow(ctx, `SELECT count(*) FROM signing_keys WHERE purpose = 'ssf' AND kid = $1`, set.Keys[0].KeyID).Scan(&n)
	if n != 1 {
		t.Fatal("the SET key isn't the ssf purpose's")
	}
}

func TestTransmitterAuth(t *testing.T) {
	t.Parallel()
	h := newTxHarness(t)
	if code, _ := h.call("GET", "/ssf/stream", nil, ""); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := h.call("GET", "/ssf/stream", nil, ssf.TokenPrefix+"nope"); code != 401 {
		t.Fatalf("bad token: %d", code)
	}
	sid := h.createStream(map[string]any{"method": ssf.DeliveryPoll})
	// Another receiver, of another enterprise, doesn't see it.
	tok, hash, _ := ssf.NewToken()
	if _, err := h.db.Super.Exec(ctx, `INSERT INTO ssf_tx_receivers (id, enterprise_id, name, token_hash, created_at)
		VALUES (gen_random_uuid(), $1, 'other', $2, now())`, fixture.EnterpriseOther, hash); err != nil {
		t.Fatal(err)
	}
	if code, _ := h.call("GET", "/ssf/stream?stream_id="+sid, nil, tok); code != 404 {
		t.Fatalf("another's stream: %d", code)
	}
	if code, out := h.call("GET", "/ssf/stream", nil, tok); code != 200 || len(out.([]any)) != 0 {
		t.Fatalf("another's list: %d %v", code, out)
	}
	if code, _ := h.call("DELETE", "/ssf/stream?stream_id="+sid, nil, tok); code != 404 {
		t.Fatalf("another deletes it: %d", code)
	}
	// Five streams at most.
	for range ssf.MaxStreams - 1 {
		h.createStream(map[string]any{"method": ssf.DeliveryPoll})
	}
	if code, _ := h.call("POST", "/ssf/stream", map[string]any{"delivery": map[string]any{"method": ssf.DeliveryPoll}}); code != 409 {
		t.Fatalf("a sixth: %d", code)
	}
	if code, _ := h.call("POST", "/ssf/stream", map[string]any{"delivery": map[string]any{"method": ssf.DeliveryPush, "endpoint_url": "http://plain.example"}}); code != 400 {
		t.Fatalf("http push: %d", code)
	}
}

func TestTransmitterStreamManagement(t *testing.T) {
	t.Parallel()
	h := newTxHarness(t)
	sid := h.createStream(map[string]any{"method": ssf.DeliveryPush, "endpoint_url": ssf.PushURL(h.ts.URL, "peer")})
	code, out := h.call("GET", "/ssf/stream?stream_id="+sid, nil)
	c := out.(map[string]any)
	if code != 200 || c["iss"] != h.ts.URL || c["aud"] != ssf.PushURL(h.ts.URL, "peer") || len(c["events_delivered"].([]any)) != len(ssf.Supported) {
		t.Fatalf("read: %d %v", code, c)
	}
	code, out = h.call("PATCH", "/ssf/stream", map[string]any{"stream_id": sid, "events_requested": []string{ssf.SessionRevoked, "https://example.com/nope"}})
	c = out.(map[string]any)
	if code != 200 || len(c["events_delivered"].([]any)) != 1 || len(c["events_requested"].([]any)) != 2 || c["description"] != "test" {
		t.Fatalf("update: %d %v", code, c)
	}
	code, out = h.call("PUT", "/ssf/stream", map[string]any{"stream_id": sid, "delivery": map[string]any{"method": ssf.DeliveryPoll}})
	c = out.(map[string]any)
	if code != 200 || c["description"] != nil || c["delivery"].(map[string]any)["endpoint_url"] != h.ts.URL+"/ssf/streams/"+sid+"/poll" {
		t.Fatalf("replace: %d %v", code, c)
	}
	code, out = h.call("POST", "/ssf/status", map[string]any{"stream_id": sid, "status": "paused", "reason": "maintenance"})
	if code != 200 || out.(map[string]any)["status"] != "paused" {
		t.Fatalf("status: %d %v", code, out)
	}
	if code, out = h.call("GET", "/ssf/status?stream_id="+sid, nil); code != 200 || out.(map[string]any)["reason"] != "maintenance" {
		t.Fatalf("get status: %d %v", code, out)
	}
	if code, _ = h.call("DELETE", "/ssf/stream?stream_id="+sid, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ = h.call("GET", "/ssf/stream?stream_id="+sid, nil); code != 404 {
		t.Fatalf("deleted: %d", code)
	}
	var n int
	_ = h.db.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event LIKE 'ssf.stream.%' AND actor_kind = 'ssf'`).Scan(&n)
	if n != 5 {
		t.Errorf("%d audit records of the receiver's changes, want 5", n)
	}
}

// TestTransmitToHagane is the transmitter pushing to Hagane's own
// receiver: verification, a revoked session, a removed subject, and a
// freeze, which the receiver acts on.
func TestTransmitToHagane(t *testing.T) {
	t.Parallel()
	h := newTxHarness(t)
	push := h.createStream(map[string]any{"method": ssf.DeliveryPush, "endpoint_url": ssf.PushURL(h.ts.URL, "peer")})
	poll := h.createStream(map[string]any{"method": ssf.DeliveryPoll})

	if code, _ := h.call("POST", "/ssf/verify", map[string]any{"stream_id": push, "state": "s1"}); code != 204 {
		t.Fatalf("verify: %d", code)
	}
	if code, _ := h.call("POST", "/ssf/verify", map[string]any{"stream_id": push, "state": "s2"}); code != 429 {
		t.Fatalf("verify again at once: %d", code)
	}
	if n := h.deliver(); n != 1 {
		t.Fatalf("pushed %d, want the verification", n)
	}
	var verified bool
	_ = h.db.Super.QueryRow(ctx, `SELECT last_verified_at IS NOT NULL FROM ssf_receivers WHERE provider_id = $1`, peer).Scan(&verified)
	if !verified {
		t.Fatal("the receiver didn't take the verification")
	}

	// alice signs out a session of hers: her sessions from the provider end.
	var sess string
	if err := h.db.Super.QueryRow(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, provider_id)
		VALUES ($1, 'session', sha256(gen_random_uuid()::text::bytea), $2) RETURNING id`, fixture.Alice, peer).Scan(&sess); err != nil {
		t.Fatal(err)
	}
	h.audit("user.session.revoked", "revokeUserSession", "principal:"+fixture.Alice, map[string]any{"session_id": uuid.NewString()})
	// Neither one org's freeze, nor an unrelated record, nor a bot's, make a SET.
	h.audit("repo.created", "createRepository", "repo:"+uuid.NewString(), nil)
	if n := h.deliver(); n != 1 {
		t.Fatalf("pushed %d, want 1", n)
	}
	var revoked bool
	_ = h.db.Super.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM credentials WHERE id = $1`, sess).Scan(&revoked)
	if !revoked {
		t.Fatal("the session-revoked SET didn't end alice's session")
	}

	// Removed, alice's events aren't sent; added again, they are.
	if code, _ := h.call("POST", "/ssf/subjects:remove", map[string]any{"stream_id": push,
		"subject": map[string]any{"format": "email", "email": "Alice@acme.example"}}); code != 204 {
		t.Fatalf("remove: %d", code)
	}
	h.audit("security.frozen", "freezeEnterpriseMember", "principal:"+fixture.Alice, map[string]any{"login": "alice"})
	if n := h.deliver(); n != 0 || h.queued(push) != 0 {
		t.Fatalf("pushed %d for a removed subject", n)
	}
	if code, _ := h.call("POST", "/ssf/subjects:add", map[string]any{"stream_id": push,
		"subject": map[string]any{"format": "iss_sub", "iss": h.ts.URL, "sub": fixture.Alice}}); code != 200 {
		t.Fatalf("add: %d", code)
	}
	// An unknown subject is taken all the same.
	if code, _ := h.call("POST", "/ssf/subjects:add", map[string]any{"stream_id": push,
		"subject": map[string]any{"format": "email", "email": "nobody@example.com"}}); code != 200 {
		t.Fatalf("add unknown: %d", code)
	}
	h.audit("security.frozen", "detect", "principal:"+fixture.Alice, map[string]any{"rule": "impossible-travel"})
	if n := h.deliver(); n != 1 {
		t.Fatalf("pushed %d, want the freeze", n)
	}
	var frozen bool
	_ = h.db.Super.QueryRow(ctx, `SELECT frozen_at IS NOT NULL FROM principals WHERE id = $1`, fixture.Alice).Scan(&frozen)
	if !frozen {
		t.Fatal("the account-disabled SET didn't freeze alice")
	}
	var detail string
	_ = h.db.Super.QueryRow(ctx, `SELECT detail::text FROM audit_log WHERE event = 'ssf.event.received' ORDER BY seq DESC LIMIT 1`).Scan(&detail)
	if !strings.Contains(detail, "account-disabled") || !strings.Contains(detail, `"principal": "alice"`) {
		t.Fatalf("received %s", detail)
	}

	// The polled stream held every one: session-revoked, and both freezes.
	code, out := h.call("POST", "/ssf/streams/"+poll+"/poll", map[string]any{"maxEvents": 2})
	sets := out.(map[string]any)["sets"].(map[string]any)
	if code != 200 || len(sets) != 2 || out.(map[string]any)["moreAvailable"] != true {
		t.Fatalf("poll: %d %v", code, out)
	}
	var acks []string
	for jti, s := range sets {
		acks = append(acks, jti)
		checkSET(t, h, s.(string), jti, h.ts.URL+"/ssf/streams/"+poll)
	}
	code, out = h.call("POST", "/ssf/streams/"+poll+"/poll", map[string]any{"ack": acks})
	if code != 200 || len(out.(map[string]any)["sets"].(map[string]any)) != 1 {
		t.Fatalf("poll after ack: %d %v", code, out)
	}
	var last []string
	for jti := range out.(map[string]any)["sets"].(map[string]any) {
		last = append(last, jti)
	}
	code, out = h.call("POST", "/ssf/streams/"+poll+"/poll", map[string]any{"setErrs": map[string]any{last[0]: map[string]any{"err": "invalid_request"}}})
	if code != 200 || len(out.(map[string]any)["sets"].(map[string]any)) != 0 || h.queued(poll) != 0 {
		t.Fatalf("poll after setErrs: %d %v", code, out)
	}
	if code, _ := h.call("POST", "/ssf/streams/"+push+"/poll", map[string]any{}); code != 400 {
		t.Fatalf("polling a push stream: %d", code)
	}
}

// checkSET verifies a SET with the transmitter's published keys, and its
// claims as SSF 1.0 has them.
func checkSET(t *testing.T, h *txHarness, s, jti, aud string) {
	t.Helper()
	tok, err := jwt.ParseSigned(s, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatal(err)
	}
	if typ := tok.Headers[0].ExtraHeaders[jose.HeaderType]; typ != "secevent+jwt" {
		t.Fatalf("typ %v", typ)
	}
	resp, err := h.ts.Client().Get(h.ts.URL + "/ssf/jwks.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var set jose.JSONWebKeySet
	_ = json.NewDecoder(resp.Body).Decode(&set)
	keys := set.Key(tok.Headers[0].KeyID)
	if len(keys) != 1 {
		t.Fatalf("kid %q isn't published", tok.Headers[0].KeyID)
	}
	var c map[string]any
	if err := tok.Claims(keys[0].Key, &c); err != nil {
		t.Fatal(err)
	}
	if c["iss"] != h.ts.URL || c["aud"] != aud || c["jti"] != jti || c["exp"] != nil || c["sub"] != nil || len(c["events"].(map[string]any)) != 1 {
		t.Fatalf("claims %v", c)
	}
	// Hagane's issuer and the person's id: no address unless an owner
	// turned include_email on.
	sub := c["sub_id"].(map[string]any)
	if sub["format"] != "iss_sub" || sub["iss"] != h.ts.URL || sub["sub"] != fixture.Alice {
		t.Fatalf("sub_id %v", sub)
	}
}

// poll takes what a polled stream holds, acknowledging it: the SETs'
// subjects.
func (h *txHarness) pollSubjects(stream string) []map[string]any {
	h.t.Helper()
	code, out := h.call("POST", "/ssf/streams/"+stream+"/poll", map[string]any{})
	if code != 200 {
		h.t.Fatalf("poll: %d %v", code, out)
	}
	var subs []map[string]any
	var acks []string
	for jti, s := range out.(map[string]any)["sets"].(map[string]any) {
		acks = append(acks, jti)
		tok, err := jwt.ParseSigned(s.(string), []jose.SignatureAlgorithm{jose.ES256})
		if err != nil {
			h.t.Fatal(err)
		}
		var c map[string]any
		if err := tok.UnsafeClaimsWithoutVerification(&c); err != nil {
			h.t.Fatal(err)
		}
		subs = append(subs, c["sub_id"].(map[string]any))
	}
	if len(acks) > 0 {
		if code, _ := h.call("POST", "/ssf/streams/"+stream+"/poll", map[string]any{"ack": acks, "maxEvents": 0}); code != 200 {
			h.t.Fatalf("ack: %d", code)
		}
	}
	return subs
}

// TestTransmitterIncludeEmail: a SET names its person by Hagane's
// iss_sub alone, unless the stream's owner turns include_email on; the
// receiver can't turn it on itself.
func TestTransmitterIncludeEmail(t *testing.T) {
	t.Parallel()
	h := newTxHarness(t)
	code, out := h.call("POST", "/ssf/stream", map[string]any{"delivery": map[string]any{"method": ssf.DeliveryPoll},
		"events_requested": ssf.Supported, "include_email": true})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	sid := out.(map[string]any)["stream_id"].(string)
	if code, _ := h.call("PATCH", "/ssf/stream", map[string]any{"stream_id": sid, "include_email": true}); code != 200 {
		t.Fatalf("update: %d", code)
	}
	var on bool
	_ = h.db.Super.QueryRow(ctx, `SELECT include_email FROM ssf_tx_streams WHERE id = $1`, sid).Scan(&on)
	if on {
		t.Fatal("the receiver turned include_email on")
	}
	h.audit("user.sessions.revoked", "revokeOtherUserSessions", "principal:"+fixture.Alice, nil)
	h.deliver()
	subs := h.pollSubjects(sid)
	if len(subs) != 1 || subs[0]["format"] != "iss_sub" || subs[0]["sub"] != fixture.Alice || subs[0]["email"] != nil {
		t.Fatalf("subjects by default %v", subs)
	}
	// The owner turns it on: the address is an alias.
	if _, err := h.db.Super.Exec(ctx, `UPDATE ssf_tx_streams SET include_email = true WHERE id = $1`, sid); err != nil {
		t.Fatal(err)
	}
	h.audit("user.sessions.revoked", "revokeOtherUserSessions", "principal:"+fixture.Alice, nil)
	h.deliver()
	subs = h.pollSubjects(sid)
	if len(subs) != 1 || subs[0]["format"] != "aliases" {
		t.Fatalf("subjects with email %v", subs)
	}
	ids := subs[0]["identifiers"].([]any)
	if len(ids) != 2 || ids[0].(map[string]any)["sub"] != fixture.Alice || ids[1].(map[string]any)["format"] != "email" ||
		!strings.EqualFold(ids[1].(map[string]any)["email"].(string), "alice@acme.example") {
		t.Fatalf("identifiers %v", ids)
	}
}

// TestTransmitterOwnerStatusSticks: a receiver pauses and resumes its own
// stream, but can't change a status an owner paused or disabled (403, SSF
// 1.0 §8.1.2.2); only an owner can.
func TestTransmitterOwnerStatusSticks(t *testing.T) {
	t.Parallel()
	h := newTxHarness(t)
	sid := h.createStream(map[string]any{"method": ssf.DeliveryPoll})
	status := func(st string) int {
		t.Helper()
		code, _ := h.call("POST", "/ssf/status", map[string]any{"stream_id": sid, "status": st, "reason": "receiver"})
		return code
	}
	if c := status("paused"); c != 200 {
		t.Fatalf("the receiver pauses: %d", c)
	}
	if c := status("enabled"); c != 200 {
		t.Fatalf("the receiver resumes its pause: %d", c)
	}
	if c := status("disabled"); c != 200 {
		t.Fatalf("the receiver disables: %d", c)
	}
	if c := status("enabled"); c != 200 {
		t.Fatalf("the receiver enables its disable: %d", c)
	}
	owner := func(st string) {
		t.Helper()
		alice := uuid.MustParse(fixture.Alice)
		ok, err := ssf.SetStatus(ctx, db.New(h.db.App), uuid.MustParse(fixture.EnterpriseAcme), uuid.MustParse(sid), nil, &alice, st, "owner", time.Now())
		if err != nil || !ok {
			t.Fatalf("the owner sets %s: %v %v", st, ok, err)
		}
	}
	for _, held := range []string{"paused", "disabled"} {
		owner(held)
		for _, st := range []string{"enabled", "paused", "disabled"} {
			code, out := h.call("POST", "/ssf/status", map[string]any{"stream_id": sid, "status": st})
			if code != 403 || !strings.Contains(out.(map[string]any)["description"].(string), "owner") {
				t.Fatalf("the receiver sets %s over the owner's %s: %d %v", st, held, code, out)
			}
		}
		var got, by, who string
		_ = h.db.Super.QueryRow(ctx, `SELECT status, status_by, coalesce(status_by_principal::text, '') FROM ssf_tx_streams WHERE id = $1`, sid).Scan(&got, &by, &who)
		if got != held || by != "owner" || who != fixture.Alice {
			t.Fatalf("after the receiver's tries: %s by %s (%s)", got, by, who)
		}
		if code, out := h.call("GET", "/ssf/status?stream_id="+sid, nil); code != 200 || out.(map[string]any)["status"] != held {
			t.Fatalf("get status: %d %v", code, out)
		}
	}
	// The owner lifts it: the receiver may pause again.
	owner("enabled")
	if c := status("paused"); c != 200 {
		t.Fatalf("the receiver pauses after the owner enabled: %d", c)
	}
	var by string
	_ = h.db.Super.QueryRow(ctx, `SELECT status_by FROM ssf_tx_streams WHERE id = $1`, sid).Scan(&by)
	if by != "receiver" {
		t.Fatalf("status_by %s", by)
	}
	// A refused change isn't audited as the receiver's.
	var n int
	_ = h.db.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'ssf.stream.status'`).Scan(&n)
	if n != 5 {
		t.Errorf("%d status changes audited, want 5", n)
	}
}

// TestTransmitterRevokedToken: a receiver's revoked token opens nothing.
func TestTransmitterRevokedToken(t *testing.T) {
	t.Parallel()
	h := newTxHarness(t)
	if code, _ := h.call("GET", "/ssf/stream", nil); code != 200 {
		t.Fatalf("live: %d", code)
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE ssf_tx_receivers SET token_revoked_at = now() WHERE id = $1`, h.recv); err != nil {
		t.Fatal(err)
	}
	if code, _ := h.call("GET", "/ssf/stream", nil); code != 401 {
		t.Fatalf("revoked: %d", code)
	}
}

func TestTransmitterPushFailures(t *testing.T) {
	t.Parallel()
	h := newTxHarness(t)
	sid := h.createStream(map[string]any{"method": ssf.DeliveryPush, "endpoint_url": h.ts.URL + "/fail"})
	h.failCode.Store(503)
	h.audit("user.sessions.revoked", "revokeOtherUserSessions", "principal:"+fixture.Alice, map[string]any{"count": 2})
	if n := h.deliver(); n != 0 || h.fails.Load() != 1 || h.queued(sid) != 1 {
		t.Fatalf("pushed %d, %d attempts, %d queued", n, h.fails.Load(), h.queued(sid))
	}
	var lastErr string
	var wait int
	_ = h.db.Super.QueryRow(ctx, `SELECT last_error, extract(epoch FROM retry_after - last_attempt_at)::int
		FROM ssf_tx_streams WHERE id = $1`, sid).Scan(&lastErr, &wait)
	if !strings.Contains(lastErr, "503") || wait != 10 {
		t.Fatalf("after a failure: %q, wait %ds", lastErr, wait)
	}
	// It waits: no attempt before retry_after.
	h.deliver()
	if h.fails.Load() != 1 {
		t.Fatalf("%d attempts while waiting", h.fails.Load())
	}
	// Then a 400 is the receiver refusing the SET: it is dropped.
	later := time.Now().Add(time.Minute)
	h.now.Store(&later)
	h.failCode.Store(400)
	h.deliver()
	_ = h.db.Super.QueryRow(ctx, `SELECT last_error FROM ssf_tx_streams WHERE id = $1`, sid).Scan(&lastErr)
	if h.fails.Load() != 2 || h.queued(sid) != 0 || !strings.Contains(lastErr, "not today") || !strings.Contains(lastErr, "sessions-revoked") {
		t.Fatalf("after a refusal: %d attempts, %d queued, %q", h.fails.Load(), h.queued(sid), lastErr)
	}
	// Disabled, nothing is held.
	if code, _ := h.call("POST", "/ssf/status", map[string]any{"stream_id": sid, "status": "disabled"}); code != 200 {
		t.Fatalf("disable: %d", code)
	}
	h.audit("user.sessions.revoked", "revokeOtherUserSessions", "principal:"+fixture.Alice, nil)
	h.deliver()
	if h.queued(sid) != 0 || h.fails.Load() != 2 {
		t.Fatal("a disabled stream held or sent an event")
	}
}

// A confirmed finding about a token is RISC credential-compromise about
// the token's owner, not whom the finding is about: leaked-token-push's
// finding is about whoever pushed the token, which may be someone else's.
func TestTransmitCredentialCompromiseSubject(t *testing.T) {
	t.Parallel()
	h := newTxHarness(t)
	poll := h.createStream(map[string]any{"method": ssf.DeliveryPoll})
	var tok, finding string
	if err := h.db.Super.QueryRow(ctx, `SELECT id FROM credentials WHERE principal_id = $1 AND kind = 'token' LIMIT 1`,
		fixture.Alice).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	// bob pushed alice's token.
	if err := h.db.Super.QueryRow(ctx, `INSERT INTO security_findings (enterprise_id, rule_id, severity, group_key, mode, principal_id,
		credential_id, first_at, last_at, state) VALUES ($1, 'leaked-token-push', 'high', $2, 'notify', $3, $4, now(), now(), 'confirmed')
		RETURNING id`, fixture.EnterpriseAcme, "principal:"+fixture.Bob, fixture.Bob, tok).Scan(&finding); err != nil {
		t.Fatal(err)
	}
	h.audit("security.finding.confirmed", "confirmEnterpriseSecurityFinding", "security_finding:"+finding, nil)
	h.deliver()
	code, out := h.call("POST", "/ssf/streams/"+poll+"/poll", map[string]any{})
	sets := out.(map[string]any)["sets"].(map[string]any)
	if code != 200 || len(sets) != 1 {
		t.Fatalf("poll: %d %v", code, out)
	}
	for _, s := range sets {
		parsed, err := jwt.ParseSigned(s.(string), []jose.SignatureAlgorithm{jose.ES256})
		if err != nil {
			t.Fatal(err)
		}
		var c map[string]any
		if err := parsed.UnsafeClaimsWithoutVerification(&c); err != nil {
			t.Fatal(err)
		}
		ev := c["events"].(map[string]any)
		if _, ok := ev[ssf.CredentialCompromise]; !ok {
			t.Fatalf("events %v", ev)
		}
		// alice has an address from the provider, so her subject is aliases.
		js, _ := json.Marshal(c["sub_id"])
		if !strings.Contains(string(js), fixture.Alice) || strings.Contains(string(js), fixture.Bob) {
			t.Fatalf("sub_id %s, want alice's", js)
		}
	}
}

// polled is what a poll of stream gives: each SET's events, verified with
// the published keys as alg, acknowledged.
func (h *txHarness) polled(stream string, alg jose.SignatureAlgorithm) []map[string]any {
	h.t.Helper()
	code, out := h.call("POST", "/ssf/streams/"+stream+"/poll", map[string]any{})
	if code != 200 {
		h.t.Fatalf("poll: %d %v", code, out)
	}
	resp, err := h.ts.Client().Get(h.ts.URL + "/ssf/jwks.json")
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var jwks jose.JSONWebKeySet
	_ = json.NewDecoder(resp.Body).Decode(&jwks)
	var evs []map[string]any
	var acks []string
	for jti, s := range out.(map[string]any)["sets"].(map[string]any) {
		tok, err := jwt.ParseSigned(s.(string), []jose.SignatureAlgorithm{alg})
		if err != nil {
			h.t.Fatalf("%s: %v", alg, err)
		}
		keys := jwks.Key(tok.Headers[0].KeyID)
		if len(keys) != 1 || keys[0].Algorithm != string(alg) {
			h.t.Fatalf("kid %s: %+v", tok.Headers[0].KeyID, keys)
		}
		var c map[string]any
		if err := tok.Claims(keys[0].Key, &c); err != nil {
			h.t.Fatal(err)
		}
		evs = append(evs, c["events"].(map[string]any))
		acks = append(acks, jti)
	}
	if len(acks) > 0 {
		if code, _ := h.call("POST", "/ssf/streams/"+stream+"/poll", map[string]any{"ack": acks, "maxEvents": 0}); code != 200 {
			h.t.Fatalf("ack: %d", code)
		}
	}
	return evs
}

// finding makes one of alice's findings, at severity.
func (h *txHarness) finding(severity string) string {
	h.t.Helper()
	var id string
	if err := h.db.Super.QueryRow(ctx, `INSERT INTO security_findings (enterprise_id, rule_id, severity, group_key, mode, principal_id,
		first_at, last_at) VALUES ($1, 'impossible-travel', $2, $3, 'notify', $4, now(), now()) RETURNING id`,
		fixture.EnterpriseAcme, severity, "principal:"+fixture.Alice+"|"+uuid.NewString(), fixture.Alice).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// A risk-level-change says how a person's level changed from what the
// receiver was told: a high finding confirmed is no change, and sends
// nothing.
func TestTransmitRiskLevels(t *testing.T) {
	t.Parallel()
	h := newTxHarness(t)
	poll := h.createStream(map[string]any{"method": ssf.DeliveryPoll})
	risk := func(what string, cur, prev string) {
		t.Helper()
		h.deliver()
		evs := h.polled(poll, jose.ES256)
		if cur == "" {
			if len(evs) != 0 {
				t.Fatalf("%s: %v, want nothing", what, evs)
			}
			return
		}
		if len(evs) != 1 {
			t.Fatalf("%s: %d SETs %v", what, len(evs), evs)
		}
		e, _ := evs[0][ssf.RiskLevelChange].(map[string]any)
		p, has := e["previous_level"]
		if e == nil || e["current_level"] != cur || (prev == "" && has) || (prev != "" && p != prev) || e["principal"] != "USER" {
			t.Fatalf("%s: %v, want %s from %q", what, evs[0], cur, prev)
		}
	}
	high := h.finding("high")
	h.audit("security.finding.raised", "detect", "finding:"+high, nil)
	risk("a high finding", "HIGH", "")
	h.audit("security.finding.confirmed", "confirmEnterpriseSecurityFinding", "security_finding:"+high, nil)
	risk("the high finding confirmed", "", "")
	// A medium one too: alice is still HIGH.
	medium := h.finding("medium")
	h.audit("security.finding.raised", "detect", "finding:"+medium, nil)
	risk("a medium finding beside it", "", "")
	h.audit("security.finding.resolved", "resolveEnterpriseSecurityFinding", "security_finding:"+high, nil)
	risk("the high one resolved", "MEDIUM", "HIGH")
	h.audit("security.finding.confirmed", "confirmEnterpriseSecurityFinding", "security_finding:"+medium, nil)
	risk("the medium one confirmed", "HIGH", "MEDIUM")
	h.audit("security.finding.dismissed", "dismissEnterpriseSecurityFinding", "security_finding:"+medium, nil)
	risk("the medium one dismissed", "LOW", "HIGH")
	// Removed from the stream, alice's change isn't sent, nor counted as
	// told: added again, the next says it changed from what was told.
	if code, _ := h.call("POST", "/ssf/subjects:remove", map[string]any{"stream_id": poll,
		"subject": map[string]any{"format": "iss_sub", "iss": h.ts.URL, "sub": fixture.Alice}}); code != 204 {
		t.Fatalf("remove: %d", code)
	}
	again := h.finding("medium")
	h.audit("security.finding.raised", "detect", "finding:"+again, nil)
	risk("removed", "", "")
	if code, _ := h.call("POST", "/ssf/subjects:add", map[string]any{"stream_id": poll,
		"subject": map[string]any{"format": "iss_sub", "iss": h.ts.URL, "sub": fixture.Alice}}); code != 200 {
		t.Fatalf("add: %d", code)
	}
	h.audit("security.finding.confirmed", "confirmEnterpriseSecurityFinding", "security_finding:"+again, nil)
	risk("added again, confirmed", "HIGH", "LOW")
}

// A receiver that chose ES384 gets SETs signed ES384, verification
// included; both keys are published, and the metadata says so.
func TestTransmitES384(t *testing.T) {
	t.Parallel()
	h := newTxHarness(t)
	resp, err := h.ts.Client().Get(h.ts.URL + "/.well-known/ssf-configuration")
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&meta)
	resp.Body.Close()
	if algs, _ := meta["signing_alg_values_supported"].([]any); len(algs) != 2 || algs[0] != "ES256" || algs[1] != "ES384" {
		t.Fatalf("metadata algs %v", meta["signing_alg_values_supported"])
	}
	jwksAlgs := func() map[string]int {
		resp, err := h.ts.Client().Get(h.ts.URL + "/ssf/jwks.json")
		if err != nil {
			t.Fatal(err)
		}
		var jwks jose.JSONWebKeySet
		_ = json.NewDecoder(resp.Body).Decode(&jwks)
		resp.Body.Close()
		algs := map[string]int{}
		for _, k := range jwks.Keys {
			algs[k.Algorithm]++
		}
		return algs
	}
	// The ES384 key is published once a receiver uses it (or it was made).
	if algs := jwksAlgs(); algs["ES256"] != 1 || algs["ES384"] != 0 {
		t.Fatalf("jwks algs before any ES384 receiver %v", algs)
	}

	poll := h.createStream(map[string]any{"method": ssf.DeliveryPoll})
	// An existing stream's receiver changes to ES384: SETs from then on.
	h.audit("user.sessions.revoked", "revokeOtherUserSessions", "principal:"+fixture.Alice, nil)
	h.deliver()
	if evs := h.polled(poll, jose.ES256); len(evs) != 1 {
		t.Fatalf("ES256: %v", evs)
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE ssf_tx_receivers SET signing_alg = 'ES384' WHERE id = $1`, h.recv); err != nil {
		t.Fatal(err)
	}
	h.audit("user.sessions.revoked", "revokeOtherUserSessions", "principal:"+fixture.Alice, nil)
	h.deliver()
	if code, _ := h.call("POST", "/ssf/verify", map[string]any{"stream_id": poll, "state": "s1"}); code != 204 {
		t.Fatalf("verify: %d", code)
	}
	evs := h.polled(poll, jose.ES384)
	if len(evs) != 2 {
		t.Fatalf("ES384: %v", evs)
	}
	if algs := jwksAlgs(); algs["ES256"] != 1 || algs["ES384"] != 1 {
		t.Fatalf("jwks algs %v", algs)
	}

	// Without ES384 keys, such a receiver's SETs aren't signed at all.
	tx := ssf.NewTransmitter(h.db.App, ssf.TransmitterOptions{BaseURL: h.ts.URL, Keys: h.keys, HTTPClient: h.ts.Client()})
	h.audit("user.sessions.revoked", "revokeOtherUserSessions", "principal:"+fixture.Alice, nil)
	if _, err := tx.Deliver(ctx); err == nil || !strings.Contains(err.Error(), "ES384") {
		t.Fatalf("deliver without ES384 keys: %v", err)
	}
}

// brokenKeys is a keyring that can't be made or read: an OpenBao policy
// that doesn't cover the ES384 key.
type brokenKeys struct{ inits atomic.Int32 }

func (k *brokenKeys) Init(context.Context) error {
	k.inits.Add(1)
	return errors.New("permission denied")
}
func (*brokenKeys) Keys(context.Context) ([]issuer.PublicKey, error) {
	return nil, errors.New("permission denied")
}
func (*brokenKeys) Sign(context.Context, string, []byte) ([]byte, error) {
	return nil, errors.New("permission denied")
}
func (*brokenKeys) Rotate(context.Context) error { return errors.New("permission denied") }
func (*brokenKeys) Name() string                 { return "broken" }

// The ES384 key is made when it's first needed, not before: while no
// receiver chose ES384 an unmakeable one costs nothing (the JWKS is the
// ES256 keys); once one did, the JWKS says it can't be had.
func TestTransmitES384Lazy(t *testing.T) {
	t.Parallel()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	keys := issuer.New(d.App, issuer.Options{URL: "https://hagane.example", Keys: issuer.NewDBKeysFor(d.App, nil, issuer.PurposeSSF, jose.ES256)})
	if err := keys.Init(ctx); err != nil {
		t.Fatal(err)
	}
	broken := &brokenKeys{}
	tx := ssf.NewTransmitter(d.App, ssf.TransmitterOptions{BaseURL: "https://hagane.example", Keys: keys,
		KeysES384: issuer.New(d.App, issuer.Options{URL: "https://hagane.example", Keys: broken, Alg: jose.ES384})})
	m := http.NewServeMux()
	tx.Register(m)
	jwks := func() (int, jose.JSONWebKeySet) {
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ssf/jwks.json", nil))
		var set jose.JSONWebKeySet
		_ = json.Unmarshal(w.Body.Bytes(), &set)
		return w.Code, set
	}
	if code, set := jwks(); code != 200 || len(set.Keys) == 0 || broken.inits.Load() != 0 {
		t.Fatalf("no ES384 receiver: %d, %d keys, %d inits", code, len(set.Keys), broken.inits.Load())
	}
	if err := tx.EnsureES384(ctx); err == nil {
		t.Fatal("EnsureES384 with a broken key succeeded")
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO ssf_tx_receivers (id, enterprise_id, name, token_hash, signing_alg, created_at)
		VALUES ($1, $2, 'siem', $3, 'ES384', now())`, uuid.New(), fixture.EnterpriseAcme, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if code, _ := jwks(); code != http.StatusServiceUnavailable {
		t.Fatalf("an ES384 receiver with no key: %d, want 503", code)
	}
}
