package integration

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/client"
)

// TestPromptsThroughProxy: the server's prompts reach an agent through the
// client's MCP proxy, and getting one is forwarded with its arguments.
func TestPromptsThroughProxy(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverT, clientT := mcp.NewInMemoryTransports()
	go func() {
		_ = client.ServeMCP(ctx, client.ProxyOptions{Server: e.url, Token: e.reader, Version: "test", Transport: serverT})
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	var names []string
	for p, err := range cs.Prompts(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, p.Name)
	}
	for _, want := range []string{"before-change", "review-branch", "orient", "check-rules", "upgrade", "why-linked"} {
		if !strings.Contains(strings.Join(names, " "), want) {
			t.Errorf("prompts %v lack %s", names, want)
		}
	}
	r, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "review-branch", Arguments: map[string]string{"branch": "faster-cart"}})
	if err != nil {
		t.Fatal(err)
	}
	if text := r.Messages[0].Content.(*mcp.TextContent).Text; !strings.Contains(text, "graph_impact with head `faster-cart`") {
		t.Errorf("review-branch:\n%s", text)
	}
	if _, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "review-branch"}); err == nil {
		t.Error("review-branch without a branch should fail")
	}
}
