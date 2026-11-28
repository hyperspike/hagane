package telemetry

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"
)

func TestRoute(t *testing.T) {
	for _, c := range []struct{ path, base, want string }{
		{"/mcp", "/portal", "/mcp"},
		{"/mcp/extra", "/portal", "other"},
		{"/rpc/codeboard.v1.GraphService/Ingest", "/portal", "/rpc"},
		{"/rpc/no.such.Service/Method", "/", "/rpc"},
		{"/rpcx", "", "other"},
		{"/oauth/callback/keycloak", "/portal", "/oauth"},
		{"/.well-known/oauth-protected-resource", "/portal", "/.well-known"},
		{"/portal", "/portal", "/portal"},
		{"/portal/m/123", "/portal", "/portal"},
		{"/portal/api/v1/graph/report", "/portal", "/portal/api"},
		{"/api/v1/session", "/", "/portal/api"},
		{"/portal/api/v2", "/portal", "/portal"},
		{"/portalx", "/portal", "other"},
		{"/anything", "/", "/portal"},
		{"/anything", "", "other"},
		{"/healthz", "", "/healthz"},
		{"/readyz", "/", "/readyz"},
	} {
		if got := Route(c.path, c.base); got != c.want {
			t.Errorf("Route(%q, %q) = %q, want %q", c.path, c.base, got, c.want)
		}
	}
}

func TestGraphCollector(t *testing.T) {
	m := New("graph", "test")
	pass := time.Unix(1700000000, 0)
	fail := false
	m.RegisterGraph(func() time.Time { return pass }, func(context.Context) (float64, float64, error) {
		if fail {
			return 0, 0, errors.New("down")
		}
		return 3, 120, nil
	})
	got := func() map[string]float64 {
		mfs, err := m.Registry.Gather()
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]float64{}
		for _, mf := range mfs {
			if strings.HasPrefix(mf.GetName(), "codeboard_graph_") {
				out[mf.GetName()] = mf.GetMetric()[0].GetGauge().GetValue()
			}
		}
		return out
	}
	want := map[string]float64{"codeboard_graph_last_pass_timestamp_seconds": 1700000000, "codeboard_graph_analytics_due": 3,
		"codeboard_graph_oldest_due_age_seconds": 120, "codeboard_graph_scrape_error": 0}
	if g := got(); !maps.Equal(g, want) {
		t.Fatalf("got %v", g)
	}
	fail = true
	if g := got(); g["codeboard_graph_scrape_error"] != 1 || len(g) != 2 {
		t.Fatalf("on error: %v", g)
	}
}
