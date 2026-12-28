package authz_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	authzv1 "github.com/hyperspike/gitdb/api/gen/gitdb/authz/v1"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/authz"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestAgentHiddenGit (docs/design/agent-hidden-files.md): once a repo
// hides files from agents, an agent can't clone or fetch it over
// Hagane's HTTPS, over SSH, nor in an agent's Actions run; a person
// still can. A push by an agent that changes a hidden path is refused by
// the policy hook. Taking the patterns away lets the agent in again.
func TestAgentHiddenGit(t *testing.T) {
	t.Parallel()
	for _, bin := range []string{"git", "ssh"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("no " + bin)
		}
	}
	ctx := context.Background()
	st := newStackOpts(t, stackOptions{hook: true})
	su := st.db.Super
	var iss struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(st.g.Admin(t, "issuer", "add", "--oidc", st.ts.URL, "--audience", server.GitdbAudience,
		"--user-tokens")), &iss); err != nil {
		t.Fatal(err)
	}
	if _, err := st.git.SyncPrincipals(ctx, su, st.ts.URL); err != nil {
		t.Fatal(err)
	}
	alice, bob := st.client(t, fixture.TokenAlice), st.client(t, fixture.TokenBob)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	rid := c.JSON201.Id
	if r, _ := alice.SetCollaboratorWithResponse(ctx, "acme", "gadgets", "bob", client.SetCollaborator{Role: "write"}); r.StatusCode() != 200 {
		t.Fatalf("bob writes: %d %s", r.StatusCode(), r.Body)
	}
	if _, err := su.Exec(ctx, `INSERT INTO repo_grants (repo_id, principal_id, role_id)
		SELECT $1, $2, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = 'write'`, rid, fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })

	run := func(dir string, env []string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), append([]string{"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@acme.test", "GIT_COMMITTER_NAME=a",
			"GIT_COMMITTER_EMAIL=a@acme.test", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "HOME=" + dir}, env...)...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	https := func(user, pass string) string {
		u, _ := url.Parse(st.ts.URL + "/acme/gadgets.git")
		u.User = url.UserPassword(user, pass)
		return u.String()
	}
	clone := func(remote string, env ...string) (string, string, error) {
		dir := t.TempDir()
		out, err := run(dir, env, "clone", "-q", remote, ".")
		return dir, out, err
	}

	// The agent's task token, on HTTPS.
	task, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "gadgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("go")})
	if err != nil || task.StatusCode() != 201 {
		t.Fatalf("a task: %v %s", err, task.Body)
	}
	cl, err := st.client(t, fixture.TokenAgentBob).ClaimRepoAgentTaskWithResponse(ctx, "acme", "gadgets", 1, client.ClaimAgentTask{})
	if err != nil || cl.StatusCode() != 200 {
		t.Fatalf("claim: %v %s", err, cl.Body)
	}
	agentHTTPS := https("agent-bob", cl.JSON200.Token)
	if _, out, err := clone(agentHTTPS); err != nil {
		t.Fatalf("the agent clones before any pattern: %v %s", err, out)
	}

	// The agent's own SSH key (agents add none through the API; a test
	// can give it one, to see that SSH refuses it too).
	var agentGitdb int64
	if err := su.QueryRow(ctx, `SELECT coalesce(gitdb_id, 0) FROM principals WHERE id = $1`, fixture.AgentBob).Scan(&agentGitdb); err != nil || agentGitdb == 0 {
		t.Fatalf("the agent's gitdb id: %d %v", agentGitdb, err)
	}
	key := newSSHKey(t)
	kid, err := st.git.AddSSHKey(ctx, "agent-bob", key.public, "agent", server.SSHKeyScope{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `INSERT INTO user_ssh_keys (principal_id, public_key, fingerprint, gitdb_id, created_at) VALUES ($1, $2, 'test', $3, now())`,
		fixture.AgentBob, key.public, kid); err != nil {
		t.Fatal(err)
	}
	sshURL := st.g.SSHURL() + "/acme/gadgets.git"
	sshDir := t.TempDir()
	waitFor(t, "the agent's SSH clone", func() bool { _, err := sshGit(t, key, sshDir, "clone", "-q", sshURL, "."); return err == nil })

	// An agent's Actions run: its job token checks the repo out.
	tip := strings.TrimSpace(mustOut(t)(run(sshDir, nil, "rev-parse", "HEAD")))
	actor := uuid.MustParse(fixture.Bob)
	runID, _, err := st.runs.Enqueue(ctx, actions.Run{Repo: rid, Workflow: "agent.yml", Name: "Agent", Event: "push",
		Ref: "refs/heads/main", Sha: tip, Source: tip, Actor: &actor, Trust: "trusted", Jobs: []actions.Job{
			{Key: "agent", Name: "agent", Payload: []byte("{}"), RunsOn: []string{"linux"}, Class: "standard"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE workflow_runs SET trust = 'agent' WHERE id = $1`, runID); err != nil {
		t.Fatal(err)
	}
	rt, err := alice.CreateRepoRunnerTokenWithResponse(ctx, "acme", "gadgets", client.CreateRunnerToken{})
	if err != nil || rt.JSON201 == nil {
		t.Fatalf("a runner token: %v %s", err, rt.Body)
	}
	rc := runnerv1connect.NewRunnerServiceClient(st.ts.Client(), st.ts.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "r", Token: rt.JSON201.Token, Labels: []string{"linux:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
	req.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
	req.Header().Set("x-runner-token", reg.Msg.Runner.Token)
	res, err := rc.FetchTask(ctx, req)
	if err != nil || res.Msg.Task == nil {
		t.Fatalf("fetch: %v %v", res, err)
	}
	jobHTTPS := https("x-access-token", res.Msg.Task.Context.Fields["token"].GetStringValue())
	if _, out, err := clone(jobHTTPS); err != nil {
		t.Fatalf("the agent's run checks out before any pattern: %v %s", err, out)
	}

	// Git LFS downloads: the task token's over HTTPS, and the token an SSH
	// login gives (git-lfs-authenticate), both taken while nothing is hidden.
	var repoGitdb int64
	_ = su.QueryRow(ctx, `SELECT gitdb_id FROM repos WHERE id = $1`, rid).Scan(&repoGitdb)
	_, lfsHeader, _, err := st.srv.LFSLogin(ctx, kid, agentGitdb, repoGitdb, false)
	if err != nil {
		t.Fatal(err)
	}
	lfsBatch := func(what string, auth func(*http.Request), want int) {
		t.Helper()
		r, _ := http.NewRequest(http.MethodPost, st.ts.URL+"/acme/gadgets.git/info/lfs/objects/batch",
			strings.NewReader(`{"operation":"download","objects":[{"oid":"`+strings.Repeat("a", 64)+`","size":1}]}`))
		auth(r)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s: an LFS download's batch: %d, want %d", what, res.StatusCode, want)
		}
	}
	taskLFS := func(r *http.Request) { r.SetBasicAuth("agent-bob", cl.JSON200.Token) }
	sshLFS := func(r *http.Request) { r.Header.Set("Authorization", lfsHeader["Authorization"]) }
	lfsBatch("the task token, nothing hidden", taskLFS, 200)
	lfsBatch("the SSH login's token, nothing hidden", sshLFS, 200)

	// The repo hides secret/.
	if r, _ := alice.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "gadgets", client.SetAgentHiddenPaths{Patterns: []string{"secret/"}}); r.StatusCode() != 200 {
		t.Fatalf("set: %d %s", r.StatusCode(), r.Body)
	}
	lfsBatch("the task token", taskLFS, http.StatusForbidden)
	lfsBatch("the SSH login's token", sshLFS, http.StatusForbidden)
	if _, out, err := clone(agentHTTPS); err == nil || !strings.Contains(out, "hides files from agents") {
		t.Errorf("the agent cloned over HTTPS: %v %s", err, out)
	}
	if _, out, err := clone(jobHTTPS); err == nil || !strings.Contains(out, "hides files from agents") {
		t.Errorf("the agent's run checked out: %v %s", err, out)
	}
	var orgP, repoP []string
	if err := su.QueryRow(ctx, `SELECT org_patterns, repo_patterns FROM hagane_gitdb_agent_hidden($1, (SELECT gitdb_id FROM repos WHERE id = $2))`,
		agentGitdb, rid).Scan(&orgP, &repoP); err != nil || len(repoP) != 1 {
		t.Fatalf("what gitdb's checks see: %v %v %v", orgP, repoP, err)
	}
	if a, err := st.prov.Check(ctx, &authzv1.CheckRequest{PrincipalId: agentGitdb, RepositoryId: repoGitdb, Op: authzv1.Op_OP_READ, AuthMethod: "ssh_key", CredentialId: kid}); err != nil || a.Allow {
		t.Errorf("Check of the agent's read: %v %v", a, err)
	}
	var out string
	waitFor(t, "SSH to refuse the agent", func() bool {
		var err error
		out, err = sshGit(t, key, sshDir, "fetch", "-q", "origin")
		return err != nil
	})
	// gitdb says no more over SSH than that the repo isn't there, as for
	// any refused read; the reason is in Hagane's answer to it.
	if !strings.Contains(out, "repository not found") {
		t.Errorf("the agent's SSH fetch: %s", out)
	}
	if a, err := st.prov.Check(ctx, &authzv1.CheckRequest{PrincipalId: agentGitdb, RepositoryId: repoGitdb, Op: authzv1.Op_OP_WRITE,
		AuthMethod: "ssh_key", CredentialId: kid}); err != nil || a.Allow || a.Reason != authz.AgentHiddenRefusal {
		t.Errorf("Check of the agent's write: %v %v", a, err)
	}
	if err := lsRemote(t, key, sshURL); err == nil {
		t.Error("the agent's ls-remote over SSH")
	}
	if _, out, err := clone(https("alice", fixture.TokenAlice)); err != nil {
		t.Errorf("alice clones: %v %s", err, out)
	}

	// Nor push, over SSH.
	if out, err := sshGit(t, key, sshDir, "push", "-q", "origin", "HEAD:refs/heads/agent/agent-bob/1"); err == nil {
		t.Errorf("the agent pushed over SSH: %s", out)
	}

	// What Hagane writes for the agent goes through the policy hook: a
	// rebase that makes new commits changing a hidden path is refused; a
	// merge whose own commit changes none goes through.
	hd, out, err := clone(https("bob", fixture.TokenBob))
	if err != nil {
		t.Fatalf("bob clones: %v %s", err, out)
	}
	commit := func(path, branch string) {
		t.Helper()
		p := filepath.Join(hd, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(path+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", path}, {"push", "-q", "origin", "HEAD:refs/heads/" + branch}} {
			mustOut(t)(run(hd, nil, args...))
		}
	}
	mustOut(t)(run(hd, nil, "checkout", "-q", "-b", "feature"))
	commit("secret/key.txt", "feature")
	mustOut(t)(run(hd, nil, "checkout", "-q", "main"))
	commit("keep.txt", "main")
	pr, err := bob.CreatePullWithResponse(ctx, "acme", "gadgets", client.CreatePull{Base: "main", Head: "feature", Title: "f"})
	if err != nil || pr.JSON201 == nil {
		t.Fatalf("a pull: %v %s", err, pr.Body)
	}
	agent := st.client(t, fixture.TokenAgentBob)
	rebase, merge := client.UpdateByRebase, client.UpdateByMerge
	if r, err := agent.UpdatePullBranchWithResponse(ctx, "acme", "gadgets", pr.JSON201.Number, client.UpdatePullBranch{Method: &rebase}); err != nil || r.StatusCode() < 400 {
		t.Errorf("the agent rebased commits changing a hidden path: %v %d %s", err, r.StatusCode(), r.Body)
	} else if !strings.Contains(string(r.Body), "hidden from agents") {
		t.Errorf("the rebase's refusal: %d %s", r.StatusCode(), r.Body)
	}
	if r, err := agent.UpdatePullBranchWithResponse(ctx, "acme", "gadgets", pr.JSON201.Number, client.UpdatePullBranch{Method: &merge}); err != nil || r.StatusCode() != 200 {
		t.Errorf("the agent's merge of main: %v %d %s", err, r.StatusCode(), r.Body)
	}

	// Without patterns, the agent clones again.
	if r, _ := alice.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "gadgets", client.SetAgentHiddenPaths{Patterns: []string{}}); r.StatusCode() != 200 {
		t.Fatalf("clear: %d %s", r.StatusCode(), r.Body)
	}
	if _, out, err := clone(agentHTTPS); err != nil {
		t.Errorf("the agent clones once nothing is hidden: %v %s", err, out)
	}
	waitFor(t, "SSH to let the agent in again", func() bool { return lsRemote(t, key, sshURL) == nil })
}

// mustOut is a git command's output, which must succeed.
func mustOut(t *testing.T) func(string, error) string {
	return func(out string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return out
	}
}
