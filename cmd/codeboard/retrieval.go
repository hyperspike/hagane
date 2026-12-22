package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
	"github.com/hyperspike/hagane/internal/codeboard/jobs"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/search"
	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
)

// embeddingSettings is the retrieval configuration read from the environment.
type embeddingSettings struct {
	kind               string // "", providerOllama or providerONNX
	ollamaURL          string
	local              embeddings.LocalConfig
	model              embeddings.Model
	minSimilarity      float64
	conflictSimilarity float64
	codeMinSimilarity  float64
	// codeSimilar is the semantically_similar_to threshold (0: off).
	codeSimilar float64
}

const (
	providerOllama = "ollama"
	providerONNX   = "onnx"
)

// loadEmbeddingSettings reads:
//
//	CODEBOARD_EMBEDDING_PROVIDER         ollama | onnx (default ollama when CODEBOARD_OLLAMA_URL
//	                                     is set; otherwise embeddings are disabled)
//	CODEBOARD_OLLAMA_URL                 Ollama base URL
//	CODEBOARD_EMBEDDING_MODEL            model name (default nomic-embed-text; bge-small-en-v1.5 for onnx)
//	CODEBOARD_EMBEDDING_DIMENSIONS       required for models without built-in defaults
//	CODEBOARD_EMBEDDING_QUERY_PREFIX     overrides the model's query instruction
//	CODEBOARD_EMBEDDING_DOCUMENT_PREFIX  overrides the model's document instruction
//	CODEBOARD_VECTOR_MIN_SIMILARITY      vector candidate floor (model default)
//	CODEBOARD_CONFLICT_SIMILARITY        conflict-candidate threshold (model default; 0 disables)
//	CODEBOARD_CODE_MIN_SIMILARITY        graph_search floor (model default, else the vector floor)
//	CODEBOARD_CODE_SIMILAR_THRESHOLD     semantically_similar_to edges (model default; 0 disables)
//
// and for the onnx provider (only in binaries built with the onnx tag):
//
//	CODEBOARD_ONNX_MODEL_DIR             directory with model.onnx and vocab.txt (required)
//	CODEBOARD_ONNXRUNTIME_LIB            onnxruntime shared library (default: loader search path)
//	CODEBOARD_ONNX_THREADS               intra-op threads (default GOMAXPROCS)
//	CODEBOARD_ONNX_CONCURRENCY           simultaneous inference calls (default 1)
//	CODEBOARD_ONNX_POOLING               cls | mean (model default; required for unknown models)
//	CODEBOARD_ONNX_MAX_TOKENS            input truncation in tokens (model default, else 512)
//	CODEBOARD_ONNX_LOWERCASE             true for uncased vocabularies (model default, else false)
func loadEmbeddingSettings() (embeddingSettings, error) {
	s := embeddingSettings{ollamaURL: os.Getenv("CODEBOARD_OLLAMA_URL"), kind: os.Getenv("CODEBOARD_EMBEDDING_PROVIDER")}
	switch s.kind {
	case "":
		if s.ollamaURL != "" {
			s.kind = providerOllama
		}
	case providerOllama:
		if s.ollamaURL == "" {
			return s, errors.New("CODEBOARD_EMBEDDING_PROVIDER=ollama needs CODEBOARD_OLLAMA_URL")
		}
	case providerONNX:
	default:
		return s, fmt.Errorf("CODEBOARD_EMBEDDING_PROVIDER %q must be %s or %s", s.kind, providerOllama, providerONNX)
	}
	defModel := "nomic-embed-text"
	if s.kind == providerONNX {
		defModel = "bge-small-en-v1.5"
	}
	name := env("CODEBOARD_EMBEDDING_MODEL", defModel)
	known, ok := embeddings.KnownModel(name)
	s.model = embeddings.Model{Name: name}
	if ok {
		s.model = known.Model
		s.minSimilarity, s.conflictSimilarity = known.MinSimilarity, known.ConflictSimilarity
		s.codeMinSimilarity = known.CodeMinSimilarity
		s.codeSimilar = known.CodeSimilarThreshold
	}
	if v := os.Getenv("CODEBOARD_EMBEDDING_DIMENSIONS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return s, fmt.Errorf("CODEBOARD_EMBEDDING_DIMENSIONS: %w", err)
		}
		s.model.Dimensions = n
	}
	if v, ok := os.LookupEnv("CODEBOARD_EMBEDDING_QUERY_PREFIX"); ok {
		s.model.QueryPrefix = v
	}
	if v, ok := os.LookupEnv("CODEBOARD_EMBEDDING_DOCUMENT_PREFIX"); ok {
		s.model.DocumentPrefix = v
	}
	for key, dst := range map[string]*float64{
		"CODEBOARD_VECTOR_MIN_SIMILARITY":  &s.minSimilarity,
		"CODEBOARD_CONFLICT_SIMILARITY":    &s.conflictSimilarity,
		"CODEBOARD_CODE_MIN_SIMILARITY":    &s.codeMinSimilarity,
		"CODEBOARD_CODE_SIMILAR_THRESHOLD": &s.codeSimilar,
	} {
		if v := os.Getenv(key); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return s, fmt.Errorf("%s: %w", key, err)
			}
			*dst = f
		}
	}
	if s.codeMinSimilarity == 0 {
		s.codeMinSimilarity = s.minSimilarity
	}
	if err := s.model.Validate(); err != nil {
		return s, err
	}
	if s.kind == providerONNX {
		return s, s.loadLocal()
	}
	return s, nil
}

// loadLocal reads the CODEBOARD_ONNX_* settings over the model's defaults.
func (s *embeddingSettings) loadLocal() error {
	c, ok := embeddings.KnownLocal(s.model.Name)
	if !ok {
		c = embeddings.LocalConfig{MaxTokens: 512}
	}
	c.ModelDir, c.LibraryPath = os.Getenv("CODEBOARD_ONNX_MODEL_DIR"), os.Getenv("CODEBOARD_ONNXRUNTIME_LIB")
	if c.ModelDir == "" {
		return errors.New("CODEBOARD_EMBEDDING_PROVIDER=onnx needs CODEBOARD_ONNX_MODEL_DIR")
	}
	if v := os.Getenv("CODEBOARD_ONNX_POOLING"); v != "" {
		c.Pooling = embeddings.Pooling(v)
	}
	if v := os.Getenv("CODEBOARD_ONNX_LOWERCASE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("CODEBOARD_ONNX_LOWERCASE: %w", err)
		}
		c.Lowercase = b
	}
	var err error
	for key, dst := range map[string]*int{
		"CODEBOARD_ONNX_THREADS":     &c.Threads,
		"CODEBOARD_ONNX_CONCURRENCY": &c.Concurrency,
		"CODEBOARD_ONNX_MAX_TOKENS":  &c.MaxTokens,
	} {
		if *dst, err = envInt(key, *dst); err != nil {
			return err
		}
	}
	// onnxruntime's own default is a thread per physical core, which
	// GOMAXPROCS does not limit: the cgo threads are not Go's.
	if c.Threads == 0 {
		c.Threads = runtime.GOMAXPROCS(0)
	}
	if c.Pooling == "" {
		return fmt.Errorf("model %s has no built-in ONNX settings; set CODEBOARD_ONNX_POOLING", s.model.Name)
	}
	s.local = c
	return c.Validate()
}

// provider returns the configured embedding provider, or nil when embeddings
// are disabled. Calls are traced (Ollama) and, with m, measured.
func (s embeddingSettings) provider(m *telemetry.Metrics, purpose string) (embeddings.EmbeddingProvider, error) {
	var p embeddings.EmbeddingProvider
	var err error
	switch s.kind {
	case "":
		return nil, nil
	case providerONNX:
		p, err = embeddings.NewLocal(s.model, s.local)
	default:
		p, err = embeddings.NewOllama(s.ollamaURL, s.model, &http.Client{Timeout: 60 * time.Second, Transport: telemetry.Transport(nil)})
	}
	if err != nil {
		return nil, err
	}
	return observe(p, m, purpose), nil
}

// noProvider explains why embeddings are disabled.
const noProvider = "no embedding provider: set CODEBOARD_OLLAMA_URL, or CODEBOARD_EMBEDDING_PROVIDER=onnx in an onnx build"

func envDuration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

func envInt(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return n, nil
}

// newSearch builds the search service for serve. Embeddings are optional:
// without a provider every search is full-text only. A configured model must
// be registered with matching dimensions, or serve refuses to start. Ollama
// itself may be down; searches then fall back per request.
//
//	CODEBOARD_QUERY_EMBED_TIMEOUT   query embedding timeout (default 2s)
//	CODEBOARD_HNSW_ITERATIVE_SCAN   off | relaxed_order | strict_order (default relaxed_order)
//	CODEBOARD_HNSW_EF_SEARCH        hnsw.ef_search (default 100)
func newSearch(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, m *telemetry.Metrics) (*search.Service, codegraph.Semantic, error) {
	s, err := loadEmbeddingSettings()
	if err != nil {
		return nil, codegraph.Semantic{}, err
	}
	p, err := s.provider(m, "query")
	if err != nil {
		return nil, codegraph.Semantic{}, err
	}
	timeout, err := envDuration("CODEBOARD_QUERY_EMBED_TIMEOUT", 2*time.Second)
	if err != nil {
		return nil, codegraph.Semantic{}, err
	}
	ef, err := envInt("CODEBOARD_HNSW_EF_SEARCH", 100)
	if err != nil {
		return nil, codegraph.Semantic{}, err
	}
	cfg := search.Config{Provider: p, QueryTimeout: timeout, EFSearch: ef,
		IterativeScan: os.Getenv("CODEBOARD_HNSW_ITERATIVE_SCAN"), MinVectorSimilarity: s.minSimilarity, Logger: logger}
	if p == nil {
		logger.Warn(noProvider + "; search is full-text only and graph_search is unavailable")
		return search.New(pool, cfg), codegraph.Semantic{}, nil
	}
	if err := embeddings.CheckRegistered(ctx, pool, s.model); err != nil {
		return nil, codegraph.Semantic{}, err
	}
	logger.Info("hybrid search enabled", "provider", s.kind, "model", s.model.Name, "dimensions", s.model.Dimensions)
	code := codegraph.Semantic{Provider: p, QueryTimeout: timeout, MinSimilarity: s.codeMinSimilarity,
		IterativeScan: cfg.IterativeScan, EFSearch: ef, Logger: logger}
	return search.New(pool, cfg), code, nil
}

// worker runs embedding jobs for the configured model: memory revisions
// (kind embed) and code graph symbols (kind embed_code).
//
//	CODEBOARD_WORKER_NAME           locked_by label (default hostname/pid)
//	CODEBOARD_WORKER_BATCH          jobs per claim and per provider call (default 16)
//	CODEBOARD_WORKER_POLL_INTERVAL  idle poll interval (default 1s)
//	CODEBOARD_WORKER_LEASE          job lease (default 5m)
//	CODEBOARD_WORKER_BACKOFF_BASE   first retry delay (default 5s)
//	CODEBOARD_WORKER_BACKOFF_MAX    retry delay cap (default 10m)
func workerCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("worker", flag.ExitOnError)
	backfill := fs.Bool("backfill", true, "enqueue jobs for current revisions that have no embedding yet")
	_ = fs.Parse(args)
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	s, err := loadEmbeddingSettings()
	if err != nil {
		return err
	}
	metrics, stopTracing, err := startTelemetry(ctx, "worker", logger)
	if err != nil {
		return err
	}
	defer stopTracing()
	p, err := s.provider(metrics, "document")
	if err != nil {
		return err
	}
	if p == nil {
		return errors.New(noProvider + "; the worker needs one")
	}
	cfg, err := jobsConfig(logger)
	if err != nil {
		return err
	}
	cfg.Metrics = metrics.Jobs()
	return withRuntimePool(ctx, "CODEBOARD_WORKER_DATABASE_URL", postgres.RoleWorker, telemetry.PGXTracer{Metrics: metrics}, func(pool *pgxpool.Pool) error {
		metrics.RegisterPool(pool, "worker")
		registerQueue(metrics, pool)
		ix, err := embeddings.NewIndexer(ctx, pool, p)
		if err != nil {
			return err
		}
		ix.ConflictThreshold = s.conflictSimilarity
		ix.Logger = logger
		cix, err := embeddings.NewCodeIndexer(ctx, pool, p)
		if err != nil {
			return err
		}
		cix.Logger = logger
		w, cw := ix.Worker(cfg), cix.Worker(cfg)
		memLive, codeLive := workerLiveness(w, cfg), workerLiveness(cw, cfg)
		live := func() error {
			if err := memLive(); err != nil {
				return err
			}
			return codeLive()
		}
		serveOps(ctx, logger, metrics, live, func(ctx context.Context) error { return pool.Ping(ctx) })
		// A wrong dimension count is a configuration error: stop now. An
		// unreachable provider is not; jobs retry until it returns.
		pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = embeddings.Probe(pctx, p)
		cancel()
		if errors.Is(err, embeddings.ErrDimensionMismatch) {
			return err
		}
		if err != nil {
			logger.Warn("embedding provider probe failed; jobs will retry", "err", err)
		}
		if *backfill {
			n, err := ix.Backfill(ctx)
			if err != nil {
				return err
			}
			c, err := cix.Backfill(ctx)
			if err != nil {
				return err
			}
			logger.Info("backfill", "jobs_enqueued", n, "code_graph_jobs_enqueued", c)
		}
		logger.Info("worker started", "model", s.model.Name, "name", cfg.Name)
		return runWorkers(ctx, w, cw)
	})
}

// runWorkers runs job workers until ctx ends or one fails; a failure stops
// the others too, so the process exits and is restarted.
func runWorkers(ctx context.Context, ws ...*jobs.Worker) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, len(ws))
	for _, w := range ws {
		go func() { errc <- w.Run(ctx) }()
	}
	var first error
	for range ws {
		if err := <-errc; err != nil && first == nil {
			first = err
			cancel()
		}
	}
	return first
}

// jobsConfig reads the CODEBOARD_WORKER_* settings shared by the
// embedding and mirror workers.
func jobsConfig(logger *slog.Logger) (jobs.Config, error) {
	host, _ := os.Hostname()
	cfg := jobs.Config{Name: env("CODEBOARD_WORKER_NAME", fmt.Sprintf("%s/%d", host, os.Getpid())), Logger: logger}
	var err error
	if cfg.BatchSize, err = envInt("CODEBOARD_WORKER_BATCH", 16); err != nil {
		return cfg, err
	}
	for key, dst := range map[string]*time.Duration{
		"CODEBOARD_WORKER_POLL_INTERVAL": &cfg.PollInterval,
		"CODEBOARD_WORKER_LEASE":         &cfg.Lease,
		"CODEBOARD_WORKER_BACKOFF_BASE":  &cfg.BackoffBase,
		"CODEBOARD_WORKER_BACKOFF_MAX":   &cfg.BackoffMax,
	} {
		if *dst, err = envDuration(key, 0); err != nil {
			return cfg, err
		}
	}
	return cfg, nil
}

func embeddingsCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: codeboard embeddings add-model|list|enable|disable")
	}
	return withPool(ctx, func(pool *pgxpool.Pool) error {
		q := db.New(pool)
		switch args[0] {
		case "add-model":
			fs := flag.NewFlagSet("embeddings add-model", flag.ExitOnError)
			name := fs.String("name", "", "model name as the provider knows it (required)")
			dims := fs.Int("dimensions", 0, "vector dimensions (required unless the model is known)")
			_ = fs.Parse(args[1:])
			m := embeddings.Model{Name: *name, Dimensions: *dims}
			if known, ok := embeddings.KnownModel(*name); ok && *dims == 0 {
				m = known.Model
			}
			if err := embeddings.AddModel(ctx, pool, m, true); err != nil {
				return err
			}
			fmt.Printf("registered %s (%d dimensions) and built indexes %s and %s\n", m.Name, m.Dimensions, m.IndexName(), m.CodeIndexName())
			fmt.Println("new revisions now enqueue jobs for it; run a worker for this model to backfill existing memories")
		case "list":
			rows, err := q.ListEmbeddingModels(ctx)
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "MODEL\tDIMENSIONS\tENABLED\tCREATED")
			for _, r := range rows {
				fmt.Fprintf(w, "%s\t%d\t%t\t%s\n", r.Name, r.Dimensions, r.Enabled, r.CreatedAt.Format(time.RFC3339))
			}
			return w.Flush()
		case "enable", "disable":
			if len(args) < 2 {
				return fmt.Errorf("usage: codeboard embeddings %s <model>", args[0])
			}
			n, err := q.SetEmbeddingModelEnabled(ctx, db.SetEmbeddingModelEnabledParams{Name: args[1], Enabled: args[0] == "enable"})
			if err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("model %q is not registered", args[1])
			}
			fmt.Printf("%sd %s\n", args[0], args[1])
		default:
			return fmt.Errorf("unknown embeddings command %q", args[0])
		}
		return nil
	})
}

func jobsCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: codeboard jobs status|dead|retry-dead")
	}
	return withPool(ctx, func(pool *pgxpool.Pool) error {
		q := db.New(pool)
		switch args[0] {
		case "status":
			rows, err := q.JobCounts(ctx)
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "KIND\tSTATUS\tJOBS")
			for _, r := range rows {
				fmt.Fprintf(w, "%s\t%s\t%d\n", r.Kind, r.Status, r.Jobs)
			}
			return w.Flush()
		case "dead":
			fs := flag.NewFlagSet("jobs dead", flag.ExitOnError)
			kind := fs.String("kind", "", "job kind (embed or git_mirror; default all)")
			limit := fs.Int("limit", 50, "maximum rows")
			_ = fs.Parse(args[1:])
			rows, err := q.ListDeadJobs(ctx, db.ListDeadJobsParams{Kind: *kind, MaxRows: int32(*limit)})
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tKIND\tATTEMPTS\tDEAD SINCE\tPAYLOAD\tLAST ERROR")
			for _, r := range rows {
				fmt.Fprintf(w, "%d\t%s\t%d/%d\t%s\t%s\t%s\n", r.ID, r.Kind, r.Attempts, r.MaxAttempts,
					r.UpdatedAt.Format(time.RFC3339), r.Payload, strings.ReplaceAll(r.LastError, "\n", " "))
			}
			return w.Flush()
		case "retry-dead":
			fs := flag.NewFlagSet("jobs retry-dead", flag.ExitOnError)
			kind := fs.String("kind", embeddings.JobKind, "job kind: embed or git_mirror")
			_ = fs.Parse(args[1:])
			n, err := q.RetryDeadJobs(ctx, *kind)
			if err != nil {
				return err
			}
			fmt.Printf("requeued %d dead %s jobs\n", n, *kind)
		default:
			return fmt.Errorf("unknown jobs command %q", args[0])
		}
		return nil
	})
}
