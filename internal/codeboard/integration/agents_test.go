package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/client"
)

func (e *graphEnv) agent(t *testing.T, token, worktree string, store client.AgentStore) (*client.Agent, *client.API) {
	t.Helper()
	api := e.api(token)
	api.Identity = &client.Identity{}
	return &client.Agent{API: api, Store: store, Server: e.url, Worktree: worktree, Repo: "shop",
		Scopes: []string{"acme/platform/payments"}, Branch: func() string { return "main" }}, api
}

// TestClientAgentLifecycle: a worktree's sessions share one agent whose
// credential is stored 0600 on the machine, a refused stored agent is
// replaced rather than reused, ephemeral agents end with their session, and
// a refused enrolled credential is an error, never a silent new agent.
func TestClientAgentLifecycle(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx := context.Background()
	store := client.AgentStore{Dir: t.TempDir()}

	first, api1 := e.agent(t, e.writer, "/work/shop/.git", store)
	if err := first.Register(ctx); err != nil {
		t.Fatal(err)
	}
	handle := api1.Identity.Handle()
	if !strings.HasPrefix(handle, "@payments-writer/shop-") {
		t.Fatalf("handle %q", handle)
	}
	rec, err := store.Load(e.url, "/work/shop/.git")
	if err != nil || !strings.HasPrefix(rec.Token, "cba_") || rec.Handle != handle {
		t.Fatalf("stored record: %+v, %v", rec, err)
	}
	entries, _ := os.ReadDir(store.Dir)
	for _, ent := range entries {
		if strings.HasSuffix(ent.Name(), ".json") {
			info, _ := os.Stat(filepath.Join(store.Dir, ent.Name()))
			if info.Mode().Perm() != 0o600 {
				t.Errorf("agent record mode %v, want 0600", info.Mode().Perm())
			}
		}
	}

	// A second session in the same worktree shares the agent but not the
	// session; another worktree gets its own agent.
	second, api2 := e.agent(t, e.writer, "/work/shop/.git", store)
	if err := second.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if api2.Identity.Handle() != handle || api2.Identity.Session() == api1.Identity.Session() {
		t.Fatalf("second session: %q %q", api2.Identity.Handle(), api2.Identity.Session())
	}
	other, api3 := e.agent(t, e.writer, "/work/shop-feature/.git", store)
	if err := other.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if api3.Identity.Handle() == handle || !strings.HasPrefix(api3.Identity.Handle(), "@payments-writer/shop-2-") {
		t.Fatalf("other worktree: %q", api3.Identity.Handle())
	}
	if err := api1.Heartbeat(ctx); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}

	// Retire the agent: the next start replaces it instead of reusing it.
	list, err := api1.ListAgents(ctx, false)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %v %v", list, err)
	}
	if err := api1.RetireAgent(ctx, rec.AgentID); err != nil {
		t.Fatal(err)
	}
	var refused *client.AgentRefused
	if err := api1.Heartbeat(ctx); !errors.As(err, &refused) {
		t.Fatalf("heartbeat after retirement: %v", err)
	}
	if err := first.Register(ctx); err != nil {
		t.Fatal(err)
	}
	after, _ := store.Load(e.url, "/work/shop/.git")
	if after.AgentID == rec.AgentID || after.Token == rec.Token || api1.Identity.Handle() == handle {
		t.Fatalf("retired agent was reused: %+v", after)
	}

	// Ephemeral: retired when its only session ends.
	eph, apiE := e.agent(t, e.writer, "", store)
	eph.Ephemeral = true
	if err := eph.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if err := apiE.EndSession(ctx); err != nil {
		t.Fatal(err)
	}
	all, _ := apiE.ListAgents(ctx, true)
	for _, a := range all {
		if a.GetHandle() == apiE.Identity.Handle() && a.GetRetiredAt() == "" {
			t.Errorf("ephemeral agent %s not retired at session end", a.GetHandle())
		}
	}

	// An enrolled credential that is refused is an error.
	ci, _ := e.agent(t, e.writer, "", store)
	ci.EnvToken = rec.Token // retired above
	if err := ci.Register(ctx); err == nil || !strings.Contains(err.Error(), "CODEBOARD_AGENT_TOKEN was refused") {
		t.Fatalf("refused enrolled credential: %v", err)
	}
}

// TestClientMCPProxyActsAsAgent: calls forwarded by the MCP proxy carry the
// agent, so revisions record the agent's handle publicly and its ids only
// in the audit log; agent_list shows it to readers of its scope.
func TestClientMCPProxyActsAsAgent(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ag, api := e.agent(t, e.writer, "/work/shop/.git", client.AgentStore{Dir: t.TempDir()})
	if err := ag.Register(ctx); err != nil {
		t.Fatal(err)
	}
	handle := api.Identity.Handle()

	serverT, clientT := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- client.ServeMCP(ctx, client.ProxyOptions{Server: e.url, Token: e.writer, Version: "test",
			Identity: api.Identity, Transport: serverT,
			Defaults: func() map[string]string { return map[string]string{"scope": "acme/platform/payments"} }})
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "memory_create", Arguments: map[string]any{
		"kind": "fact", "title": "agent attribution", "content": "written by an agent"}})
	if err != nil || res.IsError {
		t.Fatalf("memory_create: %v %v", err, res)
	}
	var attr map[string]any
	var raw []byte
	if err := e.db.Admin.QueryRow(ctx, `SELECT attribution FROM memory_revisions WHERE title = 'agent attribution'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &attr); err != nil {
		t.Fatal(err)
	}
	if attr["agent"] != handle {
		t.Errorf("revision attribution agent = %v, want %s", attr["agent"], handle)
	}
	if _, ok := attr["agent_id"]; ok {
		t.Errorf("agent id in public attribution: %v", attr)
	}
	if _, ok := attr["session_id"]; ok {
		t.Errorf("session id in public attribution: %v", attr)
	}
	var audit []byte
	if err := e.db.Admin.QueryRow(ctx, `SELECT details->'attribution' FROM audit_events WHERE action = 'memory.create' ORDER BY id DESC LIMIT 1`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audit), `"agent_id"`) || !strings.Contains(string(audit), `"session_id"`) {
		t.Errorf("audit attribution lacks agent and session ids: %s", audit)
	}

	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "agent_list", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("agent_list: %v %v", err, res)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, handle) || !strings.Contains(text, `"calling_agent": true`) ||
		!strings.HasPrefix(strings.TrimSpace(text), "{\n  \"notice\": \"UNTRUSTED DATA") {
		t.Fatalf("agent_list: %s", text)
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Logf("proxy stopped: %v", err)
	}
}
