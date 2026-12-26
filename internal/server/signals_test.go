package server_test

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

func newSignalsHarness(t *testing.T) *harness {
	t.Helper()
	s := servertest.NewWithSignals(t)
	ts := httptest.NewServer(checkPerms(t, s.DB, newConformance(t).wrap(server.New(s.Server))))
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: s, ts: ts}
}

func TestSignals(t *testing.T) {
	t.Parallel()
	h := newSignalsHarness(t)
	srv, git := h.srv.Server, h.srv.Git
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	for _, q := range []string{`UPDATE principals SET gitdb_id = 42 WHERE id = '` + fixture.Bob + `'`,
		`UPDATE repos SET gitdb_id = 7 WHERE id = '` + fixture.RepoWidgets + `'`} {
		if _, err := h.srv.DB.Super.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// Anchors go by when rows were written, the database's clock: set the
	// cursor an hour before it, and the server's clock past it.
	start := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO gitdb_cursors VALUES ('signals.anchor', $1, now())`, start.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	// The first read of the stream starts at its end.
	git.AddGitAccess(server.GitAccessRecord{Repo: 7, Principal: 42, Kind: "clone", Outcome: "ok"})
	if err := srv.ConsumeGitAccess(ctx, git); err != nil {
		t.Fatal(err)
	}
	git.AddGitAccess(
		server.GitAccessRecord{Repo: 7, Principal: 42, Transport: "ssh", Service: "git-upload-pack", Kind: "clone", Wants: 1,
			BytesOut: 2048, Outcome: "ok", ClientIP: "203.0.113.9", UserAgent: "git/2.47"},
		server.GitAccessRecord{Repo: 7, Kind: "auth", Outcome: "refused", Reason: "not_found", ClientIP: "198.51.100.1"},
		server.GitAccessRecord{RepoPath: "nobody/nothing", Kind: "auth", Outcome: "refused", Reason: "not_found"},
		server.GitAccessRecord{RepoPath: "acme/secret", Principal: 42, Kind: "auth", Outcome: "refused", Reason: "forbidden"},
	)
	if err := srv.ConsumeGitAccess(ctx, git); err != nil {
		t.Fatal(err)
	}
	// Handled once: the cursor moved.
	if err := srv.ConsumeGitAccess(ctx, git); err != nil {
		t.Fatal(err)
	}

	// A download Hagane serves itself.
	git.PushAs(fixture.RepoWidgets, "feat/x", "Add", map[string]string{"a.txt": "hello"}, 42)
	ref := "feat/x"
	a, err := bob.GetArchiveWithResponse(ctx, "acme", "widgets", &client.GetArchiveParams{Ref: &ref})
	want(t, "archive", a, err, 200)
	if err := srv.FlushSignals(ctx); err != nil {
		t.Fatal(err)
	}

	l, err := alice.ListEnterpriseSignalsWithResponse(ctx, "acme", nil)
	want(t, "the enterprise owner reads", l, err, 200)
	items := l.JSON200.Items
	// The four, and bob's token's first use from here (credential.use).
	if len(items) != 5 {
		t.Fatalf("signals %+v", items)
	}
	byClass := map[string]int{}
	for _, g := range items {
		byClass[g.Class]++
	}
	if byClass["git.access"] != 1 || byClass["git.refused"] != 2 || byClass["archive.download"] != 1 || byClass["credential.use"] != 1 {
		t.Fatalf("classes %v", byClass)
	}
	for _, g := range items {
		switch {
		case g.Class == "git.access":
			if g.Actor != "bob" || g.Repo != "acme/widgets" || g.Org != "acme" || g.SourceIp != "203.0.113.9" ||
				g.UserAgent != "git/2.47" || g.Outcome != client.SignalOutcomeAllowed || g.Detail["kind"] != "clone" || g.Detail["bytes_out"] != float64(2048) {
				t.Fatalf("clone %+v", g)
			}
		case g.Class == "git.refused" && g.Actor == "":
			if g.Repo != "acme/widgets" || g.Outcome != client.SignalOutcomeRefused || g.Detail["reason"] != "not_found" {
				t.Fatalf("anonymous refusal %+v", g)
			}
		case g.Class == "git.refused":
			// No repo: the enterprise is bob's.
			if g.Actor != "bob" || g.Repo != "" || g.Detail["path"] != "acme/secret" {
				t.Fatalf("bob's refusal %+v", g)
			}
		case g.Class == "archive.download":
			if g.Actor != "bob" || g.Repo != "acme/widgets" || g.Detail["ref"] != "feat/x" || g.CredentialId.String() == "" || g.SourceIp != "127.0.0.1" {
				t.Fatalf("archive %+v", g)
			}
		}
	}

	// Filters and pages.
	for _, c := range []struct {
		name string
		p    client.ListEnterpriseSignalsParams
		n    int
	}{
		{"refusals", client.ListEnterpriseSignalsParams{Class: ptr("git.refused")}, 2},
		{"refused", client.ListEnterpriseSignalsParams{Outcome: ptr(client.ListEnterpriseSignalsParamsOutcomeRefused)}, 2},
		{"bob's", client.ListEnterpriseSignalsParams{Actor: ptr("BOB")}, 4},
		{"no one's", client.ListEnterpriseSignalsParams{Actor: ptr("nobody")}, 0},
		{"widgets'", client.ListEnterpriseSignalsParams{Repo: ptr("acme/widgets")}, 3},
		{"acme's", client.ListEnterpriseSignalsParams{Org: ptr("acme")}, 3},
		{"two classes", client.ListEnterpriseSignalsParams{Class: ptr("git.access, archive.download")}, 2},
	} {
		r, err := alice.ListEnterpriseSignalsWithResponse(ctx, "acme", &c.p)
		want(t, c.name, r, err, 200)
		if len(r.JSON200.Items) != c.n {
			t.Fatalf("%s: %+v", c.name, r.JSON200.Items)
		}
	}
	seen := map[int64]bool{}
	var cursor *client.CursorParam
	for range 5 {
		p, err := alice.ListEnterpriseSignalsWithResponse(ctx, "acme", &client.ListEnterpriseSignalsParams{Limit: ptr(client.LimitParam(1)), Cursor: cursor})
		want(t, "a page", p, err, 200)
		if len(p.JSON200.Items) != 1 || seen[p.JSON200.Items[0].Id] {
			t.Fatalf("page %+v", p.JSON200)
		}
		seen[p.JSON200.Items[0].Id] = true
		cursor = (*client.CursorParam)(p.JSON200.NextCursor)
	}
	if cursor != nil {
		t.Fatal("a sixth page")
	}

	// The org's owners read the org's; members and agents don't.
	o, err := alice.ListOrgSignalsWithResponse(ctx, "acme", &client.ListOrgSignalsParams{Repo: ptr("widgets")})
	want(t, "the org owner reads", o, err, 200)
	if len(o.JSON200.Items) != 3 {
		t.Fatalf("org signals %+v", o.JSON200.Items)
	}
	b, err := bob.ListOrgSignalsWithResponse(ctx, "acme", nil)
	want(t, "a member", b, err, 403)
	e, err := bob.ListEnterpriseSignalsWithResponse(ctx, "acme", nil)
	want(t, "not an enterprise owner", e, err, 403)
	ag, err := h.as(fixture.TokenAgentBob).ListOrgSignalsWithResponse(ctx, "acme", nil)
	want(t, "an agent", ag, err, 403)

	// Anchored, an hour at a time, once each hour is over.
	srv.Advance(time.Since(fixture.Now) + 3*time.Hour)
	if err := srv.AnchorSignals(ctx); err != nil {
		t.Fatal(err)
	}
	if err := srv.MaintainSignals(ctx); err != nil {
		t.Fatal(err)
	}
	anchored := 0
	for _, r := range h.srv.Audit(t) {
		if r.Event == "signals.anchored" {
			anchored++
		}
	}
	if anchored == 0 {
		t.Fatal("nothing anchored")
	}
	since := start
	v, err := alice.VerifyEnterpriseSignalsWithResponse(ctx, "acme", &client.VerifyEnterpriseSignalsParams{Since: &since})
	want(t, "verify", v, err, 200)
	if !v.JSON200.Verified || v.JSON200.RowsChecked != 5 || v.JSON200.HoursChecked < 3 || v.JSON200.AnchoredThrough == nil {
		t.Fatalf("verify %+v", v.JSON200)
	}
	// Changed after the fact, it shows.
	if _, err := h.srv.SignalsSuper.Exec(ctx, `UPDATE signals SET source_ip = '192.0.2.1' WHERE class = 'git.access'`); err != nil {
		t.Fatal(err)
	}
	v, err = alice.VerifyEnterpriseSignalsWithResponse(ctx, "acme", &client.VerifyEnterpriseSignalsParams{Since: &since})
	want(t, "verify again", v, err, 200)
	if v.JSON200.Verified || len(v.JSON200.Mismatches) != 1 || v.JSON200.Mismatches[0].Rows != v.JSON200.Mismatches[0].AnchoredRows {
		t.Fatalf("tampered %+v", v.JSON200)
	}
	vb, err := bob.VerifyEnterpriseSignalsWithResponse(ctx, "acme", nil)
	want(t, "bob verifies", vb, err, 403)
}

// Without a signals database, the API says so and downloads still work.
func TestSignalsOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	l, err := h.as(fixture.TokenAlice).ListEnterpriseSignalsWithResponse(ctx, "acme", nil)
	want(t, "no signals database", l, err, 503)
	ref := "main"
	a, err := h.as(fixture.TokenBob).GetArchiveWithResponse(ctx, "acme", "widgets", &client.GetArchiveParams{Ref: &ref})
	want(t, "archive", a, err, 200)
}
