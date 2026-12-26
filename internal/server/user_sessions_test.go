package server_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/fixture"
)

func TestUserSessions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.ui(fixture.SessionAlice)
	add := func(secret, who, created, idle, revoked string) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, created_at, last_used_at,
			expires_at, idle_timeout, revoked_at, source_ip, user_agent)
			VALUES ($1, 'session', $2, $3::timestamptz + $4::interval, $3::timestamptz + $4::interval, $3::timestamptz + interval '12 hours',
				$5::interval, $3::timestamptz + $6::interval, '192.0.2.7', 'Firefox/140.0')`,
			who, fixture.Hash(secret), fixture.Now, created, idle, nilIfEmpty(revoked)); err != nil {
			t.Fatal(err)
		}
	}
	add("s-laptop", fixture.Alice, "-1 hour", "2 hours", "")
	add("s-phone", fixture.Alice, "-10 minutes", "2 hours", "")
	add("s-idle", fixture.Alice, "-3 hours", "2 hours", "")
	add("s-out", fixture.Alice, "-1 hour", "2 hours", "-1 minute")

	// A token can't see or end sessions; no one sees another's.
	tl, err := h.as(fixture.TokenAlice).ListUserSessionsWithResponse(ctx)
	want(t, "a token lists sessions", tl, err, 404)
	td, err := h.as(fixture.TokenAlice).RevokeOtherUserSessionsWithResponse(ctx)
	want(t, "a token ends sessions", td, err, 404)
	bl, err := h.ui(fixture.SessionBob).ListUserSessionsWithResponse(ctx)
	want(t, "bob lists", bl, err, 200)
	if n := len(bl.JSON200.Items); n != 1 {
		t.Fatalf("bob sees %d sessions: %s", n, bl.Body)
	}

	// The one asking first, then by last use; not the ended ones.
	l, err := alice.ListUserSessionsWithResponse(ctx)
	want(t, "list", l, err, 200)
	it := l.JSON200.Items
	if len(it) != 3 || !it[0].Current || it[1].Current || it[2].Current {
		t.Fatalf("listed %s", l.Body)
	}
	phone, laptop := it[1], it[2]
	if phone.SourceIp != "192.0.2.7" || phone.UserAgent != "Firefox/140.0" || !laptop.CreatedAt.Equal(fixture.Now.Add(-time.Hour)) {
		t.Fatalf("listed %s", l.Body)
	}
	// Idle ends the laptop's an hour from now, before its 12 hours do.
	if laptop.EndsAt == nil || !laptop.EndsAt.Equal(fixture.Now.Add(time.Hour)) || it[0].EndsAt != nil {
		t.Fatalf("ends: %s", l.Body)
	}

	// Bob can't end alice's; she can, and it stops at once.
	d, err := h.ui(fixture.SessionBob).RevokeUserSessionWithResponse(ctx, phone.Id)
	want(t, "bob ends alice's", d, err, 404)
	me, err := h.ui("s-phone").GetAuthenticatedUserWithResponse(ctx)
	want(t, "the phone before", me, err, 200)
	d, err = alice.RevokeUserSessionWithResponse(ctx, phone.Id)
	want(t, "end the phone's", d, err, 204)
	if a := h.srv.Last(t); a.Event != "user.session.revoked" || a.Resource != "principal:"+fixture.Alice {
		t.Fatalf("audit %+v", a)
	}
	me, err = h.ui("s-phone").GetAuthenticatedUserWithResponse(ctx)
	want(t, "the phone after", me, err, http.StatusUnauthorized)
	d, err = alice.RevokeUserSessionWithResponse(ctx, phone.Id)
	want(t, "end it again", d, err, 404)

	// Everywhere else: the asking session, alice's token and bob stay.
	o, err := alice.RevokeOtherUserSessionsWithResponse(ctx)
	want(t, "end the others", o, err, 204)
	if a := h.srv.Last(t); a.Event != "user.sessions.revoked" {
		t.Fatalf("audit %+v", a)
	}
	me, err = h.ui("s-laptop").GetAuthenticatedUserWithResponse(ctx)
	want(t, "the laptop after", me, err, 401)
	l, err = alice.ListUserSessionsWithResponse(ctx)
	want(t, "alice stays", l, err, 200)
	if len(l.JSON200.Items) != 1 {
		t.Fatalf("left %s", l.Body)
	}
	me, err = h.as(fixture.TokenAlice).GetAuthenticatedUserWithResponse(ctx)
	want(t, "alice's token", me, err, 200)
	me, err = h.ui(fixture.SessionBob).GetAuthenticatedUserWithResponse(ctx)
	want(t, "bob", me, err, 200)
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
