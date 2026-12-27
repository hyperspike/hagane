package server_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/window/windowtest"
)

type switchGate struct {
	ro  atomic.Bool
	gen atomic.Uint64
}

func (g *switchGate) ReadOnly() (bool, uint64) { return g.ro.Load(), g.gen.Load() }

// TestRevokeThroughWindow: while the database can't be written, revoking
// a token or a session works at once, through the window, and is written
// with its audit record by the flush; other writes still wait.
func TestRevokeThroughWindow(t *testing.T) {
	t.Parallel()
	base := newHarness(t)
	win, _ := windowtest.Start(t)
	g := &switchGate{}
	pool, err := store.OpenGated(ctx, base.srv.DB.DSN("hagane_app"), g)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	maint := maintenance.Fixed(maintenance.State{})
	srv := server.NewServer(&store.Store{Pool: pool}, base.srv.Git, server.Options{Now: func() time.Time { return fixture.Now },
		Maintenance: maint, Window: win})
	ts := httptest.NewServer(server.New(srv))
	t.Cleanup(ts.Close)
	h := &harness{t: t, srv: base.srv, ts: ts}
	readOnly := func(on bool) {
		if on {
			maint.Pin(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromOperator, Reason: "pg upgrade"})
		} else {
			maint.Pin(maintenance.State{})
		}
		g.ro.Store(on)
		g.gen.Add(1)
	}

	ui := h.ui(fixture.SessionBob)
	tok, err := ui.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "window", Scopes: &[]string{"repo:read"}})
	if err != nil || tok.JSON201 == nil {
		t.Fatalf("a token: %v %d %s", err, tok.StatusCode(), tok.Body)
	}
	if r, err := h.as(tok.JSON201.Token).GetRepositoryWithResponse(ctx, "acme", "widgets"); err != nil || r.StatusCode() != http.StatusOK {
		t.Fatalf("the token before: %v %d", err, r.StatusCode())
	}

	readOnly(true)
	if r, err := ui.RevokeUserTokenWithResponse(ctx, tok.JSON201.Id); err != nil || r.StatusCode() != http.StatusNoContent {
		t.Fatalf("revoking during the window: %v %d %s", err, r.StatusCode(), r.Body)
	}
	if r, err := h.as(tok.JSON201.Token).GetRepositoryWithResponse(ctx, "acme", "widgets"); err != nil || r.StatusCode() != http.StatusUnauthorized {
		t.Errorf("the token revoked during the window: %v %d", err, r.StatusCode())
	}
	if r, err := ui.RevokeUserTokenWithResponse(ctx, tok.JSON201.Id); err != nil || r.StatusCode() != http.StatusNotFound {
		t.Errorf("revoking someone else's or no token: %v %d", err, r.StatusCode())
	}
	if r, err := h.as(fixture.TokenBob).CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "no"}); err != nil ||
		r.StatusCode() != http.StatusServiceUnavailable {
		t.Errorf("another write during the window: %v %d", err, r.StatusCode())
	}
	var revoked, audited int
	count := func() {
		t.Helper()
		if err := base.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FILTER (WHERE revoked_at IS NOT NULL) FROM credentials WHERE id = $1`,
			tok.JSON201.Id).Scan(&revoked); err != nil {
			t.Fatal(err)
		}
		if err := base.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE operation = 'revokeUserToken'
			AND detail->>'token_id' = $1`, tok.JSON201.Id.String()).Scan(&audited); err != nil {
			t.Fatal(err)
		}
	}
	if count(); revoked != 0 || audited != 0 {
		t.Errorf("during the window: revoked %d, audited %d", revoked, audited)
	}

	readOnly(false)
	if err := srv.FlushWindow(ctx); err != nil {
		t.Fatal(err)
	}
	if count(); revoked != 1 || audited != 1 {
		t.Errorf("after the flush: revoked %d, audited %d", revoked, audited)
	}
	if r, err := h.as(tok.JSON201.Token).GetRepositoryWithResponse(ctx, "acme", "widgets"); err != nil || r.StatusCode() != http.StatusUnauthorized {
		t.Errorf("the token after the flush: %v %d", err, r.StatusCode())
	}
}
