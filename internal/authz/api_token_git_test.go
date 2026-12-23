package authz_test

import (
	"context"
	"encoding/json"
	"net/url"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestAPITokensOverGit: an API token works as git's password, or as its
// user name, on Hagane's URL, for what the token may do and while it's
// live.
func TestAPITokensOverGit(t *testing.T) {
	ctx := context.Background()
	st := newStack(t)
	var iss struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(st.g.Admin(t, "issuer", "add", "--oidc", st.ts.URL, "--audience", server.GitdbAudience,
		"--user-tokens")), &iss); err != nil {
		t.Fatal(err)
	}
	if _, err := st.git.SyncPrincipals(ctx, st.db.Super, st.ts.URL); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	ids := map[string]uuid.UUID{}
	for _, name := range []string{"gadgets", "gizmos"} {
		c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
			Name: name, AutoInit: ptr(true), Visibility: ptr(client.Private)})
		if c.StatusCode() != 201 {
			t.Fatalf("create %s: %d %s", name, c.StatusCode(), c.Body)
		}
		ids[name] = c.JSON201.Id
	}
	git := func(user, pass, dir string, args ...string) (string, error) {
		t.Helper()
		u, _ := url.Parse(st.ts.URL)
		u.User = url.UserPassword(user, pass)
		base := []string{"-C", dir, "-c", "credential.helper=", "-c", "user.name=t", "-c", "user.email=t@example.com",
			"-c", "url." + u.String() + "/.insteadOf=hagane:"}
		cmd := exec.Command("git", append(base, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	clone := func(user, pass, repo string) (string, string, error) {
		t.Helper()
		dir := t.TempDir()
		out, err := git(user, pass, dir, "clone", "-q", "hagane:acme/"+repo+".git", "r")
		return dir + "/r", out, err
	}
	push := func(user, pass, repo, branch string) (string, error) {
		t.Helper()
		dir, out, err := clone(user, pass, repo)
		if err != nil {
			return out, err
		}
		if out, err := git(user, pass, dir, "commit", "-q", "--allow-empty", "-m", branch); err != nil {
			t.Fatal(out)
		}
		return git(user, pass, dir, "push", "-q", "origin", "HEAD:refs/heads/"+branch)
	}

	for what, c := range map[string][2]string{"password": {"alice", fixture.TokenAlice}, "user-name": {fixture.TokenAlice, "x-oauth-basic"},
		"empty-password": {fixture.TokenAlice, ""}} {
		if out, err := push(c[0], c[1], "gadgets", what); err != nil {
			t.Errorf("%s: %v %s", what, err, out)
		}
	}
	// Whoever the user name says, it's the token's principal.
	if out, err := push("bob", fixture.TokenAlice, "gadgets", "other-name"); err != nil {
		t.Errorf("another user name: %v %s", err, out)
	}
	if _, out, err := clone("bob", fixture.TokenBob, "gadgets"); err == nil || !strings.Contains(out, "not found") {
		t.Errorf("bob cloned a private repo: %v %s", err, out)
	}
	if _, out, err := clone("alice", "hguser_wrong", "gadgets"); err == nil {
		t.Errorf("cloned with no such token: %s", out)
	}
	if out, err := push("agent", fixture.TokenAgentBob, "gadgets", "agent"); err == nil || !strings.Contains(out, "403") && !strings.Contains(out, "Agents") {
		t.Errorf("an agent: %v %s", err, out)
	}

	// Within the token: its repos, and what it may do.
	if r, _ := alice.SetCollaboratorWithResponse(ctx, "acme", "gadgets", "bob", client.SetCollaborator{Role: "write"}); r.StatusCode() != 200 {
		t.Fatalf("bob writes: %d %s", r.StatusCode(), r.Body)
	}
	if out, err := push("bob", fixture.TokenBob, "gadgets", "bobs"); err != nil {
		t.Errorf("bob pushes: %v %s", err, out)
	}
	if _, out, err := clone("bob", fixture.TokenBobReadOnly, "gadgets"); err != nil {
		t.Errorf("a read-only token clones: %v %s", err, out)
	}
	if out, err := push("bob", fixture.TokenBobReadOnly, "gadgets", "ro"); err == nil || !strings.Contains(out, "can't push") && !strings.Contains(out, "403") {
		t.Errorf("a read-only token pushed: %v %s", err, out)
	}
	ui := st.ui(t, fixture.SessionAlice)
	mine, err := ui.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "gizmos only", Repositories: &[]string{"acme/gizmos"}})
	if err != nil || mine.StatusCode() != 201 {
		t.Fatalf("a token: %v %s", err, mine.Body)
	}
	if out, err := push("alice", mine.JSON201.Token, "gizmos", "one"); err != nil {
		t.Errorf("the token's repo: %v %s", err, out)
	}
	if _, out, err := clone("alice", mine.JSON201.Token, "gadgets"); err == nil {
		t.Errorf("another repo: %s", out)
	}

	// Revoked, it stops at once.
	if r, err := ui.RevokeUserTokenWithResponse(ctx, mine.JSON201.Id); err != nil || r.StatusCode() != 204 {
		t.Fatalf("revoke: %v %s", err, r.Body)
	}
	if _, out, err := clone("alice", mine.JSON201.Token, "gizmos"); err == nil {
		t.Errorf("a revoked token cloned: %s", out)
	}
}
