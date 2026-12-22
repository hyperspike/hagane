package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
)

func clearEmbeddingEnv(t *testing.T) {
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "CODEBOARD_EMBEDDING_") || strings.HasPrefix(k, "CODEBOARD_ONNX") ||
			k == "CODEBOARD_OLLAMA_URL" || k == "CODEBOARD_VECTOR_MIN_SIMILARITY" || k == "CODEBOARD_CONFLICT_SIMILARITY" {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
	}
}

func modelDir(t *testing.T) string {
	dir := t.TempDir()
	for _, f := range []string{"model.onnx", "vocab.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestEmbeddingSettingsDisabledWithoutProvider(t *testing.T) {
	clearEmbeddingEnv(t)
	s, err := loadEmbeddingSettings()
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.provider(nil, "query")
	if err != nil || p != nil {
		t.Fatalf("provider = %v, %v; want disabled", p, err)
	}
}

func TestEmbeddingSettingsOllamaByURL(t *testing.T) {
	clearEmbeddingEnv(t)
	t.Setenv("CODEBOARD_OLLAMA_URL", "http://ollama:11434")
	s, err := loadEmbeddingSettings()
	if err != nil {
		t.Fatal(err)
	}
	if s.kind != providerOllama || s.model.Name != "nomic-embed-text" || s.model.Dimensions != 768 {
		t.Fatalf("settings = %+v", s)
	}
}

func TestEmbeddingSettingsONNXDefaults(t *testing.T) {
	clearEmbeddingEnv(t)
	dir := modelDir(t)
	t.Setenv("CODEBOARD_EMBEDDING_PROVIDER", "onnx")
	t.Setenv("CODEBOARD_ONNX_MODEL_DIR", dir)
	t.Setenv("CODEBOARD_ONNX_THREADS", "4")
	s, err := loadEmbeddingSettings()
	if err != nil {
		t.Fatal(err)
	}
	if s.model.Name != "bge-small-en-v1.5" || s.model.Dimensions != 384 || s.minSimilarity == 0 {
		t.Fatalf("model = %+v, min similarity %v", s.model, s.minSimilarity)
	}
	if s.local.Pooling != embeddings.PoolCLS || !s.local.Lowercase || s.local.MaxTokens != 512 ||
		s.local.Threads != 4 || s.local.ModelDir != dir {
		t.Fatalf("local = %+v", s.local)
	}
}

// Unset, the intra-op threads follow GOMAXPROCS rather than onnxruntime's
// thread per physical core, which GOMAXPROCS does not limit.
func TestEmbeddingSettingsONNXThreadsFollowGOMAXPROCS(t *testing.T) {
	clearEmbeddingEnv(t)
	t.Setenv("CODEBOARD_EMBEDDING_PROVIDER", "onnx")
	t.Setenv("CODEBOARD_ONNX_MODEL_DIR", modelDir(t))
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(3))
	s, err := loadEmbeddingSettings()
	if err != nil {
		t.Fatal(err)
	}
	if s.local.Threads != 3 {
		t.Fatalf("threads = %d, want GOMAXPROCS 3", s.local.Threads)
	}
}

func TestEmbeddingSettingsRejects(t *testing.T) {
	dir := modelDir(t)
	cases := map[string]map[string]string{
		"unknown provider":       {"CODEBOARD_EMBEDDING_PROVIDER": "openai"},
		"ollama without url":     {"CODEBOARD_EMBEDDING_PROVIDER": "ollama"},
		"onnx without model dir": {"CODEBOARD_EMBEDDING_PROVIDER": "onnx"},
		"onnx missing files": {"CODEBOARD_EMBEDDING_PROVIDER": "onnx",
			"CODEBOARD_ONNX_MODEL_DIR": t.TempDir()},
		"onnx unknown model without pooling": {"CODEBOARD_EMBEDDING_PROVIDER": "onnx",
			"CODEBOARD_ONNX_MODEL_DIR": dir, "CODEBOARD_EMBEDDING_MODEL": "my-encoder", "CODEBOARD_EMBEDDING_DIMENSIONS": "256"},
		"onnx bad pooling": {"CODEBOARD_EMBEDDING_PROVIDER": "onnx",
			"CODEBOARD_ONNX_MODEL_DIR": dir, "CODEBOARD_ONNX_POOLING": "max"},
		"onnx bad threads": {"CODEBOARD_EMBEDDING_PROVIDER": "onnx",
			"CODEBOARD_ONNX_MODEL_DIR": dir, "CODEBOARD_ONNX_THREADS": "many"},
	}
	for name, envs := range cases {
		t.Run(name, func(t *testing.T) {
			clearEmbeddingEnv(t)
			for k, v := range envs {
				t.Setenv(k, v)
			}
			if _, err := loadEmbeddingSettings(); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestEmbeddingSettingsONNXUnknownModel(t *testing.T) {
	clearEmbeddingEnv(t)
	t.Setenv("CODEBOARD_EMBEDDING_PROVIDER", "onnx")
	t.Setenv("CODEBOARD_ONNX_MODEL_DIR", modelDir(t))
	t.Setenv("CODEBOARD_EMBEDDING_MODEL", "my-encoder")
	t.Setenv("CODEBOARD_EMBEDDING_DIMENSIONS", "256")
	t.Setenv("CODEBOARD_ONNX_POOLING", "mean")
	t.Setenv("CODEBOARD_ONNX_LOWERCASE", "true")
	s, err := loadEmbeddingSettings()
	if err != nil {
		t.Fatal(err)
	}
	if s.local.Pooling != embeddings.PoolMean || !s.local.Lowercase || s.local.MaxTokens != 512 {
		t.Fatalf("local = %+v", s.local)
	}
}
