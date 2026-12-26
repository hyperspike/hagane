package authz_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestPushRulesOverGit: the push rules refuse what reaches the default
// branch over git and through Hagane's own writes, each with its reason;
// what they allow, and what goes to another branch, gets through; and a
// branch moved onto another's commits is checked as a push of them.
func TestPushRulesOverGit(t *testing.T) {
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
	write := func(path string, data []byte) {
		t.Helper()
		p := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	url := g.RemoteURL("acme/gadgets", dave)
	waitFor(t, "dave's read", func() bool { _, err := git("clone", "-q", url, "."); return err == nil })
	main, _ := git("rev-parse", "--abbrev-ref", "HEAD")
	main = strings.TrimSpace(main)

	op := client.PatternRegex
	rs, _ := alice.CreateOrgRulesetWithResponse(ctx, "acme", client.CreateRuleset{Name: "push",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}},
			RepositoryName: &client.PatternCondition{Include: []string{"~ALL"}}},
		Rules: []client.RulesetRule{
			{Type: client.RuleMaxFileSize, Parameters: &client.PullRequestRuleParameters{MaxFileSize: ptr(1)}},
			{Type: client.RuleFilePathRestriction, Parameters: &client.PullRequestRuleParameters{RestrictedFilePaths: &[]string{"secrets/**"}}},
			{Type: client.RuleFileExtensionRestriction, Parameters: &client.PullRequestRuleParameters{RestrictedFileExtensions: &[]string{"EXE"}}},
			{Type: client.RuleMaxFilePathLength, Parameters: &client.PullRequestRuleParameters{MaxFilePathLength: ptr(40)}},
			{Type: client.RuleCommitMessagePattern, Parameters: &client.PullRequestRuleParameters{Operator: &op,
				Pattern: ptr(`^[A-Z]+-[0-9]+ `), Name: ptr("a ticket first")}},
			{Type: client.RuleCommitterEmailPattern, Parameters: &client.PullRequestRuleParameters{
				Operator: ptr(client.PatternContains), Pattern: ptr("@")}},
		}})
	if rs.StatusCode() != 201 {
		t.Fatalf("ruleset: %d %s", rs.StatusCode(), rs.Body)
	}
	got := (*rs.JSON201).Rules
	if len(got) != 6 || got[2].Parameters == nil || (*got[2].Parameters.RestrictedFileExtensions)[0] != ".exe" {
		t.Fatalf("the rules read back as %+v", got)
	}

	refused := func(name, why string) {
		t.Helper()
		out, err := git("push", "origin", "HEAD:"+main)
		if err == nil || !strings.Contains(out, "ruleset push") || !strings.Contains(out, why) {
			t.Fatalf("%s reached %s: %v\n%s", name, main, err, out)
		}
		must("reset", "-q", "--hard", "HEAD^1")
	}
	commit := func(msg string) { t.Helper(); must("add", "-A"); must("commit", "-q", "-m", msg) }

	write("ok.txt", []byte("fine\n"))
	commit("ABC-1 a small file")
	if out, err := git("push", "origin", "HEAD:"+main); err != nil {
		t.Fatalf("what the rules allow: %v\n%s", err, out)
	}

	write("b.txt", []byte("b\n"))
	commit("no ticket")
	refused("a message without a ticket", "fails \"a ticket first\"")

	write("big.bin", bytes.Repeat([]byte{1}, 3<<20>>1))
	commit("ABC-2 big")
	refused("a 1.5 MiB file", "big.bin is 1.5 MiB, over 1 MiB")

	write("secrets/deep/key.pem", []byte("k\n"))
	commit("ABC-3 a secret")
	refused("a restricted path", "secrets/deep/key.pem, which matches secrets/**")

	write("bin/Tool.Exe", []byte("MZ"))
	commit("ABC-4 a tool")
	refused("a restricted extension", "bin/Tool.Exe, a .exe file")

	write(strings.Repeat("d/", 20)+"f.txt", []byte("x\n"))
	commit("ABC-5 deep")
	refused("a long path", "over 40")

	// Another branch takes them; main moved onto it is refused, the big
	// file's size read from what the repo has.
	write("big.bin", bytes.Repeat([]byte{1}, 3<<20>>1))
	commit("ABC-6 big, on dev")
	if out, err := git("push", "origin", "HEAD:refs/heads/dev"); err != nil {
		t.Fatalf("dev, which no rule covers: %v\n%s", err, out)
	}
	if out, err := git("push", "origin", "refs/remotes/origin/dev:refs/heads/"+main); err == nil || !strings.Contains(out, "over 1 MiB") {
		t.Fatalf("main moved onto dev's big file: %v\n%s", err, out)
	}
	must("reset", "-q", "--hard", "HEAD^1")

	// A merge is held to what it changes itself: side's file is fine, and
	// so is the merge that joins it.
	must("checkout", "-q", "-b", "side")
	write("side.txt", []byte("side\n"))
	commit("ABC-7 side")
	must("checkout", "-q", main)
	write("main.txt", []byte("main\n"))
	commit("ABC-8 main")
	must("merge", "-q", "--no-ff", "-m", "ABC-9 merge side", "side")
	if out, err := git("push", "origin", "HEAD:"+main); err != nil {
		t.Fatalf("a merge of allowed commits: %v\n%s", err, out)
	}

	// Hagane's own write meets them too.
	text := "x\n"
	r, err := alice.CommitFilesWithResponse(ctx, "acme", "gadgets", client.CreateCommit{Branch: main, Message: "edited on the web",
		Changes: []client.CommitChange{{Action: client.ChangeCreate, Path: "web.txt", Content: &text}}})
	if err != nil || r.StatusCode() < 400 || !strings.Contains(string(r.Body), "a ticket first") {
		t.Fatalf("a web edit without a ticket: %v %d %s", err, r.StatusCode(), r.Body)
	}
	r, err = alice.CommitFilesWithResponse(ctx, "acme", "gadgets", client.CreateCommit{Branch: main, Message: "ABC-10 edited on the web",
		Changes: []client.CommitChange{{Action: client.ChangeCreate, Path: "web.txt", Content: &text}}})
	if err != nil || r.StatusCode() != 201 {
		t.Fatalf("a web edit with one: %v %d %s", err, r.StatusCode(), r.Body)
	}
}
