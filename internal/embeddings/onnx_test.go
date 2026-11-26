//go:build onnx

package embeddings

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// newTestLocal loads bge-small-en-v1.5 from CODEBOARD_TEST_ONNX_MODEL_DIR
// with the library in CODEBOARD_ONNXRUNTIME_LIB (make test-onnx).
func newTestLocal(t *testing.T) *Local {
	t.Helper()
	dir := os.Getenv("CODEBOARD_TEST_ONNX_MODEL_DIR")
	if dir == "" {
		t.Skip("set CODEBOARD_TEST_ONNX_MODEL_DIR (bge-small-en-v1.5 model.onnx + vocab.txt) and CODEBOARD_ONNXRUNTIME_LIB")
	}
	d, _ := KnownModel("bge-small-en-v1.5")
	cfg, _ := KnownLocal("bge-small-en-v1.5")
	cfg.ModelDir, cfg.LibraryPath, cfg.Concurrency = dir, os.Getenv("CODEBOARD_ONNXRUNTIME_LIB"), 2
	l, err := NewLocal(d.Model, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// TestLocalMatchesReference checks vectors against the Python onnxruntime
// reference, in one padded batch, so padding must not leak into CLS pooling.
func TestLocalMatchesReference(t *testing.T) {
	l := newTestLocal(t)
	ref := loadBGEReference(t)
	var texts []string
	for _, e := range ref.Embeddings {
		texts = append(texts, e.Text)
	}
	got, err := l.Embed(context.Background(), texts)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range ref.Embeddings {
		var dot float64
		for d := range e.Embedding {
			dot += float64(got[i][d]) * float64(e.Embedding[d])
		}
		if dot < 0.9999 {
			t.Errorf("text %d (%.40q): cosine with reference %.6f", i, e.Text, dot)
		}
	}
}

func TestLocalQueryAndDocumentSimilarity(t *testing.T) {
	l := newTestLocal(t)
	ctx := context.Background()
	q, err := EmbedQuery(ctx, l, "how do we undo a failed schema migration?")
	if err != nil {
		t.Fatal(err)
	}
	docs, err := EmbedDocuments(ctx, l, []string{
		"Database migrations are forward-only; roll back by writing a new migration that reverts the change.",
		"The portal uses a dark theme with a teal accent colour.",
	})
	if err != nil {
		t.Fatal(err)
	}
	related, unrelated := cosine(q, docs[0]), cosine(q, docs[1])
	if related <= unrelated {
		t.Fatalf("related %.3f <= unrelated %.3f", related, unrelated)
	}
}

func cosine(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

func TestLocalCancelled(t *testing.T) {
	l := newTestLocal(t)
	long := make([]string, 64)
	for i := range long {
		long[i] = repeatWords(500)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if _, err := l.Embed(ctx, long); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Embed with expired context: %v", err)
	}
	// The provider still works afterwards.
	if _, err := l.Embed(context.Background(), []string{"still alive"}); err != nil {
		t.Fatal(err)
	}
}

func repeatWords(n int) string {
	b := make([]byte, 0, n*6)
	for i := 0; i < n; i++ {
		b = append(b, "token "...)
	}
	return string(b)
}

func TestLocalRejectsWrongDimensions(t *testing.T) {
	l := newTestLocal(t)
	l.model.Dimensions = 768
	if _, err := l.Embed(context.Background(), []string{"x"}); !errors.Is(err, ErrDimensionMismatch) {
		t.Fatalf("Embed with misconfigured dimensions: %v", err)
	}
}
