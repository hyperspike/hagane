package authz_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestLinearHistoryOverGit: a push that brings a merge commit to a branch
// under required_linear_history is refused; a linear one isn't, nor the
// merge on another branch.
func TestLinearHistoryOverGit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	ctx := context.Background()
	st := newStackOpts(t, stackOptions{hook: true})
	g, su := st.g, st.db.Super
	dave := g.CreateUser(t, "dave", "acme", "read")
	if _, err := su.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, "dave"), fixture.Dave); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	if r, _ := alice.SetCollaboratorWithResponse(ctx, "acme", "gadgets", "dave", client.SetCollaborator{Role: "write"}); r.StatusCode() != 200 {
		t.Fatalf("dave writes: %d %s", r.StatusCode(), r.Body)
	}
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })
	dir := t.TempDir()
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=d", "GIT_AUTHOR_EMAIL=d@x", "GIT_COMMITTER_NAME=d", "GIT_COMMITTER_EMAIL=d@x",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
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

	rs, _ := alice.CreateOrgRulesetWithResponse(ctx, "acme", client.CreateRuleset{Name: "linear",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}},
			RepositoryName: &client.PatternCondition{Include: []string{"~ALL"}}},
		Rules: []client.RulesetRule{{Type: client.RequiredLinearHistory}}})
	if rs.StatusCode() != 201 {
		t.Fatalf("ruleset: %d %s", rs.StatusCode(), rs.Body)
	}
	main, _ := git("rev-parse", "--abbrev-ref", "HEAD")
	main = strings.TrimSpace(main)
	must("checkout", "-q", "-b", "side")
	must("commit", "-q", "--allow-empty", "-m", "side")
	must("checkout", "-q", main)
	must("commit", "-q", "--allow-empty", "-m", "main")
	must("merge", "-q", "--no-ff", "-m", "merge side", "side")
	out, err := git("push", "origin", "HEAD:"+main)
	if err == nil || !strings.Contains(out, "ruleset linear") {
		t.Fatalf("a merge commit reached %s: %v\n%s", main, err, out)
	}
	if out, err := git("push", "origin", "HEAD:refs/heads/dev"); err != nil {
		t.Fatalf("the merge on dev: %v\n%s", err, out)
	}
	// main moved to dev's commits brings no new object, and is refused too.
	if out, err := git("push", "origin", "refs/remotes/origin/dev:refs/heads/"+main); err == nil || !strings.Contains(out, "ruleset linear") {
		t.Fatalf("main moved to dev's merge: %v\n%s", err, out)
	}
	// A new branch at the merge is checked against main's history.
	if out, err := git("push", "origin", "HEAD:refs/heads/other"); err != nil {
		t.Fatalf("other (not linear-protected): %v\n%s", err, out)
	}
	must("reset", "-q", "--hard", "HEAD^1")
	if out, err := git("push", "origin", "HEAD:"+main); err != nil {
		t.Fatalf("a linear push: %v\n%s", err, out)
	}
}
