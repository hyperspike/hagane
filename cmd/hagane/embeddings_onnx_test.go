//go:build onnx

package main

import (
	"context"
	"os"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
)

// With the model and onnxruntime at hand, Hagane's configuration embeds
// queries and symbols in process, with one provider for both.
func TestSemanticInProcess(t *testing.T) {
	dir := os.Getenv("CODEBOARD_TEST_ONNX_MODEL_DIR")
	if dir == "" {
		t.Skip("set CODEBOARD_TEST_ONNX_MODEL_DIR (bge-small-en-v1.5 model.onnx + vocab.txt) and CODEBOARD_ONNXRUNTIME_LIB")
	}
	t.Setenv("HAGANE_OLLAMA_URL", "")
	t.Setenv("HAGANE_ONNX_MODEL_DIR", dir)
	t.Setenv("HAGANE_ONNXRUNTIME_LIB", os.Getenv("CODEBOARD_ONNXRUNTIME_LIB"))
	sem, batches, err := semantic(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	q, err := embeddings.EmbedQuery(ctx, sem.Provider, "parse a configuration file")
	if err != nil {
		t.Fatal(err)
	}
	docs, err := embeddings.EmbedDocuments(ctx, batches, []string{"func ParseConfig(path string) (*Config, error)", "func DrawCircle(r float64)"})
	if err != nil {
		t.Fatal(err)
	}
	dot := func(a, b []float32) (s float32) {
		for i := range a {
			s += a[i] * b[i]
		}
		return s
	}
	if len(q) != 384 || dot(q, docs[0]) <= dot(q, docs[1]) {
		t.Fatalf("dimensions %d; similarity to the parser %.3f, to the circle %.3f", len(q), dot(q, docs[0]), dot(q, docs[1]))
	}
}
