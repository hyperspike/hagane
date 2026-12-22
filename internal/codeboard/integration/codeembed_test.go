package integration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"net/http/httptest"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
	"github.com/hyperspike/hagane/internal/codeboard/jobs"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/server"
)

// countingProvider records how many texts were embedded.
type countingProvider struct {
	embeddings.EmbeddingProvider
	mu    sync.Mutex
	texts int
}

func (c *countingProvider) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	c.mu.Lock()
	c.texts += len(texts)
	c.mu.Unlock()
	return c.EmbeddingProvider.Embed(ctx, texts)
}

func (c *countingProvider) take() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.texts
	c.texts = 0
	return n
}

func documented(path, name, summary string) codegraph.File {
	return codegraph.File{Path: path, Language: "go", Nodes: []codegraph.Node{
		{Key: path, Kind: "file", Name: path},
		{Key: path + "::" + name, Kind: "function", Name: name, QualifiedName: "pkg." + name,
			Signature: "func " + name + "()", Summary: summary},
	}}
}

func semanticRepo() []codegraph.File {
	return []codegraph.File{
		documented("ratelimit.go", "Allow", "Allow reports whether a request fits within the token bucket rate limit of its principal."),
		documented("vocab.go", "LoadVocab", "LoadVocab reads a WordPiece vocabulary file, one token per line."),
		documented("retry.go", "Backoff", "Backoff returns the exponential retry delay with jitter."),
	}
}

// drainCode runs code embedding jobs as the worker role until none are ready.
func (f *graphFixture) drainCode(t *testing.T, ix *embeddings.CodeIndexer) int {
	t.Helper()
	w := ix.Worker(jobs.Config{Name: "code"})
	total := 0
	for {
		n, err := w.RunOnce(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return total
		}
		total += n
	}
}

func (f *graphFixture) codeIndexer(t *testing.T, p embeddings.EmbeddingProvider) *embeddings.CodeIndexer {
	t.Helper()
	ix, err := embeddings.NewCodeIndexer(context.Background(), f.db.Worker, p)
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

func (f *graphFixture) codeEmbeddings(t *testing.T, graph uuid.UUID, model string) int {
	t.Helper()
	var n int
	if err := f.db.Admin.QueryRow(context.Background(),
		`SELECT count(*) FROM code_node_embeddings WHERE graph_id = $1 AND model = $2`, graph, model).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *graphFixture) jobStatus(t *testing.T) map[string]int {
	t.Helper()
	rows, err := f.db.Admin.Query(context.Background(), `SELECT status, count(*) FROM jobs WHERE kind = 'embed_code' GROUP BY status`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			t.Fatal(err)
		}
		out[s] = n
	}
	return out
}

func TestCodeEmbeddingsFollowIngests(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	counter := &countingProvider{EmbeddingProvider: f.embedder}
	f.graphs.Semantic = codegraph.Semantic{Provider: f.embedder, MinSimilarity: fakeMinSimilarity}
	ix := f.codeIndexer(t, counter)
	ref := codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "payments-api", Ref: "main"}

	res := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: semanticRepo()})
	// Before the worker runs, nothing matches and the gap is reported.
	_, got, meta, err := f.graphs.SearchNodes(ctx, f.writer, ref, "token bucket rate limit", nil, 5)
	if err != nil || len(got) != 0 || meta.Pending != 3 || meta.Model != "nomic-embed-text" {
		t.Fatalf("before embedding: %v %+v %v", matchKeys(got), meta, err)
	}

	if jobs := f.drainCode(t, ix); jobs != 1 {
		t.Fatalf("first ingest ran %d embed_code jobs, want 1", jobs)
	}
	if n := counter.take(); n != 3 {
		t.Fatalf("embedded %d texts, want the 3 non-file nodes", n)
	}
	if n := f.codeEmbeddings(t, res.GraphID, "nomic-embed-text"); n != 3 {
		t.Fatalf("%d embeddings stored, want 3", n)
	}
	f.db.Guard.Reset()
	for query, want := range map[string]string{
		"token bucket rate limit for a request": "ratelimit.go::Allow",
		"read the vocabulary file":              "vocab.go::LoadVocab",
		"exponential retry delay":               "retry.go::Backoff",
	} {
		_, got, meta, err := f.graphs.SearchNodes(ctx, f.writer, ref, query, nil, 5)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 0 || got[0].Key != want || got[0].Similarity == nil || meta.Pending != 0 {
			t.Errorf("%q: %v (meta %+v), want %s first", query, matchKeys(got), meta, want)
		}
	}
	if n := f.db.Guard.Violations(); n != 0 {
		t.Fatalf("semantic search ran %d statements outside a transaction", n)
	}
	if _, got, _, _ := f.graphs.SearchNodes(ctx, f.writer, ref, "token bucket rate limit", []string{"method"}, 5); len(got) != 0 {
		t.Errorf("kind filter: got %v, want none (all nodes are functions)", matchKeys(got))
	}

	// Names: the query's words are matched against names too, and fused
	// with the vector matches. Agreement ranks first, file nodes stay out.
	_, got, _, err = f.graphs.SearchNodesOpts(ctx, f.writer, ref, codegraph.SearchOptions{Query: "exponential retry delay in Backoff", Limit: 5, Names: true})
	if err != nil || len(got) == 0 || got[0].Key != "retry.go::Backoff" || got[0].Similarity == nil {
		t.Fatalf("names: %v, %v; want retry.go::Backoff first, with its similarity", matchKeys(got), err)
	}
	for _, n := range got {
		if n.Kind == "file" {
			t.Errorf("names listed file %s", n.Key)
		}
	}
	if _, got, _, _ := f.graphs.SearchNodesOpts(ctx, f.writer, ref, codegraph.SearchOptions{Query: "LoadVocab", Limit: 5, Names: true, Kinds: []string{"method"}}); len(got) != 0 {
		t.Errorf("names kind filter: got %v, want none", matchKeys(got))
	}
	// With no vector match above the floor, a name match still comes back,
	// without a similarity.
	f.graphs.Semantic.MinSimilarity = 1.01
	_, got, _, err = f.graphs.SearchNodesOpts(ctx, f.writer, ref, codegraph.SearchOptions{Query: "LoadVocab", Limit: 5, Names: true})
	f.graphs.Semantic.MinSimilarity = fakeMinSimilarity
	if err != nil || len(got) != 1 || got[0].Key != "vocab.go::LoadVocab" || got[0].Similarity != nil {
		t.Fatalf("name-only: %v, %v", matchKeys(got), err)
	}

	// An incremental ingest re-embeds only the node whose text changed.
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Files: []codegraph.File{
		documented("vocab.go", "LoadVocab", "LoadVocab parses a BERT vocabulary into token ids."),
		documented("retry.go", "Backoff", "Backoff returns the exponential retry delay with jitter."),
	}})
	f.drainCode(t, ix)
	if n := counter.take(); n != 1 {
		t.Fatalf("incremental ingest embedded %d texts, want 1 (only LoadVocab changed)", n)
	}
	if _, got, _, _ := f.graphs.SearchNodes(ctx, f.writer, ref, "parses BERT token ids", nil, 1); len(got) != 1 || got[0].Key != "vocab.go::LoadVocab" {
		t.Errorf("changed summary not searchable: %v", matchKeys(got))
	}

	// Removing a file removes its vectors with its nodes.
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c3, BaseCommit: c2, Removed: []string{"retry.go"}})
	if n := f.codeEmbeddings(t, res.GraphID, "nomic-embed-text"); n != 2 {
		t.Fatalf("%d embeddings after removing retry.go, want 2", n)
	}
	f.drainCode(t, ix)
	if n := counter.take(); n != 0 {
		t.Errorf("removal embedded %d texts, want 0", n)
	}
	if st := f.jobStatus(t); st["succeeded"] != 3 || len(st) != 1 {
		t.Errorf("embed_code jobs = %v, want 3 succeeded", st)
	}
}

func TestCodeEmbeddingBudgetContinues(t *testing.T) {
	f := newGraphFixture(t)
	ix := f.codeIndexer(t, f.embedder)
	ix.Budget = 10
	var files []codegraph.File
	for i := range 25 {
		files = append(files, documented(fmt.Sprintf("f%02d.go", i), fmt.Sprintf("Func%02d", i), "does a thing"))
	}
	res := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: files})
	if jobs := f.drainCode(t, ix); jobs != 3 {
		t.Fatalf("ran %d jobs for 25 nodes at a budget of 10, want 3 (two continuations)", jobs)
	}
	if n := f.codeEmbeddings(t, res.GraphID, "nomic-embed-text"); n != 25 {
		t.Fatalf("%d embeddings, want 25", n)
	}
}

func TestCodeEmbeddingBackfillForNewModel(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	res := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: semanticRepo()})

	// The migration built the code index for the model registered then;
	// add-model builds one for a later model, under the same naming rule.
	other := embeddings.NewFake("other-model", 16)
	if err := embeddings.AddModel(ctx, f.db.Admin, other.Model(), false); err != nil {
		t.Fatal(err)
	}
	for _, m := range []embeddings.Model{f.embedder.Model(), other.Model()} {
		var ok bool
		if err := f.db.Admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_class WHERE relname = $1)`, m.CodeIndexName()).Scan(&ok); err != nil || !ok {
			t.Errorf("code index %s for %s missing (%v)", m.CodeIndexName(), m.Name, err)
		}
	}

	ix := f.codeIndexer(t, other)
	if n, err := ix.Backfill(ctx); err != nil || n != 1 {
		t.Fatalf("backfill enqueued %d jobs (%v), want 1", n, err)
	}
	if n, _ := ix.Backfill(ctx); n != 0 {
		t.Errorf("second backfill enqueued %d jobs, want 0", n)
	}
	f.drainCode(t, ix)
	if n := f.codeEmbeddings(t, res.GraphID, "other-model"); n != 3 {
		t.Fatalf("%d other-model embeddings, want 3", n)
	}
	// The default model's ingest job is untouched by the other worker.
	if n := f.codeEmbeddings(t, res.GraphID, "nomic-embed-text"); n != 0 {
		t.Errorf("other-model worker wrote %d nomic embeddings", n)
	}
}

func TestSemanticSearchUnavailable(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: semanticRepo()})
	ref := codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "payments-api", Ref: "main"}
	if _, _, _, err := f.graphs.SearchNodes(ctx, f.writer, ref, "rate limit", nil, 5); !errors.Is(err, codegraph.ErrSemanticUnavailable) {
		t.Fatalf("without a provider: %v", err)
	}
	failing := embeddings.NewFake("nomic-embed-text", 768)
	failing.SetFailure(errors.New("connection refused to ollama.internal:11434"))
	f.graphs.Semantic = codegraph.Semantic{Provider: failing}
	_, _, _, err := f.graphs.SearchNodes(ctx, f.writer, ref, "rate limit", nil, 5)
	if !errors.Is(err, codegraph.ErrSemanticUnavailable) {
		t.Fatalf("failing provider: %v", err)
	}
	if strings.Contains(err.Error(), "ollama.internal") {
		t.Errorf("error leaks the provider detail: %v", err)
	}
}

// TestGraphSearchMCPTool drives graph_search through /mcp after the worker
// has embedded an ingest.
func TestGraphSearchMCPTool(t *testing.T) {
	ctx := context.Background()
	tr := newTree(t)
	h := server.New(server.Options{Pool: tr.pool, Search: tr.search, DisablePortal: true, RatePerSecond: -1,
		DefaultScope: "acme/platform/payments",
		CodeSearch:   codegraph.Semantic{Provider: tr.embedder, MinSimilarity: fakeMinSimilarity}})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	writer := tr.member(t, "Payments writer", "acme/platform/payments", memory.RoleWriter, false)
	f := &graphFixture{tree: tr, graphs: codegraph.NewService(tr.pool, tr.svc), writer: writer}
	f.ingest(t, writer, codegraph.IngestInput{Commit: c1, Full: true, Files: semanticRepo()})
	f.drainCode(t, f.codeIndexer(t, tr.embedder))

	tok, err := auth.NewPATs(tr.db.Admin).Issue(ctx, writer.ID, "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := (&mcpEnv{url: srv.URL + "/mcp", tr: tr}).connect(t, tok.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	out, isErr := call(t, cs, "graph_search", map[string]any{"query": "token bucket rate limit", "limit": 2})
	if isErr {
		t.Fatalf("graph_search: %v", out)
	}
	nodes, _ := out["nodes"].([]any)
	if len(nodes) == 0 || nodes[0].(map[string]any)["key"] != "ratelimit.go::Allow" {
		t.Fatalf("graph_search nodes = %v", out["nodes"])
	}
	if sim, _ := nodes[0].(map[string]any)["similarity"].(float64); sim <= 0 || sim > 1 {
		t.Errorf("similarity %v outside (0, 1]", sim)
	}
	meta, _ := out["meta"].(map[string]any)
	if meta["model"] != "nomic-embed-text" || meta["pending_embeddings"] != float64(0) {
		t.Errorf("meta = %v", meta)
	}
	if n, _ := out["notice"].(string); !strings.HasPrefix(n, "UNTRUSTED DATA") {
		t.Errorf("result lacks the untrusted-data notice: %v", out["notice"])
	}
}

// TestCodeGraphSimilarityEdges: the graph worker joins declarations whose
// embeddings are close with semantically_similar_to edges, leaving out
// same-file pairs, tests and generated code; ingest keeps the edges until
// their nodes go, and structure analytics ignore them.
func TestCodeGraphSimilarityEdges(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	const doc = "Parse reads a comma separated ledger export, validates every column and returns the posted entries."
	withAttrs := func(file codegraph.File, attrs map[string]any) codegraph.File {
		for i := range file.Nodes {
			file.Nodes[i].Attrs = attrs
		}
		return file
	}
	files := []codegraph.File{
		documented("a.go", "ParseLedger", doc),
		documented("b.go", "ReadLedger", doc),
		withAttrs(documented("a_test.go", "TestParse", doc), map[string]any{"test": true}),
		withAttrs(documented("gen.go", "GenParse", doc), map[string]any{"generated": true}),
		documented("z.go", "Zebra", "Zebra paints stripes on a canvas in alternating colours."),
	}
	res := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: files})
	f.drainCode(t, f.codeIndexer(t, f.embedder))

	m := codegraph.NewMaintainer(f.db.Graph)
	m.Similarity = &codegraph.Similarity{Model: f.embedder.Model().Name, Threshold: 0.8, Quiet: time.Nanosecond}
	pass, err := m.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pass.Similarity.Graphs != 1 || pass.Similarity.Added != 1 {
		t.Fatalf("first pass: %+v", pass.Similarity)
	}
	similar := func() []string {
		var out []string
		for _, e := range f.edges(t, f.writer, res.GraphID) {
			if strings.Contains(e, "-semantically_similar_to->") {
				out = append(out, e)
			}
		}
		return out
	}
	if got := similar(); len(got) != 1 || got[0] != "a.go::ParseLedger -semantically_similar_to-> b.go::ReadLedger" {
		t.Fatalf("similar edges: %v", got)
	}
	// Nothing changed: the next pass does nothing.
	if pass, err = m.RunOnce(ctx); err != nil || pass.Similarity.Graphs != 0 {
		t.Fatalf("idle pass: %+v, %v", pass.Similarity, err)
	}
	// Re-extracting b.go with the same declarations keeps the edge.
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Files: []codegraph.File{documented("b.go", "ReadLedger", doc)}})
	if got := similar(); len(got) != 1 {
		t.Fatalf("after re-ingesting b.go: %v", got)
	}
	// Degrees, recomputed now that the edge exists, measure structure:
	// ParseLedger has no other edge.
	if _, err := m.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var degree int
	if err := f.db.Admin.QueryRow(ctx, `SELECT degree FROM code_nodes WHERE graph_id = $1 AND key = 'a.go::ParseLedger'`,
		res.GraphID).Scan(&degree); err != nil || degree != 0 {
		t.Fatalf("degree %d, %v", degree, err)
	}
	// ...and the change log does not record the worker's edges.
	if d, err := f.graphs.History(ctx, f.writer, codegraph.GraphRef{Scope: "acme/platform/payments"}, c1, 0); err != nil ||
		d.Edges != (codegraph.EdgeCounts{}) {
		t.Fatalf("history: %+v, %v", d.Edges, err)
	}
	// Removing b.go removes its node and the edge with it.
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c3, BaseCommit: c2, Removed: []string{"b.go"}})
	if got := similar(); len(got) != 0 {
		t.Fatalf("after removing b.go: %v", got)
	}
	// Clients cannot send the kind.
	bad := documented("y.go", "Y", "y")
	bad.Edges = []codegraph.Edge{{Src: "y.go::Y", Dst: "a.go::ParseLedger", Kind: codegraph.SimilarKind,
		Provenance: codegraph.ProvenanceInferred, Confidence: 90}}
	var invalid *memory.ValidationError
	if _, err := f.graphs.Ingest(ctx, f.writer, codegraph.IngestInput{Scope: "acme/platform/payments", Repo: "payments-api",
		Ref: "main", Extractor: "codeboard/1", Commit: c4, BaseCommit: c3, Files: []codegraph.File{bad}}); !errors.As(err, &invalid) {
		t.Fatalf("client similarity edge: %v", err)
	}
}

// TestCodeSearchRanksDocumentsBelowCode: graph_search ranks Markdown,
// HTML and CSS nodes below code of similar meaning unless asked not to;
// reported similarities are the raw cosines.
func TestCodeSearchRanksDocumentsBelowCode(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	f.graphs.Semantic = codegraph.Semantic{Provider: f.embedder, MinSimilarity: fakeMinSimilarity}
	doc := codegraph.File{Path: "docs/limits.md", Language: "markdown", Nodes: []codegraph.Node{
		{Key: "docs/limits.md", Kind: "file", Name: "limits.md"},
		{Key: "docs/limits.md::rate-limits", Kind: "section", Name: "Rate limits",
			Summary: "Allow reports whether a request fits within the token bucket rate limit of its principal, per replica and scope."},
	}}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: append(semanticRepo(), doc)})
	f.drainCode(t, f.codeIndexer(t, f.embedder))
	ref := codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "payments-api", Ref: "main"}
	search := func(includeDocs bool) []codegraph.NodeView {
		_, got, _, err := f.graphs.SearchNodesOpts(ctx, f.writer, ref, codegraph.SearchOptions{
			Query: "whether a request fits the token bucket rate limit of its principal", Limit: 2, IncludeDocs: includeDocs})
		if err != nil || len(got) != 2 {
			t.Fatalf("search: %v %v", matchKeys(got), err)
		}
		return got
	}
	with := search(true)
	if with[0].Key != "docs/limits.md::rate-limits" || *with[0].Similarity <= *with[1].Similarity {
		t.Fatalf("with documents ranked like code, the closer section should lead: %v %v %v", matchKeys(with), *with[0].Similarity, *with[1].Similarity)
	}
	without := search(false)
	if without[0].Key != "ratelimit.go::Allow" || without[1].Key != "docs/limits.md::rate-limits" {
		t.Fatalf("by default code should lead: %v", matchKeys(without))
	}
	if *without[1].Similarity != *with[0].Similarity {
		t.Errorf("reported similarity changed: %v vs %v", *without[1].Similarity, *with[0].Similarity)
	}
}
