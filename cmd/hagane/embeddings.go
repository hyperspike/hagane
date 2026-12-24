package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
	"github.com/hyperspike/hagane/internal/tracing"
)

// The embedding provider: Ollama at HAGANE_OLLAMA_URL, or the in-process
// ONNX provider with the model in HAGANE_ONNX_MODEL_DIR, in a binary built
// with the onnx tag (make build-onnx) and onnxruntime's shared library
// (OnnxRuntimeAPIVersion) beside it. Either way HAGANE_EMBEDDING_MODEL is
// the model the graph's symbols are embedded with, registered by hagane
// graph add-model.
//
// The ONNX provider's settings default to the model's own, for the models
// Hagane knows (bge-small-en-v1.5, its default there):
//
//	HAGANE_ONNXRUNTIME_LIB     onnxruntime's shared library (default: the
//	                           platform loader's search)
//	HAGANE_ONNX_POOLING        cls or mean
//	HAGANE_ONNX_LOWERCASE      true for uncased models
//	HAGANE_ONNX_MAX_TOKENS     inputs are cut to this, [CLS] and [SEP] included
//	HAGANE_ONNX_THREADS        onnxruntime's threads a call (default GOMAXPROCS)
//	HAGANE_ONNX_CONCURRENCY    calls at once (default 1)

// embeddingConfig is what the environment asks for.
type embeddingConfig struct {
	model     embeddings.Model
	minSim    float64
	ollamaURL string
	local     *embeddings.LocalConfig // nil: Ollama
}

// loadEmbeddingConfig reads the provider's settings; ok is false when none
// is configured, so there's no semantic search.
func loadEmbeddingConfig(getenv func(string) string) (c embeddingConfig, ok bool, err error) {
	c.ollamaURL = getenv("HAGANE_OLLAMA_URL")
	dir := getenv("HAGANE_ONNX_MODEL_DIR")
	switch {
	case c.ollamaURL == "" && dir == "":
		return c, false, nil
	case c.ollamaURL != "" && dir != "":
		return c, false, errors.New("set HAGANE_OLLAMA_URL or HAGANE_ONNX_MODEL_DIR, not both")
	}
	name := getenv("HAGANE_EMBEDDING_MODEL")
	if name == "" {
		name = "nomic-embed-text"
		if dir != "" {
			name = "bge-small-en-v1.5"
		}
	}
	c.model = embeddings.Model{Name: name}
	if known, found := embeddings.KnownModel(name); found {
		c.model, c.minSim = known.Model, known.CodeMinSimilarity
	}
	if dir == "" {
		return c, true, nil
	}
	l, found := embeddings.KnownLocal(name)
	if !found {
		l = embeddings.LocalConfig{MaxTokens: 512}
	}
	l.ModelDir, l.LibraryPath = dir, getenv("HAGANE_ONNXRUNTIME_LIB")
	if v := getenv("HAGANE_ONNX_POOLING"); v != "" {
		l.Pooling = embeddings.Pooling(v)
	}
	if v := getenv("HAGANE_ONNX_LOWERCASE"); v != "" {
		if l.Lowercase, err = strconv.ParseBool(v); err != nil {
			return c, false, fmt.Errorf("HAGANE_ONNX_LOWERCASE: want true or false, got %q", v)
		}
	}
	for key, dst := range map[string]*int{"HAGANE_ONNX_MAX_TOKENS": &l.MaxTokens,
		"HAGANE_ONNX_THREADS": &l.Threads, "HAGANE_ONNX_CONCURRENCY": &l.Concurrency} {
		if v := getenv(key); v != "" {
			if *dst, err = strconv.Atoi(v); err != nil {
				return c, false, fmt.Errorf("%s: want a number, got %q", key, v)
			}
		}
	}
	// onnxruntime's own default is a thread per core, which GOMAXPROCS
	// doesn't limit: its threads aren't Go's.
	if l.Threads == 0 {
		l.Threads = runtime.GOMAXPROCS(0)
	}
	if l.Pooling == "" {
		return c, false, fmt.Errorf("Hagane has no ONNX settings for model %s: set HAGANE_ONNX_POOLING", name)
	}
	if c.model.Dimensions == 0 {
		return c, false, fmt.Errorf("Hagane doesn't know model %s's dimensions: use one it knows, such as bge-small-en-v1.5", name)
	}
	c.local = &l
	return c, true, l.Validate()
}

// semantic embeds semantic search's queries with the configured provider
// and model, which must be the model the graph's symbols were embedded
// with: no provider, and no semantic search, without one. The second
// provider is the embedding worker's: uncached, since a symbol's text is
// embedded once, and with longer to answer a batch.
func semantic(m *telemetry.Metrics) (codegraph.Semantic, embeddings.EmbeddingProvider, error) {
	c, ok, err := loadEmbeddingConfig(os.Getenv)
	if err != nil || !ok {
		return codegraph.Semantic{}, nil, err
	}
	var p, batches embeddings.EmbeddingProvider
	if c.local != nil {
		// One provider for both: onnxruntime is loaded once a process,
		// and its concurrency cap is the model's to share.
		local, err := embeddings.NewLocal(c.model, *c.local)
		if errors.Is(err, embeddings.ErrLocalUnsupported) {
			return codegraph.Semantic{}, nil, errors.New("HAGANE_ONNX_MODEL_DIR needs a binary built with make build-onnx (the onnx tag)")
		}
		if err != nil {
			return codegraph.Semantic{}, nil, fmt.Errorf("HAGANE_ONNX_MODEL_DIR: %w", err)
		}
		p, batches = local, local
	} else {
		if p, err = embeddings.NewOllama(c.ollamaURL, c.model, &http.Client{Timeout: 30 * time.Second, Transport: tracing.Transport(nil)}); err != nil {
			return codegraph.Semantic{}, nil, fmt.Errorf("HAGANE_OLLAMA_URL: %w", err)
		}
		// 32 texts a call: on a busy CPU, such as the demo's, one takes a
		// minute or more.
		if batches, err = embeddings.NewOllama(c.ollamaURL, c.model, &http.Client{Timeout: 3 * time.Minute, Transport: tracing.Transport(nil)}); err != nil {
			return codegraph.Semantic{}, nil, fmt.Errorf("HAGANE_OLLAMA_URL: %w", err)
		}
	}
	p, batches = observed(p, m, "query"), observed(batches, m, "document")
	var wait time.Duration
	if v := os.Getenv("HAGANE_EMBEDDING_QUERY_TIMEOUT"); v != "" {
		if wait, err = time.ParseDuration(v); err != nil || wait <= 0 {
			return codegraph.Semantic{}, nil, fmt.Errorf("HAGANE_EMBEDDING_QUERY_TIMEOUT: want a duration such as 10s, got %q", v)
		}
	}
	slog.Info("semantic code search", "model", c.model.Name, "in_process", c.local != nil)
	// A search across repos asks for its query's embedding once per repo.
	cached := embeddings.NewQueryCache(p, 1024, 10*time.Minute)
	return codegraph.Semantic{Provider: cached, MinSimilarity: c.minSim, QueryTimeout: wait, Logger: slog.Default()}, batches, nil
}

// observedProvider records an embedding provider's latency and errors in
// the code graph's metrics (codeboard_embedding_*), by purpose: query for
// searches, document for the workers.
type observedProvider struct {
	embeddings.EmbeddingProvider
	m       *telemetry.Metrics
	purpose string
}

func (p observedProvider) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	start := time.Now()
	v, err := p.EmbeddingProvider.Embed(ctx, texts)
	p.m.Embedding(p.Model().Name, p.purpose, time.Since(start), err)
	return v, err
}

func observed(p embeddings.EmbeddingProvider, m *telemetry.Metrics, purpose string) embeddings.EmbeddingProvider {
	if p == nil || m == nil {
		return p
	}
	return observedProvider{EmbeddingProvider: p, m: m, purpose: purpose}
}
