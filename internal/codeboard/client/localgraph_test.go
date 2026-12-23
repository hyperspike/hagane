package client

import (
	"context"
	"encoding/json"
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

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
)

func TestLocalGraphOn(t *testing.T) {
	env := func(v string) Getenv { return func(string) string { return v } }
	if !localGraphOn(env("")) || localGraphOn(env("off")) || localGraphOn(env(" OFF ")) || !localGraphOn(nil) {
		t.Fatal("HAGANE_CLIENT_LOCAL_GRAPH is on unless set to off")
	}
}

// goRepo is a git repository with one commit on main: lib.Run calls
// lib.Clean, and origin is on hagane.example.
func goRepo(t *testing.T) *Repo {
	t.Helper()
	dir := t.TempDir()
	g, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.CreateRemote(&gitconfig.RemoteConfig{Name: "origin", URLs: []string{"git@hagane.example:acme/widgets.git"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.CreateRemote(&gitconfig.RemoteConfig{Name: "github", URLs: []string{"https://github.com/someone/fork"}}); err != nil {
		t.Fatal(err)
	}
	for rel, text := range map[string]string{
		"go.mod":     "module example.com/w\n\ngo 1.22\n",
		"lib/lib.go": "package lib\n\n// Run runs.\nfunc Run() {\n\tClean()\n}\n\nfunc Clean() {}\n",
	} {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wt, err := g.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("."); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("lib", &git.CommitOptions{Author: &object.Signature{Name: "Dev", Email: "dev@example.com",
		When: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}}); err != nil {
		t.Fatal(err)
	}
	r, err := OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSettingsFromTheRemote(t *testing.T) {
	repo := goRepo(t)
	if o, r, err := repo.RemoteRepo("https://hagane.example"); err != nil || o != "acme" || r != "widgets" {
		t.Fatalf("remote on hagane.example: %s/%s %v", o, r, err)
	}
	if o, r, err := repo.RemoteRepo("https://github.com/"); err != nil || o != "someone" || r != "fork" {
		t.Fatalf("remote on github.com: %s/%s %v", o, r, err)
	}
	if _, _, err := repo.RemoteRepo("https://elsewhere.example"); err == nil || !strings.Contains(err.Error(), "HAGANE_REPO") {
		t.Fatalf("no remote on the host: %v", err)
	}
	env := map[string]string{"HAGANE_URL": "https://hagane.example", "HAGANE_TOKEN": "t"}
	get := func(k string) string { return env[k] }
	st, _, err := ResolveSettings(SessionConfig{Dir: repo.Root, Getenv: get})
	if err != nil || st.FullName() != "acme/widgets" {
		t.Fatalf("settings: %+v %v", st, err)
	}
	env["HAGANE_REPO"] = "beta/other"
	if st, _, err = ResolveSettings(SessionConfig{Dir: repo.Root, Getenv: get}); err != nil || st.FullName() != "beta/other" {
		t.Fatalf("HAGANE_REPO overrides: %+v %v", st, err)
	}
	env["HAGANE_REPO"] = "nope"
	if _, _, err = ResolveSettings(SessionConfig{Dir: repo.Root, Getenv: get}); err == nil {
		t.Fatal("a bad HAGANE_REPO was accepted")
	}
	delete(env, "HAGANE_TOKEN")
	if _, _, err = ResolveSettings(SessionConfig{Dir: repo.Root, Getenv: get}); err == nil || !strings.Contains(err.Error(), "HAGANE_TOKEN") {
		t.Fatalf("no token: %v", err)
	}
}

// indexed is goRepo's local index, at its commit.
func indexed(t *testing.T) (*Repo, *LocalGraph) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	repo := goRepo(t)
	st := Settings{URL: "https://hagane.example", Owner: "acme", Repo: "widgets"}
	local, err := NewLocalGraph(repo, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	x := &Indexer{Repo: repo, Local: local, Extractors: []extract.Extractor{golang.Extractor{}}}
	if out, err := x.Index(t.Context()); err != nil || out.Action != "indexed" {
		t.Fatalf("index: %+v %v", out, err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, ok := local.Status(); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the index never became ready")
		}
	}
	if out, _ := x.Index(t.Context()); out.Action != "up_to_date" {
		t.Fatalf("index again: %+v", out)
	}
	return repo, local
}

// result decodes a local answer.
func result[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.HasPrefix(text, `{"notice":"Answered by the local client`) {
		t.Fatalf("no notice first: %s", text)
	}
	var v T
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestLocalAnswers(t *testing.T) {
	repo, local := indexed(t)
	head, _ := repo.Head()
	res, ok := local.Serve(t.Context(), "find_graph_nodes", map[string]any{"owner": "acme", "repo": "widgets", "ref": "master", "q": "run"})
	if !ok {
		t.Fatal("find_graph_nodes was forwarded")
	}
	found := result[api.GraphNodeList](t, res)
	if found.CommitId != head.Commit || found.Ref != head.Ref || len(found.Nodes) == 0 || found.Nodes[0].Name != "Run" ||
		found.Nodes[0].Degree != 2 || // contained by its file, calls Clean
		found.Nodes[0].HubScore != nil || found.Nodes[0].Community != nil {
		t.Fatalf("find: %+v", found)
	}
	res, ok = local.Serve(t.Context(), "get_graph_source", map[string]any{"key": found.Nodes[0].Key})
	if !ok {
		t.Fatal("get_graph_source was forwarded")
	}
	if src := result[api.GraphSource](t, res); !strings.Contains(src.Text, "func Run() {\n\tClean()\n}") || src.File != "lib/lib.go" {
		t.Fatalf("source: %+v", src)
	}
	// Another repository, an unknown name, or an argument the index
	// doesn't know: forwarded.
	for _, args := range []map[string]any{
		{"owner": "beta", "q": "run"},
		{"ref": "other", "q": "run"},
		{"q": "nothing-matches-this"},
		{"q": "run", "if_none_match": "x"},
	} {
		if _, ok := local.Serve(t.Context(), "find_graph_nodes", args); ok {
			t.Errorf("%v was answered locally", args)
		}
	}
	if _, ok := local.Serve(t.Context(), "get_graph_node", map[string]any{"key": found.Nodes[0].Key}); ok {
		t.Error("get_graph_node was answered locally")
	}
}

// The proxy answers locally only while Hagane's graph of the branch is at
// another commit.
func TestLocalAnswersOnlyUnbuiltCommits(t *testing.T) {
	repo, local := indexed(t)
	head, _ := repo.Head()
	built := ""
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/acme/widgets/graph/branches" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"branches": []map[string]any{{"ref": head.Ref, "commit_id": built,
			"updated_at": time.Now(), "analytics_pending": false}}})
	}))
	defer ts.Close()
	st := Settings{URL: ts.URL, Token: "t", Owner: "acme", Repo: "widgets"}
	rest, err := st.REST(nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	o := ProxyOptions{Local: local, Built: &Built{REST: rest, Settings: st, TTL: time.Nanosecond}}
	built = "0000000000000000000000000000000000000000"
	if !unbuilt(t.Context(), o) {
		t.Fatal("a commit Hagane hasn't built isn't answered locally")
	}
	built = head.Commit
	if unbuilt(t.Context(), o) {
		t.Fatal("a commit Hagane has built is answered locally")
	}
	// Unreachable, Hagane has built nothing: the index answers.
	ts.Close()
	if !unbuilt(context.Background(), ProxyOptions{Local: local, Built: &Built{REST: rest, Settings: st, TTL: time.Nanosecond}}) {
		t.Fatal("with Hagane unreachable the index doesn't answer")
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

func TestFillDefaultsNests(t *testing.T) {
	props := map[string]bool{"owner": true, "repo": true, "ref": true}
	d := map[string]string{"owner": "acme", "repo": "widgets", "ref": "feature"}
	args := map[string]any{}
	fillDefaults(args, d, props)
	if args["owner"] != "acme" || args["repo"] != "widgets" || args["ref"] != "feature" {
		t.Fatalf("defaults: %v", args)
	}
	// Another repository gets its own default branch, not this one's.
	args = map[string]any{"repo": "site"}
	fillDefaults(args, d, props)
	if args["owner"] != "acme" || args["ref"] != nil {
		t.Fatalf("another repo: %v", args)
	}
	args = map[string]any{"owner": "beta"}
	fillDefaults(args, d, props)
	if args["repo"] != nil || args["ref"] != nil {
		t.Fatalf("another owner: %v", args)
	}
}

func TestPromptArgsFillDefaults(t *testing.T) {
	o := ProxyOptions{Defaults: func() map[string]string {
		return map[string]string{"owner": "acme", "repo": "widgets", "ref": "feature"}
	}}
	props := map[string]bool{"node": true, "owner": true, "repo": true, "ref": true}
	got := promptArgs(map[string]string{"node": "Run", "ref": ""}, o, props)
	if got["owner"] != "acme" || got["repo"] != "widgets" || got["ref"] != "feature" || got["node"] != "Run" {
		t.Fatalf("defaults: %v", got)
	}
	// A prompt that doesn't declare ref isn't given one.
	if got = promptArgs(nil, o, map[string]bool{"owner": true, "repo": true}); got["ref"] != "" || got["repo"] != "widgets" {
		t.Fatalf("undeclared: %v", got)
	}
	if got = promptArgs(map[string]string{"repo": "site"}, o, props); got["owner"] != "acme" || got["ref"] != "" {
		t.Fatalf("another repo: %v", got)
	}
}
