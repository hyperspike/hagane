package server_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/signals"
)

// TestSSHKeySightings: an SSH key's use over git, from gitdb's git access
// stream, is a credential.use signal once an hour a place, and so a
// sighting, a sparkline and a last use, on your page and the owners'. A
// use after 30 days unused wakes it (dormant_days).
func TestSSHKeySightings(t *testing.T) {
	t.Parallel()
	h := newGeoHarness(t)
	srv, git := h.srv.Server, h.srv.Git
	var key, other uuid.UUID
	now := srv.Clock()
	for _, q := range []string{`UPDATE principals SET gitdb_id = 42 WHERE id = '` + fixture.Bob + `'`,
		`UPDATE repos SET gitdb_id = 7 WHERE id = '` + fixture.RepoWidgets + `'`} {
		if _, err := h.srv.DB.Super.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.srv.DB.Super.QueryRow(ctx, `INSERT INTO user_ssh_keys (principal_id, title, public_key, fingerprint, gitdb_id, created_at, last_used_at)
		VALUES ($1, 'laptop', 'ssh-ed25519 AAAA', 'SHA256:laptop', 900, $2::timestamptz - interval '60 days', $2::timestamptz - interval '40 days')
		RETURNING id`, fixture.Bob, now).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.DB.Super.QueryRow(ctx, `INSERT INTO user_ssh_keys (principal_id, title, public_key, fingerprint, gitdb_id, created_at)
		VALUES ($1, 'ci', 'ssh-ed25519 BBBB', 'SHA256:ci', 901, $2) RETURNING id`, fixture.Bob, now).Scan(&other); err != nil {
		t.Fatal(err)
	}

	// The first read of the stream starts at its end.
	git.AddGitAccess(server.GitAccessRecord{Repo: 7, Principal: 42, Kind: "clone", Outcome: "ok"})
	if err := srv.ConsumeGitAccess(ctx, git); err != nil {
		t.Fatal(err)
	}
	ssh := func(kind, outcome, reason string, principal int64) server.GitAccessRecord {
		return server.GitAccessRecord{Repo: 7, Principal: principal, Credential: 900, AuthMethod: "ssh_key", Transport: "ssh",
			Service: "upload-pack", Kind: kind, Outcome: outcome, Reason: reason, ClientIP: "127.0.0.5",
			UserAgent: "SSH-2.0-OpenSSH_9.6p1 Ubuntu-3ubuntu13.5", At: now}
	}
	push := ssh("push", "ok", "", 42)
	push.Service, push.Ref = "receive-pack", "refs/heads/main"
	git.AddGitAccess(ssh("clone", "ok", "", 42), ssh("fetch", "ok", "", 42), ssh("auth", "refused", "unauthenticated", 0),
		ssh("auth", "refused", "forbidden", 42), push)
	if err := srv.ConsumeGitAccess(ctx, git); err != nil {
		t.Fatal(err)
	}

	// One place this hour: the first use, which woke the key.
	uses := stored(t, h.srv, fixture.EnterpriseAcme, signals.CredentialUse)
	if len(uses) != 1 {
		t.Fatalf("uses %+v", uses)
	}
	u := uses[0]
	if *u.CredentialID != key || u.PrincipalID.String() != fixture.Bob || u.Detail["credential_kind"] != "ssh_key" ||
		u.Detail["network"] != "127.0.0.0/24" || u.Detail["ua_family"] != "OpenSSH/9" || u.ASN != 64500 ||
		dormant(u) != 40 || u.OrgID == nil || u.OrgID.String() != fixture.OrgAcme {
		t.Fatalf("use %+v", u)
	}
	// The key's git.access and git.refused name it, so the rules that
	// count a credential's reads and refusals count the key's.
	reads := stored(t, h.srv, fixture.EnterpriseAcme, signals.GitAccess)
	refused := stored(t, h.srv, fixture.EnterpriseAcme, signals.GitRefused)
	n := 0
	for _, g := range append(reads, refused...) {
		if g.CredentialID != nil && *g.CredentialID == key {
			n++
		}
	}
	if n != 3 { // the clone, the fetch and the forbidden one; not the key's own refusal, nor the push
		t.Fatalf("signals naming the key: %d of %+v %+v", n, reads, refused)
	}

	// A key that only pushes is sighted too: gitdb records a push that
	// committed, though it's no read.
	git.AddGitAccess(server.GitAccessRecord{Repo: 7, Principal: 42, Credential: 901, AuthMethod: "ssh_key", Transport: "ssh",
		Service: "receive-pack", Kind: "push", Outcome: "ok", Ref: "refs/heads/main", ClientIP: "127.0.0.9", UserAgent: "SSH-2.0-Go", At: now})
	if err := srv.ConsumeGitAccess(ctx, git); err != nil {
		t.Fatal(err)
	}
	pushes := 0
	for _, g := range stored(t, h.srv, fixture.EnterpriseAcme, signals.CredentialUse) {
		if g.CredentialID != nil && *g.CredentialID == other && g.Detail["ua_family"] == "Go" {
			pushes++
		}
	}
	for _, g := range stored(t, h.srv, fixture.EnterpriseAcme, signals.GitAccess) {
		if g.Detail["kind"] == "push" {
			t.Fatalf("a push as git.access %+v", g)
		}
	}
	if pushes != 1 {
		t.Fatalf("the pushing key's uses: %d", pushes)
	}

	ui := h.ui(fixture.SessionBob)
	m, err := ui.ListMySightingsWithResponse(ctx, nil)
	want(t, "bob's sightings", m, err, 200)
	found := false
	for _, s := range m.JSON200.Items {
		if s.CredentialId == key {
			found = s.Network == "127.0.0.0/24" && s.UaFamily == "OpenSSH/9" && s.Seen == 1
		}
	}
	if !found {
		t.Fatalf("sightings %+v", m.JSON200.Items)
	}
	s, err := ui.GetMySecuritySummaryWithResponse(ctx)
	want(t, "bob's summary", s, err, 200)
	found = false
	for _, c := range s.JSON200.Credentials {
		if c.CredentialId == key {
			found = c.Hours[len(c.Hours)-1] == 1
		}
	}
	if !found {
		t.Fatalf("summary %+v", s.JSON200.Credentials)
	}
	ks, err := ui.ListSSHKeysWithResponse(ctx)
	want(t, "bob's keys", ks, err, 200)
	for _, k := range ks.JSON200.Items {
		switch k.Id {
		case key:
			if k.LastUsedAt == nil || !k.LastUsedAt.Equal(now) {
				t.Fatalf("laptop's last use %v", k.LastUsedAt)
			}
		case other:
			if k.LastUsedAt == nil || !k.LastUsedAt.Equal(now) {
				t.Fatalf("the pushing key's last use %v", k.LastUsedAt)
			}
		}
	}

	// The enterprise's owner sees the key's last use and its sparkline.
	alice := h.as(fixture.TokenAlice)
	c, err := alice.ListEnterpriseMemberCredentialsWithResponse(ctx, "acme", "bob")
	want(t, "bob's credentials", c, err, 200)
	found = false
	for _, x := range c.JSON200.Items {
		if x.Id == key {
			found = x.Kind == client.MemberCredentialKindSshKey && x.LastUsedAt != nil && x.Hours != nil && len(*x.Hours) == 30 &&
				(*x.Hours)[29] == 1
		}
		if x.Id == other && (x.Hours == nil || len(*x.Hours) != 30 || (*x.Hours)[29] != 1) {
			t.Fatalf("the pushing key %+v", x)
		}
	}
	if !found {
		t.Fatalf("credentials %+v", c.JSON200.Items)
	}

	// The rules that read credential.use read the key's: its wake-up is
	// dormant-credential, and its first network, past its learning
	// period, new-network.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO gitdb_cursors VALUES ('signals.detect', $1, now())`,
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)+"/0"); err != nil {
		t.Fatal(err)
	}
	if err := srv.DetectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	fl, err := alice.ListEnterpriseSecurityFindingsWithResponse(ctx, "acme", nil)
	want(t, "findings", fl, err, 200)
	rules := map[string]bool{}
	for _, f := range fl.JSON200.Items {
		if f.CredentialId == key.String() {
			rules[f.Rule] = true
		}
	}
	if !rules["dormant-credential"] || !rules["new-network"] {
		t.Fatalf("the key's findings %v of %+v", rules, fl.JSON200.Items)
	}

	// Again, a day on, from the same place: used yesterday, so not dormant.
	git.AddGitAccess(server.GitAccessRecord{Repo: 7, Principal: 42, Credential: 900, AuthMethod: "ssh_key", Transport: "ssh",
		Kind: "fetch", Outcome: "ok", ClientIP: "127.0.0.5", UserAgent: "SSH-2.0-OpenSSH_9.7", At: now.Add(24 * time.Hour)})
	if err := srv.ConsumeGitAccess(ctx, git); err != nil {
		t.Fatal(err)
	}
	var keys []signals.Signal
	for _, g := range stored(t, h.srv, fixture.EnterpriseAcme, signals.CredentialUse) {
		if g.CredentialID != nil && *g.CredentialID == key {
			keys = append(keys, g)
		}
	}
	if len(keys) != 2 || keys[0].Detail["dormant_days"] != nil {
		t.Fatalf("a day on %+v", keys)
	}
}

func dormant(g signals.Signal) float64 {
	d, _ := g.Detail["dormant_days"].(float64)
	return d
}
