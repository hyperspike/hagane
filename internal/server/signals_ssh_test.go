package server_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/issuer"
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

	// The org's owners see the key on the org's repos: an org sighting,
	// and the org's own sparkline of it (a token's use names no org, so
	// the org page draws none for it).
	ou := h.ui(fixture.SessionAlice)
	orgSights, err := ou.ListOrgSightingsWithResponse(ctx, "acme", &client.ListOrgSightingsParams{Actor: ptr("bob")})
	want(t, "acme's sightings", orgSights, err, 200)
	found = false
	for _, x := range orgSights.JSON200.Items {
		if x.CredentialId == key {
			found = x.Network == "127.0.0.0/24" && x.UaFamily == "OpenSSH/9" && x.Seen == 1 && x.Asn == 64500
		}
	}
	if !found {
		t.Fatalf("acme's sightings %+v", orgSights.JSON200.Items)
	}
	oc, err := alice.ListOrgMemberCredentialsWithResponse(ctx, "acme", "bob")
	want(t, "bob's credentials in acme", oc, err, 200)
	found = false
	for _, x := range oc.JSON200.Items {
		switch {
		case x.Id == key:
			found = x.Hours != nil && len(*x.Hours) == 30 && (*x.Hours)[29] == 1
		case x.Kind != client.MemberCredentialKindSshKey && x.Hours != nil:
			t.Fatalf("a %s's hours in the org %+v", x.Kind, x)
		}
	}
	if !found {
		t.Fatalf("org credentials %+v", oc.JSON200.Items)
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

// TestDownloadSightings: the downloads and git that don't pass through
// authorize (LFS, the registries, git over HTTPS) sight the credential for
// the enterprise and, on the org's repo, for the org's owners, once an
// hour a place.
func TestDownloadSightings(t *testing.T) {
	t.Parallel()
	h := newGeoHarness(t)
	srv := h.srv.Server
	is := issuer.New(h.srv.DB.App, issuer.Options{URL: "https://hagane.test"})
	if err := is.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	srv.SetIssuer(is)
	for _, q := range []string{`UPDATE principals SET gitdb_id = 42 WHERE id = '` + fixture.Bob + `'`,
		`UPDATE repos SET gitdb_id = 7 WHERE id = '` + fixture.RepoWidgets + `'`} {
		if _, err := h.srv.DB.Super.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	// LFS, with bob's token.
	l := newLFS(t, h)
	const w = "acme/widgets"
	file := "a large file"
	l.is("upload", l.batch(fixture.TokenBob, w, "upload", file, 200), "upload")
	l.put(fixture.TokenBob, w, oidOf(file), file, 200)
	for range 2 {
		l.is("download", l.batch(fixture.TokenBob, w, "download", file, 200), "download")
	}
	// The npm registry, with alice's: bob publishes, alice installs.
	n := newNpm(t, h)
	n.publish(fixture.TokenBob, "@acme/widgets", "1.0.0", "latest", widgetsRepo, 201)
	n.want("tarball", n.do(fixture.TokenAlice, "GET", "@acme/widgets/-/widgets-1.0.0.tgz", nil), 200)
	// git over HTTPS, with bob's read-only token, through the proxy to a
	// gitdb that answers anything.
	gitdb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(gitdb.Close)
	target, _ := url.Parse(gitdb.URL)
	proxy := httptest.NewServer(srv.GitProxy(target, nil))
	t.Cleanup(proxy.Close)
	for range 2 {
		r, _ := http.NewRequest("GET", proxy.URL+"/acme/widgets.git/info/refs?service=git-upload-pack", nil)
		r.SetBasicAuth("x", fixture.TokenBobReadOnly)
		r.Header.Set("User-Agent", "git/2.47.1")
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("git over HTTPS: %d", res.StatusCode)
		}
	}
	if err := srv.FlushSignals(ctx); err != nil {
		t.Fatal(err)
	}

	bobs, bobRead, alices := tokenID(t, h, fixture.TokenBob), tokenID(t, h, fixture.TokenBobReadOnly), tokenID(t, h, fixture.TokenAlice)
	// The enterprise's: each credential's use once this hour.
	uses := map[uuid.UUID][]signals.Signal{}
	for _, g := range stored(t, h.srv, fixture.EnterpriseAcme, signals.CredentialUse) {
		uses[*g.CredentialID] = append(uses[*g.CredentialID], g)
	}
	for _, c := range []struct {
		name string
		id   uuid.UUID
		ua   string
	}{{"bob's, over LFS", bobs, "Go-http-client/1"}, {"alice's, from npm", alices, "Go-http-client/1"}, {"bob's, over git", bobRead, "git/2"}} {
		if u := uses[c.id]; len(u) != 1 || u[0].Detail["ua_family"] != c.ua || u[0].Detail["network"] != "127.0.0.0/24" {
			t.Fatalf("%s uses %+v", c.name, u)
		}
	}
	// The org's.
	ui := h.ui(fixture.SessionAlice)
	seen := map[uuid.UUID]int64{}
	for _, actor := range []string{"bob", "alice"} {
		l, err := ui.ListOrgSightingsWithResponse(ctx, "acme", &client.ListOrgSightingsParams{Actor: ptr(actor)})
		want(t, actor+" in acme", l, err, 200)
		for _, x := range l.JSON200.Items {
			seen[x.CredentialId] += x.Seen
		}
	}
	if seen[bobs] != 1 || seen[alices] != 1 || seen[bobRead] != 1 {
		t.Fatalf("acme's sightings %v (bob %s, alice %s, bob read-only %s)", seen, bobs, alices, bobRead)
	}
	if rows := stored(t, h.srv, fixture.EnterpriseAcme, signals.OrgSighting); len(rows) != 0 {
		t.Fatalf("org sightings as signals %+v", rows)
	}
}
