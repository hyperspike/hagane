package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestResolveConflicts: a pull request whose branches conflict lists the
// conflicted file with markers, refuses resolutions that leave a path out,
// name another or keep the markers, and takes a full one as a merge on
// head; the head's rulesets apply.
func TestResolveConflicts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	l, err := bob.ListPullConflictsWithResponse(ctx, "acme", "widgets", 1)
	want(t, "no conflicts", l, err, 200)
	if len(l.JSON200.Conflicts) != 0 {
		t.Fatalf("conflicts %+v", l.JSON200.Conflicts)
	}
	h.srv.Git.PushAs(fixture.RepoWidgets, "main", "Theirs", map[string]string{"pkg/w/w.go": "package w // main\n"}, 42)

	l, err = bob.ListPullConflictsWithResponse(ctx, "acme", "widgets", 1)
	want(t, "conflicts", l, err, 200)
	cs := l.JSON200
	if !cs.Resolvable || len(cs.Conflicts) != 1 || cs.Conflicts[0].Path != "pkg/w/w.go" || cs.Conflicts[0].Content == nil ||
		!strings.Contains(*cs.Conflicts[0].Content, "=======\npackage w // main\n>>>>>>> ") {
		t.Fatalf("conflicts %+v", cs)
	}
	d, err := dave.ListPullConflictsWithResponse(ctx, "acme", "widgets", 1)
	want(t, "dave can't see widgets", d, err, 404)

	good := "package w // both\n"
	for name, files := range map[string][]client.ConflictResolution{
		"another path": {{Path: "pkg/w/w.go", Content: &good}, {Path: "README.md", Content: &good}},
		"markers":      {{Path: "pkg/w/w.go", Content: cs.Conflicts[0].Content}},
		"both":         {{Path: "pkg/w/w.go", Content: &good, Delete: ptr(true)}},
		"neither":      {{Path: "pkg/w/w.go"}},
	} {
		r, err := bob.ResolvePullConflictsWithResponse(ctx, "acme", "widgets", 1, client.ResolvePullConflicts{Sha: cs.HeadSha, Files: files})
		want(t, name, r, err, 400)
	}
	r, err := bob.ResolvePullConflictsWithResponse(ctx, "acme", "widgets", 1, client.ResolvePullConflicts{Sha: cs.BaseSha,
		Files: []client.ConflictResolution{{Path: "pkg/w/w.go", Content: &good}}})
	want(t, "a stale sha", r, err, 409)

	// A rule on the head refuses it.
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "linear",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"feature/*"}}},
		Rules:      []client.RulesetRule{{Type: client.RequiredLinearHistory}}})
	want(t, "the ruleset", rs, err, 201)
	r, err = bob.ResolvePullConflictsWithResponse(ctx, "acme", "widgets", 1, client.ResolvePullConflicts{Sha: cs.HeadSha,
		Files: []client.ConflictResolution{{Path: "pkg/w/w.go", Content: &good}}})
	want(t, "a merge on a linear head", r, err, 403)
	del, err := alice.DeleteRepoRulesetWithResponse(ctx, "acme", "widgets", rs.JSON201.Id)
	want(t, "drop the ruleset", del, err, 204)

	r, err = bob.ResolvePullConflictsWithResponse(ctx, "acme", "widgets", 1, client.ResolvePullConflicts{Sha: cs.HeadSha,
		Files: []client.ConflictResolution{{Path: "pkg/w/w.go", Content: &good}}})
	want(t, "resolve", r, err, 200)
	if r.JSON200.Head.Sha == cs.HeadSha || r.JSON200.Mergeable == nil || !*r.JSON200.Mergeable {
		t.Fatalf("after: head %s mergeable %v", r.JSON200.Head.Sha, r.JSON200.Mergeable)
	}
	l, err = bob.ListPullConflictsWithResponse(ctx, "acme", "widgets", 1)
	want(t, "none left", l, err, 200)
	if len(l.JSON200.Conflicts) != 0 {
		t.Fatalf("left %+v", l.JSON200.Conflicts)
	}
	found := false
	for _, a := range h.srv.Audit(t) {
		found = found || (a.Event == "pull.conflicts.resolved" && a.Actor == "bob")
	}
	if !found {
		t.Fatal("no pull.conflicts.resolved record")
	}
}
