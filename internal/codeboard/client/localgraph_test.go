package client

import (
	"log/slog"
	"strings"
	"testing"

	cbmcp "github.com/hyperspike/hagane/internal/codeboard/mcp"
)

// Local answers must carry the server's notice word for word.
func TestLocalGraphNoticeIsTheServers(t *testing.T) {
	if localGraphNotice != cbmcp.GraphNotice {
		t.Fatal("localGraphNotice differs from internal/mcp.GraphNotice")
	}
}

func TestLocalGraphOn(t *testing.T) {
	env := func(v string) Getenv { return func(string) string { return v } }
	if localGraphOn(env("")) || localGraphOn(env("off")) || !localGraphOn(env(" ON ")) || localGraphOn(nil) {
		t.Fatal("CODEBOARD_CLIENT_LOCAL_GRAPH is on only when set to on")
	}
}

// A daemon session reads its settings through the shim's preamble and the
// daemon's defaults, not its own environment: the flag must survive both.
func TestDaemonSessionTurnsLocalGraphOn(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	repo := emptyRepo(t)
	s := Settings{Server: "https://cb", Scope: "acme/x", Repo: "x"}
	build := func(getenv Getenv) *Syncer {
		return buildSyncer(repo, s, getenv, nil, StateStore{}, nil, nil, "test", slog.New(slog.DiscardHandler))
	}
	fromShim := LayerEnv(FilterEnv(map[string]string{localGraphEnv: "on"}), nil)
	if build(fromShim).Local == nil {
		t.Error("the shim's CODEBOARD_CLIENT_LOCAL_GRAPH=on did not reach the session")
	}
	fromDaemon := LayerEnv(FilterEnv(map[string]string{}), map[string]string{localGraphEnv: "on"})
	if build(fromDaemon).Local == nil {
		t.Error("the daemon's CODEBOARD_CLIENT_LOCAL_GRAPH=on default did not reach the session")
	}
	shimOff := LayerEnv(FilterEnv(map[string]string{localGraphEnv: "off"}), map[string]string{localGraphEnv: "on"})
	if build(shimOff).Local != nil {
		t.Error("the daemon's default overrode the shim's CODEBOARD_CLIENT_LOCAL_GRAPH=off")
	}
}

func TestBlobCacheEvicts(t *testing.T) {
	c := newBlobCache(10)
	c.put("a", "1234")
	c.put("b", "5678")
	if _, ok := c.get("a"); !ok { // a is now the most recent
		t.Fatal("a missing")
	}
	c.put("c", "90ab")
	if _, ok := c.get("b"); ok {
		t.Error("the least recently used entry was kept")
	}
	if _, ok := c.get("a"); !ok {
		t.Error("a recently used entry was evicted")
	}
	c.put("big", strings.Repeat("x", 11))
	if _, ok := c.get("big"); ok {
		t.Error("an entry over the budget was cached")
	}
}

func TestLocalServeRefusesUnknownArguments(t *testing.T) {
	var l *LocalGraph
	if _, ok := l.Serve(t.Context(), "graph_find", map[string]any{"query": "x"}); ok {
		t.Error("a nil index answered")
	}
	l = &LocalGraph{}
	if _, ok := l.Serve(t.Context(), "graph_find", map[string]any{"query": "x", "dependency": "go:x@v1"}); ok {
		t.Error("an unknown argument was answered locally")
	}
	if _, ok := l.Serve(t.Context(), "graph_node", map[string]any{"node": "x"}); ok {
		t.Error("graph_node was answered locally")
	}
}
