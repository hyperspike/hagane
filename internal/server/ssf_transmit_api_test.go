package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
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
	if st.DeliveryMethod != "urn:ietf:rfc:8935" || st.Aud != "https://siem.example/ssf" || st.Status != "enabled" || len(st.EventsDelivered) != len(l.JSON200.EventsSupported) {
		t.Fatalf("stream %+v", st)
	}
	if b, err := alice.CreateSsfTransmitterStreamWithResponse(ctx, "acme", rid, client.CreateSSFTransmitterStream{EndpointUrl: "http://plain.example"}); err != nil || b.StatusCode() != 400 {
		t.Fatalf("an http endpoint: %v %d", err, b.StatusCode())
	}
	u, err := alice.UpdateSsfTransmitterStreamWithResponse(ctx, "acme", st.Id, client.SetSSFTransmitterStreamStatus{Status: "paused", Reason: ptr("change window")})
	want(t, "pause", u, err, 200)
	if u.JSON200.Status != "paused" || u.JSON200.StatusReason != "change window" {
		t.Fatalf("paused %+v", u.JSON200)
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
	if n != 6 {
		t.Errorf("%d audit records, want 6", n)
	}
}
