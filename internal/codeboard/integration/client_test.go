package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// gitRepo is a throwaway repository driven with go-git.
type gitRepo struct {
	t    *testing.T
	dir  string
	repo *git.Repository
	when time.Time
}

func newGitRepo(t *testing.T) *gitRepo {
	t.Helper()
	dir := t.TempDir()
	r, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	g := &gitRepo{t: t, dir: dir, repo: r, when: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)}
	g.write("go.mod", "module example.com/shop\n\ngo 1.24\n")
	return g
}

func (g *gitRepo) write(rel, content string) {
	g.t.Helper()
	p := filepath.Join(g.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gitRepo) commit(msg string, remove ...string) string {
	g.t.Helper()
	wt, err := g.repo.Worktree()
	if err != nil {
		g.t.Fatal(err)
	}
	for _, rel := range remove {
		if _, err := wt.Remove(rel); err != nil {
			g.t.Fatal(err)
		}
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		g.t.Fatal(err)
	}
	g.when = g.when.Add(time.Minute)
	h, err := wt.Commit(msg, &git.CommitOptions{Author: &object.Signature{Name: "Dev", Email: "dev@example.com", When: g.when}})
	if err != nil {
		g.t.Fatal(err)
	}
	return h.String()
}

func (g *gitRepo) reset(commit string) {
	g.t.Helper()
	wt, _ := g.repo.Worktree()
	if err := wt.Reset(&git.ResetOptions{Commit: plumbing.NewHash(commit), Mode: git.HardReset}); err != nil {
		g.t.Fatal(err)
	}
}

func (e *graphEnv) syncer(t *testing.T, g *gitRepo, stateDir string) *client.Syncer {
	t.Helper()
	repo, err := client.OpenRepo(g.dir)
	if err != nil {
		t.Fatal(err)
	}
	return &client.Syncer{Repo: repo, Store: client.StateStore{Dir: stateDir}, Scope: "acme/platform/payments", RepoName: "shop",
		API: &client.API{Base: e.url, Token: e.writer, UserAgent: "codeboard-client/test"}}
}

func mustSync(t *testing.T, s *client.Syncer, wantAction string) client.Outcome {
	t.Helper()
	out, err := s.Sync(context.Background())
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if out.Action != wantAction {
		t.Fatalf("sync action %q (%s), want %q", out.Action, out.Reason, wantAction)
	}
	return out
}

func (e *graphEnv) graphKeys(t *testing.T) []string {
	t.Helper()
	var keys []string
	rows, err := e.db.Admin.Query(context.Background(),
		`SELECT n.key FROM code_nodes n JOIN code_graphs g ON g.id = n.graph_id JOIN code_repos r ON r.id = g.repo_id
		 WHERE r.name = 'shop' AND g.ref = 'master' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		keys = append(keys, k)
	}
	return keys
}

func TestClientSyncFollowsCommits(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return helper() }\n\nfunc helper() int { return 1 }\n")
	g.write("api/api.go", "package api\n\nimport \"example.com/shop/cart\"\n\nfunc Serve() int { return cart.New() }\n")
	c1 := g.commit("first")
	a := e.syncer(t, g, t.TempDir())

	out := mustSync(t, a, "ingested")
	if !out.Full || out.Commit != c1 || out.Ref != "master" {
		t.Fatalf("first sync: %+v", out)
	}
	mustSync(t, a, "up_to_date")

	// An incremental commit sends only what changed.
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return helper() + 1 }\n\nfunc helper() int { return 1 }\n\nfunc Extra() {}\n")
	g.commit("extra")
	out = mustSync(t, a, "ingested")
	if out.Full || out.Result.FilesChanged != 1 || out.Result.FilesRemoved != 0 {
		t.Fatalf("incremental sync: %+v %+v", out, out.Result)
	}

	// Uncommitted work never reaches the shared graph.
	g.write("cart/draft.go", "package cart\n\nfunc Draft() {}\n")
	mustSync(t, a, "up_to_date")
	if slices.Contains(e.graphKeys(t), "cart::Draft") {
		t.Fatal("an uncommitted file was ingested")
	}
	if err := os.Remove(filepath.Join(g.dir, "cart", "draft.go")); err != nil {
		t.Fatal(err)
	}

	// A deleted file is removed from the graph.
	c3 := g.commit("drop api", "api/api.go")
	out = mustSync(t, a, "ingested")
	if out.Full || out.Result.FilesRemoved != 1 {
		t.Fatalf("removal sync: %+v", out.Result)
	}
	keys := e.graphKeys(t)
	if slices.Contains(keys, "api::Serve") || !slices.Contains(keys, "cart::Extra") {
		t.Fatalf("graph after removal: %v", keys)
	}

	// A second machine with no local state adopts the server's graph of the
	// same commit instead of re-sending it.
	b := e.syncer(t, g, t.TempDir())
	out = mustSync(t, b, "up_to_date")
	if !strings.Contains(out.Reason, "another client") {
		t.Fatalf("second machine: %+v", out)
	}

	// Built by another extractor (an older client got to the commit
	// first), the server's graph of the same commit is not adopted: a
	// newer client replaces it with its own full extraction.
	if _, err := e.db.Admin.Exec(context.Background(),
		`UPDATE code_graphs SET extractor = 'codeboard/0' WHERE ref = 'master'
		 AND repo_id = (SELECT id FROM code_repos WHERE name = 'shop')`); err != nil {
		t.Fatal(err)
	}
	out = mustSync(t, e.syncer(t, g, t.TempDir()), "ingested")
	if !out.Full || out.Commit != c3 {
		t.Fatalf("machine with a newer extractor: %+v", out)
	}
	var built string
	if err := e.db.Admin.QueryRow(context.Background(),
		`SELECT g.extractor FROM code_graphs g JOIN code_repos r ON r.id = g.repo_id
		 WHERE r.name = 'shop' AND g.ref = 'master'`).Scan(&built); err != nil || built != extract.Version {
		t.Fatalf("graph extractor %q (%v), want %s", built, err, extract.Version)
	}
	// Built by a newer extractor, it is left alone: this older client skips
	// rather than rewriting the graph the newer one would then rewrite back,
	// and does not extract the commit again on its next sync.
	if _, err := e.db.Admin.Exec(context.Background(),
		`UPDATE code_graphs SET extractor = 'codeboard/999999' WHERE ref = 'master'
		 AND repo_id = (SELECT id FROM code_repos WHERE name = 'shop')`); err != nil {
		t.Fatal(err)
	}
	behind := e.syncer(t, g, t.TempDir())
	if out = mustSync(t, behind, "skipped"); !strings.Contains(out.Reason, "codeboard/999999") {
		t.Fatalf("machine with an older extractor: %+v", out)
	}
	mustSync(t, behind, "up_to_date")
	if _, err := e.db.Admin.Exec(context.Background(),
		`UPDATE code_graphs SET extractor = $1 WHERE ref = 'master'
		 AND repo_id = (SELECT id FROM code_repos WHERE name = 'shop')`, extract.Version); err != nil {
		t.Fatal(err)
	}

	// A machine behind the server (here: the branch reset to an older
	// commit after another client ingested a newer one) does not overwrite
	// the newer graph.
	g.write("cart/more.go", "package cart\n\nfunc More() {}\n")
	c4 := g.commit("more")
	mustSync(t, a, "ingested")
	g.reset(c3)
	stale := e.syncer(t, g, t.TempDir())
	out = mustSync(t, stale, "skipped")
	if !strings.Contains(out.Reason, c4[:12]) {
		t.Fatalf("stale machine: %+v", out)
	}
	if !slices.Contains(e.graphKeys(t), "cart::More") {
		t.Fatal("a stale client overwrote a newer graph")
	}
	// Moving forward again (a descendant of the server's head) syncs with a
	// full extraction on top of it.
	g.reset(c4)
	g.write("cart/last.go", "package cart\n\nfunc Last() {}\n")
	g.commit("last")
	out = mustSync(t, stale, "ingested")
	if !out.Full || !slices.Contains(e.graphKeys(t), "cart::Last") {
		t.Fatalf("catch-up sync: %+v", out)
	}

	// Detached HEAD is never synced.
	wt, _ := g.repo.Worktree()
	if err := wt.Checkout(&git.CheckoutOptions{Hash: plumbing.NewHash(c1)}); err != nil {
		t.Fatal(err)
	}
	mustSync(t, a, "skipped")
}

func TestClientMCPProxyDefaultsArguments(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\n// Checkout totals the cart.\nfunc Checkout() int { return 1 }\n")
	g.commit("first")
	s := e.syncer(t, g, t.TempDir())
	guard := client.Guard{Dir: t.TempDir()}
	s.Guard = &guard
	mustSync(t, s, "ingested")

	// The sync told the agent hooks what the graph holds, so a read of a
	// synced file is nudged toward the graph...
	head, err := s.Repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	read := func(session string) string {
		in := client.GuardInput{SessionID: session, HookEventName: "PreToolUse", Cwd: g.dir, ToolName: "Read",
			ToolInput: json.RawMessage(`{"file_path": "` + filepath.Join(g.dir, "cart", "cart.go") + `"}`)}
		return guard.Decide(in, client.GuardOptions{Root: s.Repo.Root, Head: head})
	}
	if out := read("sess"); !strings.Contains(out, `graph_node {\"node\":\"cart/cart.go\"}`) {
		t.Fatalf("hook before any graph query: %s", out)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverT, clientT := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- client.ServeMCP(ctx, client.ProxyOptions{Server: e.url, Token: e.reader, Version: "test", Syncer: s,
			Guard: &guard, SessionID: "sess",
			Transport: serverT, Defaults: func() map[string]string {
				return map[string]string{"scope": "acme/platform/payments", "repo": "shop", "ref": "master"}
			}})
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()

	var names []string
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	for _, want := range []string{"memory_search", "graph_find", "graph_traverse", "codeboard_sync_status"} {
		if !slices.Contains(names, want) {
			t.Fatalf("tool %s not proxied: %v", want, names)
		}
	}
	// No scope, repo or ref: the proxy fills them in.
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "graph_find", Arguments: map[string]any{"query": "checkout"}})
	if err != nil || res.IsError {
		t.Fatalf("graph_find through the proxy: %v %v", err, res)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "cart::Checkout") || !strings.HasPrefix(strings.TrimSpace(text), "{\n  \"notice\": \"UNTRUSTED DATA") {
		t.Fatalf("graph_find result: %s", text)
	}
	// ...and once the session uses a graph tool, the hook stays quiet for
	// it, but not for other sessions.
	if out := read("sess"); out != "" {
		t.Fatalf("hook after a graph query: %s", out)
	}
	if out := read("other"); out == "" {
		t.Fatal("another session's hook went quiet")
	}
	// Server-side authorization still applies: the reader cannot write.
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "memory_create", Arguments: map[string]any{
		"kind": "fact", "title": "t", "content": "c"}})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "permission_denied") {
		t.Fatalf("memory_create as a reader through the proxy: %v %v", err, res)
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "codeboard_sync_status"})
	if err != nil {
		t.Fatal(err)
	}
	var status map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &status); err != nil || status["up_to_date"] != true {
		t.Fatalf("sync status: %v %v", status, err)
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("proxy: %v", err)
	}
}

// TestClientWatchSyncsOnCommit: the watcher picks up a commit from git's
// own file events (polling is effectively off) and syncs it.
func TestClientWatchSyncsOnCommit(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() {}\n")
	g.commit("first")
	s := e.syncer(t, g, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = s.Watch(ctx, client.WatchOptions{Debounce: 50 * time.Millisecond, Poll: time.Hour}) }()

	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if ok() {
				return
			}
		}
		t.Fatalf("timed out waiting for %s (last sync %+v)", what, s.Last())
	}
	waitFor("the initial sync", func() bool { return slices.Contains(e.graphKeys(t), "cart::New") })
	g.write("cart/more.go", "package cart\n\nfunc More() {}\n")
	c2 := g.commit("more")
	waitFor("the commit to be synced", func() bool { return s.Last().Commit == c2 && s.Last().Action == "ingested" })
	if !slices.Contains(e.graphKeys(t), "cart::More") {
		t.Fatal("watched commit not in the graph")
	}
}

// prSource is a client.PRSource with one pull request, #7.
type prSource struct {
	head, base string
	updated    time.Time
	files      []string
}

func (p prSource) DefaultBranch(context.Context, string) (string, error) { return p.base, nil }
func (p prSource) OpenPRs(ctx context.Context, repo string, _ int) ([]client.GitHubPR, error) {
	one, err := p.PR(ctx, repo, 7)
	return []client.GitHubPR{one}, err
}
func (p prSource) PR(_ context.Context, _ string, n int) (client.GitHubPR, error) {
	if n != 7 {
		return client.GitHubPR{}, errors.New("not found")
	}
	return client.GitHubPR{Number: 7, Title: "Speed up the cart", HeadRefName: p.head, BaseRefName: p.base, UpdatedAt: p.updated}, nil
}
func (p prSource) PRFiles(context.Context, string, int) ([]string, error) { return p.files, nil }

// TestClientPRImpactThroughProxy: pr_impact asks GitHub (faked here) for the
// pull request and its files, and the server's graph_impact for what they
// touch, through the proxy's defaults.
func TestClientPRImpactThroughProxy(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return helper() }\n\nfunc helper() int { return 1 }\n")
	g.write("api/api.go", "package api\n\nimport \"example.com/shop/cart\"\n\nfunc Serve() int { return cart.New() }\n")
	g.write("docs/cart.md", "# Cart\n\n## Totals\n\nTotals include tax.\n\n## Refunds\n\nAsk support.\n")
	g.commit("first")
	mustSync(t, e.syncer(t, g, t.TempDir()), "ingested")

	updated, _ := time.Parse(time.RFC3339, "2026-11-26T00:00:00Z")
	pr := prSource{head: "faster-cart", base: "master", updated: updated, files: []string{"cart/cart.go", "README.md"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverT, clientT := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- client.ServeMCP(ctx, client.ProxyOptions{Server: e.url, Token: e.reader, Version: "test", Transport: serverT, PRs: pr, RepoRoot: g.dir,
			Defaults: func() map[string]string { return map[string]string{"scope": "acme/platform/payments", "repo": "shop"} }})
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "pr_impact", Arguments: map[string]any{"number": 7}})
	if err != nil || res.IsError {
		t.Fatalf("pr_impact: %v %v", err, res)
	}
	var out struct {
		Notice string `json:"notice"`
		Result struct {
			PR struct {
				Status      string `json:"status"`
				ImpactError string `json:"impact_error"`
				Impact      struct {
					Mode       string   `json:"mode"`
					Files      []string `json:"files"`
					Unmatched  int      `json:"unmatched_files"`
					Changed    int      `json:"changed"`
					Dependents int      `json:"dependents"`
				} `json:"impact"`
			} `json:"pull_request"`
		} `json:"result"`
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	im := out.Result.PR.Impact
	// doc_section reads a section from the working tree by its graph key.
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "doc_section", Arguments: map[string]any{"section": "docs/cart.md::totals"}})
	if err != nil || res.IsError {
		t.Fatalf("doc_section: %v %v", err, res)
	}
	if sec := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(sec, "Totals include tax.") || strings.Contains(sec, "Ask support") {
		t.Fatalf("doc_section text: %s", sec)
	}
	if res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "doc_section", Arguments: map[string]any{"section": "../../etc/passwd.md"}}); err != nil || !res.IsError {
		t.Fatalf("doc_section outside the repository: %v %v", err, res)
	}
	// The branch was never synced, so by file: New and helper changed, and
	// api.Serve depends on New.
	if !strings.HasPrefix(out.Notice, "UNTRUSTED DATA") || out.Result.PR.Status != "READY" && out.Result.PR.Status != "STALE" || out.Result.PR.ImpactError != "" ||
		im.Mode != "files" || im.Changed != 2 || im.Dependents != 1 || im.Unmatched != 1 {
		t.Fatalf("pr_impact result: %s", text)
	}

	// With diagram: the branch is not synced, so the server cannot draw it
	// and the result says how to draw it locally.
	type archOut struct {
		Result struct {
			PR struct {
				ArchitectureError string `json:"architecture_error"`
				Architecture      *struct {
					Counts struct {
						Added int `json:"modules_added"`
					} `json:"counts"`
					Diagram string `json:"diagram"`
				} `json:"architecture"`
			} `json:"pull_request"`
		} `json:"result"`
	}
	arch := func() archOut {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "pr_impact", Arguments: map[string]any{"number": 7, "diagram": true}})
		if err != nil || res.IsError {
			t.Fatalf("pr_impact with diagram: %v %v", err, res)
		}
		var a archOut
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	if a := arch(); a.Result.PR.Architecture != nil ||
		!strings.Contains(a.Result.PR.ArchitectureError, "codeboard client diagram --base origin/master --rev origin/faster-cart") {
		t.Fatalf("unsynced branch: %+v", a.Result.PR)
	}
	// Synced, the branch adds package promo, which imports cart.
	wt, err := g.repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName("faster-cart"), Create: true}); err != nil {
		t.Fatal(err)
	}
	g.write("promo/promo.go", "package promo\n\nimport \"example.com/shop/cart\"\n\nfunc Deal() int { return cart.New() }\n")
	g.commit("promo")
	mustSync(t, e.syncer(t, g, t.TempDir()), "ingested")
	a := arch().Result.PR
	if a.Architecture == nil || a.Architecture.Counts.Added == 0 || !strings.Contains(a.Architecture.Diagram, "flowchart LR") ||
		!strings.Contains(a.Architecture.Diagram, "promo") {
		t.Fatalf("synced branch: %+v, error %q", a.Architecture, a.ArchitectureError)
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("proxy: %v", err)
	}
}

// TestClientForcedSync: force re-sends a commit the server already has,
// from this machine or a fresh one, but still never overwrites a newer
// graph; codeboard_sync runs it, for this worktree or another local
// repository, through the proxy.
func TestClientForcedSync(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx := context.Background()
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return 1 }\n")
	c1 := g.commit("first")
	a := e.syncer(t, g, t.TempDir())
	mustSync(t, a, "ingested")
	mustSync(t, a, "up_to_date")

	force := func(s *client.Syncer, want string) client.Outcome {
		t.Helper()
		out, err := s.SyncWith(ctx, client.SyncOptions{Force: true})
		if err != nil || out.Action != want {
			t.Fatalf("forced sync: %+v %v, want %s", out, err, want)
		}
		return out
	}
	if out := force(a, "ingested"); !out.Full || out.Commit != c1 || out.Result.FilesChanged == 0 {
		t.Fatalf("forced sync on the machine that ingested it: %+v %+v", out, out.Result)
	}
	// A fresh machine forcing does not adopt the server's graph.
	if out := force(e.syncer(t, g, t.TempDir()), "ingested"); !out.Full {
		t.Fatalf("forced sync from a fresh machine: %+v", out)
	}
	// Still behind a newer graph: skipped.
	g.write("cart/more.go", "package cart\n\nfunc More() {}\n")
	c2 := g.commit("more")
	mustSync(t, a, "ingested")
	g.reset(c1)
	force(e.syncer(t, g, t.TempDir()), "skipped")
	if !slices.Contains(e.graphKeys(t), "cart::More") {
		t.Fatal("a forced stale sync overwrote a newer graph")
	}
	g.reset(c2)

	// Through the proxy.
	other := newGitRepo(t)
	other.write("basket/basket.go", "package basket\n\nfunc Fill() {}\n")
	other.commit("basket")
	stateDir := t.TempDir()
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	serverT, clientT := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- client.ServeMCP(pctx, client.ProxyOptions{Server: e.url, Token: e.writer, Version: "test", Syncer: a,
			RepoRoot: g.dir, Transport: serverT,
			OpenSyncer: func(dir, scope, repo string) (*client.Syncer, error) {
				r, err := client.OpenRepo(dir)
				if err != nil {
					return nil, err
				}
				return &client.Syncer{Repo: r, Store: client.StateStore{Dir: stateDir}, Scope: "acme/platform/payments",
					RepoName: repo, API: &client.API{Base: e.url, Token: e.writer, UserAgent: "codeboard-client/test"}}, nil
			}})
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "0"}, nil).Connect(pctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	call := func(args map[string]any) (client.SyncReport, bool) {
		t.Helper()
		res, err := cs.CallTool(pctx, &mcp.CallToolParams{Name: "codeboard_sync", Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		var rep client.SyncReport
		_ = json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &rep)
		return rep, res.IsError
	}
	if rep, isErr := call(map[string]any{}); isErr || rep.Outcome.Action != "up_to_date" || rep.Repo != "shop" {
		t.Fatalf("codeboard_sync of this worktree: %+v", rep)
	}
	if rep, isErr := call(map[string]any{"force": true}); isErr || rep.Outcome.Action != "ingested" || !rep.Outcome.Full {
		t.Fatalf("forced codeboard_sync of this worktree: %+v", rep)
	}
	rep, isErr := call(map[string]any{"path": other.dir, "repo": "basket"})
	if isErr || rep.Outcome.Action != "ingested" || rep.Repo != "basket" || rep.Outcome.Ref != "master" {
		t.Fatalf("codeboard_sync of another repository: %+v", rep)
	}
	var n int
	if err := e.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_nodes n JOIN code_graphs g ON g.id = n.graph_id
		JOIN code_repos r ON r.id = g.repo_id WHERE r.name = 'basket' AND n.key = 'basket::Fill'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("basket graph: %d %v", n, err)
	}
	if rep, isErr := call(map[string]any{"path": t.TempDir()}); !isErr {
		t.Fatalf("codeboard_sync outside a repository: %+v", rep)
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("proxy: %v", err)
	}
}
