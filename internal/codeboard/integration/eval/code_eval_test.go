package eval

// Semantic code search evaluation (graph_search) on this repository's own
// code graph, extracted live. It backs docs/decisions/code-embeddings.md and
// runs only when configured:
//
//	CODEBOARD_EVAL_CODE_MODELS=nomic-embed-text CODEBOARD_OLLAMA_URL=... \
//	  go test -count=1 -v -run TestCodeSearchEval ./integration/eval/
//
// bge-small-en-v1.5 runs in-process with -tags onnx and CODEBOARD_ONNX_*
// (see eval_test.go). The labels name symbols of this repository; a label
// that no longer exists is reported, not silently dropped.

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/jobs"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

type codeQuery struct {
	Query    string
	Relevant []string
}

// Paraphrases of what a symbol does, avoiding its name where possible.
var codeQueries = []codeQuery{
	{"token bucket that decides whether a request is allowed", []string{"internal/ratelimit::Limiter.Allow", "internal/ratelimit::Limiter"}},
	{"read a BERT vocabulary file for tokenization", []string{"internal/embeddings::LoadWordPiece", "internal/embeddings::ReadWordPiece", "internal/embeddings::WordPiece"}},
	{"scan text for leaked credentials and API keys", []string{"internal/secrets::Scan", "internal/memory::Service.SecretScan"}},
	{"delay before retrying a failed background job", []string{"internal/jobs::Backoff"}},
	{"release jobs whose worker lease expired", []string{"internal/jobs::Worker.Reap"}},
	{"apply a commit's extracted code graph to a branch", []string{"internal/codegraph::Service.Ingest"}},
	{"shortest chain of edges between two symbols", []string{"internal/codegraph::Service.ShortestPath"}},
	{"find symbols despite typos in their name", []string{"internal/codegraph::Service.FuzzyFindNodes"}},
	{"refuse database roles that could bypass row level security", []string{"internal/postgres::CheckRuntimeRole"}},
	{"stop taking new requests before the process exits", []string{"internal/server::Server.Drain"}},
	{"export memories as files into a git repository", []string{"internal/mirror::Exporter.ExportRepository", "internal/mirror::Exporter"}},
	{"check that the embedding provider is reachable", []string{"internal/embeddings::Probe"}},
	{"create a personal access token for a user", []string{"internal/auth::PATs.Issue"}},
	{"verify a bearer token and find who it belongs to", []string{"internal/auth::PATs.Authenticate"}},
	{"apply pending database schema migrations", []string{"internal/postgres::Migrate"}},
	{"sync the graph whenever the checked out commit changes", []string{"internal/client::Syncer.Watch"}},
	{"error when another client moved the branch head first", []string{"internal/codegraph::ConflictError"}},
	{"tune the HNSW index scan for a vector query", []string{"internal/embeddings::ApplyVectorSettings"}},
}

// Queries that name part of the answer, as agents often write them, mixed
// with a description. Written before graph_query and graph_search were
// measured with fusion (docs/decisions/code-search-fusion.md).
var codeNamedQueries = []codeQuery{
	{"how does ingest validate edges and nodes", []string{"internal/codegraph::validate", "internal/codegraph::validateRepo", "internal/codegraph::validated.validNode"}},
	{"Limiter token bucket refill", []string{"internal/ratelimit::Limiter.Allow", "internal/ratelimit::Limiter"}},
	{"worker reap expired job leases", []string{"internal/jobs::Worker.Reap"}},
	{"Backoff delay for retried jobs", []string{"internal/jobs::Backoff"}},
	{"Migrate database schema on startup", []string{"internal/postgres::Migrate"}},
	{"Drain the server before shutdown", []string{"internal/server::Server.Drain"}},
	{"PATs authenticate bearer token", []string{"internal/auth::PATs.Authenticate"}},
	{"CodeNodeText embedding text for symbols", []string{"internal/embeddings::CodeNodeText"}},
	{"ShortestPath between two graph symbols", []string{"internal/codegraph::Service.ShortestPath"}},
	{"SecretScan memory content for credentials", []string{"internal/memory::Service.SecretScan", "internal/secrets::Scan"}},
}

var codeUnanswerable = []string{
	"train a convolutional neural network on images",
	"bake sourdough bread at home",
	"send an SMS text message to a phone",
	"render a 3D scene with ray tracing",
}

type CodeQueryResult struct {
	Query        string  `json:"query"`
	Rank         int     `json:"rank"` // of the first relevant result in the top 10; 0 = miss
	Similarity   float64 `json:"relevant_similarity,omitempty"`
	TopKey       string  `json:"top_key"`
	TopSim       float64 `json:"top_similarity"`
	MissingLabel bool    `json:"missing_label,omitempty"`
}

type CodeFloorRow struct {
	MinSimilarity       float64 `json:"min_similarity"`
	RecallAt5           float64 `json:"recall_at_5"`
	UnanswerableResults float64 `json:"unanswerable_mean_results"`
}

type CodeReport struct {
	Model            string            `json:"model"`
	Nodes            int               `json:"embedded_nodes"`
	EmbedSeconds     float64           `json:"embed_seconds"`
	RecallAt1        float64           `json:"recall_at_1"`
	RecallAt5        float64           `json:"recall_at_5"`
	MRR              float64           `json:"mrr_at_10"`
	QueryP50ms       float64           `json:"query_p50_ms"`
	Queries          []CodeQueryResult `json:"queries"`
	UnanswerableTops []float64         `json:"unanswerable_top_similarity"`
	Sweep            []CodeFloorRow    `json:"min_similarity_sweep"`
	// Variants scores each ranking on both query sets: graph_search by
	// similarity (vector), graph_search with names fused (names), and the
	// order of graph_query's seeds (query_seeds).
	Variants []CodeVariant `json:"variants"`
}

// CodeVariant is one ranking's scores on one query set.
type CodeVariant struct {
	Ranking   string  `json:"ranking"`
	Set       string  `json:"set"`
	RecallAt1 float64 `json:"recall_at_1"`
	RecallAt5 float64 `json:"recall_at_5"`
	MRR       float64 `json:"mrr_at_10"`
	// Unanswerable is the mean number of results for unanswerable queries.
	Unanswerable float64 `json:"unanswerable_mean_results"`
	Ranks        []int   `json:"ranks"`
}

func TestCodeSearchEval(t *testing.T) {
	models := os.Getenv("CODEBOARD_EVAL_CODE_MODELS")
	if models == "" {
		t.Skip("set CODEBOARD_EVAL_CODE_MODELS (and CODEBOARD_OLLAMA_URL or CODEBOARD_ONNX_MODEL_DIR) to run the code search evaluation")
	}
	res, err := extract.Extract(context.Background(), extract.Options{Root: "../../../.."}, golang.Extractor{})
	if err != nil {
		t.Fatal(err)
	}
	// This package holds the queries and labels; indexing it would let the
	// queries match themselves.
	files := res.Files[:0]
	for _, f := range res.Files {
		if !strings.HasPrefix(f.Path, "integration/eval/") {
			files = append(files, f)
		}
	}
	out := os.Getenv("CODEBOARD_EVAL_OUT")
	if out == "" {
		out = "."
	}
	for _, name := range strings.Split(models, ",") {
		name = strings.TrimSpace(name)
		t.Run(name, func(t *testing.T) {
			rep := evaluateCode(t, name, files)
			b, _ := json.MarshalIndent(rep, "", "  ")
			file := filepath.Join(out, "code-results-"+strings.NewReplacer(":", "-", "/", "-").Replace(name)+".json")
			if err := os.WriteFile(file, b, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: %d nodes embedded in %.1fs; recall@1 %.3f recall@5 %.3f MRR %.3f; query p50 %.0f ms",
				name, rep.Nodes, rep.EmbedSeconds, rep.RecallAt1, rep.RecallAt5, rep.MRR, rep.QueryP50ms)
			for _, q := range rep.Queries {
				t.Logf("  rank %2d sim %.3f top %.3f %-45s %q", q.Rank, q.Similarity, q.TopSim, q.TopKey, q.Query)
			}
			t.Logf("  unanswerable top similarities %v", rep.UnanswerableTops)
			for _, r := range rep.Sweep {
				t.Logf("  floor %.2f: recall@5 %.3f, unanswerable mean results %.1f", r.MinSimilarity, r.RecallAt5, r.UnanswerableResults)
			}
			for _, v := range rep.Variants {
				t.Logf("  %-12s %-10s recall@1 %.3f recall@5 %.3f MRR %.3f unanswerable %.1f ranks %v",
					v.Ranking, v.Set, v.RecallAt1, v.RecallAt5, v.MRR, v.Unanswerable, v.Ranks)
			}
		})
	}
}

func evaluateCode(t *testing.T, name string, files []codegraph.File) CodeReport {
	ctx := context.Background()
	defaults, ok := embeddings.KnownModel(name)
	if !ok {
		t.Fatalf("model %s has no built-in defaults", name)
	}
	pool := testdb.New(t)
	if err := embeddings.AddModel(ctx, pool, defaults.Model, false); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE embedding_models SET enabled = (name = $1)", name); err != nil {
		t.Fatal(err)
	}
	svc := memory.NewService(pool)
	pr, err := db.New(pool).CreatePrincipal(ctx, db.CreatePrincipalParams{Kind: "human", DisplayName: "Eval"})
	if err != nil {
		t.Fatal(err)
	}
	owner := memory.Principal{ID: pr.ID, Kind: pr.Kind, DisplayName: pr.DisplayName}
	if _, err := svc.CreateOrganization(ctx, owner.ID, "acme", "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateScope(ctx, uuid.Nil, "acme", "team", "platform", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateScope(ctx, uuid.Nil, "acme/platform", "project", "codeboard", ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddMember(ctx, uuid.Nil, "acme", owner.ID, memory.RoleMaintainer, true); err != nil {
		t.Fatal(err)
	}
	graphs := codegraph.NewService(pool, nil)
	if _, err := graphs.Ingest(ctx, owner, codegraph.IngestInput{Scope: "acme/platform/codeboard", Repo: "codeboard", Ref: "main",
		Commit: strings.Repeat("a", 40), Full: true, Extractor: extract.Version, Files: files}); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, f := range files {
		for _, n := range f.Nodes {
			keys[n.Key] = true
		}
	}

	provider := newProvider(t, os.Getenv("CODEBOARD_OLLAMA_URL"), defaults.Model)
	ix, err := embeddings.NewCodeIndexer(ctx, pool, provider)
	if err != nil {
		t.Fatal(err)
	}
	ix.Budget = 1 << 30
	start := time.Now()
	w := ix.Worker(jobs.Config{Name: "eval", Lease: time.Hour})
	for {
		n, err := w.RunOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	rep := CodeReport{Model: name, EmbedSeconds: round(time.Since(start).Seconds())}
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM code_node_embeddings").Scan(&rep.Nodes)

	graphs.Semantic = codegraph.Semantic{Provider: provider, QueryTimeout: time.Minute}
	ref := codegraph.GraphRef{Scope: "acme/platform/codeboard", Repo: "codeboard", Ref: "main"}
	type hit struct {
		key string
		sim float64
	}
	search := func(q string) ([]hit, float64) {
		s := time.Now()
		_, nodes, _, err := graphs.SearchNodes(ctx, owner, ref, q, nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		var hs []hit
		for _, n := range nodes {
			hs = append(hs, hit{n.Key, float64(*n.Similarity)})
		}
		return hs, float64(time.Since(s).Microseconds()) / 1000
	}
	var lat []float64
	ranked := make([][]hit, len(codeQueries))
	for i, q := range codeQueries {
		hs, ms := search(q.Query)
		lat = append(lat, ms)
		ranked[i] = hs
		r := CodeQueryResult{Query: q.Query}
		if len(hs) > 0 {
			r.TopKey, r.TopSim = hs[0].key, round(hs[0].sim)
		}
		missing := true
		for _, k := range q.Relevant {
			missing = missing && !keys[k]
		}
		r.MissingLabel = missing
		for j, h := range hs {
			if slices.Contains(q.Relevant, h.key) {
				r.Rank, r.Similarity = j+1, round(h.sim)
				break
			}
		}
		if r.Rank == 1 {
			rep.RecallAt1++
		}
		if r.Rank >= 1 && r.Rank <= 5 {
			rep.RecallAt5++
		}
		if r.Rank > 0 {
			rep.MRR += 1 / float64(r.Rank)
		}
		rep.Queries = append(rep.Queries, r)
	}
	n := float64(len(codeQueries))
	rep.RecallAt1, rep.RecallAt5, rep.MRR = round(rep.RecallAt1/n), round(rep.RecallAt5/n), round(rep.MRR/n)
	slices.Sort(lat)
	rep.QueryP50ms = round(lat[len(lat)/2])
	unans := make([][]hit, len(codeUnanswerable))
	for i, q := range codeUnanswerable {
		unans[i], _ = search(q)
		if len(unans[i]) > 0 {
			rep.UnanswerableTops = append(rep.UnanswerableTops, round(unans[i][0].sim))
		}
	}
	for _, th := range []float64{0, 0.3, 0.4, 0.45, 0.5, 0.55, 0.6, 0.65, 0.7, 0.75, 0.8} {
		row := CodeFloorRow{MinSimilarity: th}
		for i, q := range codeQueries {
			for j, h := range ranked[i] {
				if j < 5 && h.sim >= th && slices.Contains(q.Relevant, h.key) {
					row.RecallAt5++
					break
				}
			}
		}
		for _, hs := range unans {
			for _, h := range hs {
				if h.sim >= th {
					row.UnanswerableResults++
				}
			}
		}
		row.RecallAt5 = round(row.RecallAt5 / n)
		row.UnanswerableResults = round(row.UnanswerableResults / float64(len(unans)))
		rep.Sweep = append(rep.Sweep, row)
	}

	rankings := []struct {
		name string
		keys func(string) []string
	}{
		{"vector", func(q string) []string {
			return searchKeys(t, graphs, owner, ref, codegraph.SearchOptions{Query: q, Limit: 10})
		}},
		{"names", func(q string) []string {
			return searchKeys(t, graphs, owner, ref, codegraph.SearchOptions{Query: q, Limit: 10, Names: true})
		}},
		{"query_seeds", func(q string) []string {
			_, res, err := graphs.Query(ctx, owner, ref, codegraph.QueryInput{Query: q, Budget: codegraph.MinQueryBudget})
			if err != nil {
				t.Fatal(err)
			}
			var ks []string
			for _, sd := range res.Seeds {
				ks = append(ks, sd.Key)
			}
			return ks
		}},
	}
	sets := []struct {
		name string
		qs   []codeQuery
	}{{"paraphrase", codeQueries}, {"named", codeNamedQueries}}
	for _, r := range rankings {
		for _, set := range sets {
			v := CodeVariant{Ranking: r.name, Set: set.name}
			for _, q := range set.qs {
				rank := 0
				for j, k := range r.keys(q.Query) {
					if j < 10 && slices.Contains(q.Relevant, k) {
						rank = j + 1
						break
					}
				}
				v.Ranks = append(v.Ranks, rank)
				if rank == 1 {
					v.RecallAt1++
				}
				if rank >= 1 && rank <= 5 {
					v.RecallAt5++
				}
				if rank > 0 {
					v.MRR += 1 / float64(rank)
				}
			}
			n := float64(len(set.qs))
			v.RecallAt1, v.RecallAt5, v.MRR = round(v.RecallAt1/n), round(v.RecallAt5/n), round(v.MRR/n)
			for _, q := range codeUnanswerable {
				v.Unanswerable += float64(len(r.keys(q)))
			}
			v.Unanswerable = round(v.Unanswerable / float64(len(codeUnanswerable)))
			rep.Variants = append(rep.Variants, v)
		}
	}
	return rep
}

func searchKeys(t *testing.T, graphs *codegraph.Service, owner memory.Principal, ref codegraph.GraphRef, o codegraph.SearchOptions) []string {
	t.Helper()
	_, nodes, _, err := graphs.SearchNodesOpts(context.Background(), owner, ref, o)
	if err != nil {
		t.Fatal(err)
	}
	var ks []string
	for _, n := range nodes {
		ks = append(ks, n.Key)
	}
	return ks
}

// newProvider runs models with built-in ONNX settings in-process and every
// other model through Ollama.
func newProvider(t *testing.T, url string, model embeddings.Model) embeddings.EmbeddingProvider {
	t.Helper()
	if cfg, ok := embeddings.KnownLocal(model.Name); ok {
		cfg.ModelDir, cfg.LibraryPath = os.Getenv("CODEBOARD_ONNX_MODEL_DIR"), os.Getenv("CODEBOARD_ONNXRUNTIME_LIB")
		p, err := embeddings.NewLocal(model, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close() })
		return p
	}
	if url == "" {
		t.Fatalf("model %s needs CODEBOARD_OLLAMA_URL", model.Name)
	}
	p, err := embeddings.NewOllama(url, model, &http.Client{Timeout: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func round(f float64) float64 { return math.Round(f*1000) / 1000 }
