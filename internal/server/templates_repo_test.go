package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestRepoTemplates: a repo marked as a template starts others with its
// default branch's files, in one commit of their own; a repo that isn't a
// template, or that the caller can't read, starts nothing.
func TestRepoTemplates(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenCarol)
	create := func(c *client.ClientWithResponses, b client.CreateRepository) *client.CreateOrgRepositoryResponse {
		t.Helper()
		r, err := c.CreateOrgRepositoryWithResponse(ctx, "acme", nil, b)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := create(alice, client.CreateRepository{Name: "one", Template: ptr("acme/widgets")}); r.StatusCode() != 400 ||
		!strings.Contains(string(r.Body), "isn't a template") {
		t.Fatalf("from a repo that isn't a template: %d %s", r.StatusCode(), r.Body)
	}
	g, err := alice.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "get", g, err, 200)
	if g.JSON200.IsTemplate {
		t.Fatal("widgets is a template already")
	}
	tag := g.HTTPResponse.Header.Get("ETag")
	u, err := alice.UpdateRepositoryWithResponse(ctx, "acme", "widgets", &client.UpdateRepositoryParams{IfMatch: &tag},
		client.UpdateRepository{IsTemplate: ptr(true)})
	want(t, "make it a template", u, err, 200)
	if !u.JSON200.IsTemplate {
		t.Fatalf("updated: %+v", u.JSON200)
	}

	if r := create(alice, client.CreateRepository{Name: "two", Template: ptr("acme/widgets"), AutoInit: ptr(true)}); r.StatusCode() != 400 {
		t.Fatalf("a template and auto_init: %d %s", r.StatusCode(), r.Body)
	}
	if r := create(alice, client.CreateRepository{Name: "two", Template: ptr("acme/nothing")}); r.StatusCode() != 400 {
		t.Fatalf("no such template: %d %s", r.StatusCode(), r.Body)
	}
	// Carol can't read widgets: she hears what she would of no repo at all.
	nope := create(carol, client.CreateRepository{Name: "two", Template: ptr("acme/widgets")})
	if nope.StatusCode() == 201 || strings.Contains(string(nope.Body), "isn't a template") {
		t.Fatalf("carol, from a repo she can't read: %d %s", nope.StatusCode(), nope.Body)
	}

	r := create(alice, client.CreateRepository{Name: "gizmo", Template: ptr("acme/widgets"), DefaultBranch: ptr("trunk")})
	if r.StatusCode() != 201 {
		t.Fatalf("from the template: %d %s", r.StatusCode(), r.Body)
	}
	if r.JSON201.IsTemplate || r.JSON201.DefaultBranch != "trunk" {
		t.Fatalf("the new repo: %+v", r.JSON201)
	}
	tree, err := alice.GetTreeWithResponse(ctx, "acme", "gizmo", &client.GetTreeParams{CountCommits: ptr(true)})
	want(t, "the new repo's tree", tree, err, 200)
	var names []string
	for _, e := range tree.JSON200.Entries {
		names = append(names, string(e.Type)+":"+e.Name)
	}
	v := tree.JSON200
	if strings.Join(names, ",") != "tree:cmd,tree:docs,blob:README.md,blob:logo.png" || val(v.CommitCount) != 1 ||
		v.Commits[0].Subject != "Initial commit" {
		t.Fatalf("gizmo: %v, %d commits, %+v", names, val(v.CommitCount), v.Commits)
	}
	cm, err := alice.GetCommitWithResponse(ctx, "acme", "gizmo", v.Commits[0].Id, nil)
	want(t, "the first commit", cm, err, 200)
	if b := val(cm.JSON200.Commit.Body); !strings.Contains(b, "acme/widgets") || len(cm.JSON200.Commit.ParentIds) != 0 {
		t.Fatalf("the first commit: %+v", cm.JSON200.Commit)
	}
	logo, err := alice.GetRawBlobWithResponse(ctx, "acme", "gizmo", &client.GetRawBlobParams{Path: "logo.png"})
	if err != nil {
		t.Fatal(err)
	}
	orig, _ := alice.GetRawBlobWithResponse(ctx, "acme", "widgets", &client.GetRawBlobParams{Path: "logo.png"})
	if logo.StatusCode() != 200 || string(logo.Body) != string(orig.Body) {
		t.Fatalf("logo.png: %d, %d bytes, want %d", logo.StatusCode(), len(logo.Body), len(orig.Body))
	}
}
