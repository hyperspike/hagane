package mcpgw_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/graphsvc"
	"github.com/hyperspike/hagane/internal/mcpgw"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// TestAgentReadsTheGraphOverMCP is S5's G4 done-when: an agent asks
// Hagane's MCP for a repo's dependents with its own token, and is refused
// another org's repo, though that repo has a graph too.
func TestAgentReadsTheGraphOverMCP(t *testing.T) {
	ctx := context.Background()
	cg, fs := servertest.GraphDB(t)
	fx := servertest.NewWithGraph(t, func(git server.Git) server.Graph { return graphsvc.New(cg, fs, git) })
	mux := http.NewServeMux()
	mux.Handle("/api/", server.New(fx.Server))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	gw, err := mcpgw.New(ts.URL+"/api/v1", ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return gw }, nil))

	// widgets is bob's (and his agent's); alice's new org beta isn't.
	files := []codegraph.File{
		servertest.GoFile("app/main.go", []string{"main"}, map[string]string{"main": "lib/lib.go::Run"}),
		servertest.GoFile("lib/lib.go", []string{"Run"}, map[string]string{"Run": "lib/util.go::Clean"}),
		servertest.GoFile("lib/util.go", []string{"Clean"}, nil),
	}
	servertest.IngestGraph(t, cg, fixture.RepoWidgets, fixture.OrgAcme, "widgets", "main", fx.Git.Tip(fixture.RepoWidgets, "main"), files)
	alice, err := client.NewClientWithResponses(ts.URL+"/api/v1", client.WithHTTPClient(&http.Client{Transport: bearer{fixture.TokenAlice, http.DefaultTransport}}))
	if err != nil {
		t.Fatal(err)
	}
	org, err := alice.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "beta"})
	if err != nil || org.StatusCode() != 201 {
		t.Fatalf("create beta: %v %s", err, org.Body)
	}
	repo, err := alice.CreateOrgRepositoryWithResponse(ctx, "beta", nil, client.CreateRepository{Name: "secret", AutoInit: ptr(true)})
	if err != nil || repo.StatusCode() != 201 {
		t.Fatalf("create beta/secret: %v %s", err, repo.Body)
	}
	servertest.IngestGraph(t, cg, repo.JSON201.Id.String(), org.JSON201.Id.String(), "secret", "main", "1111111111111111111111111111111111111111", files)

	cs := connect(t, ts.URL, fixture.TokenAgentBob)
	res, m := call(t, cs, "list_graph_dependents", map[string]any{"owner": "acme", "repo": "widgets", "key": "lib/util.go::Clean"})
	if res.IsError {
		t.Fatalf("dependents: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	var keys []string
	for _, d := range m["dependents"].([]any) {
		keys = append(keys, d.(map[string]any)["key"].(string))
	}
	if !slices.Contains(keys, "lib/lib.go::Run") || !slices.Contains(keys, "app/main.go::main") {
		t.Fatalf("dependents of Clean: %v", keys)
	}
	// An array argument goes as the parameter repeated.
	res, m = call(t, cs, "list_graph_neighbors", map[string]any{"owner": "acme", "repo": "widgets", "key": "lib/lib.go::Run",
		"edge_kind": []any{"calls", "imports"}})
	if res.IsError || len(m["neighbors"].([]any)) != 2 {
		t.Fatalf("neighbours by edge kind: %v %v", res.IsError, m)
	}
	for _, tool := range []string{"list_graph_dependents", "get_graph_source", "traverse_graph"} {
		res, m = call(t, cs, tool, map[string]any{"owner": "beta", "repo": "secret", "key": "lib/util.go::Clean"})
		if !res.IsError || m["code"] != "not_found" {
			t.Fatalf("%s on beta/secret: %v %v", tool, res.IsError, m)
		}
	}
	// Alice reads her own repo's graph, so the refusal was the agent's.
	if r, err := alice.ListGraphDependentsWithResponse(ctx, "beta", "secret", "lib/util.go::Clean", nil); err != nil || r.StatusCode() != 200 {
		t.Fatalf("alice on beta/secret: %v %s", err, r.Body)
	}
}

// connect is an MCP client session as the given token.
func connect(t *testing.T, url, token string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "0"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   url + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{token, http.DefaultTransport}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func ptr[T any](v T) *T { return &v }
