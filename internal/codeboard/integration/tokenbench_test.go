package integration

// Tier 1 of the token benchmark (docs/decisions/token-benchmark.md): for
// each question, the tokens of what a fixed Codeboard tool sequence returns
// against the tokens of the whole files holding the gold anchors, and
// whether the Codeboard material reaches each anchor. No agent runs. It
// syncs this repository at the question set's pinned commit into a test
// server, so it is slow, and runs only when asked:
//
//	CODEBOARD_TOKENBENCH=../research/tokenbench/codeboard/questions.json \
//	  TEST_DATABASE_URL=... go test -count=1 -v -run TestTokenBenchTier1 ./integration/
//
// Tokens come from the Messages API count_tokens endpoint when credentials
// are available (ANTHROPIC_API_KEY or an `ant auth login` profile, and
// CODEBOARD_TOKENBENCH_COUNT=api), cached by content hash in
// research/tokenbench/token-cache.json so reruns cost nothing; otherwise
// they are estimated at four bytes a token and the results say so.
// CODEBOARD_TOKENBENCH_OUT names a file for the JSON results.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/client"
)

// benchModel is the model whose tokenizer counts (the design's model).
const benchModel = "claude-opus-5-5"

type benchSet struct {
	Corpus    string          `json:"corpus"`
	Commit    string          `json:"commit"`
	Questions []benchQuestion `json:"questions"`
}

type benchQuestion struct {
	ID       string   `json:"id"`
	Category string   `json:"category"`
	Split    string   `json:"split"`
	Question string   `json:"question"`
	Facts    []string `json:"facts"`
	Anchors  []string `json:"anchors"`
	Negative bool     `json:"negative,omitempty"`
}

// benchAnchor is path:start-end.
type benchAnchor struct {
	Path       string
	Start, End int
}

func parseAnchor(s string) (benchAnchor, error) {
	p, r, ok := strings.Cut(s, ":")
	a, b, ok2 := strings.Cut(r, "-")
	start, err1 := strconv.Atoi(a)
	end, err2 := strconv.Atoi(b)
	if !ok || !ok2 || err1 != nil || err2 != nil || start < 1 || end < start {
		return benchAnchor{}, fmt.Errorf("anchor %q: want path:start-end", s)
	}
	return benchAnchor{p, start, end}, nil
}

// tier1Result is one question's measurement.
type tier1Result struct {
	ID       string `json:"id"`
	Category string `json:"category"`
	Split    string `json:"split"`
	// Codeboard is the tool sequence's output, Baseline the whole anchor
	// files, in tokens.
	Codeboard int `json:"codeboard_tokens"`
	Baseline  int `json:"baseline_tokens"`
	// AnchorsHit and Anchors: how many gold anchors the Codeboard material
	// reaches. Without it a small token count means nothing.
	AnchorsHit int      `json:"anchors_hit"`
	Anchors    int      `json:"anchors"`
	Missed     []string `json:"missed,omitempty"`
	TopHit     string   `json:"top_hit"`
	Calls      []string `json:"calls"`
}

type tier1Report struct {
	Corpus string `json:"corpus"`
	Commit string `json:"commit"`
	Model  string `json:"model"`
	// Counting is "count_tokens" or "estimate (4 bytes a token)".
	Counting string `json:"counting"`
	// Sequence is the fixed tool sequence every question gets.
	Sequence string `json:"sequence"`
	// Semantic is false: the test server has no embeddings, so graph_query
	// ranks by names only, unlike a deployment with them.
	Semantic     bool          `json:"semantic"`
	CorpusTokens int           `json:"corpus_tokens_estimate"`
	Results      []tier1Result `json:"results"`
}

func TestTokenBenchTier1(t *testing.T) {
	qpath := os.Getenv("CODEBOARD_TOKENBENCH")
	if qpath == "" {
		t.Skip("set CODEBOARD_TOKENBENCH to a question set (research/tokenbench/<corpus>/questions.json)")
	}
	raw, err := os.ReadFile(qpath)
	if err != nil {
		t.Fatal(err)
	}
	var set benchSet
	if err := json.Unmarshal(raw, &set); err != nil {
		t.Fatal(err)
	}
	if set.Corpus != "codeboard" {
		t.Fatalf("corpus %q: only this repository (codeboard) is wired up", set.Corpus)
	}
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	counter := newTokenCounter(t, filepath.Join(root, "research", "tokenbench", "token-cache.json"))

	// This repository at the pinned commit, on a branch (detached HEADs are
	// not synced), with only committed files.
	// The .git directory is copied rather than cloned: go-git's local
	// transport would run git-upload-pack, which this repository never
	// does. History comes along, for change frequency and co-change.
	dir := t.TempDir()
	if err := os.CopyFS(filepath.Join(dir, ".git"), os.DirFS(filepath.Join(root, ".git"))); err != nil {
		t.Fatal(err)
	}
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Checkout(&git.CheckoutOptions{Hash: plumbing.NewHash(set.Commit), Branch: plumbing.NewBranchReferenceName("tokenbench"),
		Create: true, Force: true}); err != nil {
		t.Fatalf("check out %s: %v", set.Commit, err)
	}

	e := newGraphEnv(t, 0)
	crepo, err := client.OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &client.Syncer{Repo: crepo, Store: client.StateStore{Dir: t.TempDir()}, Scope: "acme/platform/payments", RepoName: "shop",
		API: &client.API{Base: e.url, Token: e.writer, UserAgent: "codeboard-client/tokenbench"}}
	s.Source = client.LoadSourceOptions(dir)
	if out := mustSync(t, s, "ingested"); out.Commit != set.Commit {
		t.Fatalf("synced %s, want %s", out.Commit, set.Commit)
	}
	env := &mcpEnv{url: e.url + "/mcp", tr: e.tree}
	cs, err := env.connect(t, e.writer, "")
	if err != nil {
		t.Fatal(err)
	}
	callText := func(name string, args map[string]any) string {
		t.Helper()
		args["scope"], args["repo"] = "acme/platform/payments", "shop"
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}

	rep := tier1Report{Corpus: set.Corpus, Commit: set.Commit, Model: benchModel, Counting: counter.method(),
		Sequence: "graph_query {query: question} (default budget), then graph_source on its first node that is not a package or module"}
	rep.CorpusTokens = corpusEstimate(t, dir)
	// CODEBOARD_TOKENBENCH_SPLIT=dev measures one half only, so that
	// ranking work can be tuned on dev without looking at held-out.
	split := os.Getenv("CODEBOARD_TOKENBENCH_SPLIT")
	dump := os.Getenv("CODEBOARD_TOKENBENCH_DUMP") // a directory for the raw results
	for _, q := range set.Questions {
		if split != "" && q.Split != split {
			continue
		}
		var anchors []benchAnchor
		files := map[string]bool{}
		for _, s := range q.Anchors {
			a, err := parseAnchor(s)
			if err != nil {
				t.Fatalf("%s: %v", q.ID, err)
			}
			anchors = append(anchors, a)
			files[a.Path] = true
		}
		// The fixed sequence: the same for every question, so it cannot
		// be tuned to the answer.
		query := callText("graph_query", map[string]any{"query": q.Question})
		material := []string{query}
		calls := []string{"graph_query"}
		top := topNode(query)
		if top != "" {
			material = append(material, callText("graph_source", map[string]any{"node": top}))
			calls = append(calls, "graph_source "+top)
		}
		if dump != "" {
			if err := os.WriteFile(filepath.Join(dump, q.ID+".txt"), []byte(strings.Join(material, "\n\n")), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		r := tier1Result{ID: q.ID, Category: q.Category, Split: q.Split, Anchors: len(anchors), TopHit: top, Calls: calls,
			Codeboard: counter.count(ctx, strings.Join(material, "\n"))}
		for _, a := range anchors {
			if reaches(material, a) {
				r.AnchorsHit++
			} else {
				r.Missed = append(r.Missed, fmt.Sprintf("%s:%d-%d", a.Path, a.Start, a.End))
			}
		}
		var whole []string
		for _, p := range slices.Sorted(mapsKeys(files)) {
			b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
			if err != nil {
				t.Fatalf("%s: anchor file %s: %v", q.ID, p, err)
			}
			whole = append(whole, string(b))
		}
		r.Baseline = counter.count(ctx, strings.Join(whole, "\n"))
		rep.Results = append(rep.Results, r)
	}
	counter.save(t)

	t.Logf("tokens counted by %s; graph_query without embeddings; corpus about %d tokens", rep.Counting, rep.CorpusTokens)
	t.Logf("%-6s %-15s %-7s %10s %10s %8s  %s", "id", "category", "split", "codeboard", "files", "anchors", "top hit")
	for _, r := range rep.Results {
		t.Logf("%-6s %-15s %-7s %10d %10d %4d/%-3d  %s", r.ID, r.Category, r.Split, r.Codeboard, r.Baseline, r.AnchorsHit, r.Anchors, r.TopHit)
	}
	if out := os.Getenv("CODEBOARD_TOKENBENCH_OUT"); out != "" {
		b, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(out, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func mapsKeys(m map[string]bool) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// nodeLine is a graph_query text line: key [kind] path:line ...
var nodeLine = regexp.MustCompile(`(?m)^(\S+) \[([a-z_]+)\] (\S+):(\d+)`)

// topNode is the first node graph_query lists, best first, that
// graph_source can return: not a package or module, which span files.
// (The pilot's first run took the very first node; graph_source refused
// it in half the questions.)
func topNode(queryJSON string) string {
	var out struct {
		Result struct {
			Text string `json:"text"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(queryJSON), &out) != nil {
		return ""
	}
	for _, m := range nodeLine.FindAllStringSubmatch(out.Result.Text, -1) {
		if m[2] != "package" && m[2] != "module" {
			return m[1]
		}
	}
	return ""
}

// reaches reports whether the material points into anchor a: a node line
// of graph_query at a line inside it, or a graph_source span overlapping
// it.
func reaches(material []string, a benchAnchor) bool {
	for _, m := range material {
		var q struct {
			Result struct {
				Text string `json:"text"`
			} `json:"result"`
			Source struct {
				File      string `json:"file"`
				StartLine int    `json:"start_line"`
				EndLine   int    `json:"end_line"`
			} `json:"source"`
		}
		if json.Unmarshal([]byte(m), &q) != nil {
			continue
		}
		if s := q.Source; s.File == a.Path && s.StartLine <= a.End && s.EndLine >= a.Start {
			return true
		}
		for _, n := range nodeLine.FindAllStringSubmatch(q.Result.Text, -1) {
			if line, _ := strconv.Atoi(n[4]); n[3] == a.Path && line >= a.Start && line <= a.End {
				return true
			}
		}
	}
	return false
}

// corpusEstimate is the committed tree's text at four bytes a token: the
// context-stuffing upper bound, too large to count exactly in one request.
// Files with a NUL byte (WebAssembly, gzip) are not text and are left out.
func corpusEstimate(t *testing.T, dir string) int {
	t.Helper()
	var n int
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if b, err := os.ReadFile(p); err == nil && !bytes.Contains(b, []byte{0}) {
			n += len(b)
		}
		return nil
	})
	return n / 4
}

// tokenCounter counts with count_tokens, cached by content hash, or
// estimates.
type tokenCounter struct {
	t      *testing.T
	api    *anthropic.Client
	path   string
	mu     sync.Mutex
	cache  map[string]int
	misses int
}

func newTokenCounter(t *testing.T, cachePath string) *tokenCounter {
	c := &tokenCounter{t: t, path: cachePath, cache: map[string]int{}}
	if b, err := os.ReadFile(cachePath); err == nil {
		_ = json.Unmarshal(b, &c.cache)
	}
	if os.Getenv("CODEBOARD_TOKENBENCH_COUNT") == "api" {
		cl := anthropic.NewClient() // ANTHROPIC_API_KEY, or the `ant auth login` profile
		c.api = &cl
	}
	return c
}

func (c *tokenCounter) method() string {
	if c.api != nil {
		return "count_tokens (" + benchModel + ")"
	}
	return "estimate (4 bytes a token)"
}

func (c *tokenCounter) count(ctx context.Context, text string) int {
	if c.api == nil {
		return (len(text) + 3) / 4
	}
	sum := sha256.Sum256([]byte(benchModel + "\x00" + text))
	key := hex.EncodeToString(sum[:])
	c.mu.Lock()
	n, ok := c.cache[key]
	c.mu.Unlock()
	if ok {
		return n
	}
	res, err := c.api.Messages.CountTokens(ctx, anthropic.MessageCountTokensParams{
		Model:    benchModel,
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(text))},
	})
	if err != nil {
		c.t.Fatalf("count_tokens: %v", err)
	}
	c.mu.Lock()
	c.cache[key] = int(res.InputTokens)
	c.misses++
	c.mu.Unlock()
	return int(res.InputTokens)
}

// save writes the cache back when count_tokens added to it.
func (c *tokenCounter) save(t *testing.T) {
	if c.misses == 0 {
		return
	}
	b, _ := json.MarshalIndent(c.cache, "", " ")
	if err := os.WriteFile(c.path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
