package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
)

func TestLoadEmbeddingConfig(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"model.onnx", "vocab.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}

	if _, ok, err := loadEmbeddingConfig(env()); ok || err != nil {
		t.Fatalf("nothing set: ok %v err %v", ok, err)
	}
	if _, _, err := loadEmbeddingConfig(env("HAGANE_OLLAMA_URL", "http://o", "HAGANE_ONNX_MODEL_DIR", dir)); err == nil {
		t.Fatal("both providers were accepted")
	}

	c, ok, err := loadEmbeddingConfig(env("HAGANE_OLLAMA_URL", "http://o"))
	if !ok || err != nil || c.local != nil || c.model.Name != "nomic-embed-text" {
		t.Fatalf("ollama: %+v %v %v", c, ok, err)
	}

	// In process: the known model's settings, and threads bounded by Go's.
	c, ok, err = loadEmbeddingConfig(env("HAGANE_ONNX_MODEL_DIR", dir, "HAGANE_ONNX_CONCURRENCY", "2"))
	if !ok || err != nil || c.local == nil {
		t.Fatalf("onnx: %+v %v %v", c, ok, err)
	}
	if c.model.Name != "bge-small-en-v1.5" || c.model.Dimensions == 0 || c.local.Pooling != embeddings.PoolCLS || !c.local.Lowercase ||
		c.local.MaxTokens != 512 || c.local.Concurrency != 2 || c.local.Threads != runtime.GOMAXPROCS(0) || c.local.ModelDir != dir {
		t.Fatalf("onnx settings: %+v %+v", c.model, *c.local)
	}

	for _, bad := range [][]string{
		{"HAGANE_ONNX_MODEL_DIR", t.TempDir()}, // no model files
		{"HAGANE_ONNX_MODEL_DIR", dir, "HAGANE_ONNX_LOWERCASE", "maybe"},
		{"HAGANE_ONNX_MODEL_DIR", dir, "HAGANE_ONNX_THREADS", "many"},
		{"HAGANE_ONNX_MODEL_DIR", dir, "HAGANE_ONNX_POOLING", "max"},
		{"HAGANE_ONNX_MODEL_DIR", dir, "HAGANE_EMBEDDING_MODEL", "unknown-model"}, // no pooling, no dimensions
	} {
		if _, _, err := loadEmbeddingConfig(env(bad...)); err == nil {
			t.Errorf("%s: accepted", strings.Join(bad, " "))
		}
	}
}
