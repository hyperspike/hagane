package authz_test

import (
	"context"
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/ssf"
)

// pushFile commits name with content onto branch (from what the repo has
// there, if anything) and pushes it over SSH, with extra push args; it
// gives git's output.
func pushFile(t *testing.T, key sshKey, url, branch, name, content string, extra ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	if out, err := sshGit(t, key, dir, "init", "-q"); err != nil {
		t.Fatalf("init: %v %s", err, out)
	}
	_, _ = sshGit(t, key, dir, "fetch", "-q", url, "refs/heads/"+branch)
	_, _ = sshGit(t, key, dir, "reset", "-q", "--hard", "FETCH_HEAD")
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "c"}} {
		if out, err := sshGit(t, key, dir, args...); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	return sshGit(t, key, dir, append([]string{"push", "-q", url, "HEAD:refs/heads/" + branch}, extra...)...)
}

// leakLog is an authz.Leaks that keeps what it hears.
type leakLog struct {
	mu   sync.Mutex
	seen []server.LeakedPush
}

func (l *leakLog) LeakedTokens(_ context.Context, p server.LeakedPush) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen = append(l.seen, p)
}

func (l *leakLog) all() []server.LeakedPush {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.seen)
}

// TestSecretScanning: gitdb refuses a push that brings a credential and
// says how to bypass it, and Hagane shows its findings, closes them, sets
// the repo's level and approves bypasses; a live Hagane token is refused
// with no bypass, and a revoked one gets through.
func TestSecretScanning(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh client")
	}
	ctx := context.Background()
	st := newStackOpts(t, stackOptions{hook: true})
	g, su := st.g, st.db.Super
	g.CreateUser(t, "alice", "acme", "read")
	if _, err := su.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, "alice"), fixture.Alice); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	if c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)}); c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	repo, _ := alice.GetRepositoryWithResponse(ctx, "acme", "gadgets")
	url := *repo.JSON200.SshUrl
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })
	ui := st.ui(t, fixture.SessionAlice)
	ak := newSSHKey(t)
	if r, err := ui.AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: ak.public}); err != nil || r.StatusCode() != 201 {
		t.Fatalf("alice adds a key: %v %d %s", err, r.StatusCode(), r.Body)
	}
	findings := func(state string) []client.SecretFinding {
		t.Helper()
		var p *client.ListSecretFindingsParams
		if state != "" {
			p = &client.ListSecretFindingsParams{State: ptr(client.ListSecretFindingsParamsState(state))}
		}
		l, err := alice.ListSecretFindingsWithResponse(ctx, "acme", "gadgets", p)
		if err != nil || l.StatusCode() != 200 {
			t.Fatalf("findings: %v %d %s", err, l.StatusCode(), l.Body)
		}
		return l.JSON200.Items
	}
	if s, _ := alice.GetSecretScanningWithResponse(ctx, "acme", "gadgets"); s.StatusCode() != 200 || s.JSON200.ProtectionLevel != client.ProtectionStandard {
		t.Fatalf("a new repo's level: %d %s", s.StatusCode(), s.Body)
	}

	// gitdb refuses an AWS key, and shows the finding as blocked; a
	// bypass with a reason gets it in.
	aws := "AKIA" + "Z7QW3RTY5UIOJPLK"
	out, err := pushFile(t, ak, url, "main", "config.env", "AWS_ACCESS_KEY_ID="+aws+"\n")
	if err == nil || !strings.Contains(out, "config.env:1") || !strings.Contains(out, "gitdb.secret-bypass=") {
		t.Fatalf("a push with an AWS key: %v %s", err, out)
	}
	if f := findings("blocked"); len(f) != 1 || f[0].Path != "config.env" || f[0].Category != client.FindingCredential || f[0].Pusher == nil {
		t.Fatalf("the blocked finding: %+v", f)
	}
	if out, err := pushFile(t, ak, url, "main", "config.env", "AWS_ACCESS_KEY_ID="+aws+"\n", "-o", "gitdb.secret-bypass=tests"); err != nil {
		t.Fatalf("a bypass: %v %s", err, out)
	}
	byp := findings("bypassed")
	if len(byp) != 1 || byp[0].BypassReason == nil || *byp[0].BypassReason != "tests" {
		t.Fatalf("the bypassed finding: %+v", byp)
	}
	if r, _ := alice.ResolveSecretFindingWithResponse(ctx, "acme", "gadgets", byp[0].Id, client.ResolveSecretFinding{State: client.ResolveUsedInTests}); r.StatusCode() != 204 {
		t.Fatalf("resolve: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.ResolveSecretFindingWithResponse(ctx, "acme", "gadgets", byp[0].Id, client.ResolveSecretFinding{State: client.ResolveResolved}); r.StatusCode() != 409 {
		t.Fatalf("resolving it again: %d %s", r.StatusCode(), r.Body)
	}
	if f := findings("used_in_tests"); len(f) != 1 {
		t.Fatalf("closed findings: %+v", f)
	}

	// A live Hagane token is refused, with no bypass; revoked, it gets in.
	tok, err := ui.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "laptop"})
	if err != nil || tok.StatusCode() != 201 {
		t.Fatalf("a token: %v %d %s", err, tok.StatusCode(), tok.Body)
	}
	secret := tok.JSON201.Token
	leaks := &leakLog{}
	st.prov.SetLeaks(leaks)
	out, err = pushFile(t, ak, url, "main", ".env", "\nHAGANE_TOKEN="+secret+"\n", "-o", "gitdb.secret-bypass=false_positive")
	if err == nil || !strings.Contains(out, "a live Hagane token in .env:2 (hguser_…"+secret[len(secret)-4:]+")") || !strings.Contains(out, "can't be bypassed") {
		t.Fatalf("a push with a live Hagane token: %v %s", err, out)
	}
	// The signals hear of it, for leaked-token-push (gitdb runs the hook
	// once; a retry on another replica would tell them again).
	if got := leaks.all(); len(got) == 0 || got[0].Ref != "refs/heads/main" || got[0].Pusher != g.PrincipalID(t, "alice") ||
		len(got[0].Tokens) != 1 || got[0].Tokens[0].Path != ".env" || got[0].Tokens[0].Line != 2 || got[0].Tokens[0].Hash != sha256.Sum256([]byte(secret)) {
		t.Fatalf("leaks heard: %+v", got)
	}
	heard := len(leaks.all())
	if r, _ := ui.RevokeUserTokenWithResponse(ctx, tok.JSON201.Id); r.StatusCode() != 204 {
		t.Fatalf("revoke: %d %s", r.StatusCode(), r.Body)
	}
	if out, err := pushFile(t, ak, url, "main", ".env", "\nHAGANE_TOKEN="+secret+"\n"); err != nil {
		t.Fatalf("a push with a revoked Hagane token: %v %s", err, out)
	}
	if n := len(leaks.all()); n != heard {
		t.Fatalf("a revoked token was heard of: %d", n)
	}

	// A Shared Signals receiver's token is refused the same; revoked (as
	// leaked-token-push does), it gets in.
	ssfTok, ssfHash, err := ssf.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `INSERT INTO ssf_tx_receivers (id, enterprise_id, name, token_hash, created_at)
		VALUES (gen_random_uuid(), $1, 'siem', $2, now())`, fixture.EnterpriseAcme, ssfHash); err != nil {
		t.Fatal(err)
	}
	out, err = pushFile(t, ak, url, "main", "ssf.env", "SSF="+ssfTok+"\n")
	if err == nil || !strings.Contains(out, "a live Hagane token in ssf.env:1 (hgssf_…"+ssfTok[len(ssfTok)-4:]+")") || !strings.Contains(out, "Shared Signals") {
		t.Fatalf("a push with a receiver's token: %v %s", err, out)
	}
	if got := leaks.all(); len(got) != heard+1 || got[heard].Tokens[0].Hash != sha256.Sum256([]byte(ssfTok)) {
		t.Fatalf("leaks heard: %+v", got)
	}
	if _, err := su.Exec(ctx, `UPDATE ssf_tx_receivers SET token_revoked_at = now() WHERE token_hash = $1`, ssfHash); err != nil {
		t.Fatal(err)
	}
	if out, err := pushFile(t, ak, url, "main", "ssf.env", "SSF="+ssfTok+"\n"); err != nil {
		t.Fatalf("a push with a revoked receiver's token: %v %s", err, out)
	}

	// Restricted needs an admin's approval to bypass.
	if r, _ := alice.SetSecretScanningWithResponse(ctx, "acme", "gadgets", client.SecretScanning{ProtectionLevel: client.ProtectionRestricted}); r.StatusCode() != 200 ||
		r.JSON200.ProtectionLevel != client.ProtectionRestricted {
		t.Fatalf("restricted: %d %s", r.StatusCode(), r.Body)
	}
	gh := "ghp_" + "Rk3vQ8mW2xLp9TzN4bYc7HdJ6fGs1aE5uKoX"
	if out, err := pushFile(t, ak, url, "main", "ci.yml", "token: "+gh+"\n", "-o", "gitdb.secret-bypass=fix_later"); err == nil ||
		!strings.Contains(out, "approval") {
		t.Fatalf("a bypass on restricted without approval: %v %s", err, out)
	}
	ap, err := alice.CreateBypassApprovalWithResponse(ctx, "acme", "gadgets", client.CreateBypassApproval{Note: ptr("rotating it")})
	if err != nil || ap.StatusCode() != 201 || !strings.HasPrefix(ap.JSON201.PushOption, "gitdb.secret-bypass-approval=apr_") {
		t.Fatalf("approval: %v %d %s", err, ap.StatusCode(), ap.Body)
	}
	// Bob, with no role, sees nothing.
	if l, _ := st.client(t, fixture.TokenBob).ListSecretFindingsWithResponse(ctx, "acme", "gadgets", nil); l.StatusCode() != 404 {
		t.Fatalf("bob lists findings: %d", l.StatusCode())
	}
}
