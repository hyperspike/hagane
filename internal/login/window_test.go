package login_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/login"
	"github.com/hyperspike/hagane/internal/login/idptest"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/window/windowtest"
)

// gate is a pool's read-only switch.
type gate struct {
	ro  atomic.Bool
	gen atomic.Uint64
}

func (g *gate) ReadOnly() (bool, uint64) { return g.ro.Load(), g.gen.Load() }
func (g *gate) set(v bool)               { g.ro.Store(v); g.gen.Add(1) }

// TestSignInDuringMaintenance: while the database can't be written,
// signing in and out goes through Valkey (decision 11), and the flush
// writes it all once the cell can.
func TestSignInDuringMaintenance(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	win, vc := windowtest.Start(t)
	g := &gate{}
	pool, err := store.OpenGated(ctx, h.db.DSN("hagane_app"), g)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	maint := maintenance.Fixed(maintenance.State{})
	srv := server.NewServer(&store.Store{Pool: pool}, server.NewFakeGit(fixture.Now, fixture.Branches,
		fixture.RepoWidgets, fixture.RepoSite, fixture.RepoHandbook), server.Options{Now: h.clock.now, Maintenance: maint, Window: win})
	mux := http.NewServeMux()
	mux.Handle("/api/", server.New(srv))
	ts := httptest.NewUnstartedServer(mux)
	ts.StartTLS()
	t.Cleanup(ts.Close)
	h.ts = ts
	login.New(pool, login.Options{BaseURL: ts.URL, HTTPClient: h.idp.Client(), Now: h.clock.now, Secrets: h.key, Window: win,
		Refusing: func() (string, bool) {
			st := maint.State()
			return st.Message(), st.Mode == maintenance.ReadOnly
		}}).Register(mux)
	readOnly := func(on bool) {
		if on {
			maint.Pin(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromOperator, Reason: "pg upgrade"})
		} else {
			maint.Pin(maintenance.State{})
		}
		g.set(on)
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := h.db.Super.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	alice := idptest.User{Subject: "sub-alice", PreferredUsername: "alice"}

	// Signed in before the window: a session in Postgres.
	before := h.browser()
	if resp := h.signIn(before, alice, widgets); resp.StatusCode != 200 {
		t.Fatalf("sign-in before: %d", resp.StatusCode)
	}
	beforeSecret := cookie(t, before, ts.URL)
	sessions := count(`SELECT count(*) FROM credentials WHERE principal_id = $1 AND kind = 'session'`, fixture.Alice)

	readOnly(true)
	during := h.browser()
	resp := h.signIn(during, alice, widgets)
	if resp.StatusCode != 200 || resp.Request.URL.Path != widgets {
		t.Fatalf("sign-in during the window ended at %s with %d", resp.Request.URL, resp.StatusCode)
	}
	if got := h.get(during, widgets); got != 200 {
		keys, _ := vc.Do(ctx, vc.B().Keys().Pattern("hagane:win:*").Build()).AsStrSlice()
		t.Errorf("a session signed in during the window: %d (user %d; keys %v)", got, h.get(during, "/api/ui/user"), keys)
	}
	if n := count(`SELECT count(*) FROM credentials WHERE principal_id = $1 AND kind = 'session'`, fixture.Alice); n != sessions {
		t.Errorf("sessions in Postgres during the window: %d, want %d", n, sessions)
	}
	// The org's single sign-on holds for a session of the window too.
	if _, err := h.db.Super.Exec(ctx, `INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id)
		VALUES ($1, 'other', $2, 'other-client')`, fixture.EnterpriseAcme, h.idp.Issuer); err != nil {
		t.Fatal(err)
	}
	require := func(slug string) {
		t.Helper()
		if _, err := h.db.Super.Exec(ctx, `UPDATE orgs SET sso_provider_id = (SELECT id FROM identity_providers WHERE slug = $1)
			WHERE id = $2`, slug, fixture.OrgAcme); err != nil {
			t.Fatal(err)
		}
	}
	require("other")
	if got := h.get(during, widgets); got != 403 {
		t.Errorf("a window session from another provider than the org's: %d", got)
	}
	require("acme")
	if got := h.get(during, widgets); got != 200 {
		t.Errorf("a window session from the org's provider: %d", got)
	}
	// Nobody new during the window.
	if resp := h.signIn(h.browser(), idptest.User{Subject: "sub-new", PreferredUsername: "newcomer"}, widgets); resp.StatusCode != 403 {
		t.Errorf("an unlinked identity during the window: %d", resp.StatusCode)
	}
	// Signing out the session from before: refused everywhere at once.
	if out, err := before.Post(ts.URL+"/logout", "", nil); err != nil || out.StatusCode != 204 {
		t.Fatalf("logout during the window: %v %v", out, err)
	}
	replay := h.browser()
	replay.Jar.SetCookies(mustURL(ts.URL), []*http.Cookie{{Name: "__Host-session", Value: beforeSecret, Path: "/", Secure: true}})
	if got := h.get(replay, widgets); got != 404 {
		t.Errorf("a session signed out during the window: %d", got)
	}
	if n := count(`SELECT count(*) FROM audit_log WHERE event LIKE 'auth.%' AND detail ? 'maintenance'`); n != 0 {
		t.Errorf("%d audit records written during the window", n)
	}

	// Writable again: the flush writes the session, the sign-out and the
	// records, and the session goes on from Postgres.
	readOnly(false)
	if err := srv.FlushWindow(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM credentials WHERE principal_id = $1 AND kind = 'session'`, fixture.Alice); n != sessions+1 {
		t.Errorf("sessions after the flush: %d, want %d", n, sessions+1)
	}
	if n := count(`SELECT count(*) FROM credentials WHERE secret_hash = sha256($1::bytea) AND revoked_at IS NOT NULL`, beforeSecret); n != 1 {
		t.Error("the session signed out during the window isn't revoked")
	}
	var events []string
	rows, err := h.db.Super.Query(ctx, `SELECT event FROM audit_log
		WHERE event LIKE 'auth.%' AND detail ? 'maintenance' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var ev string
		if err := rows.Scan(&ev); err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
	if strings.Join(events, ",") != "auth.login,auth.logout" {
		t.Errorf("audit records flushed: %v", events)
	}
	if got := h.get(during, widgets); got != 200 {
		t.Errorf("the window's session after the flush: %d", got)
	}
	if got := h.get(replay, widgets); got != 404 {
		t.Errorf("the signed-out session after the flush: %d", got)
	}
	if out, err := during.Post(ts.URL+"/logout", "", nil); err != nil || out.StatusCode != 204 {
		t.Fatalf("logout after: %v %v", out, err)
	}
	if got := h.get(during, widgets); got != 404 {
		t.Errorf("after signing out: %d", got)
	}
}

func cookie(t *testing.T, b *http.Client, base string) string {
	t.Helper()
	for _, c := range b.Jar.Cookies(mustURL(base)) {
		if c.Name == "__Host-session" {
			return c.Value
		}
	}
	t.Fatal("no session cookie")
	return ""
}
