package server_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/signing"
	"github.com/hyperspike/hagane/internal/signing/signingtest"
)

// TestSigningKeys: users add and remove signing keys; a commit signed
// with one verifies when its committer email is the key's owner's (from
// SCIM), and stops verifying when the key goes; gitdb's own keys verify
// what Hagane wrote.
func TestSigningKeys(t *testing.T) {
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `WITH p AS (INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id)
		VALUES ($1, 'okta', 'https://idp.example', 'c') RETURNING id)
		INSERT INTO scim_users (principal_id, provider_id, user_name, external_id, emails, created_at, updated_at)
		SELECT $2, p.id, 'alice', 'ext-alice', '[{"value": "Alice@Acme.test", "primary": true}]', now(), now() FROM p`,
		fixture.EnterpriseAcme, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	k := signingtest.NewKey(t)
	bad, err := alice.AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: "ssh-rsa nope"})
	want(t, "a bad key", bad, err, 400)
	ag, err := h.as(fixture.TokenAgentBob).AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: k.Public})
	want(t, "an agent", ag, err, 403)
	add, err := alice.AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: k.Public + " alice@laptop", Title: ptr("Laptop")})
	want(t, "add", add, err, 201)
	if add.JSON201.Kind != client.SigningKeySSH || add.JSON201.Title != "Laptop" {
		t.Fatalf("key %+v", add.JSON201)
	}
	again, err := bob.AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: k.Public})
	want(t, "bob claims alice's key", again, err, 409)
	ls, err := bob.ListSigningKeysWithResponse(ctx)
	want(t, "bob's keys", ls, err, 200)
	if len(ls.JSON200.Items) != 0 {
		t.Fatalf("bob sees %+v", ls.JSON200.Items)
	}

	W := server.RepoKey{ID: fixture.RepoWidgets}
	tip, _, _ := h.srv.Git.Branch(ctx, W, "main")
	x, _, _ := h.srv.Git.Branch(ctx, W, "feature/x")
	p1 := signingtest.Commit("alice@acme.test", "one")
	h.srv.Git.SignCommit(fixture.RepoWidgets, tip, k.Sign(t, p1), p1)
	p2 := signingtest.Commit("eve@elsewhere.test", "two")
	h.srv.Git.SignCommit(fixture.RepoWidgets, x, k.Sign(t, p2), p2)
	verified := func(sha string) client.CommitVerification {
		t.Helper()
		c, err := alice.GetCommitWithResponse(ctx, "acme", "widgets", sha, nil)
		want(t, "commit", c, err, 200)
		if c.JSON200.Commit.Verification == nil {
			t.Fatalf("%s has no verification", sha)
		}
		return *c.JSON200.Commit.Verification
	}
	if v := verified(tip); !v.Verified || v.Reason != client.VerifyValid || *v.Signer != "alice" || *v.Kind != client.VerifySSH {
		t.Fatalf("main: %+v", v)
	}
	if v := verified(x); v.Verified || v.Reason != client.VerifyUnverifiedEmail {
		t.Fatalf("feature/x: %+v", v)
	}
	lc, err := alice.ListCommitsWithResponse(ctx, "acme", "widgets", &client.ListCommitsParams{Ref: ptr("main")})
	want(t, "list", lc, err, 200)
	if v := lc.JSON200.Items[0].Verification; v == nil || !v.Verified {
		t.Fatalf("listed: %+v", v)
	}
	// An unchanged ETag would serve the old verification.
	first, _ := alice.GetCommitWithResponse(ctx, "acme", "widgets", tip, nil)
	del, err := alice.DeleteSigningKeyWithResponse(ctx, add.JSON201.Id)
	want(t, "delete", del, err, 204)
	if v := verified(tip); v.Verified || v.Reason != client.VerifyUnknownKey {
		t.Fatalf("after removal: %+v", v)
	}
	after, _ := alice.GetCommitWithResponse(ctx, "acme", "widgets", tip, nil)
	if first.HTTPResponse.Header.Get("ETag") == after.HTTPResponse.Header.Get("ETag") {
		t.Fatal("the ETag didn't change with the keys")
	}
	if cc := after.HTTPResponse.Header.Get("Cache-Control"); strings.Contains(cc, "immutable") {
		t.Fatalf("a signed commit cached for good: %s", cc)
	}

	// gitdb's key verifies what Hagane wrote, as hagane.
	fk := signingtest.NewKey(t)
	h.srv.Git.Forge = []signing.ForgeKey{{PublicKey: fk.Public, Created: time.Now()}}
	p3 := signingtest.Commit("bob@acme.test", "merged")
	h.srv.Git.SignCommit(fixture.RepoWidgets, tip, fk.Sign(t, p3), p3)
	if v := verified(tip); !v.Verified || *v.Signer != "hagane" {
		t.Fatalf("forge-signed: %+v", v)
	}
}
