package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/server"
)

// TestPortalAdvisories: the portal's advisories page reads the matches
// graph_advisories gives, for a reader of the scope, and a bad level is
// refused.
func TestPortalAdvisories(t *testing.T) {
	ctx := context.Background()
	e := newGraphEnv(t, 0)
	tier, _, err := reference.InitTier(ctx, e.db.Operator, "public-deps", "Public dependencies")
	if err != nil {
		t.Fatal(err)
	}
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	w, _ := zw.Create("GHSA-aaaa-bbbb-cccc.json")
	_, _ = w.Write([]byte(`{"id":"GHSA-aaaa-bbbb-cccc","modified":"2026-11-02T00:00:00Z","aliases":["CVE-2026-2222"],"summary":"Weak defaults",
 "affected":[{"package":{"ecosystem":"Go","name":"example.com/lib"},"ranges":[{"type":"SEMVER","events":[{"introduced":"1.0.0"},{"fixed":"1.5.0"}]}]}],
 "database_specific":{"severity":"HIGH"}}`))
	_ = zw.Close()
	if _, err := reference.ImportAdvisories(ctx, e.db.Reference, tier, "go", bytes.NewReader(zb.Bytes()), int64(zb.Len())); err != nil {
		t.Fatal(err)
	}
	g := newGitRepo(t)
	g.write("go.mod", "module example.com/shop\n\ngo 1.21\n\nrequire example.com/lib v1.4.1\n")
	g.write("main.go", "package main\n\nimport \"example.com/lib\"\n\nfunc main() { lib.Run() }\n")
	g.commit("first")
	mustSync(t, e.syncer(t, g, t.TempDir()), "ingested")

	srv := httptest.NewServer(server.New(server.Options{Pool: e.pool, Search: e.search,
		DefaultScope: "acme/platform/payments", RatePerSecond: -1}))
	t.Cleanup(srv.Close)
	get := func(token string, q url.Values) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/portal/api/v1/graph/advisories?"+q.Encode(), nil)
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
	q := url.Values{"scope": {"acme/platform/payments"}, "repo": {"shop"}}
	status, out := get(e.reader, q)
	if status != http.StatusOK {
		t.Fatalf("advisories: %d %v", status, out)
	}
	rep, _ := out["advisories"].(map[string]any)
	ms, _ := rep["matches"].([]any)
	if len(ms) != 1 {
		t.Fatalf("matches: %v", rep)
	}
	m, _ := ms[0].(map[string]any)
	if m["advisory"] != "GHSA-aaaa-bbbb-cccc" || m["level"] != "imported" || m["fixed"] != "1.5.0" || m["severity"] != "HIGH" ||
		m["dependency"] != "go:example.com/lib" || m["version"] != "v1.4.1" {
		t.Errorf("match %v", m)
	}
	q.Set("min_level", "reachable")
	if status, out := get(e.reader, q); status != http.StatusOK || len(out["advisories"].(map[string]any)["matches"].([]any)) != 0 {
		t.Errorf("reachable only: %d %v", status, out)
	}
	q.Set("min_level", "everything")
	if status, _ := get(e.reader, q); status != http.StatusBadRequest {
		t.Errorf("a bad level: %d", status)
	}
}
