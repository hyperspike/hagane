package server_test

import (
	"encoding/base64"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestCommitFiles: files are made, changed, moved and deleted in one
// commit, on a branch or a new one; a file someone else changed isn't
// written over, and rulesets and permissions hold.
func TestCommitFiles(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	commit := func(c *client.ClientWithResponses, name string, b client.CreateCommit, status int) *client.CommitFilesResponse {
		t.Helper()
		if b.Message == "" {
			b.Message = name
		}
		r, err := c.CommitFilesWithResponse(ctx, "acme", "widgets", b)
		want(t, name, r, err, status)
		return r
	}
	read := func(ref, path string) string {
		t.Helper()
		r, err := bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Ref: &ref, Path: path})
		want(t, "read "+path, r, err, 200)
		return r.JSON200.File.Content
	}
	gone := func(ref, path string) {
		t.Helper()
		r, err := bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Ref: &ref, Path: path})
		want(t, "gone "+path, r, err, 404)
	}
	create := func(path, text string) client.CommitChange {
		return client.CommitChange{Action: client.ChangeCreate, Path: path, Content: &text}
	}
	update := func(path, text string) client.CommitChange {
		return client.CommitChange{Action: client.ChangeUpdate, Path: path, Content: &text}
	}
	on := func(branch string, cs ...client.CommitChange) client.CreateCommit {
		return client.CreateCommit{Branch: branch, Changes: cs}
	}

	enc, bin := client.ChangeBase64, base64.StdEncoding.EncodeToString([]byte{0, 1, 2})
	first := commit(bob, "several", on("main", create("notes/a.txt", "a\n"), create("notes/b.txt", "b\n"),
		client.CommitChange{Action: client.ChangeCreate, Path: "logo.bin", Content: &bin, Encoding: &enc}), 201).JSON201
	if read("main", "notes/a.txt") != "a\n" || read("main", "logo.bin") != bin {
		t.Fatal("the files aren't as sent")
	}
	moved := "a, moved\n"
	commit(bob, "move and delete", on("main",
		client.CommitChange{Action: client.ChangeMove, Path: "docs/a.txt", FromPath: ptr("notes/a.txt"), Content: &moved},
		client.CommitChange{Action: client.ChangeDelete, Path: "logo.bin"}), 201)
	gone("main", "notes/a.txt")
	gone("main", "logo.bin")
	if read("main", "docs/a.txt") != moved {
		t.Fatal("the moved file isn't as sent")
	}

	// Made against an older head: refused only when the file changed too.
	stale := on("main", update("notes/b.txt", "b2\n"))
	stale.ExpectedHead = &first.CommitId
	commit(bob, "another file moved on", stale, 201)
	stale.Changes = []client.CommitChange{update("notes/b.txt", "b3\n")}
	commit(bob, "the same file moved on", stale, 409)
	if read("main", "notes/b.txt") != "b2\n" {
		t.Fatal("written over")
	}

	// A new branch.
	nb := on("bob/edit", update("notes/b.txt", "on a branch\n"))
	commit(bob, "no such branch", nb, 400)
	nb.From = ptr("main")
	commit(bob, "a new branch", nb, 201)
	if read("bob/edit", "notes/b.txt") != "on a branch\n" || read("main", "notes/b.txt") != "b2\n" {
		t.Fatal("the new branch isn't its own")
	}
	commit(bob, "the branch exists", nb, 409)

	for name, c := range map[string]client.CommitChange{
		"dot dot":        create("a/../b", ""),
		"git dir":        create("x/.GIT/config", ""),
		"absolute":       create("/etc/x", ""),
		"no content":     {Action: client.ChangeCreate, Path: "x"},
		"not base64":     {Action: client.ChangeCreate, Path: "x", Content: ptr("%"), Encoding: &enc},
		"a move of none": {Action: client.ChangeMove, Path: "x"},
	} {
		commit(bob, name, on("main", c), 400)
	}
	commit(bob, "twice", on("main", create("x", "1"), create("x", "2")), 400)
	commit(bob, "create over", on("main", create("notes/b.txt", "")), 409)
	commit(bob, "update none", on("main", update("nope", "")), 409)
	commit(dave, "someone outside", on("main", create("x", "")), 404)

	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "by pull request",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"main"}}},
		Rules:      []client.RulesetRule{{Type: client.PullRequest}}})
	want(t, "the ruleset", rs, err, 201)
	commit(bob, "a protected branch", on("main", create("x", "")), 403)
	nb.Branch = "bob/edit-2"
	commit(bob, "a branch beside it", nb, 201)

	log, err := alice.ListEnterpriseAuditLogWithResponse(ctx, "acme", &client.ListEnterpriseAuditLogParams{Event: ptr("commit.created")})
	want(t, "audit", log, err, 200)
	if len(log.JSON200.Items) != 5 {
		t.Fatalf("%d audit records", len(log.JSON200.Items))
	}
}
