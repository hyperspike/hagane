package server_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/secretscan"
	"github.com/hyperspike/hagane/internal/server"
)

func TestSSFTransmitterAPI(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	l, err := alice.ListSsfTransmitterReceiversWithResponse(ctx, "acme")
	want(t, "list, none yet", l, err, 200)
	if len(l.JSON200.Items) != 0 || !strings.HasSuffix(l.JSON200.ConfigurationUrl, "/.well-known/ssf-configuration") ||
		!strings.HasSuffix(l.JSON200.JwksUri, "/ssf/jwks.json") || len(l.JSON200.EventsSupported) == 0 {
		t.Fatalf("list %+v", l.JSON200)
	}
	c, err := alice.CreateSsfTransmitterReceiverWithResponse(ctx, "acme", client.CreateSSFTransmitterReceiver{Name: "siem"})
	want(t, "create a receiver", c, err, 201)
	if !strings.HasPrefix(c.JSON201.Token, "hgssf_") || c.JSON201.Receiver.Name != "siem" {
		t.Fatalf("created %+v", c.JSON201)
	}
	rid := c.JSON201.Receiver.Id
	var hash []byte
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT token_hash FROM ssf_tx_receivers WHERE id = $1`, rid).Scan(&hash)
	if len(hash) != 32 {
		t.Fatal("the token isn't kept as a hash")
	}
	if d, err := alice.CreateSsfTransmitterReceiverWithResponse(ctx, "acme", client.CreateSSFTransmitterReceiver{Name: "SIEM"}); err != nil || d.StatusCode() != 409 {
		t.Fatalf("the same name: %v %d", err, d.StatusCode())
	}
	s, err := alice.CreateSsfTransmitterStreamWithResponse(ctx, "acme", rid, client.CreateSSFTransmitterStream{EndpointUrl: "https://siem.example/ssf"})
	want(t, "create a stream", s, err, 201)
	st := s.JSON201
	if st.DeliveryMethod != "urn:ietf:rfc:8935" || st.Aud != "https://siem.example/ssf" || st.Status != "enabled" || len(st.EventsDelivered) != len(l.JSON200.EventsSupported) ||
		st.IncludeEmail {
		t.Fatalf("stream %+v", st)
	}
	if b, err := alice.CreateSsfTransmitterStreamWithResponse(ctx, "acme", rid, client.CreateSSFTransmitterStream{EndpointUrl: "http://plain.example"}); err != nil || b.StatusCode() != 400 {
		t.Fatalf("an http endpoint: %v %d", err, b.StatusCode())
	}
	paused := client.SSFTransmitterStreamStatus("paused")
	u, err := alice.UpdateSsfTransmitterStreamWithResponse(ctx, "acme", st.Id, client.UpdateSSFTransmitterStream{Status: &paused, Reason: ptr("change window")})
	want(t, "pause", u, err, 200)
	if u.JSON200.Status != "paused" || u.JSON200.StatusReason != "change window" || u.JSON200.StatusBy != "owner" || u.JSON200.StatusByLogin != "alice" ||
		u.JSON200.IncludeEmail {
		t.Fatalf("paused %+v", u.JSON200)
	}
	// include_email alone leaves the status as it was.
	u, err = alice.UpdateSsfTransmitterStreamWithResponse(ctx, "acme", st.Id, client.UpdateSSFTransmitterStream{IncludeEmail: ptr(true)})
	want(t, "include email", u, err, 200)
	if !u.JSON200.IncludeEmail || u.JSON200.Status != "paused" || u.JSON200.StatusByLogin != "alice" {
		t.Fatalf("include email %+v", u.JSON200)
	}
	if b, err := alice.UpdateSsfTransmitterStreamWithResponse(ctx, "acme", st.Id, client.UpdateSSFTransmitterStream{Reason: ptr("why")}); err != nil || b.StatusCode() != 400 {
		t.Fatalf("a reason alone: %v %d", err, b.StatusCode())
	}
	// A stream the owner makes may name people by address from the start.
	e, err := alice.CreateSsfTransmitterStreamWithResponse(ctx, "acme", rid, client.CreateSSFTransmitterStream{EndpointUrl: "https://siem.example/e", IncludeEmail: ptr(true)})
	want(t, "create a stream with email", e, err, 201)
	if !e.JSON201.IncludeEmail {
		t.Fatalf("with email %+v", e.JSON201)
	}
	if d, err := alice.DeleteSsfTransmitterStreamWithResponse(ctx, "acme", e.JSON201.Id); err != nil || d.StatusCode() != 204 {
		t.Fatalf("delete it: %v %d", err, d.StatusCode())
	}

	// A new token: the old one stops working; a revoked one is live again.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE ssf_tx_receivers SET token_revoked_at = now(), token_revoked_reason = 'Revoked by the leaked-token-push rule.' WHERE id = $1`, rid); err != nil {
		t.Fatal(err)
	}
	l, err = alice.ListSsfTransmitterReceiversWithResponse(ctx, "acme")
	want(t, "list revoked", l, err, 200)
	if rv := l.JSON200.Items[0]; rv.TokenRevokedAt == nil || rv.TokenRevokedReason == nil || *rv.TokenRevokedReason == "" {
		t.Fatalf("revoked %+v", rv)
	}
	rot, err := alice.RotateSsfTransmitterReceiverTokenWithResponse(ctx, "acme", rid)
	want(t, "a new token", rot, err, 200)
	var newHash []byte
	var revoked bool
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT token_hash, token_revoked_at IS NOT NULL FROM ssf_tx_receivers WHERE id = $1`, rid).Scan(&newHash, &revoked)
	if !strings.HasPrefix(rot.JSON200.Token, "hgssf_") || string(newHash) == string(hash) || revoked || rot.JSON200.Receiver.TokenRevokedAt != nil ||
		len(rot.JSON200.Receiver.Streams) != 1 {
		t.Fatalf("rotated %+v", rot.JSON200)
	}
	l, err = alice.ListSsfTransmitterReceiversWithResponse(ctx, "acme")
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 1 || len(l.JSON200.Items[0].Streams) != 1 || l.JSON200.Items[0].Streams[0].Status != "paused" {
		t.Fatalf("list %+v", l.JSON200)
	}
	// Owners only: bob (a member) neither sees nor changes them; carol (of
	// another enterprise) doesn't either.
	if b, err := h.as(fixture.TokenBob).ListSsfTransmitterReceiversWithResponse(ctx, "acme"); err != nil || b.StatusCode() != 403 {
		t.Fatalf("bob lists: %v %d", err, b.StatusCode())
	}
	if b, err := h.as(fixture.TokenBob).DeleteSsfTransmitterStreamWithResponse(ctx, "acme", st.Id); err != nil || b.StatusCode() != 403 {
		t.Fatalf("bob deletes: %v %d", err, b.StatusCode())
	}
	if c, err := h.as(fixture.TokenCarol).ListSsfTransmitterReceiversWithResponse(ctx, "acme"); err != nil || c.StatusCode() == 200 {
		t.Fatalf("carol lists: %v %d", err, c.StatusCode())
	}
	d, err := alice.DeleteSsfTransmitterStreamWithResponse(ctx, "acme", st.Id)
	want(t, "delete the stream", d, err, 204)
	if d, err := alice.DeleteSsfTransmitterStreamWithResponse(ctx, "acme", st.Id); err != nil || d.StatusCode() != 404 {
		t.Fatalf("delete again: %v %d", err, d.StatusCode())
	}
	if _, err := alice.CreateSsfTransmitterStreamWithResponse(ctx, "acme", rid, client.CreateSSFTransmitterStream{EndpointUrl: "https://siem.example/ssf"}); err != nil {
		t.Fatal(err)
	}
	r, err := alice.DeleteSsfTransmitterReceiverWithResponse(ctx, "acme", rid)
	want(t, "delete the receiver", r, err, 204)
	var n int
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM ssf_tx_streams`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d streams left with their receiver gone", n)
	}
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event LIKE 'ssf.%'`).Scan(&n)
	// receiver created, stream created, paused, include_email, stream
	// created and deleted, token rotated, stream deleted, stream created,
	// receiver deleted.
	if n != 10 {
		t.Errorf("%d audit records, want 10", n)
	}
}

// TestLeakedSSFToken: a Shared Signals receiver's token pushed is raised
// by leaked-token-push and, enforcing, revoked: not frozen, and its
// pusher isn't frozen either. A new token from an owner opens again.
func TestLeakedSSFToken(t *testing.T) {
	t.Parallel()
	h := newSignalsHarness(t)
	srv := h.srv.Server
	alice := h.as(fixture.TokenAlice)
	for _, q := range []string{`UPDATE principals SET gitdb_id = 42 WHERE id = '` + fixture.Bob + `'`,
		`UPDATE repos SET gitdb_id = 7 WHERE id = '` + fixture.RepoWidgets + `'`} {
		if _, err := h.srv.DB.Super.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	mode := client.SecurityRuleEnforce
	u, err := alice.UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", "leaked-token-push", nil, client.UpdateSecurityRule{Mode: &mode})
	want(t, "enforce leaked-token-push", u, err, 200)
	c, err := alice.CreateSsfTransmitterReceiverWithResponse(ctx, "acme", client.CreateSSFTransmitterReceiver{Name: "siem"})
	want(t, "a receiver", c, err, 201)
	tok, rid := c.JSON201.Token, c.JSON201.Receiver.Id
	hash := sha256.Sum256([]byte(tok))
	var live int
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT hagane_live_token_count(ARRAY[$1::bytea])`, hash[:]).Scan(&live)
	if live != 1 {
		t.Fatalf("a receiver's token counts %d live", live)
	}
	if err := srv.RecordLeakedTokens(ctx, server.LeakedPush{Repo: 7, Pusher: 42, Ref: "refs/heads/main",
		Tokens: []server.LeakedToken{{Hash: hash, Path: "ssf.env", Line: 1, Redacted: secretscan.Redact(tok)}}}); err != nil {
		t.Fatal(err)
	}
	if err := srv.FlushSignals(ctx); err != nil {
		t.Fatal(err)
	}
	if err := srv.DetectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	l, err := alice.ListEnterpriseSecurityFindingsWithResponse(ctx, "acme", &client.ListEnterpriseSecurityFindingsParams{Rule: ptr("leaked-token-push")})
	want(t, "findings", l, err, 200)
	if len(l.JSON200.Items) != 1 {
		t.Fatalf("findings %+v", l.JSON200.Items)
	}
	f := l.JSON200.Items[0]
	if f.Actor != "bob" || f.Response != "revoked_ssf_token" || f.Evidence.Summary["leaked_ssf_receiver_id"] != rid.String() || f.Evidence.Summary["path"] != "ssf.env" {
		t.Fatalf("finding %+v", f)
	}
	var revoked, bobFrozen bool
	var reason string
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT token_revoked_at IS NOT NULL, token_revoked_reason FROM ssf_tx_receivers WHERE id = $1`, rid).Scan(&revoked, &reason)
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT frozen_at IS NOT NULL FROM principals WHERE id = $1`, fixture.Bob).Scan(&bobFrozen)
	if !revoked || !strings.Contains(reason, "leaked-token-push") || bobFrozen {
		t.Fatalf("revoked %v (%q), bob frozen %v", revoked, reason, bobFrozen)
	}
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT hagane_live_token_count(ARRAY[$1::bytea])`, hash[:]).Scan(&live)
	if live != 0 {
		t.Fatal("a revoked receiver's token is still live")
	}
	var audited int
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'ssf.receiver.token.revoked' AND resource = $1`, "ssf_receiver:"+rid.String()).Scan(&audited)
	if audited != 1 {
		t.Fatalf("%d revocations audited", audited)
	}
	r, err := alice.RotateSsfTransmitterReceiverTokenWithResponse(ctx, "acme", rid)
	want(t, "a new token", r, err, 200)
	fresh := sha256.Sum256([]byte(r.JSON200.Token))
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT hagane_live_token_count(ARRAY[$1::bytea, $2::bytea])`, hash[:], fresh[:]).Scan(&live)
	if live != 1 {
		t.Fatalf("after a new token, %d live, want the new one", live)
	}
}

// An owner chooses what a receiver's SETs are signed with: ES256 unless
// they say, ES384 at creation or later.
func TestSSFTransmitterReceiverAlg(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	c, err := alice.CreateSsfTransmitterReceiverWithResponse(ctx, "acme", client.CreateSSFTransmitterReceiver{Name: "idp"})
	want(t, "create", c, err, 201)
	if c.JSON201.Receiver.SigningAlg != "ES256" {
		t.Fatalf("default alg %q", c.JSON201.Receiver.SigningAlg)
	}
	c, err = alice.CreateSsfTransmitterReceiverWithResponse(ctx, "acme", client.CreateSSFTransmitterReceiver{Name: "siem", SigningAlg: ptr(client.ES384)})
	want(t, "create ES384", c, err, 201)
	if c.JSON201.Receiver.SigningAlg != "ES384" {
		t.Fatalf("alg %q", c.JSON201.Receiver.SigningAlg)
	}
	rid := c.JSON201.Receiver.Id
	u, err := alice.UpdateSsfTransmitterReceiverWithResponse(ctx, "acme", rid, client.UpdateSSFTransmitterReceiver{SigningAlg: "ES256"})
	want(t, "update", u, err, 200)
	if u.JSON200.SigningAlg != "ES256" || u.JSON200.Name != "siem" {
		t.Fatalf("updated %+v", u.JSON200)
	}
	var alg string
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT signing_alg FROM ssf_tx_receivers WHERE id = $1`, rid).Scan(&alg)
	if alg != "ES256" {
		t.Fatalf("stored %q", alg)
	}
	if b, err := alice.UpdateSsfTransmitterReceiverWithResponse(ctx, "acme", rid, client.UpdateSSFTransmitterReceiver{SigningAlg: "RS256"}); err != nil || b.StatusCode() != 400 {
		t.Fatalf("RS256: %v %d", err, b.StatusCode())
	}
	if b, err := h.as(fixture.TokenBob).UpdateSsfTransmitterReceiverWithResponse(ctx, "acme", rid, client.UpdateSSFTransmitterReceiver{SigningAlg: "ES384"}); err != nil || b.StatusCode() != 403 {
		t.Fatalf("bob: %v %d", err, b.StatusCode())
	}
	if b, err := alice.UpdateSsfTransmitterReceiverWithResponse(ctx, "acme", uuid.New(), client.UpdateSSFTransmitterReceiver{SigningAlg: "ES384"}); err != nil || b.StatusCode() != 404 {
		t.Fatalf("no such receiver: %v %d", err, b.StatusCode())
	}
	var n int
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'ssf.receiver.updated' AND detail->>'signing_alg' = 'ES256'`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d audit records of the change", n)
	}
}

// Choosing ES384 makes its key ready first, and says so when it can't be
// made (an OpenBao policy without it): the receiver isn't changed, and
// ES256 is unaffected.
func TestSSFTransmitterReceiverES384Unavailable(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	calls := 0
	h.srv.Server.SetSSFES384(func(context.Context) error { calls++; return errors.New("permission denied") })
	alice := h.as(fixture.TokenAlice)
	c, err := alice.CreateSsfTransmitterReceiverWithResponse(ctx, "acme", client.CreateSSFTransmitterReceiver{Name: "siem", SigningAlg: ptr(client.ES384)})
	want(t, "create ES384", c, err, 503)
	c, err = alice.CreateSsfTransmitterReceiverWithResponse(ctx, "acme", client.CreateSSFTransmitterReceiver{Name: "idp"})
	want(t, "create ES256", c, err, 201)
	rid := c.JSON201.Receiver.Id
	u, err := alice.UpdateSsfTransmitterReceiverWithResponse(ctx, "acme", rid, client.UpdateSSFTransmitterReceiver{SigningAlg: "ES384"})
	want(t, "update to ES384", u, err, 503)
	var alg string
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT signing_alg FROM ssf_tx_receivers WHERE id = $1`, rid).Scan(&alg)
	if alg != "ES256" || calls != 2 {
		t.Fatalf("stored %q after %d tries, want ES256 after 2", alg, calls)
	}
}
