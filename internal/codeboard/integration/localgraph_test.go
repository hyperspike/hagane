package integration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// TestLocalGraphMatchesServer is the golden test of the client daemon's
// local graph index (docs/decisions/client-graph-index.md, "One
// ranking"): for a fixed set of graph_find and graph_source calls, the
// index answers with the server's text, byte for byte, and what it cannot
// answer exactly it forwards.
func TestLocalGraphMatchesServer(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	e := newGraphEnv(t, 0)
	ctx := context.Background()
	g := newGitRepo(t)
	secret := "h7Gq2LmZ9" + "xVb4Rt1Nc8K"
	g.write("cart/cart.go", "package cart\n\nconst dbPassword = \""+secret+"\"\n\n"+
		"// New makes a cart.\nfunc New() *Cart { return &Cart{} }\n\n"+
		"// Cart holds items.\ntype Cart struct{ Items []Item }\n\n"+
		"// Item is one line of a cart.\ntype Item struct{ SKU string }\n\n"+
		"// Add puts an item in the cart, "+strings.Repeat("and says so at length ", 20)+".\n"+
		"func (c *Cart) Add(i Item) { c.Items = append(c.Items, i) }\n\n"+
		"func (c *Cart) Total() int { return len(c.Items) }\n\n"+
		// A call through a function value: the file's unresolved_calls,
		// which the index must report as the server does.
		"func (c *Cart) Each(f func(Item)) { for _, i := range c.Items { f(i) } }\n\n\n")
	g.write("cart/cart_test.go", "package cart\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tc := New()\n\tc.Add(Item{})\n"+
		"\tif c.Total() != 1 {\n\t\tt.Fatal(\"total\")\n\t}\n}\n")
	g.write("api/api.go", "package api\n\nimport \"example.com/shop/cart\"\n\n// Serve serves carts.\nfunc Serve() { _ = cart.New() }\n\n"+
		"// NewServer is not New.\nfunc NewServer() {}\n\nfunc New() {}\n")
	g.write("api/handlers/cart.go", "package handlers\n\nimport \"example.com/shop/cart\"\n\nfunc AddToCart(c *cart.Cart) { c.Add(cart.Item{}) }\n")
	g.write("README.md", "# Shop\n\n## Setup\n\nRun it.\n\n## Usage\n\nCall New.\n")
	g.write("tools/__init__.py", "")
	g.write("tools/gen.py", "from .gone import thing\n\ndef gen():\n    return thing\n")
	g.commit("first")

	s := e.syncer(t, g, t.TempDir())
	s.Source = client.LoadSourceOptions(g.dir)
	local, err := client.NewLocalGraph(s)
	if err != nil {
		t.Fatal(err)
	}
	local.Poll, local.Wait = 20*time.Millisecond, 30*time.Second
	s.Local = local
	mustSync(t, s, "ingested")
	// The graph worker computes degrees, hub scores and communities; the
	// index waits for them.
	m := codegraph.NewMaintainer(e.db.Graph)
	t.Cleanup(m.Close)
	if _, err := m.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if st, ok := local.Status(); ok {
			if st.Nodes == 0 {
				t.Fatal("empty local index")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the local index never became ready")
		}
		time.Sleep(20 * time.Millisecond)
	}

	env := &mcpEnv{url: e.url + "/mcp", tr: e.tree}
	cs, err := env.connect(t, e.writer, "")
	if err != nil {
		t.Fatal(err)
	}
	sel := map[string]any{"scope": "acme/platform/payments", "repo": "shop", "ref": "master"}
	with := func(args map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range sel {
			out[k] = v
		}
		// Arguments as they arrive over MCP: numbers are float64.
		b, _ := json.Marshal(args)
		_ = json.Unmarshal(b, &out)
		return out
	}
	server := func(tool string, args map[string]any) string {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		if res.IsError {
			t.Fatalf("server %s %v: %s", tool, args, text)
		}
		return text
	}
	same := func(tool string, a map[string]any) {
		t.Helper()
		args := with(a)
		res, ok := local.Serve(ctx, tool, args)
		if !ok {
			t.Errorf("%s %v was forwarded, want a local answer", tool, a)
			return
		}
		if res.Meta["codeboard/served-by"] != "client" {
			t.Errorf("%s %v: meta %v", tool, a, res.Meta)
		}
		got, want := res.Content[0].(*mcp.TextContent).Text, server(tool, args)
		if got != want {
			t.Errorf("%s %v differs from the server's answer\nlocal:  %s\nserver: %s", tool, a, got, want)
		}
	}
	forwarded := func(tool string, a map[string]any) {
		t.Helper()
		if _, ok := local.Serve(ctx, tool, with(a)); ok {
			t.Errorf("%s %v was answered locally, want it forwarded", tool, a)
		}
	}

	// The fixture's call through a function value reached the index.
	if res, ok := local.Serve(ctx, "graph_find", with(map[string]any{"query": "cart.go"})); !ok ||
		!strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"unresolved_calls": 1`) {
		t.Errorf("graph_find cart.go: want unresolved_calls 1 locally; served %v", ok)
	}
	// So did the fixture's relative import of no file.
	if res, ok := local.Serve(ctx, "graph_find", with(map[string]any{"query": "gen.py"})); !ok ||
		!strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"unresolved_imports": 1`) {
		t.Errorf("graph_find gen.py: want unresolved_imports 1 locally; served %v", ok)
	}
	same("graph_find", map[string]any{"query": "gen.py"})
	for _, a := range []map[string]any{
		{"query": "new"},              // exact names in two packages, then prefixes
		{"query": "New"},              // case-insensitive
		{"query": "  cart "},          // trimmed; exact, prefix and substring tiers
		{"query": "cart", "limit": 3}, // ties broken by degree, then key bytes
		{"query": "a", "limit": 200},  // every tier, a long list
		{"query": "cart", "kinds": []string{"function", "method"}},
		{"query": "cart", "path_prefix": "./api/"},
		{"query": "cart", "path_prefix": "api/handlers"},
		{"query": "add", "include_source": true},
		{"query": "cart", "include_source": true, "source_chars": 250}, // the budget runs out
		{"query": "readme"},
		{"query": "setup"},
		{"query": "testadd", "include_source": true}, // a test, with its test info
	} {
		same("graph_find", a)
	}
	for _, a := range []map[string]any{
		{"node": "cart/cart.go"}, // a whole file, its credential redacted
		{"node": "example.com/shop/cart::Cart.Add"},
		{"node": "Add"},
		{"node": "serve", "context": 2},
		{"node": "cart/cart.go", "max_chars": 120}, // truncated
		{"node": "TestAdd"},
	} {
		if k, _ := a["node"].(string); strings.Contains(k, "::") {
			// Keys are the extractor's; look the method's up rather than
			// guessing its form.
			found := server("graph_find", with(map[string]any{"query": "Add", "kinds": []string{"method"}}))
			var out struct {
				Nodes []codegraph.NodeView `json:"nodes"`
			}
			if err := json.Unmarshal([]byte(found), &out); err != nil || len(out.Nodes) == 0 {
				t.Fatalf("finding Cart.Add: %v %s", err, found)
			}
			a["node"] = out.Nodes[0].Key
		}
		same("graph_source", a)
	}

	forwarded("graph_find", map[string]any{"query": "crat"})                    // no exact, prefix or substring match: fuzzy is the server's
	forwarded("graph_find", map[string]any{"query": "cart", "dependency": "x"}) // an argument the index does not take
	forwarded("graph_find", map[string]any{"query": "cart", "ref": "other"})    // another graph
	forwarded("graph_find", map[string]any{"query": "cart", "limit": "3"})      // a malformed argument: the server's error
	forwarded("graph_source", map[string]any{"node": "New"})                    // ambiguous: the server lists candidates
	forwarded("graph_source", map[string]any{"node": "nothing-like-this"})      // unknown
	forwarded("graph_neighbors", map[string]any{"node": "New"})                 // not a local tool
	var pkgs struct {
		Nodes []codegraph.NodeView `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(server("graph_find", with(map[string]any{"query": "cart", "kinds": []string{"package"}}))), &pkgs); err != nil || len(pkgs.Nodes) == 0 {
		t.Fatalf("no package node: %v", err)
	}
	forwarded("graph_source", map[string]any{"node": pkgs.Nodes[0].Key}) // a package spans files

	// Through the session's MCP server: the index answers before the
	// server is asked, and codeboard_sync_status reports it.
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	serverT, clientT := mcp.NewInMemoryTransports()
	go func() {
		_ = client.ServeMCP(pctx, client.ProxyOptions{Server: e.url, Token: e.reader, Version: "test", Syncer: s,
			Transport: serverT, Defaults: func() map[string]string { return sel2(sel) }})
	}()
	agent, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "0"}, nil).Connect(pctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agent.Close() }()
	res, err := agent.CallTool(pctx, &mcp.CallToolParams{Name: "graph_find", Arguments: map[string]any{"query": "new"}})
	if err != nil || res.IsError || res.Meta["codeboard/served-by"] != "client" {
		t.Fatalf("graph_find through the proxy: %v %+v", err, res)
	}
	if got, want := res.Content[0].(*mcp.TextContent).Text, server("graph_find", with(map[string]any{"query": "new"})); got != want {
		t.Errorf("graph_find through the proxy differs\nlocal:  %s\nserver: %s", got, want)
	}
	res, err = agent.CallTool(pctx, &mcp.CallToolParams{Name: "graph_find", Arguments: map[string]any{"query": "crat"}})
	if err != nil || res.Meta["codeboard/served-by"] != nil {
		t.Fatalf("a fuzzy graph_find through the proxy: %v %+v", err, res.Meta)
	}
	res, err = agent.CallTool(pctx, &mcp.CallToolParams{Name: "codeboard_sync_status"})
	if err != nil || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"local_graph"`) {
		t.Fatalf("sync status without the local graph: %v %+v", err, res)
	}

	// A new commit: until the index has caught up, nothing is local.
	g.write("api/api.go", "package api\n\nfunc Serve() {}\n")
	g.commit("second")
	forwarded("graph_find", map[string]any{"query": "serve"})
}

func sel2(m map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k], _ = v.(string)
	}
	return out
}
