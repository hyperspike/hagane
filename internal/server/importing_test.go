package server_test

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestImportingClosed: a repo being imported, public or not, is seen only
// by those who may run its org's imports, and nobody writes to it. What is
// pushed while it is, or up to the generation the import ended at, is no
// push; afterwards all is as before.
func TestImportingClosed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pushes := func() int {
		t.Helper()
		var n int
		if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM events WHERE repo_id = $1 AND type LIKE 'push.%'`, fixture.RepoSite).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	r, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "About " + secretWord, Body: ptr(secretWord)})
	want(t, "an issue", r, err, 201)
	exec(`UPDATE repos SET description = $1 WHERE id = $2`, secretWord, fixture.RepoSite)
	n := r.JSON201.Number
	open := h.sweep(fixture.TokenDave, n)
	if !slices.Contains(open, "getRepository") || !slices.Contains(open, "getIssue") {
		t.Fatalf("while open, dave reads the word from %v", open)
	}

	exec(`UPDATE repos SET importing = true WHERE id = $1`, fixture.RepoSite)
	for name, token := range map[string]string{"nobody": "", "dave": fixture.TokenDave, "bob": fixture.TokenBob, "carol": fixture.TokenCarol} {
		if got := h.sweep(token, n); len(got) != 0 {
			t.Errorf("%s reads a repo being imported from %v", name, got)
		}
	}
	got, err := alice.GetRepositoryWithResponse(ctx, "acme", "site")
	want(t, "an owner reads it", got, err, 200)
	for _, p := range *got.JSON200.ViewerPermissions {
		if p != "repo.metadata.read" && p != "repo.contents.read" && p != "repo.properties.read" && p != "repo.issues.read" &&
			p != "repo.issues.confidential.read" && p != "repo.pulls.read" {
			t.Errorf("an owner may %s on it", p)
		}
	}
	w, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "x"})
	if err != nil || w.StatusCode() < 400 {
		t.Errorf("an owner wrote to it: %v %d", err, w.StatusCode())
	}

	before := pushes()
	h.srv.Git.PushAs(fixture.RepoSite, "fetched", "Old", map[string]string{"a.txt": "a\n"}, 0)
	drain()
	if got := pushes(); got != before {
		t.Errorf("%d push events from an import", got-before)
	}
	// The consumer is behind when the import finishes.
	h.srv.Git.PushAs(fixture.RepoSite, "late", "Old", map[string]string{"b.txt": "b\n"}, 0)
	exec(`UPDATE repos SET importing = false, import_generation = 1000000 WHERE id = $1`, fixture.RepoSite)
	drain()
	if got := pushes(); got != before {
		t.Errorf("%d push events from an import that has ended", got-before)
	}
	exec(`UPDATE repos SET import_generation = 0 WHERE id = $1`, fixture.RepoSite)
	h.srv.Git.PushAs(fixture.RepoSite, "after", "New", map[string]string{"c.txt": "c\n"}, 0)
	drain()
	if got := pushes(); got <= before {
		t.Error("a push after the import has no event")
	}
	if again := h.sweep(fixture.TokenDave, n); !slices.Equal(again, open) {
		t.Errorf("once open, dave reads from %v, not %v", again, open)
	}
}
