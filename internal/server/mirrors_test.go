package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestMirrors: a pull mirror fetches its remote's refs when due, with its
// secret lent for the run; a push mirror is pushed after a push; admins
// alone see and change them, and secrets never come back.
func TestMirrors(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	git.SetRemote("https://mirror.test/widgets.git", fixture.RepoWidgets)
	git.SetRemote("https://backup.test/site.git", fixture.RepoHandbook)

	create := func(c *client.ClientWithResponses, repo string, b client.CreateRepoMirror, status int) *client.RepoMirror {
		t.Helper()
		r, err := c.CreateRepoMirrorWithResponse(ctx, "acme", repo, b)
		want(t, "mirror "+b.Url, r, err, status)
		return r.JSON201
	}
	create(bob, "site", client.CreateRepoMirror{Direction: client.CreateMirrorPull, Url: "https://mirror.test/widgets.git"}, 403)
	create(alice, "site", client.CreateRepoMirror{Direction: client.CreateMirrorPull, Url: "https://user:pw@mirror.test/x.git"}, 400)
	create(alice, "site", client.CreateRepoMirror{Direction: client.CreateMirrorPull, Url: "git@mirror.test:x.git"}, 400) // no known_hosts
	create(alice, "site", client.CreateRepoMirror{Direction: client.CreateMirrorPull, Url: "ftp://mirror.test/x"}, 400)
	pull := create(alice, "site", client.CreateRepoMirror{Direction: client.CreateMirrorPull, Url: "https://mirror.test/widgets.git",
		Username: ptr("x-access-token"), Secret: ptr("s3cret")}, 201)
	if !pull.HasSecret || pull.EverySeconds != 8*3600 || !pull.Prune {
		t.Errorf("pull %+v", pull)
	}
	create(alice, "site", client.CreateRepoMirror{Direction: client.CreateMirrorPull, Url: "https://mirror.test/widgets.git"}, 409)

	if err := h.srv.Mirrors(ctx); err != nil {
		t.Fatal(err)
	}
	calls := git.MirrorCalls()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "fetch https://mirror.test/widgets.git as x-access-token@") || strings.HasSuffix(calls[0], "@") {
		t.Fatalf("calls %v", calls)
	}
	br, err := alice.ListBranchesWithResponse(ctx, "acme", "site", nil)
	want(t, "branches", br, err, 200)
	var names []string
	for _, b := range br.JSON200.Items {
		names = append(names, b.Name)
	}
	if !strings.Contains(strings.Join(names, ","), "feature/x") {
		t.Errorf("site's branches after the fetch: %v", names)
	}
	l, err := alice.ListRepoMirrorsWithResponse(ctx, "acme", "site")
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 1 || deref(l.JSON200.Items[0].LastStatus) != client.MirrorOk || !l.JSON200.Items[0].NextAt.After(l.JSON200.Items[0].CreatedAt) {
		t.Errorf("after %+v", l.JSON200.Items)
	}
	if strings.Contains(string(l.Body), "s3cret") {
		t.Error("the secret came back")
	}
	// Not due again until asked.
	if err := h.srv.Mirrors(ctx); err != nil || len(git.MirrorCalls()) != 1 {
		t.Fatalf("ran again: %v %v", err, git.MirrorCalls())
	}
	s, err := alice.SyncRepoMirrorWithResponse(ctx, "acme", "site", pull.Id)
	want(t, "sync", s, err, 202)
	if err := h.srv.Mirrors(ctx); err != nil || len(git.MirrorCalls()) != 2 {
		t.Fatalf("sync: %v %v", err, git.MirrorCalls())
	}

	// A push mirror of widgets, to a remote that fails: backed off.
	push := create(alice, "widgets", client.CreateRepoMirror{Direction: client.CreateMirrorPush, Url: "https://nowhere.test/x.git"}, 201)
	if err := h.srv.Mirrors(ctx); err != nil {
		t.Fatal(err)
	}
	pl, err := alice.ListRepoMirrorsWithResponse(ctx, "acme", "widgets")
	want(t, "push list", pl, err, 200)
	if got := pl.JSON200.Items[0]; deref(got.LastStatus) != client.MirrorFailed || got.Failures != 1 || got.LastError == "" {
		t.Errorf("a failed push %+v", got)
	}
	off, err := alice.UpdateRepoMirrorWithResponse(ctx, "acme", "widgets", push.Id, client.UpdateRepoMirror{Enabled: ptr(false)})
	want(t, "off", off, err, 200)
	if off.JSON200.Enabled {
		t.Error("still on")
	}
	d, err := alice.DeleteRepoMirrorWithResponse(ctx, "acme", "widgets", push.Id)
	want(t, "delete", d, err, 204)
}
