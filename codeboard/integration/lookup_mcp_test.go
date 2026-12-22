package integration

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestGraphLookup: graph_lookup answers each point question in plain text,
// one line per answer, file:line first, through the MCP server.
func TestGraphLookup(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return helper() }\n\nfunc helper() int { return 1 }\n")
	g.write("api/api.go", "package api\n\nimport \"example.com/shop/cart\"\n\nfunc Serve() int {\n\treturn cart.New()\n}\n")
	g.write("api/api_test.go", "package api\n\nimport \"testing\"\n\nfunc TestServe(t *testing.T) {\n\tif Serve() != 1 {\n\t\tt.Fatal(\"no\")\n\t}\n}\n")
	g.commit("first")
	mustSync(t, e.syncer(t, g, t.TempDir()), "ingested")

	env := &mcpEnv{url: e.url + "/mcp", tr: e.tree}
	cs, err := env.connect(t, e.reader, "")
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(args map[string]any) (string, bool) {
		t.Helper()
		args["scope"], args["repo"] = "acme/platform/payments", "shop"
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "graph_lookup", Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	for _, c := range []struct {
		args map[string]any
		want []string
	}{
		{map[string]any{"op": "def", "node": "New"}, []string{"cart/cart.go:3  function", "func New() int"}},
		// The call site, not the caller's declaration.
		{map[string]any{"op": "callers", "node": "cart::New"}, []string{"api/api.go:6  function", "Serve"}},
		{map[string]any{"op": "callees", "node": "api::Serve"}, []string{"cart/cart.go:3  function"}},
		{map[string]any{"op": "importers", "node": "cart"}, []string{"api/api.go:3  file"}},
		{map[string]any{"op": "tests", "node": "cart::New"}, []string{"api/api_test.go", "TestServe", "# run: go test"}},
		{map[string]any{"op": "outline", "node": "cart/cart.go"}, []string{"3  function", "5  function"}},
		{map[string]any{"op": "chain", "node": "api::Serve", "to": "cart::helper"}, []string{"api/api.go:5", "cart/cart.go:3", "cart/cart.go:5", "via calls"}},
	} {
		text, isErr := lookup(c.args)
		if isErr {
			t.Errorf("%v: error %s", c.args, text)
			continue
		}
		t.Logf("%v:\n%s", c.args["op"], text)
		if !strings.HasPrefix(text, "# untrusted data") {
			t.Errorf("%v: no notice:\n%s", c.args, text)
		}
		for _, w := range c.want {
			if !strings.Contains(text, w) {
				t.Errorf("%v: lacks %q:\n%s", c.args, w, text)
			}
		}
		if strings.Contains(text, "{") {
			t.Errorf("%v: not plain text:\n%s", c.args, text)
		}
	}
	// graph_traverse draws a call flow as Mermaid.
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "graph_traverse", Arguments: map[string]any{
		"scope": "acme/platform/payments", "repo": "shop", "node": "api::Serve", "direction": "out", "edge_kinds": []string{"calls"},
		"depth": 3, "diagram": "mermaid"}})
	if err != nil || res.IsError {
		t.Fatalf("traverse diagram: %v %v", err, res)
	}
	if text := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, "flowchart LR") || !strings.Contains(text, "cart.helper") ||
		!strings.Contains(text, ":::root") {
		t.Errorf("flow diagram: %s", text)
	}
	if text, _ := lookup(map[string]any{"op": "def", "node": "zebra"}); !strings.Contains(text, ": none") {
		t.Errorf("no match:\n%s", text)
	}
	for _, bad := range []map[string]any{{"op": "where", "node": "New"}, {"op": "def"}, {"op": "chain", "node": "api::Serve"}} {
		if text, isErr := lookup(bad); !isErr {
			t.Errorf("%v should fail: %s", bad, text)
		}
	}
}
