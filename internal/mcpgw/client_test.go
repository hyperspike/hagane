package mcpgw_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	cbclient "github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/graphsvc"
	"github.com/hyperspike/hagane/internal/mcpgw"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// TestClientOnHagane is the client redone on Hagane (S5, G4): a session's
// local MCP server forwards to Hagane's with the agent's own token, filling
// in this worktree's repository from its git remote, and answers from its
// local index only while Hagane's graph of the branch is at another commit.
func TestClientOnHagane(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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

	// A worktree of acme/widgets: its origin is on Hagane's host.
	dir := t.TempDir()
	g, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.CreateRemote(&gitconfig.RemoteConfig{Name: "origin", URLs: []string{ts.URL + "/acme/widgets.git"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, text := range map[string]string{"go.mod": "module example.com/w\n\ngo 1.22\n",
		"lib/lib.go": "package lib\n\nfunc Run() {\n\tTidy()\n}\n\nfunc Tidy() {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wt, _ := g.Worktree()
	if _, err := wt.Add("."); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("lib", &git.CommitOptions{Author: &object.Signature{Name: "Dev", Email: "dev@example.com", When: time.Now()}}); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{"HAGANE_URL": ts.URL, "HAGANE_TOKEN": fixture.TokenAgentBob}
	getenv := func(k string) string { return env[k] }
	st, repo, err := cbclient.ResolveSettings(cbclient.SessionConfig{Dir: dir, Getenv: getenv})
	if err != nil || st.FullName() != "acme/widgets" {
		t.Fatalf("settings: %+v %v", st, err)
	}
	head, _ := repo.Head()
	// Hagane's graph of the branch is at another commit, without Tidy.
	servertest.IngestGraph(t, cg, fixture.RepoWidgets, fixture.OrgAcme, "widgets", head.Ref, "2222222222222222222222222222222222222222",
		[]codegraph.File{servertest.GoFile("lib/lib.go", []string{"Run", "Clean"}, map[string]string{"Run": "lib/lib.go::Clean"})})

	shared := cbclient.NewShared(ctx, nil)
	x, release, err := shared.Watch(repo, st, getenv, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, ok := x.Local.Status(); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the local index never became ready: %+v", x.Last())
		}
	}
	rest, err := st.REST(nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	serverT, clientT := mcp.NewInMemoryTransports()
	go func() {
		_ = cbclient.ServeMCP(ctx, cbclient.ProxyOptions{Server: st.URL, Token: st.Token, Transport: serverT,
			Local: x.Local, Built: &cbclient.Built{REST: rest, Settings: st, TTL: time.Nanosecond},
			Defaults: func() map[string]string {
				return map[string]string{"owner": st.Owner, "repo": st.Repo, "ref": head.Ref}
			}})
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	text := func(res *mcp.CallToolResult) string { return res.Content[0].(*mcp.TextContent).Text }

	// Unbuilt: the local index answers, from the checked-out commit.
	res, _ := call(t, cs, "find_graph_nodes", map[string]any{"q": "tidy"})
	if res.IsError || !strings.Contains(text(res), "Answered by the local client") || !strings.Contains(text(res), head.Commit) {
		t.Fatalf("local find: %s", text(res))
	}
	// Other tools are forwarded, as the agent, with the repo filled in.
	res, m := call(t, cs, "list_graph_dependents", map[string]any{"key": "lib/lib.go::Clean"})
	if res.IsError || len(m["dependents"].([]any)) != 1 {
		t.Fatalf("forwarded dependents: %s", text(res))
	}
	// Built: Hagane answers.
	servertest.AdvanceGraph(t, cg, fixture.RepoWidgets, fixture.OrgAcme, "widgets", head.Ref, "2222222222222222222222222222222222222222", head.Commit,
		[]codegraph.File{servertest.GoFile("lib/lib.go", []string{"Run", "Tidy"}, map[string]string{"Run": "lib/lib.go::Tidy"})})
	res, m = call(t, cs, "find_graph_nodes", map[string]any{"q": "tidy"})
	if res.IsError || strings.Contains(text(res), "Answered by the local client") || m["commit_id"] != head.Commit {
		t.Fatalf("find, built: %s", text(res))
	}
	// The local server's own status tool says which.
	res, m = call(t, cs, "codeboard_index_status", nil)
	if res.IsError || m["hagane_up_to_date"] != true || m["answers_locally"] != false {
		t.Fatalf("index status: %s", text(res))
	}
}
