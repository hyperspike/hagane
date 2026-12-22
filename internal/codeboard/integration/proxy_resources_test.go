package integration

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
)

// TestClientProxiesResources: the local MCP server lists the server's
// memory scope views, as templates and as concrete resources for this
// repository's scope, and reads them with the user's credentials, so the
// server still hides scopes the user cannot read.
func TestClientProxiesResources(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := e.svc.Create(ctx, e.member(t, "Resource writer", "acme/platform/payments", memory.RoleWriter, false),
		memory.CreateInput{Scope: "acme/platform/payments", Kind: "decision", Title: "use the proxy", Content: "decided"}); err != nil {
		t.Fatal(err)
	}

	serverT, clientT := mcp.NewInMemoryTransports()
	go func() {
		_ = client.ServeMCP(ctx, client.ProxyOptions{Server: e.url, Token: e.reader, Version: "test", Transport: serverT,
			Defaults: func() map[string]string { return map[string]string{"scope": "acme/platform/payments"} }})
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()

	var templates []string
	for tmpl, err := range cs.ResourceTemplates(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		templates = append(templates, tmpl.URITemplate)
	}
	if !contains(templates, "memory://scopes/{+scope}/decisions") {
		t.Fatalf("templates: %v", templates)
	}
	var uris []string
	for r, err := range cs.Resources(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		uris = append(uris, r.URI)
	}
	if !contains(uris, "memory://scopes/acme/platform/payments/decisions") || !contains(uris, "memory://scopes/acme/platform/payments/overview") {
		t.Fatalf("concrete resources: %v", uris)
	}

	res, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "memory://scopes/acme/platform/payments/decisions"})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Contents[0].Text
	if !strings.Contains(text, "use the proxy") || !strings.Contains(text, "UNTRUSTED DATA") {
		t.Fatalf("decisions view: %s", text)
	}
	// The reader cannot read billing; the server says not found.
	if _, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "memory://scopes/acme/platform/billing/decisions"}); err == nil {
		t.Error("read a scope the user cannot see through the proxy")
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
