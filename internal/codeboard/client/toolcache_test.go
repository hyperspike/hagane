package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func addEcho(s *mcp.Server, name string) {
	s.AddTool(&mcp.Tool{Name: name, InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: name}}}, nil
		})
}

// serveLocal runs ServeMCP on an in-memory transport and connects a host
// to it, which records list-changed notifications.
func serveLocal(t *testing.T, o ProxyOptions) (*mcp.ClientSession, <-chan struct{}) {
	t.Helper()
	hostSide, localSide := mcp.NewInMemoryTransports()
	o.Transport = localSide
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = ServeMCP(ctx, o) }()
	changed := make(chan struct{}, 16)
	host := mcp.NewClient(&mcp.Implementation{Name: "host", Version: "0"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { changed <- struct{}{} },
	})
	s, err := host.Connect(ctx, hostSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, changed
}

func listed(t *testing.T, s *mcp.ClientSession) []string {
	t.Helper()
	var names []string
	for tool, err := range s.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

func TestProxyFollowsListChangesAndServesFromCache(t *testing.T) {
	remote := mcp.NewServer(&mcp.Implementation{Name: "codeboard-server", Version: "0"}, nil)
	addEcho(remote, "graph_find")
	addEcho(remote, "memory_search")
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return remote }, nil))
	defer srv.Close()

	cache := &ToolCache{}
	o := ProxyOptions{Server: srv.URL, Token: "cb_test", Version: "test", Tools: cache}
	host, changed := serveLocal(t, o)
	if got := listed(t, host); !slices.Equal(got, []string{"graph_find", "memory_search"}) {
		t.Fatalf("tools %v", got)
	}

	// The server's list changes: the host hears of it and sees the new
	// list, and the cache follows.
	addEcho(remote, "graph_path")
	remote.RemoveTools("memory_search")
	want := []string{"graph_find", "graph_path"}
	deadline := time.After(10 * time.Second)
	for !slices.Equal(listed(t, host), want) {
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("the local server did not follow the change: %v", listed(t, host))
		}
	}
	if l := cache.get(srv.URL + "\x00" + fingerprint("cb_test")); l == nil || len(l.Tools) != 2 {
		t.Fatalf("cache after the change: %+v", l)
	}

	// A new session serves the cached lists before it connects, even with
	// the server gone; its calls then report the server unreachable.
	srv.CloseClientConnections() // the first session's stream would hold Close open
	srv.Close()
	cold, _ := serveLocal(t, o)
	if got := listed(t, cold); !slices.Equal(got, want) {
		t.Fatalf("cached tools %v", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := cold.CallTool(ctx, &mcp.CallToolParams{Name: "graph_find", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "could not be reached") {
		t.Fatalf("a call with the server down: %+v", res)
	}
}
