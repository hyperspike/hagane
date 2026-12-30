package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestForks: bob forks the private acme/widgets into his own org, opens a
// pull request from the fork, keeps it up to date, and it merges; then he
// syncs the fork. Alice, who can't see the fork, still reviews and merges.
func TestForks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	git := h.srv.Git
	W := fixture.RepoWidgets
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org)
		VALUES ('77777777-7777-4777-8777-777777777777', $1, 'bobs', 'Bob''s', 'bobs')`, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO org_members (org_id, principal_id, role_id)
		SELECT '77777777-7777-4777-8777-777777777777', $1, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'owner'`,
		fixture.Bob); err != nil {
		t.Fatal(err)
	}

	// With no org, a fork is the caller's own: TestPersonalForksAndTransfers.
	bad, err := bob.CreateForkWithResponse(ctx, "acme", "widgets", nil, client.CreateFork{Organization: ptr("nope")})
	want(t, "no such org", bad, err, 404)
	bad, err = dave.CreateForkWithResponse(ctx, "acme", "widgets", nil, client.CreateFork{Organization: ptr("bobs")})
	want(t, "dave can't see widgets", bad, err, 404)
	bad, err = bob.CreateForkWithResponse(ctx, "acme", "widgets", nil, client.CreateFork{Organization: ptr("acme")})
	if err != nil || bad.StatusCode() != 403 && bad.StatusCode() != 409 {
		t.Fatalf("bob forks into acme: %v %d %s", err, bad.StatusCode(), bad.Body)
	}
	fk, err := bob.CreateForkWithResponse(ctx, "acme", "widgets", nil, client.CreateFork{Organization: ptr("bobs")})
	want(t, "fork", fk, err, 202)
	f := fk.JSON202
	if f.FullName != "bobs/widgets" || f.ForkOf == nil || f.ForkOf.String() != W || f.Visibility != client.Private {
		t.Fatalf("fork %+v", f)
	}
	F := f.Id.String()
	if _, ok, _ := git.Branch(ctx, server.RepoKey{ID: F}, "feature/x"); ok {
		t.Fatal("default_branch_only kept feature/x")
	}
	lf, err := bob.ListForksWithResponse(ctx, "acme", "widgets", nil)
	want(t, "forks", lf, err, 200)
	if len(lf.JSON200.Items) != 1 || lf.JSON200.Items[0].FullName != "bobs/widgets" {
		t.Fatalf("forks %+v", lf.JSON200.Items)
	}
	if lf.JSON200.TotalCount != nil {
		t.Fatalf("total %d without count", *lf.JSON200.TotalCount)
	}
	lc, err := bob.ListForksWithResponse(ctx, "acme", "widgets", &client.ListForksParams{Limit: ptr(1), Count: ptr(client.CountParam(true))})
	want(t, "forks, counted", lc, err, 200)
	if lc.JSON200.TotalCount == nil || *lc.JSON200.TotalCount != 1 {
		t.Fatalf("total %v, want 1", lc.JSON200.TotalCount)
	}

	// A pull request from the fork.
	br, err := bob.CreateBranchWithResponse(ctx, "bobs", "widgets", client.CreateBranch{Name: "fix", From: "main"})
	want(t, "branch in the fork", br, err, 201)
	tip := git.Push(F, "fix", "Fix it", map[string]string{"FIX.md": "fixed\n"})
	bad2, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "x", Head: "fix", Base: "main", HeadRepo: ptr("acme/site")})
	want(t, "not the network", bad2, err, 400)
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Fix", Head: "fix", Base: "main", HeadRepo: ptr("bobs/widgets")})
	want(t, "open from the fork", cr, err, 201)
	n := cr.JSON201.Number
	if hd := cr.JSON201.Head; hd.Sha != tip || hd.CrossRepo == nil || !*hd.CrossRepo || hd.Repo == nil || *hd.Repo != "bobs/widgets" || cr.JSON201.Commits != 1 {
		t.Fatalf("head %+v, %d commits", hd, cr.JSON201.Commits)
	}
	if m, _, _ := git.Ref(ctx, server.RepoKey{ID: W}, "refs/pull/1/head"); m != tip {
		t.Fatalf("mirror %q, want %s", m, tip)
	}
	again, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Fix", Head: "fix", Base: "main", HeadRepo: ptr("bobs/widgets")})
	want(t, "a second", again, err, 409)
	// The fork moves; alice, who can't see it, reads the new head.
	tip = git.Push(F, "fix", "More", map[string]string{"FIX.md": "fixed twice\n"})
	g, err := alice.GetPullWithResponse(ctx, "acme", "widgets", n)
	want(t, "alice reads", g, err, 200)
	if g.JSON200.Head.Sha != tip || g.JSON200.Commits != 2 || g.JSON200.Mergeable == nil || !*g.JSON200.Mergeable {
		t.Fatalf("after a push: %+v, %d commits", g.JSON200.Head, g.JSON200.Commits)
	}
	// Updating the head writes to the fork: bob may, alice may not.
	git.Push(W, "main", "Main moves", map[string]string{"MAIN.md": "m\n"})
	up, err := alice.UpdatePullBranchWithResponse(ctx, "acme", "widgets", n, client.UpdatePullBranch{})
	want(t, "alice updates the fork", up, err, 403)
	up, err = bob.UpdatePullBranchWithResponse(ctx, "acme", "widgets", n, client.UpdatePullBranch{})
	want(t, "bob updates", up, err, 200)
	if up.JSON200.Behind != 0 || up.JSON200.Head.Sha == tip {
		t.Fatalf("after updating: %+v, %d behind", up.JSON200.Head, up.JSON200.Behind)
	}
	if ft, _, _ := git.Branch(ctx, server.RepoKey{ID: F}, "fix"); ft != up.JSON200.Head.Sha {
		t.Fatalf("the fork's fix is %s, the head %s", ft, up.JSON200.Head.Sha)
	}
	// A branch renamed in the fork takes the pull request along.
	rn, err := bob.RenameBranchWithResponse(ctx, "bobs", "widgets", "fix", nil, client.RenameBranch{NewName: "fix2"})
	want(t, "rename in the fork", rn, err, 200)
	g, err = alice.GetPullWithResponse(ctx, "acme", "widgets", n)
	want(t, "after the rename", g, err, 200)
	if g.JSON200.Head.Ref != "fix2" || g.JSON200.Head.Sha == "" {
		t.Fatalf("head after the rename %+v", g.JSON200.Head)
	}
	mg, err := alice.MergePullWithResponse(ctx, "acme", "widgets", n, nil, client.MergePull{DeleteBranch: ptr(true)})
	want(t, "delete a fork's branch", mg, err, 400)
	mg, err = alice.MergePullWithResponse(ctx, "acme", "widgets", n, nil, client.MergePull{})
	want(t, "merge", mg, err, 200)
	b, _, err := git.BlobView(ctx, server.RepoKey{ID: W}, "main", "FIX.md")
	if err != nil || b.File.Content != "fixed twice\n" {
		t.Fatalf("FIX.md on main %q: %v", b.File.Content, err)
	}

	// Syncing the fork's main from upstream.
	nf, err := bob.SyncForkBranchWithResponse(ctx, "acme", "widgets", "main")
	want(t, "widgets isn't a fork", nf, err, 409)
	sy, err := bob.SyncForkBranchWithResponse(ctx, "bobs", "widgets", "main")
	want(t, "sync", sy, err, 200)
	if !sy.JSON200.FastForwarded || sy.JSON200.Commit != git.Tip(W, "main") {
		t.Fatalf("sync %+v, upstream main %s", sy.JSON200, git.Tip(W, "main"))
	}
	sy, err = bob.SyncForkBranchWithResponse(ctx, "bobs", "widgets", "main")
	want(t, "sync again", sy, err, 200)
	if sy.JSON200.FastForwarded {
		t.Fatal("fast-forwarded an up-to-date branch")
	}
	git.Push(F, "main", "Fork only", map[string]string{"F.md": "f\n"})
	git.Push(W, "main", "Upstream only", map[string]string{"U.md": "u\n"})
	sy, err = bob.SyncForkBranchWithResponse(ctx, "bobs", "widgets", "main")
	want(t, "diverged", sy, err, 409)
}
