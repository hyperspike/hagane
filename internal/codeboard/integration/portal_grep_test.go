package integration

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/server"
)

// TestPortalGrepGraphSource: the portal's code search reads stored source
// as graph_grep does, for a reader of the scope with a bearer token.
func TestPortalGrepGraphSource(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return 1 }\n")
	g.write("api/api.go", "package api\n\nfunc Serve() {}\n")
	g.commit("first")
	s := e.syncer(t, g, t.TempDir())
	s.Source = client.LoadSourceOptions(g.dir)
	mustSync(t, s, "ingested")

	srv := httptest.NewServer(server.New(server.Options{Pool: e.pool, Search: e.search,
		DefaultScope: "acme/platform/payments", RatePerSecond: -1}))
	t.Cleanup(srv.Close)
	get := func(token string, q url.Values) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/portal/api/v1/graph/grep?"+q.Encode(), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		return resp.StatusCode, out
	}
	q := url.Values{"scope": {"acme/platform/payments"}, "repo": {"shop"}, "pattern": {"return 1"}}
	status, out := get(e.reader, q)
	if status != http.StatusOK {
		t.Fatalf("grep: %d %v", status, out)
	}
	res, _ := out["result"].(map[string]any)
	ms, _ := res["matches"].([]any)
	if len(ms) != 1 {
		t.Fatalf("matches: %v", res)
	}
	m, _ := ms[0].(map[string]any)
	if m["file"] != "cart/cart.go" || m["line"] != float64(3) || m["node"] != "cart::New" {
		t.Errorf("match: %v", m)
	}
	// A regular expression, and a path prefix that excludes the file.
	q.Set("pattern", `func \w+\(\)`)
	q.Set("regex", "true")
	if _, out := get(e.reader, q); len(out["result"].(map[string]any)["matches"].([]any)) != 2 {
		t.Errorf("regex grep: %v", out)
	}
	q.Set("path_prefix", "api/")
	if _, out := get(e.reader, q); len(out["result"].(map[string]any)["matches"].([]any)) != 1 {
		t.Errorf("grep under api/: %v", out)
	}
	// Another project's writer sees no such graph.
	if status, out := get(e.other, q); status != http.StatusNotFound {
		t.Errorf("sibling project: %d %v", status, out)
	}
	// A bad pattern is the caller's error.
	q.Set("pattern", "(")
	if status, _ := get(e.reader, q); status != http.StatusBadRequest {
		t.Errorf("invalid regex: %d", status)
	}
}
