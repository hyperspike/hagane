package authz_test

import (
	"context"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"golang.org/x/crypto/ssh"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestForgeKeysPublished: with gitdb signing what API writes make, anyone
// gets its instance key, at Hagane's /signing-key.gpg and .pub and at
// Gitea's /signing-key.gpg and .ssh: the SSH key is the one a commit Hagane
// made verifies with, and the armored OpenPGP key is gitdb's certified
// form of it, for gpg --import (Argo CD's keyring).
func TestForgeKeysPublished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStackOpts(t, stackOptions{signing: true})
	alice := st.client(t, fixture.TokenAlice)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	br, _ := alice.GetBranchWithResponse(ctx, "acme", "gadgets", "main")
	if br.StatusCode() != 200 {
		t.Fatalf("main: %d %s", br.StatusCode(), br.Body)
	}
	cm, _ := alice.GetCommitWithResponse(ctx, "acme", "gadgets", br.JSON200.Commit, nil)
	if cm.StatusCode() != 200 || cm.JSON200.Commit.Verification == nil || !cm.JSON200.Commit.Verification.Verified ||
		cm.JSON200.Commit.Verification.KeyFingerprint == nil {
		t.Fatalf("the first commit: %d %s", cm.StatusCode(), cm.Body)
	}
	signedBy := *cm.JSON200.Commit.Verification.KeyFingerprint

	nobody := tool{t, st.ts.URL, ""}
	resp, pub := nobody.raw("GET", "/api/v1/signing-key.pub", "", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/plain" {
		t.Fatalf("signing-key.pub: %d %s", resp.StatusCode, pub)
	}
	var fps []string
	for line := range strings.Lines(string(pub)) {
		k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		fps = append(fps, ssh.FingerprintSHA256(k))
	}
	if len(fps) != 1 || fps[0] != signedBy {
		t.Fatalf("published %v, signed by %s", fps, signedBy)
	}

	fks, err := st.git.ForgeKeys(ctx)
	if err != nil || len(fks) != 1 || fks[0].OpenPGPPublicKey == "" {
		t.Fatalf("gitdb's keys %+v: %v", fks, err)
	}
	resp, gpg := nobody.raw("GET", "/api/v1/signing-key.gpg", "", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/pgp-keys" {
		t.Fatalf("signing-key.gpg: %d %s", resp.StatusCode, gpg)
	}
	el, err := openpgp.ReadArmoredKeyRing(strings.NewReader(string(gpg)))
	if err != nil || len(el) != 1 || !strings.EqualFold(hex.EncodeToString(el[0].PrimaryKey.Fingerprint), fks[0].OpenPGPFingerprint) ||
		len(el[0].Identities) != 1 {
		t.Fatalf("the OpenPGP key (%v):\n%s", err, gpg)
	}

	resp, compat := nobody.raw("GET", "/compat/gitea/api/v1/signing-key.gpg", "", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" || string(compat) != string(gpg) {
		t.Fatalf("Gitea's signing-key.gpg: %d %q\n%s", resp.StatusCode, resp.Header.Get("Content-Type"), compat)
	}
	resp, compat = nobody.raw("GET", "/compat/gitea/api/v1/signing-key.ssh", "", nil)
	if resp.StatusCode != 200 || string(compat) != string(pub) {
		t.Fatalf("Gitea's signing-key.ssh: %d %s", resp.StatusCode, compat)
	}
}
