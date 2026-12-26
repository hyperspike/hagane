package server_test

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestAuthCache: while its listener is connected, a process keeps what a
// secret authenticated as and a repo's row, and drops them on any change
// they depend on, whatever made it: here SQL, as a trigger or another
// replica would. A credential's use alone drops nothing; a write request
// drops everything the process keeps before it answers; an expiring
// credential isn't kept past its expiry; and without the listener nothing
// is kept.
func TestAuthCache(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	// other reads the repo for settled: a credential of its own, so its
	// reads keep nothing of alice's or bob's.
	other := h.as(fixture.TokenAliceWidgetsOnly)
	widgets := uuid.MustParse(fixture.RepoWidgets)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	hash := func(secret string) []byte { s := sha256.Sum256([]byte(secret)); return s[:] }
	read := func(c *client.ClientWithResponses, status int) {
		t.Helper()
		g, err := c.GetRepositoryWithResponse(ctx, "acme", "widgets")
		want(t, "read widgets", g, err, status)
	}
	// eventually waits for cond, which a notice makes true.
	eventually := func(what string, cond func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	// settled waits until the listener has handled every notice sent so
	// far: notices come in commit order, so once a repo change sent
	// after them has dropped widgets, they have been handled.
	settled := func() {
		t.Helper()
		read(other, 200)
		if !h.srv.RepoCached(widgets) {
			t.Fatal("widgets isn't kept")
		}
		exec(`UPDATE repos SET description = description || '.' WHERE id = $1`, widgets)
		eventually("a repo change didn't drop the repo", func() bool { return !h.srv.RepoCached(widgets) })
	}

	if h.srv.AuthCacheLive() {
		t.Skip("the fixture runs the listener (HAGANE_TEST_AUTH_CACHE)")
	}
	read(alice, 200)
	if h.srv.AuthCached(fixture.TokenAlice) || h.srv.RepoCached(widgets) {
		t.Fatal("kept without the listener")
	}

	lctx, stop := context.WithCancel(ctx)
	defer stop()
	go h.srv.RunAuthCache(lctx)
	eventually("the listener didn't connect", h.srv.AuthCacheLive)

	read(alice, 200)
	if !h.srv.AuthCached(fixture.TokenAlice) || !h.srv.RepoCached(widgets) {
		t.Fatal("not kept with the listener")
	}

	// A revoke in SQL: dropped, and refused.
	exec(`UPDATE credentials SET revoked_at = now() WHERE secret_hash = $1`, hash(fixture.TokenAlice))
	eventually("a revoke didn't drop the credential", func() bool { return !h.srv.AuthCached(fixture.TokenAlice) })
	read(alice, 401)

	// Use alone (last_used_at) keeps it.
	read(bob, 200)
	exec(`UPDATE credentials SET last_used_at = now() WHERE secret_hash = $1`, hash(fixture.TokenBob))
	settled()
	if !h.srv.AuthCached(fixture.TokenBob) {
		t.Fatal("a credential's use dropped it")
	}

	// A change to the principal drops its credentials.
	exec(`UPDATE principals SET display_name = 'Bobby' WHERE id = $1`, fixture.Bob)
	eventually("a principal change didn't drop its credential", func() bool { return !h.srv.AuthCached(fixture.TokenBob) })

	// A write request drops what the process keeps before it answers.
	read(bob, 200)
	cr, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "kept?"})
	want(t, "an issue", cr, err, 201)
	if h.srv.AuthCached(fixture.TokenBob) || h.srv.RepoCached(widgets) {
		t.Fatal("a write request didn't drop what was kept")
	}

	// A credential that expires is kept no longer than it lives.
	exec(`UPDATE credentials SET expires_at = $2 WHERE secret_hash = $1`, hash(fixture.TokenBob), h.srv.Clock().Add(10*time.Second))
	settled()
	read(bob, 200)
	if !h.srv.AuthCached(fixture.TokenBob) {
		t.Fatal("an expiring credential wasn't kept")
	}
	h.srv.Advance(15 * time.Second)
	if h.srv.AuthCached(fixture.TokenBob) {
		t.Fatal("kept past its expiry")
	}
	read(bob, 401)

	// Without the listener nothing is kept.
	stop()
	eventually("the listener didn't stop", func() bool { return !h.srv.AuthCacheLive() })
	if h.srv.RepoCached(widgets) {
		t.Fatal("kept after the listener stopped")
	}
}
