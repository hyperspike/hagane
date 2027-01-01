package authz_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestActionsGitCrossRepo (#24, s4-actions.md §5.1): a job's token
// clones, and reads through the API, another repo that is public, or is
// in its org and has opted in, and never pushes there; an untrusted fork
// run reads public repos only, an agent's run only those that let agents
// in; every such read is audited.
func TestActionsGitCrossRepo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStack(t)
	st.g.Admin(t, "issuer", "add", "--oidc", st.ts.URL, "--audience", server.GitdbAudience, "--user-tokens")
	if _, err := st.git.SyncPrincipals(ctx, st.db.Super, st.ts.URL); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	ids := map[string]uuid.UUID{}
	for _, r := range []struct {
		name string
		vis  client.Visibility
	}{{"gadgets", client.Private}, {"gizmos", client.Private}, {"open", client.Public}} {
		c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
			Name: r.name, AutoInit: ptr(true), Visibility: ptr(r.vis)})
		if c.StatusCode() != 201 {
			t.Fatalf("create %s: %d %s", r.name, c.StatusCode(), c.Body)
		}
		ids[r.name] = c.JSON201.Id
	}
	b, err := alice.GetBranchWithResponse(ctx, "acme", "gadgets", "main")
	if err != nil || b.JSON200 == nil {
		t.Fatalf("main: %v", err)
	}
	tip := b.JSON200.Commit

	// A job that reads its repo's contents, and one that reads only its
	// metadata.
	actor := uuid.MustParse(fixture.Alice)
	run, _, err := st.runs.Enqueue(ctx, actions.Run{Repo: ids["gadgets"], Workflow: "ci.yml", Name: "CI", Event: "push",
		Ref: "refs/heads/main", Sha: tip, Source: tip, Actor: &actor, Trust: "trusted", Jobs: []actions.Job{
			{Key: "reader", Name: "reader", Payload: []byte("{}"), RunsOn: []string{"linux"}, Class: "standard",
				Permissions: []string{"repo.contents.read", "repo.metadata.read"}},
			{Key: "meta", Name: "meta", Payload: []byte("{}"), RunsOn: []string{"linux"}, Class: "standard",
				Permissions: []string{"repo.metadata.read"}},
		}})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := alice.CreateRepoRunnerTokenWithResponse(ctx, "acme", "gadgets", client.CreateRunnerToken{})
	if err != nil || rt.JSON201 == nil {
		t.Fatalf("a runner token: %v", err)
	}
	rc := runnerv1connect.NewRunnerServiceClient(st.ts.Client(), st.ts.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "r", Token: rt.JSON201.Token, Labels: []string{"linux:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{}
	for range 2 {
		req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
		req.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
		req.Header().Set("x-runner-token", reg.Msg.Runner.Token)
		res, err := rc.FetchTask(ctx, req)
		if err != nil || res.Msg.Task == nil {
			t.Fatalf("fetch: %v %v", res, err)
		}
		tokens[res.Msg.Task.Context.Fields["job"].GetStringValue()] = res.Msg.Task.Context.Fields["token"].GetStringValue()
	}
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@acme.test", "GIT_COMMITTER_NAME=a",
			"GIT_COMMITTER_EMAIL=a@acme.test", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// clone sends the token with every request, as git wouldn't for a
	// public repo, which it clones without asking for one.
	clone := func(job, repo string) (string, error) {
		t.Helper()
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tokens[job]))
		dir := t.TempDir()
		out, err := git(dir, "-c", "http.extraHeader=Authorization: Basic "+basic, "clone", "-q", st.ts.URL+"/acme/"+repo+".git", ".")
		if err == nil {
			_, err = git(dir, "config", "http.extraHeader", "Authorization: Basic "+basic)
		}
		return dir, wrap(err, out)
	}
	// apiReads says the job's token reads the repo's default branch and a
	// file through the API.
	apiReads := func(job, repo string) bool {
		t.Helper()
		c := st.client(t, tokens[job])
		br, err := c.GetBranchWithResponse(ctx, "acme", repo, "main")
		if err != nil {
			t.Fatal(err)
		}
		bl, err := c.GetBlobWithResponse(ctx, "acme", repo, &client.GetBlobParams{Path: "README.md"})
		if err != nil {
			t.Fatal(err)
		}
		if (br.StatusCode() == 200) != (bl.StatusCode() == 200) {
			t.Fatalf("%s on %s: branch %d, blob %d", job, repo, br.StatusCode(), bl.StatusCode())
		}
		return br.StatusCode() == 200
	}
	setTrust := func(trust string) {
		t.Helper()
		if _, err := st.db.Super.Exec(ctx, `UPDATE workflow_runs SET trust = $2 WHERE id = $1`, run, trust); err != nil {
			t.Fatal(err)
		}
	}
	access := func(repo string, level client.ActionsAccessAccessLevel, agents bool) {
		t.Helper()
		r, err := alice.SetActionsAccessWithResponse(ctx, "acme", repo, client.ActionsAccess{AccessLevel: level, Agents: &agents})
		if err != nil || r.JSON200 == nil || r.JSON200.AccessLevel != level || *r.JSON200.Agents != agents {
			t.Fatalf("set access on %s: %v %s", repo, err, r.Body)
		}
	}
	audited := func(repo string) int {
		t.Helper()
		var n int
		if err := st.db.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'actions.repo.read' AND resource = $1`,
			"repo:"+ids[repo].String()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	check := func(what, job, repo string, want bool) {
		t.Helper()
		before := audited(repo)
		if _, err := clone(job, repo); (err == nil) != want {
			t.Errorf("%s: %s clones %s: %v, want %v", what, job, repo, err, want)
		}
		if got := apiReads(job, repo); got != want {
			t.Errorf("%s: %s reads %s through the API: %v, want %v", what, job, repo, got, want)
		}
		if n := audited(repo) - before; want && n == 0 || !want && n != 0 {
			t.Errorf("%s: %s on %s: %d audit records", what, job, repo, n)
		}
	}

	g, err := alice.GetActionsAccessWithResponse(ctx, "acme", "gizmos")
	if err != nil || g.JSON200 == nil || g.JSON200.AccessLevel != client.ActionsAccessNone || *g.JSON200.Agents {
		t.Fatalf("the default: %v %s", err, g.Body)
	}
	// A trusted run: public repos, and the org's once they opt in, within
	// the job's own read permissions.
	check("trusted", "reader", "open", true)
	check("trusted", "reader", "gizmos", false)
	check("trusted", "meta", "open", true)
	access("gizmos", client.ActionsAccessOrganization, false)
	check("opted in", "reader", "gizmos", true)
	check("opted in", "meta", "gizmos", false)
	// Never a push.
	dir, err := clone("reader", "gizmos")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := git(dir, "commit", "-q", "--allow-empty", "-m", "x"); err != nil {
		t.Fatalf("commit: %v %s", err, out)
	}
	if out, err := git(dir, "push", "-q", "origin", "HEAD:refs/heads/from-job"); err == nil {
		t.Errorf("the job pushed to another repo: %s", out)
	}
	var rec struct {
		Via, Source, Trust string
		RunID              int64 `json:"run_id"`
	}
	var detail []byte
	if err := st.db.Super.QueryRow(ctx, `SELECT detail FROM audit_log WHERE event = 'actions.repo.read' AND resource = $1
		AND detail->>'via' = 'git' ORDER BY id DESC LIMIT 1`, "repo:"+ids["gizmos"].String()).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(detail, &rec); err != nil || rec.Source != "acme/gadgets" || rec.RunID != run || rec.Trust != "trusted" {
		t.Errorf("the audit record: %s", detail)
	}

	// An untrusted fork pull request's run: public repos only.
	setTrust("untrusted")
	check("untrusted", "reader", "open", true)
	check("untrusted", "reader", "gizmos", false)

	// An agent's run: only repos that let agents in.
	setTrust("agent")
	check("agent", "reader", "open", false)
	check("agent", "reader", "gizmos", false)
	access("gizmos", client.ActionsAccessOrganization, true)
	access("open", client.ActionsAccessNone, true)
	check("agents let in", "reader", "gizmos", true)
	check("agents let in", "reader", "open", true)

	// Turned off, nothing but public.
	setTrust("trusted")
	access("gizmos", client.ActionsAccessNone, false)
	check("turned off", "reader", "gizmos", false)

	// The setting is the repo's admins'.
	bob := st.client(t, fixture.TokenBob)
	if r, err := bob.SetActionsAccessWithResponse(ctx, "acme", "gizmos", client.ActionsAccess{AccessLevel: client.ActionsAccessOrganization}); err != nil ||
		r.StatusCode() == 200 {
		t.Errorf("bob set it: %v %d", err, r.StatusCode())
	}
}
