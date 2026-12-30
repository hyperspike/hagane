package authz_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/url"
	"os/exec"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestSVIDsOverGit: a bot's JWT-SVID works as git's password, as its API
// tokens do (forge-operator's hagane-spiffe.md §7.1), for what the bot may
// do; one Hagane didn't verify still goes to gitdb, which refuses it.
func TestSVIDsOverGit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStackOpts(t, stackOptions{spiffe: true})
	st.g.Admin(t, "issuer", "add", "--oidc", st.ts.URL, "--audience", server.GitdbAudience, "--user-tokens")
	alice := st.client(t, fixture.TokenAlice)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "ES256", Use: "jwt-svid"}}})
	var b client.JWKS
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	if r, err := alice.CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: "acme.example", Bundle: &b}); err != nil || r.StatusCode() != 201 {
		t.Fatalf("trust: %v %s", err, r.Body)
	}
	if r, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "ci-bot", SpiffeId: ptr("spiffe://acme.example/ci")}); err != nil || r.StatusCode() != 201 {
		t.Fatalf("bot: %v %s", err, r.Body)
	}
	for _, name := range []string{"gadgets", "gizmos"} {
		c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
			Name: name, AutoInit: ptr(true), Visibility: ptr(client.Private)})
		if c.StatusCode() != 201 {
			t.Fatalf("create %s: %d %s", name, c.StatusCode(), c.Body)
		}
	}
	if r, _ := alice.SetCollaboratorWithResponse(ctx, "acme", "gadgets", "ci-bot", client.SetCollaborator{Role: "write"}); r.StatusCode() != 200 {
		t.Fatalf("the bot writes gadgets: %d %s", r.StatusCode(), r.Body)
	}
	if _, err := st.git.SyncPrincipals(ctx, st.db.Super, st.ts.URL); err != nil {
		t.Fatal(err)
	}

	svid := func(k *ecdsa.PrivateKey, sub string) string {
		t.Helper()
		sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: k}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
		if err != nil {
			t.Fatal(err)
		}
		tok, err := jwt.Signed(sig).Claims(jwt.Claims{Subject: sub, Audience: jwt.Audience{st.ts.URL},
			Expiry: jwt.NewNumericDate(time.Now().Add(5 * time.Minute)), IssuedAt: jwt.NewNumericDate(time.Now())}).Serialize()
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	git := func(pass, dir string, args ...string) (string, error) {
		t.Helper()
		u, _ := url.Parse(st.ts.URL)
		u.User = url.UserPassword("ci-bot", pass)
		base := []string{"-C", dir, "-c", "credential.helper=", "-c", "user.name=t", "-c", "user.email=t@example.com",
			"-c", "url." + u.String() + "/.insteadOf=hagane:"}
		cmd := exec.Command("git", append(base, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	clone := func(pass, repo string) (string, string, error) {
		t.Helper()
		dir := t.TempDir()
		out, err := git(pass, dir, "clone", "-q", "hagane:acme/"+repo+".git", "r")
		return dir + "/r", out, err
	}

	good := svid(key, "spiffe://acme.example/ci")
	dir, out, err := clone(good, "gadgets")
	if err != nil {
		t.Fatalf("the bot clones with its SVID: %v %s", err, out)
	}
	if out, err := git(good, dir, "commit", "-q", "--allow-empty", "-m", "svid"); err != nil {
		t.Fatal(out)
	}
	if out, err := git(good, dir, "push", "-q", "origin", "HEAD:refs/heads/svid"); err != nil {
		t.Errorf("the bot pushes with its SVID: %v %s", err, out)
	}
	if _, out, err := clone(good, "gizmos"); err == nil {
		t.Errorf("the bot cloned a repo it has no role on: %s", out)
	}
	if _, out, err := clone(svid(other, "spiffe://acme.example/ci"), "gadgets"); err == nil {
		t.Errorf("an SVID from an untrusted key cloned: %s", out)
	}
	if _, out, err := clone(svid(key, "spiffe://acme.example/nobody"), "gadgets"); err == nil {
		t.Errorf("an SVID no bot is bound to cloned: %s", out)
	}
}
