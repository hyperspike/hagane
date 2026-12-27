package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store"
)

// TestMaintenanceRefusesWrites: in maintenance, every write is 503
// maintenance with Retry-After and the reason, while reads go on and
// GET /meta says why; out of it, writes work again.
func TestMaintenanceRefusesWrites(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	until := fixture.Now.Add(20 * time.Minute)
	for _, mode := range []maintenance.Mode{maintenance.Draining, maintenance.ReadOnly} {
		h.srv.SetMaintenance(maintenance.Fixed(maintenance.State{Mode: mode, Source: maintenance.FromOperator,
			Reason: "upgrading Postgres", StartedAt: fixture.Now, DrainUntil: fixture.Now.Add(time.Minute), Until: until}))
		w, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "during maintenance"})
		if err != nil {
			t.Fatal(err)
		}
		if w.StatusCode() != http.StatusServiceUnavailable || code(t, w.Body) != "maintenance" {
			t.Fatalf("%s: createIssue: %d %s", mode, w.StatusCode(), w.Body)
		}
		if ra, _ := strconv.Atoi(w.HTTPResponse.Header.Get("Retry-After")); ra != 1200 {
			t.Errorf("%s: Retry-After %q, want 1200 (until)", mode, w.HTTPResponse.Header.Get("Retry-After"))
		}
		r, err := alice.GetRepositoryWithResponse(ctx, "acme", "widgets")
		if err != nil || r.StatusCode() != http.StatusOK {
			t.Fatalf("%s: a read: %v %d", mode, err, r.StatusCode())
		}
		m, err := h.as("").GetMetaWithResponse(ctx)
		if err != nil || m.JSON200 == nil {
			t.Fatalf("%s: getMeta: %v %s", mode, err, m.Body)
		}
		if string(m.JSON200.Maintenance.Mode) != mode.String() || m.JSON200.Maintenance.Reason == nil ||
			*m.JSON200.Maintenance.Reason != "upgrading Postgres" || m.JSON200.Version == "" {
			t.Errorf("%s: meta %s", mode, m.Body)
		}
	}
	h.srv.SetMaintenance(nil)
	if w, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "after"}); err != nil || w.JSON201 == nil {
		t.Fatalf("after maintenance: %v %d %s", err, w.StatusCode(), w.Body)
	}
	if m, _ := h.as("").GetMetaWithResponse(ctx); m.JSON200 == nil || m.JSON200.Maintenance.Mode != "off" {
		t.Errorf("meta after: %s", m.Body)
	}
}

// TestMaintenanceHeader: while not off, every response says so.
func TestMaintenanceHeader(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
	for _, tc := range []struct {
		w    *maintenance.Watcher
		want string
	}{
		{nil, ""},
		{maintenance.Fixed(maintenance.State{Mode: maintenance.Draining, Reason: "x", DrainUntil: time.Now().Add(time.Hour)}), "draining"},
		{maintenance.Fixed(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromEnv}), "read-only"},
	} {
		h.srv.SetMaintenance(tc.w)
		rec := httptest.NewRecorder()
		h.srv.MaintenanceHeader(ok).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if got := rec.Header().Get("Hagane-Maintenance"); got != tc.want {
			t.Errorf("header %q, want %q", got, tc.want)
		}
	}
}

// TestReadOnlyServesReads: on connections that can't write, as during a
// Postgres upgrade, reads with a token, a session or none still answer:
// nothing on their path writes.
func TestReadOnlyServesReads(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ro, err := store.OpenGated(ctx, h.srv.DB.DSN("hagane_app"), alwaysReadOnly{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ro.Close)
	srv := server.NewServer(&store.Store{Pool: ro}, h.srv.Git, server.Options{Now: func() time.Time { return fixture.Now }})
	srv.SetMaintenance(maintenance.Fixed(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromOperator, Reason: "pg upgrade"}))
	ts := httptest.NewServer(server.New(srv))
	t.Cleanup(ts.Close)
	as := func(tok string) *client.ClientWithResponses {
		c, err := client.NewClientWithResponses(ts.URL+"/api/v1", client.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
			if tok != "" {
				r.Header.Set("Authorization", "Bearer "+tok)
			}
			return nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, tok := range []string{fixture.TokenAlice, fixture.TokenBob, ""} {
		c := as(tok)
		for name, call := range map[string]func() (int, []byte, error){
			"getRepository": func() (int, []byte, error) {
				r, err := c.GetRepositoryWithResponse(ctx, "acme", "site")
				return r.StatusCode(), r.Body, err
			},
			"listIssues": func() (int, []byte, error) {
				r, err := c.ListIssuesWithResponse(ctx, "acme", "site", nil)
				return r.StatusCode(), r.Body, err
			},
			"getMeta": func() (int, []byte, error) {
				r, err := c.GetMetaWithResponse(ctx)
				return r.StatusCode(), r.Body, err
			},
			"searchRepositories": func() (int, []byte, error) {
				r, err := c.SearchRepositoriesWithResponse(ctx, &client.SearchRepositoriesParams{Q: "site"})
				return r.StatusCode(), r.Body, err
			},
		} {
			code, body, err := call()
			if err != nil || code != http.StatusOK {
				t.Errorf("%q %s: %v %d %s", tok, name, err, code, body)
			}
		}
	}
	if r, err := as(fixture.TokenAlice).GetAuthenticatedUserWithResponse(ctx); err != nil || r.StatusCode() != http.StatusOK {
		t.Errorf("getAuthenticatedUser: %v %d %s", err, r.StatusCode(), r.Body)
	}
	w, err := as(fixture.TokenAlice).CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "no"})
	if err != nil || w.StatusCode() != http.StatusServiceUnavailable {
		t.Errorf("a write: %v %d %s", err, w.StatusCode(), w.Body)
	}
}

type alwaysReadOnly struct{}

func (alwaysReadOnly) ReadOnly() (bool, uint64) { return true, 1 }

// TestLicenceReadOnly: while only an expired licence refuses writes, a
// write marked x-maintenance: licence (revoking a token) goes through and
// others don't; under the operator's read-only, it doesn't.
func TestLicenceReadOnly(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ui := h.ui(fixture.SessionBob)
	mk := func() client.NewWorkloadToken {
		t.Helper()
		r, err := ui.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "t" + strconv.Itoa(int(time.Now().UnixNano()%1e6)), Scopes: &[]string{"repo:read"}})
		if err != nil || r.JSON201 == nil {
			t.Fatalf("a token: %v %d %s", err, r.StatusCode(), r.Body)
		}
		return *r.JSON201
	}
	first, second := mk(), mk()
	h.srv.SetMaintenance(maintenance.Fixed(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromLicence,
		Reason: "The licence expired on 2026-03-01.", KeepDatabase: true}))
	w, err := h.as(fixture.TokenBob).CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "no"})
	if err != nil || w.StatusCode() != http.StatusServiceUnavailable || code(t, w.Body) != "maintenance" {
		t.Fatalf("a write: %v %d %s", err, w.StatusCode(), w.Body)
	}
	if r, err := ui.RevokeUserTokenWithResponse(ctx, first.Id); err != nil || r.StatusCode() >= 300 {
		t.Errorf("revoking a token: %v %d %s", err, r.StatusCode(), r.Body)
	}
	h.srv.SetMaintenance(maintenance.Fixed(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromOperator, Reason: "x"}))
	if r, err := ui.RevokeUserTokenWithResponse(ctx, second.Id); err != nil || r.StatusCode() != http.StatusServiceUnavailable {
		t.Errorf("revoking under the operator's read-only: %v %d %s", err, r.StatusCode(), r.Body)
	}
}
