package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// cacheCall is a request to the cache API as @actions/cache makes it.
func cacheCall(t *testing.T, r *actionsRig, token, method, path string, body []byte, hd map[string]string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, actions.CacheURL(r.url)+"_apis/artifactcache/"+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	for k, v := range hd {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

// TestActionsCacheAPI (S4 A9): people list a repo's cache entries and
// delete them, one or every one with a key, and the job that found one
// no longer does; its chunks' blobs go at housekeeping.
func TestActionsCacheAPI(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	git.PushAs(fixture.RepoWidgets, "main", "Build", map[string]string{".github/workflows/build.yml": artifactCI}, 42)
	r.drain(t)
	run := r.runner(t, "widgets", client.RunnerStandard)
	build := run.next(t, "push")
	if build == nil {
		t.Fatal("no task")
	}
	tok := build.Context.Fields["forgejo_runtime_token"].GetStringValue()
	// The job saves deps-1 at main.
	c, b := cacheCall(t, r, tok, "POST", "caches", []byte(`{"key":"deps-1","version":"v1","cacheSize":5}`), nil)
	if c != 200 {
		t.Fatalf("reserve: %d %s", c, b)
	}
	var out struct{ CacheID int64 }
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	id := out.CacheID
	path := "caches/" + strconv.FormatInt(id, 10)
	if c, _ := cacheCall(t, r, tok, "PATCH", path, []byte("hello"), map[string]string{"Content-Range": "bytes 0-4/*"}); c != 204 {
		t.Fatalf("chunk: %d", c)
	}
	if c, _ := cacheCall(t, r, tok, "POST", path, []byte(`{"size":5}`), nil); c != 204 {
		t.Fatalf("commit: %d", c)
	}
	var chunk string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT blob_key FROM cache_chunks WHERE cache_id = $1`, id).Scan(&chunk); err != nil {
		t.Fatal(err)
	}
	// A fork's entry with the same key, and one still being uploaded.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO actions_caches (enterprise_id, org_id, repo_id, ref, tier, key, version, status, size,
		created_at, committed_at, used_at)
		SELECT o.enterprise_id, r.org_id, r.id, x.ref, x.tier, x.key, 'v1', x.status, 6, now(), now(), now()
		FROM repos r JOIN orgs o ON o.id = r.org_id,
		  (VALUES ('refs/pull/1/head', 'isolated', 'deps-1', 'committed'), ('refs/heads/main', 'trusted', 'tools-1', 'pending')) x(ref, tier, key, status)
		WHERE r.id = $1`, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}

	// Listed newest first, without the pending one; by key and by ref.
	keys := func(p *client.ActionsCachePage) []string {
		var out []string
		for _, c := range p.Items {
			out = append(out, c.Key+"@"+c.Ref+"/"+string(c.Tier))
		}
		return out
	}
	ls, err := h.as(fixture.TokenBob).ListActionsCachesWithResponse(ctx, "acme", "widgets", &client.ListActionsCachesParams{})
	want(t, "list", ls, err, 200)
	if got := keys(ls.JSON200); !slices.Equal(got, []string{"deps-1@refs/pull/1/head/isolated", "deps-1@refs/heads/main/trusted"}) {
		t.Fatalf("listed %v", got)
	}
	if e := ls.JSON200.Items[1]; e.Id != id || e.Size != 5 || e.Version != "v1" {
		t.Errorf("main's entry: %+v", e)
	}
	one, err := h.as(fixture.TokenBob).ListActionsCachesWithResponse(ctx, "acme", "widgets", &client.ListActionsCachesParams{Limit: ptr(client.LimitParam(1))})
	want(t, "a page", one, err, 200)
	if len(one.JSON200.Items) != 1 || one.JSON200.NextCursor == nil {
		t.Fatalf("a page: %+v", one.JSON200)
	}
	next, err := h.as(fixture.TokenBob).ListActionsCachesWithResponse(ctx, "acme", "widgets",
		&client.ListActionsCachesParams{Limit: ptr(client.LimitParam(1)), Cursor: one.JSON200.NextCursor})
	want(t, "the next page", next, err, 200)
	if got := keys(next.JSON200); !slices.Equal(got, []string{"deps-1@refs/heads/main/trusted"}) || next.JSON200.NextCursor != nil {
		t.Fatalf("the next page: %v %v", got, next.JSON200.NextCursor)
	}
	byRef, err := h.as(fixture.TokenBob).ListActionsCachesWithResponse(ctx, "acme", "widgets",
		&client.ListActionsCachesParams{Ref: ptr("refs/heads/main"), Key: ptr("deps")})
	want(t, "by ref and key", byRef, err, 200)
	if got := keys(byRef.JSON200); !slices.Equal(got, []string{"deps-1@refs/heads/main/trusted"}) {
		t.Fatalf("by ref: %v", got)
	}
	dave, err := h.as(fixture.TokenDave).ListActionsCachesWithResponse(ctx, "acme", "widgets", &client.ListActionsCachesParams{})
	want(t, "dave's list", dave, err, 404)
	ro, err := h.as(fixture.TokenBobReadOnly).DeleteActionsCacheWithResponse(ctx, "acme", "widgets", id)
	want(t, "a read-only delete", ro, err, 403)

	// Purged by key at the fork's ref, then main's by id.
	byKey, err := h.as(fixture.TokenBob).DeleteActionsCachesByKeyWithResponse(ctx, "acme", "widgets",
		&client.DeleteActionsCachesByKeyParams{Key: "deps-1", Ref: ptr("refs/pull/1/head")})
	want(t, "delete by key", byKey, err, 200)
	if got := keys(byKey.JSON200); !slices.Equal(got, []string{"deps-1@refs/pull/1/head/isolated"}) {
		t.Fatalf("deleted by key: %v", got)
	}
	none, err := h.as(fixture.TokenBob).DeleteActionsCachesByKeyWithResponse(ctx, "acme", "widgets",
		&client.DeleteActionsCachesByKeyParams{Key: "tools-1"})
	want(t, "a pending key", none, err, 200)
	if len(none.JSON200.Items) != 0 {
		t.Errorf("a pending entry was deleted: %v", keys(none.JSON200))
	}
	del, err := h.as(fixture.TokenBob).DeleteActionsCacheWithResponse(ctx, "acme", "widgets", id)
	want(t, "delete", del, err, 204)
	again, err := h.as(fixture.TokenBob).DeleteActionsCacheWithResponse(ctx, "acme", "widgets", id)
	want(t, "again", again, err, 404)
	// The job no longer finds it.
	if c, _ := cacheCall(t, r, tok, "GET", "cache?keys=deps-1&version=v1", nil, nil); c != 204 {
		t.Errorf("a deleted entry is found: %d", c)
	}
	if _, err := r.svc.Housekeep(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.Blobs.Get(ctx, chunk); err == nil {
		t.Errorf("chunk %s outlived its entry", chunk)
	}
	audit := h.srv.Audit(t)
	for _, res := range []string{"actions_cache:" + strconv.FormatInt(id, 10), "actions_cache_key:deps-1"} {
		if !slices.ContainsFunc(audit, func(a server.AuditRecord) bool {
			return a.Event == "workflow.cache.deleted" && a.Actor == "bob" && a.Resource == res
		}) {
			t.Errorf("no audit record of deleting %s", res)
		}
	}
}
