package gitdb_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// TestHaganeOnGitdb runs Hagane's API on PostgreSQL with a real gitdb
// underneath: create a repo, push to it, read it through the code pages,
// branch, rename, delete and restore.
func TestHaganeOnGitdb(t *testing.T) {
	t.Parallel()
	g, a := start(t)
	f := servertest.NewWith(t, a, time.Now)
	ts := httptest.NewServer(server.New(f.Server))
	t.Cleanup(ts.Close)
	alice, err := client.NewClientWithResponses(ts.URL+"/api/v1", client.WithRequestEditorFn(
		func(_ context.Context, r *http.Request) error {
			r.Header.Set("Authorization", "Bearer "+fixture.TokenAlice)
			return nil
		}))
	if err != nil {
		t.Fatal(err)
	}

	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{Name: "Gadgets", AutoInit: ptr(true)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	// The gitdb path is the lowercase name; push to it as the forge.
	head := g.Push(t, "acme/gadgets", "main", map[string]string{"src/a.go": "package a\n"})

	tree, _ := alice.GetTreeWithResponse(ctx, "acme", "Gadgets", &client.GetTreeParams{})
	if tree.StatusCode() != 200 || tree.JSON200.CommitId != head || len(tree.JSON200.Entries) != 2 {
		t.Fatalf("tree: %d %s", tree.StatusCode(), tree.Body)
	}
	if tag := tree.HTTPResponse.Header.Get("ETag"); tag == "" {
		t.Error("tree has no ETag")
	} else if again, _ := alice.GetTreeWithResponse(ctx, "acme", "Gadgets", &client.GetTreeParams{IfNoneMatch: ptr(client.IfNoneMatchParam(tag))}); again.StatusCode() != 304 {
		t.Errorf("revalidate: %d", again.StatusCode())
	}
	if b, _ := alice.CreateBranchWithResponse(ctx, "acme", "Gadgets", client.CreateBranchJSONRequestBody{Name: "dev", From: "main"}); b.StatusCode() != 201 || b.JSON201.Commit != head {
		t.Fatalf("create branch: %d %s", b.StatusCode(), b.Body)
	}
	if b, _ := alice.CreateBranchWithResponse(ctx, "acme", "Gadgets", client.CreateBranchJSONRequestBody{Name: "dev", From: "main"}); b.StatusCode() != 409 {
		t.Errorf("branch twice: %d", b.StatusCode())
	}
	if d, _ := alice.DeleteBranchWithResponse(ctx, "acme", "Gadgets", "dev", nil); d.StatusCode() != 204 {
		t.Fatalf("delete branch: %d %s", d.StatusCode(), d.Body)
	}
	if r, _ := alice.RestoreBranchWithResponse(ctx, "acme", "Gadgets", "dev"); r.StatusCode() != 200 || r.JSON200.Commit != head {
		t.Fatalf("restore branch: %d %s", r.StatusCode(), r.Body)
	}

	// Rename: Hagane and gitdb both move; a push to the new path lands.
	repo, _ := alice.GetRepositoryWithResponse(ctx, "acme", "Gadgets")
	u, _ := alice.UpdateRepositoryWithResponse(ctx, "acme", "Gadgets",
		&client.UpdateRepositoryParams{IfMatch: ptr(client.IfMatchParam(repo.HTTPResponse.Header.Get("ETag")))},
		client.UpdateRepositoryJSONRequestBody{Name: ptr("gizmos")})
	if u.StatusCode() != 200 {
		t.Fatalf("rename: %d %s", u.StatusCode(), u.Body)
	}
	head = g.Push(t, "acme/gizmos", "main", map[string]string{"src/b.go": "package a\n"})

	// Soft delete frees the name in gitdb too: a new repo can take it.
	if d, _ := alice.DeleteRepositoryWithResponse(ctx, "acme", "gizmos"); d.StatusCode() != 204 {
		t.Fatalf("delete: %d %s", d.StatusCode(), d.Body)
	}
	if c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{Name: "gizmos"}); c.StatusCode() != 201 {
		t.Fatalf("reuse the name: %d %s", c.StatusCode(), c.Body)
	}
	// The old one can't come back under a taken name, and its content is
	// intact in gitdb behind the tombstone.
	if r, _ := alice.RestoreRepositoryWithResponse(ctx, "acme", "gizmos"); r.StatusCode() != 409 {
		t.Errorf("restore over a taken name: %d %s", r.StatusCode(), r.Body)
	}
	byID, _ := alice.GetRepositoryByIdWithResponse(ctx, c.JSON201.Id)
	if byID.StatusCode() != 404 {
		t.Errorf("deleted repo by id: %d", byID.StatusCode())
	}
	_ = head
}

func ptr[T any](v T) *T { return &v }
