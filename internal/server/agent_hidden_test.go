package server_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestAgentHiddenFiles: patterns an org's owner and a repo's admin set
// hide files from an agent in every code read, and from no person; an
// agent can't read or change them, nor write to a hidden path; clearing
// them shows everything again.
func TestAgentHiddenFiles(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "Secrets", map[string]string{"secret/key.txt": "hunter2\n", "keep.txt": "ok\n"})

	// Who sets them.
	if r, _ := bob.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: []string{"x"}}); r.StatusCode() != http.StatusForbidden && r.StatusCode() != http.StatusNotFound {
		t.Fatalf("bob, a writer: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := agent.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: []string{}}); r.StatusCode() != http.StatusForbidden {
		t.Fatalf("the agent: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: []string{"x\n", strings256()}}); r.StatusCode() != http.StatusBadRequest {
		t.Fatalf("a long pattern: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.SetOrgAgentHiddenPathsWithResponse(ctx, "acme", client.SetAgentHiddenPaths{Patterns: []string{"*.png", "# images"}}); r.StatusCode() != 200 ||
		!slices.Equal(r.JSON200.Patterns, []string{"*.png"}) || val(r.JSON200.UpdatedBy) != "alice" {
		t.Fatalf("the org's: %d %s", r.StatusCode(), r.Body)
	}
	if got := h.srv.Last(t); got.Event != "org.agenthidden.updated" {
		t.Errorf("audit: %+v", got)
	}
	r, _ := alice.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: []string{"secret/", "cmd/", "!logo.png"}})
	if r.StatusCode() != 200 || !slices.Equal(val(r.JSON200.OrgPatterns), []string{"*.png"}) || len(r.JSON200.Patterns) != 3 {
		t.Fatalf("the repo's: %d %s", r.StatusCode(), r.Body)
	}
	if got := h.srv.Last(t); got.Event != "repo.agenthidden.updated" {
		t.Errorf("audit: %+v", got)
	}
	if g, _ := agent.GetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets"); g.StatusCode() != http.StatusForbidden && g.StatusCode() != http.StatusNotFound {
		t.Fatalf("the agent read them: %d %s", g.StatusCode(), g.Body)
	}

	// The tree: bob sees all, the agent not cmd/, secret/ or logo.png (the
	// repo's "!" can't take back the org's pattern).
	names := func(c *client.ClientWithResponses, path *string) ([]string, int, int) {
		t.Helper()
		r, _ := c.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{Path: path})
		if r.StatusCode() != 200 {
			return nil, 0, r.StatusCode()
		}
		var out []string
		for _, e := range r.JSON200.Entries {
			out = append(out, e.Name)
		}
		return out, val(r.JSON200.HiddenEntries), 200
	}
	all, n, _ := names(bob, nil)
	if !slices.Contains(all, "cmd") || !slices.Contains(all, "secret") || n != 0 {
		t.Fatalf("bob's tree: %v %d", all, n)
	}
	seen, n, _ := names(agent, nil)
	if slices.Contains(seen, "cmd") || slices.Contains(seen, "secret") || slices.Contains(seen, "logo.png") || !slices.Contains(seen, "keep.txt") ||
		n != 3 || len(seen) != len(all)-3 {
		t.Fatalf("the agent's tree: %v (hidden %d) of %v", seen, n, all)
	}
	if _, _, code := names(agent, ptr("cmd")); code != 404 {
		t.Errorf("a hidden directory: %d", code)
	}
	if _, _, code := names(agent, ptr("cmd/widgets")); code != 404 {
		t.Errorf("under a hidden directory: %d", code)
	}

	// Reading a hidden file is a 404, as a missing one is.
	for what, code := range map[string]int{
		"blob":  status(agent.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "secret/key.txt"})),
		"raw":   status(agent.GetRawBlobWithResponse(ctx, "acme", "widgets", &client.GetRawBlobParams{Path: "logo.png"})),
		"blame": status(agent.GetBlameWithResponse(ctx, "acme", "widgets", &client.GetBlameParams{Path: "cmd/widgets/main.go"})),
		"log":   status(agent.ListCommitsWithResponse(ctx, "acme", "widgets", &client.ListCommitsParams{Path: ptr("secret/key.txt")})),
	} {
		if code != 404 {
			t.Errorf("%s of a hidden file: %d", what, code)
		}
	}
	if code := status(agent.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "keep.txt"})); code != 200 {
		t.Errorf("a file not hidden: %d", code)
	}
	if code := status(bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "secret/key.txt"})); code != 200 {
		t.Errorf("bob reads it: %d", code)
	}

	// A commit's files, a compare's, and their patches leave it out and
	// say so.
	tip := h.srv.Git.Tip(fixture.RepoWidgets, "main")
	cm, _ := agent.GetCommitWithResponse(ctx, "acme", "widgets", tip, nil)
	if cm.StatusCode() != 200 || len(cm.JSON200.Files) != 1 || cm.JSON200.Files[0].Path != "keep.txt" || val(cm.JSON200.HiddenFiles) != 1 {
		t.Fatalf("the agent's commit: %d %s", cm.StatusCode(), cm.Body)
	}
	if cm, _ := bob.GetCommitWithResponse(ctx, "acme", "widgets", tip, nil); len(cm.JSON200.Files) != 2 || val(cm.JSON200.HiddenFiles) != 0 {
		t.Fatalf("bob's commit: %s", cm.Body)
	}
	first := cm.JSON200.Commit.ParentIds[0]
	cmp, _ := agent.CompareCommitsWithResponse(ctx, "acme", "widgets", &client.CompareCommitsParams{Base: first, Head: tip})
	if cmp.StatusCode() != 200 || len(cmp.JSON200.Files) != 1 || val(cmp.JSON200.HiddenFiles) != 1 || cmp.JSON200.Additions != 1 {
		t.Fatalf("the agent's compare: %d %s", cmp.StatusCode(), cmp.Body)
	}
	fp, _ := agent.ListCompareFilesWithResponse(ctx, "acme", "widgets", &client.ListCompareFilesParams{BaseId: first, HeadId: tip})
	if fp.StatusCode() != 200 || len(fp.JSON200.Files) != 1 || val(fp.JSON200.HiddenFiles) != 1 {
		t.Fatalf("the agent's patches: %d %s", fp.StatusCode(), fp.Body)
	}

	// No archive, no fork, no hidden write.
	if code := status(agent.GetArchiveWithResponse(ctx, "acme", "widgets", nil)); code != http.StatusForbidden {
		t.Errorf("the agent's archive: %d", code)
	}
	if code := status(bob.GetArchiveWithResponse(ctx, "acme", "widgets", nil)); code != 200 {
		t.Errorf("bob's archive: %d", code)
	}
	content := "x"
	w, _ := agent.CommitFilesWithResponse(ctx, "acme", "widgets", client.CreateCommit{Branch: "agent/agent-bob/1", From: ptr("main"), Message: "m",
		Changes: []client.CommitChange{{Action: client.ChangeUpdate, Path: "secret/key.txt", Content: &content}}})
	if w.StatusCode() != http.StatusForbidden {
		t.Errorf("the agent's write to a hidden path: %d %s", w.StatusCode(), w.Body)
	}

	// Cleared, the agent sees it all.
	for _, c := range []func() int{
		func() int {
			return status(alice.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: []string{}}))
		},
		func() int {
			return status(alice.SetOrgAgentHiddenPathsWithResponse(ctx, "acme", client.SetAgentHiddenPaths{Patterns: []string{}}))
		},
	} {
		if code := c(); code != 200 {
			t.Fatalf("clear: %d", code)
		}
	}
	if seen, n, _ := names(agent, nil); len(seen) != len(all) || n != 0 {
		t.Fatalf("after clearing: %v %d", seen, n)
	}
	if g, _ := alice.GetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 200 || len(g.JSON200.Patterns) != 0 {
		t.Fatalf("cleared: %d %s", g.StatusCode(), g.Body)
	}
}

func strings256() string {
	b := make([]byte, 513)
	for i := range b {
		b[i] = 'x'
	}
	return string(b)
}

// status is a response's code.
func status[R interface{ StatusCode() int }](r R, err error) int {
	if err != nil {
		return 0
	}
	return r.StatusCode()
}
