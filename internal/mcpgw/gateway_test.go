package mcpgw_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/mcpgw"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// setup runs the API and the MCP gateway on one server, as the forge would,
// and connects an MCP client as the given token.
func setup(t *testing.T, token string) (*mcp.ClientSession, *servertest.Fixture) {
	t.Helper()
	fx := servertest.New(t)
	mux := http.NewServeMux()
	mux.Handle("/api/", server.New(fx.Server))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	gw, err := mcpgw.New(ts.URL+"/api/v1", ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return gw }, nil))

	c := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "0"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   ts.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{token, http.DefaultTransport}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, fx
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (*mcp.CallToolResult, map[string]any) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	m, _ := res.StructuredContent.(map[string]any)
	if m == nil && len(res.Content) > 0 {
		_ = json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &m)
	}
	return res, m
}

func TestToolsAreTheAgentSurface(t *testing.T) {
	cs, _ := setup(t, fixture.TokenAgentBob)
	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]*mcp.Tool{}
	for _, tl := range list.Tools {
		names[tl.Name] = tl
	}
	// x-agent: deny operations are not tools at all.
	for _, denied := range []string{"delete_repository", "approve_approval", "transfer_repository"} {
		if names[denied] != nil {
			t.Errorf("%s is exposed", denied)
		}
	}
	if tl := names["get_branch"]; tl == nil || !tl.Annotations.ReadOnlyHint {
		t.Fatalf("get_branch: %+v", tl)
	}
	if tl := names["delete_branch"]; tl == nil || tl.Annotations.DestructiveHint == nil || !*tl.Annotations.DestructiveHint {
		t.Fatalf("delete_branch: %+v", tl)
	}
}

func TestToolCallsGoThroughTheAPI(t *testing.T) {
	cs, fx := setup(t, fixture.TokenAgentBob)

	// A read; the slash in the branch name survives as one path argument.
	res, m := call(t, cs, "get_branch", map[string]any{"owner": "acme", "repo": "widgets", "branch": "feature/x"})
	if res.IsError || m["name"] != "feature/x" {
		t.Fatalf("get_branch: %+v", res.Content[0])
	}

	// A write; audited as the agent on behalf of bob, like a direct API call.
	res, m = call(t, cs, "create_branch", map[string]any{"owner": "acme", "repo": "widgets",
		"body": map[string]any{"name": "agent/mcp", "from": "main"}})
	if res.IsError || m["name"] != "agent/mcp" {
		t.Fatalf("create_branch: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	if last := fx.Last(t); last.Actor != "agent-bob" || last.OnBehalfOf != "bob" {
		t.Fatalf("audit %+v", last)
	}

	// The API's validation and authz answer as tool errors carrying the problem.
	res, m = call(t, cs, "create_branch", map[string]any{"owner": "acme", "repo": "widgets",
		"body": map[string]any{"name": "bad..name", "from": "main"}})
	if !res.IsError || m["code"] != "invalid_request" {
		t.Fatalf("bad name: %v %v", res.IsError, m)
	}
	res, m = call(t, cs, "update_repository", map[string]any{"owner": "acme", "repo": "widgets",
		"if_match": `"v1"`, "body": map[string]any{"description": "x"}})
	if !res.IsError || m["code"] != "forbidden" {
		t.Fatalf("capped agent: %v %v", res.IsError, m)
	}
	// An unknown repo is 404, same as the API.
	if res, m = call(t, cs, "get_repository", map[string]any{"owner": "acme", "repo": "nope"}); !res.IsError || m["code"] != "not_found" {
		t.Fatalf("404: %v", m)
	}
}

func TestApprovalOverMCP(t *testing.T) {
	cs, fx := setup(t, fixture.TokenAgentBob)
	args := map[string]any{"owner": "acme", "repo": "widgets", "branch": "dev"}

	res, m := call(t, cs, "delete_branch", args)
	if res.IsError || m["state"] != "pending" {
		t.Fatalf("delete_branch: %v %v", res.IsError, m)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "approval_id") {
		t.Fatalf("no instructions for the model: %s", text)
	}
	id := m["id"].(string)

	// Bob approves in the UI (here: the API, as bob).
	req, _ := http.NewRequest("POST", "/api/v1/approvals/"+id+"/approve", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+fixture.TokenBob)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.New(fx.Server).ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}

	if _, m = call(t, cs, "get_approval", map[string]any{"approval_id": id}); m["state"] != "approved" {
		t.Fatalf("get_approval: %v", m)
	}
	args["approval_id"] = id
	if res, _ = call(t, cs, "delete_branch", args); res.IsError {
		t.Fatalf("approved delete: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	if last := fx.Last(t); last.Event != "branch.deleted" || last.ApprovedBy != "bob" {
		t.Fatalf("audit %+v", last)
	}
}
