package server_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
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
	t.Parallel()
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
	ag, err := h.as(fixture.TokenAgentBob).CreateSigningKeyChallengeWithResponse(ctx)
	want(t, "an agent's challenge", ag, err, 403)
	tok := challenge(t, alice)
	add, err := alice.AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: k.Public + " alice@laptop", Title: ptr("Laptop"),
		Challenge: tok, Signature: string(k.SignProof(t, tok))})
	want(t, "add", add, err, 201)
	if add.JSON201.Kind != client.SigningKeySSH || add.JSON201.Title != "Laptop" || add.JSON201.ConfirmedAt == nil {
		t.Fatalf("key %+v", add.JSON201)
	}
	// Bob can't prove alice's key is his, and can't take it once it's hers.
	other := signingtest.NewKey(t)
	tok = challenge(t, bob)
	notHis, err := bob.AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: k.Public, Challenge: tok, Signature: string(other.SignProof(t, tok))})
	want(t, "bob signs for alice's key with his own", notHis, err, 400)
	again, err := bob.AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: other.Public, Challenge: tok, Signature: string(other.SignProof(t, tok))})
	want(t, "bob's own key, on the challenge his refusal left open", again, err, 201)
	ls, err := bob.ListSigningKeysWithResponse(ctx)
	want(t, "bob's keys", ls, err, 200)
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].Fingerprint != again.JSON201.Fingerprint {
		t.Fatalf("bob sees %+v", ls.JSON200.Items)
	}
	if len(ls.JSON200.CommitEmails) != 0 {
		t.Fatalf("bob, with no SCIM emails, has %v", ls.JSON200.CommitEmails)
	}

	// A GPG key comes with its key id, expiry, subkeys and state; alice's
	// emails are SCIM's, in lower case.
	made := h.srv.Clock().Add(-2 * time.Hour)
	cfg := &packet.Config{Time: func() time.Time { return made }, KeyLifetimeSecs: 3600}
	e, err := openpgp.NewEntity("Alice", "", "alice@acme.test", cfg)
	if err != nil {
		t.Fatal(err)
	}
	var armored bytes.Buffer
	aw, _ := armor.Encode(&armored, openpgp.PublicKeyType, nil)
	_ = e.Serialize(aw)
	_ = aw.Close()
	tok = challenge(t, alice)
	expired, err := alice.AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: armored.String(), Challenge: tok,
		Signature: gpgSign(t, e, tok, cfg)})
	want(t, "an expired GPG key can't prove itself", expired, err, 400)
	// Added while it could sign, it shows as expired once it has expired.
	h.srv.Advance(-2 * time.Hour)
	gpg, err := alice.AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: armored.String(), Challenge: tok,
		Signature: gpgSign(t, e, tok, cfg)})
	h.srv.Advance(2 * time.Hour)
	if err != nil || gpg.StatusCode() != 201 {
		t.Fatalf("add a GPG key: %v %d %s", err, gpg.StatusCode(), gpg.Body)
	}
	g := gpg.JSON201
	if g.Kind != client.SigningKeyGPG || g.State != client.SigningKeyValid || g.KeyId == nil || *g.KeyId != fmt.Sprintf("%016X", e.PrimaryKey.KeyId) ||
		g.ExpiresAt == nil || !g.ExpiresAt.Equal(made.Add(time.Hour).Truncate(time.Second)) || g.Subkeys == nil || len(*g.Subkeys) != 1 || (*g.Subkeys)[0].CanSign {
		t.Fatalf("the GPG key: %+v", g)
	}
	mine, err := alice.ListSigningKeysWithResponse(ctx)
	want(t, "alice's keys", mine, err, 200)
	byKind := map[client.SigningKeyKind]client.SigningKey{}
	for _, k := range mine.JSON200.Items {
		byKind[k.Kind] = k
	}
	if fmt.Sprint(mine.JSON200.CommitEmails) != "[alice@acme.test]" || len(mine.JSON200.Items) != 2 ||
		byKind[client.SigningKeySSH].State != client.SigningKeyValid || byKind[client.SigningKeySSH].KeyId != nil ||
		byKind[client.SigningKeyGPG].State != client.SigningKeyExpired {
		t.Fatalf("alice's keys: %+v", mine.JSON200)
	}
	gdel, err := alice.DeleteSigningKeyWithResponse(ctx, g.Id)
	want(t, "delete the GPG key", gdel, err, 204)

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
	// The verifications were kept, and are read back the same.
	stored := 0
	for _, key := range h.srv.Results.Keys() {
		if strings.HasPrefix(key, "hagane:c:verification:") {
			stored++
		}
	}
	if stored == 0 {
		t.Fatal("no verification was kept")
	}
	if v := verified(tip); !v.Verified || *v.Signer != "alice" {
		t.Fatalf("main, again: %+v", v)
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

// challenge is a fresh challenge of c's.
func challenge(t *testing.T, c *client.ClientWithResponses) string {
	t.Helper()
	r, err := c.CreateSigningKeyChallengeWithResponse(ctx)
	want(t, "a challenge", r, err, 201)
	if !strings.HasPrefix(r.JSON201.Token, "hagane-key-proof-") || r.JSON201.ExpiresAt.IsZero() {
		t.Fatalf("challenge %+v", r.JSON201)
	}
	return r.JSON201.Token
}

// gpgSign is e's armored detached signature over msg, as gpg --armor
// --detach-sign makes it.
func gpgSign(t *testing.T, e *openpgp.Entity, msg string, cfg *packet.Config) string {
	t.Helper()
	var b bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&b, e, strings.NewReader(msg), cfg); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestSigningKeyProof: a challenge is its user's, works once and expires;
// a key added before proof was asked for is unconfirmed, verifies nothing
// until its owner confirms it, and goes to whoever proves they hold it.
func TestSigningKeyProof(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `WITH p AS (INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id)
		VALUES ($1, 'okta', 'https://idp.example', 'c') RETURNING id)
		INSERT INTO scim_users (principal_id, provider_id, user_name, external_id, emails, created_at, updated_at)
		SELECT $2, p.id, 'alice', 'ext-alice', '[{"value": "alice@acme.test"}]', now(), now() FROM p`,
		fixture.EnterpriseAcme, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	k := signingtest.NewKey(t)
	add := func(c *client.ClientWithResponses, tok, sig string) *client.AddSigningKeyResponse {
		t.Helper()
		r, err := c.AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: k.Public, Challenge: tok, Signature: sig})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	code := func(r *client.AddSigningKeyResponse) string {
		if r.ApplicationproblemJSON400 != nil && r.ApplicationproblemJSON400.Errors != nil && len(*r.ApplicationproblemJSON400.Errors) > 0 {
			return (*r.ApplicationproblemJSON400.Errors)[0].Field
		}
		return ""
	}

	// Not a challenge at all; bob's; one in git's namespace; one expired.
	if r := add(alice, "hagane-key-proof-made-up", string(k.SignProof(t, "hagane-key-proof-made-up"))); r.StatusCode() != 400 || code(r) != "challenge" {
		t.Fatalf("a made-up challenge: %d %s", r.StatusCode(), r.Body)
	}
	bobs := challenge(t, bob)
	if r := add(alice, bobs, string(k.SignProof(t, bobs))); r.StatusCode() != 400 || code(r) != "challenge" {
		t.Fatalf("bob's challenge: %d %s", r.StatusCode(), r.Body)
	}
	tok := challenge(t, alice)
	if r := add(alice, tok, string(k.Sign(t, []byte(tok)))); r.StatusCode() != 400 || code(r) != "signature" ||
		!strings.Contains(string(r.Body), "-n hagane") {
		t.Fatalf("a signature in git's namespace: %d %s", r.StatusCode(), r.Body)
	}
	h.srv.Advance(11 * time.Minute)
	if r := add(alice, tok, string(k.SignProof(t, tok))); r.StatusCode() != 400 || code(r) != "challenge" {
		t.Fatalf("an expired challenge: %d %s", r.StatusCode(), r.Body)
	}
	// One works once.
	tok = challenge(t, alice)
	if r := add(alice, tok, string(k.SignProof(t, tok))); r.StatusCode() != 201 {
		t.Fatalf("add: %d %s", r.StatusCode(), r.Body)
	}
	other := signingtest.NewKey(t)
	if r, _ := alice.AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: other.Public, Challenge: tok,
		Signature: string(other.SignProof(t, tok))}); r.StatusCode() != 400 {
		t.Fatalf("a spent challenge: %d %s", r.StatusCode(), r.Body)
	}

	// A key from before proof: bob's, on alice's key. Her commits signed
	// with it show unconfirmed_key, as bob's.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE commit_signing_keys SET principal_id = $1, confirmed_at = NULL WHERE principal_id = $2`,
		fixture.Bob, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	W := server.RepoKey{ID: fixture.RepoWidgets}
	tip, _, _ := h.srv.Git.Branch(ctx, W, "main")
	p := signingtest.Commit("alice@acme.test", "one")
	h.srv.Git.SignCommit(fixture.RepoWidgets, tip, k.Sign(t, p), p)
	verified := func() (client.CommitVerification, string) {
		t.Helper()
		c, err := alice.GetCommitWithResponse(ctx, "acme", "widgets", tip, nil)
		want(t, "commit", c, err, 200)
		return *c.JSON200.Commit.Verification, c.HTTPResponse.Header.Get("ETag")
	}
	if v, _ := verified(); v.Verified || v.Reason != client.VerifyUnconfirmedKey || v.Signer == nil || *v.Signer != "bob" {
		t.Fatalf("bob's unconfirmed key: %+v", v)
	}
	ls, err := bob.ListSigningKeysWithResponse(ctx)
	want(t, "bob's keys", ls, err, 200)
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].ConfirmedAt != nil {
		t.Fatalf("bob's keys: %+v", ls.JSON200)
	}
	// Bob can't confirm it: he doesn't hold it.
	tok = challenge(t, bob)
	cf, err := bob.ConfirmSigningKeyWithResponse(ctx, ls.JSON200.Items[0].Id, client.ConfirmSigningKey{Challenge: tok,
		Signature: string(other.SignProof(t, tok))})
	want(t, "bob confirms a key he doesn't hold", cf, err, 400)
	// Alice proves she holds it, and it's hers.
	tok = challenge(t, alice)
	if r := add(alice, tok, string(k.SignProof(t, tok))); r.StatusCode() != 201 {
		t.Fatalf("alice takes her key back: %d %s", r.StatusCode(), r.Body)
	}
	if ls, _ := bob.ListSigningKeysWithResponse(ctx); len(ls.JSON200.Items) != 0 {
		t.Fatalf("bob still has %+v", ls.JSON200.Items)
	}
	if v, _ := verified(); !v.Verified || *v.Signer != "alice" {
		t.Fatalf("alice's key: %+v", v)
	}

	// Alice's own key from before proof: unconfirmed until she confirms it,
	// which changes the commit's ETag; then it can't be confirmed again.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE commit_signing_keys SET confirmed_at = NULL WHERE principal_id = $1 AND deleted_at IS NULL`,
		fixture.Alice); err != nil {
		t.Fatal(err)
	}
	v, before := verified()
	if v.Reason != client.VerifyUnconfirmedKey {
		t.Fatalf("alice's unconfirmed key: %+v", v)
	}
	mine, _ := alice.ListSigningKeysWithResponse(ctx)
	id := mine.JSON200.Items[0].Id
	tok = challenge(t, alice)
	cf, err = alice.ConfirmSigningKeyWithResponse(ctx, id, client.ConfirmSigningKey{Challenge: tok, Signature: string(k.SignProof(t, tok))})
	want(t, "confirm", cf, err, 200)
	if cf.JSON200.ConfirmedAt == nil {
		t.Fatalf("confirmed: %+v", cf.JSON200)
	}
	v, after := verified()
	if !v.Verified || before == after {
		t.Fatalf("after confirming: %+v (ETag %s, was %s)", v, after, before)
	}
	tok = challenge(t, alice)
	cf, err = alice.ConfirmSigningKeyWithResponse(ctx, id, client.ConfirmSigningKey{Challenge: tok, Signature: string(k.SignProof(t, tok))})
	want(t, "confirm again", cf, err, 409)
	nf, err := bob.ConfirmSigningKeyWithResponse(ctx, id, client.ConfirmSigningKey{Challenge: tok, Signature: string(k.SignProof(t, tok))})
	want(t, "bob confirms alice's key", nf, err, 404)

	// At most 20 open challenges each.
	n := 0
	for {
		r, err := bob.CreateSigningKeyChallengeWithResponse(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode() == 429 {
			break
		}
		if n++; n > 25 {
			t.Fatal("no limit on challenges")
		}
	}
	if n > 20 {
		t.Fatalf("%d challenges", n)
	}
}

// TestForgeSigningKeys: anyone gets the versions of gitdb's instance key,
// armored for gpg and as authorized-keys lines, and not an org's own key;
// with no keys, both are 404s.
func TestForgeSigningKeys(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	anyone := h.as("")
	gpg, err := anyone.GetSigningKeyGpgWithResponse(ctx)
	want(t, "no OpenPGP keys", gpg, err, 404)
	pub, err := anyone.GetSigningKeySshWithResponse(ctx)
	want(t, "no SSH keys", pub, err, 404)

	armored := func(comment string) (string, string) {
		e, err := openpgp.NewEntity("gitdb", comment, "", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		w, _ := armor.Encode(&b, openpgp.PublicKeyType, nil)
		_ = e.Serialize(w)
		_ = w.Close()
		return b.String(), fmt.Sprintf("%X", e.PrimaryKey.Fingerprint)
	}
	v1, fp1 := armored("")
	v2, fp2 := armored("")
	org, fpOrg := armored("acme")
	k1, k2, ko := signingtest.NewKey(t), signingtest.NewKey(t), signingtest.NewKey(t)
	h.srv.Git.Forge = []signing.ForgeKey{
		{PublicKey: k1.Public, Created: time.Now(), OpenPGPFingerprint: fp1, OpenPGPPublicKey: v1},
		{PublicKey: k2.Public, Created: time.Now(), OpenPGPFingerprint: fp2, OpenPGPPublicKey: v2},
		{PublicKey: ko.Public, Created: time.Now(), OpenPGPFingerprint: fpOrg, OpenPGPPublicKey: org, Org: 3},
	}
	gpg, err = anyone.GetSigningKeyGpgWithResponse(ctx)
	want(t, "the OpenPGP keys", gpg, err, 200)
	if ct, cc := gpg.HTTPResponse.Header.Get("Content-Type"), gpg.HTTPResponse.Header.Get("Cache-Control"); ct != "application/pgp-keys" ||
		cc != "public, max-age=60" {
		t.Fatalf("headers %q %q", ct, cc)
	}
	if block := func(a string) string { return strings.TrimRight(a, "\n") + "\n" }; string(gpg.Body) != block(v1)+block(v2) {
		t.Fatalf("OpenPGP keys:\n%s", gpg.Body)
	}
	pub, err = anyone.GetSigningKeySshWithResponse(ctx)
	want(t, "the SSH keys", pub, err, 200)
	if string(pub.Body) != k1.Public+"\n"+k2.Public+"\n" || pub.HTTPResponse.Header.Get("Content-Type") != "text/plain" {
		t.Fatalf("SSH keys %q", pub.Body)
	}

	// Signing in SSH's format only, gitdb certifies no OpenPGP key.
	h.srv.Git.Forge = []signing.ForgeKey{{PublicKey: k1.Public, Created: time.Now(), OpenPGPFingerprint: fp1}}
	gpg, err = anyone.GetSigningKeyGpgWithResponse(ctx)
	want(t, "no armored key", gpg, err, 404)
	pub, err = anyone.GetSigningKeySshWithResponse(ctx)
	want(t, "the SSH key", pub, err, 200)
}
