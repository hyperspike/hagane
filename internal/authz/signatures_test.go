package authz_test

import (
	"context"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/signing/signingtest"
)

// TestSignaturesOverGit: under required_signatures a push of an unsigned
// commit is refused, and one signed with the pusher's registered key (git's
// own SSH signing) isn't. Hagane's writes are checked too: a branch it
// makes at an unsigned commit is refused, and a squash merge, which gitdb
// signs, isn't.
func TestSignaturesOverGit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	ctx := context.Background()
	st := newStackOpts(t, stackOptions{hook: true, signing: true})
	g, su := st.g, st.db.Super
	dave := g.CreateUser(t, "dave", "acme", "read")
	if _, err := su.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, "dave"), fixture.Dave); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `WITH p AS (INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id)
		VALUES ($1, 'okta', 'https://idp.example', 'c') RETURNING id)
		INSERT INTO scim_users (principal_id, provider_id, user_name, external_id, emails, created_at, updated_at)
		SELECT $2, p.id, 'dave', 'ext-dave', '[{"value": "dave@acme.test"}]', now(), now() FROM p`,
		fixture.EnterpriseAcme, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	alice, dv := st.client(t, fixture.TokenAlice), st.client(t, fixture.TokenDave)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	if r, _ := alice.SetCollaboratorWithResponse(ctx, "acme", "gadgets", "dave", client.SetCollaborator{Role: "write"}); r.StatusCode() != 200 {
		t.Fatalf("dave writes: %d %s", r.StatusCode(), r.Body)
	}
	k := signingtest.NewKey(t)
	keyFile := filepath.Join(t.TempDir(), "id")
	block, err := ssh.MarshalPrivateKey(k.Ed25519, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	// Dave proves the key is his as the keys page tells him to, with
	// ssh-keygen in Hagane's namespace.
	ch, _ := dv.CreateSigningKeyChallengeWithResponse(ctx)
	if ch.StatusCode() != 201 {
		t.Fatalf("a challenge: %d %s", ch.StatusCode(), ch.Body)
	}
	sign := exec.Command("ssh-keygen", "-Y", "sign", "-n", "hagane", "-f", keyFile)
	sign.Stdin = strings.NewReader(ch.JSON201.Token)
	proof, err := sign.Output()
	if err != nil {
		t.Fatalf("ssh-keygen -Y sign: %v", err)
	}
	if r, _ := dv.AddSigningKeyWithResponse(ctx, client.AddSigningKey{Key: k.Public, Challenge: ch.JSON201.Token,
		Signature: string(proof)}); r.StatusCode() != 201 {
		t.Fatalf("dave's key: %d %s", r.StatusCode(), r.Body)
	}

	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })
	dir := t.TempDir()
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=d", "GIT_AUTHOR_EMAIL=dave@acme.test", "GIT_COMMITTER_NAME=d",
			"GIT_COMMITTER_EMAIL=dave@acme.test", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) {
		t.Helper()
		if out, err := git(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	url := g.RemoteURL("acme/gadgets", dave)
	waitFor(t, "dave's read", func() bool { _, err := git("clone", "-q", url, "."); return err == nil })
	must("config", "gpg.format", "ssh")
	must("config", "user.signingkey", keyFile)

	rs, _ := alice.CreateOrgRulesetWithResponse(ctx, "acme", client.CreateRuleset{Name: "signed",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH", "release/**"}},
			RepositoryName: &client.PatternCondition{Include: []string{"~ALL"}}},
		Rules: []client.RulesetRule{{Type: client.RequiredSignatures}}})
	if rs.StatusCode() != 201 {
		t.Fatalf("ruleset: %d %s", rs.StatusCode(), rs.Body)
	}
	main, _ := git("rev-parse", "--abbrev-ref", "HEAD")
	main = strings.TrimSpace(main)
	must("commit", "-q", "--allow-empty", "-m", "unsigned")
	if out, err := git("push", "origin", "HEAD:"+main); err == nil || !strings.Contains(out, "ruleset signed") || !strings.Contains(out, "unsigned") {
		t.Fatalf("an unsigned commit reached %s: %v\n%s", main, err, out)
	}
	if out, err := git("push", "origin", "HEAD:refs/heads/dev"); err != nil {
		t.Fatalf("unsigned on dev: %v\n%s", err, out)
	}
	unsigned, _ := git("rev-parse", "HEAD")
	// Hagane making a protected branch at it is refused by the same rule.
	if r, _ := alice.CreateBranchWithResponse(ctx, "acme", "gadgets", client.CreateBranch{Name: "release/1", From: strings.TrimSpace(unsigned)}); r.StatusCode() < 400 {
		t.Fatalf("release/1 at an unsigned commit: %d %s", r.StatusCode(), r.Body)
	}

	must("reset", "-q", "--hard", "HEAD^1")
	must("commit", "-q", "-S", "--allow-empty", "-m", "signed")
	if out, err := git("push", "origin", "HEAD:"+main); err != nil {
		t.Fatalf("a signed push: %v\n%s", err, out)
	}
	tip, _ := git("rev-parse", "HEAD")
	cm, _ := alice.GetCommitWithResponse(ctx, "acme", "gadgets", strings.TrimSpace(tip), nil)
	if cm.StatusCode() != 200 || cm.JSON200.Commit.Verification == nil || !cm.JSON200.Commit.Verification.Verified ||
		*cm.JSON200.Commit.Verification.Signer != "dave" {
		t.Fatalf("the signed commit: %d %s", cm.StatusCode(), cm.Body)
	}

	// A key added before proof was asked for, and never confirmed, signs
	// nothing a protected branch takes.
	if _, err := su.Exec(ctx, `UPDATE commit_signing_keys SET confirmed_at = NULL WHERE principal_id = $1`, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	must("commit", "-q", "-S", "--allow-empty", "-m", "signed, unconfirmed")
	if out, err := git("push", "origin", "HEAD:"+main); err == nil || !strings.Contains(out, "unconfirmed key") {
		t.Fatalf("a push signed with an unconfirmed key: %v\n%s", err, out)
	}
	must("reset", "-q", "--hard", "HEAD^1")

	// A squash merge of unsigned work: gitdb signs the commit it writes.
	must("push", "-q", "origin", "refs/remotes/origin/dev:refs/heads/feature")
	pr, _ := dv.CreatePullWithResponse(ctx, "acme", "gadgets", client.CreatePull{Base: main, Head: "feature", Title: "Feature"})
	if pr.StatusCode() != 201 {
		t.Fatalf("pull: %d %s", pr.StatusCode(), pr.Body)
	}
	m, _ := alice.MergePullWithResponse(ctx, "acme", "gadgets", pr.JSON201.Number, nil, client.MergePull{Method: ptr(client.MergeMethodSquash)})
	if m.StatusCode() != 200 {
		t.Fatalf("a gitdb-signed squash: %d %s", m.StatusCode(), m.Body)
	}
}
