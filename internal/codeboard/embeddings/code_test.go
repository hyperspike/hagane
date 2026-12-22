package embeddings

import (
	"bytes"
	"strings"
	"testing"
)

func TestCodeNodeText(t *testing.T) {
	got := CodeNodeText("method", "Allow", "ratelimit.Limiter.Allow", "internal/ratelimit/limiter.go",
		"func (l *Limiter) Allow(key string) bool", "Allow reports whether a request fits.")
	want := "method ratelimit.Limiter.Allow\nfunc (l *Limiter) Allow(key string) bool\nAllow reports whether a request fits.\nin internal/ratelimit/limiter.go"
	if got != want {
		t.Fatalf("CodeNodeText =\n%q\nwant\n%q", got, want)
	}
	if got := CodeNodeText("constant", "maxSummary", "", "emit.go", "", ""); got != "constant maxSummary\nin emit.go" {
		t.Fatalf("minimal node text = %q", got)
	}
}

func TestCodeTextHashCoversPrefix(t *testing.T) {
	a := Model{Name: "m", Dimensions: 4}
	b := a
	b.DocumentPrefix = "search_document: "
	if bytes.Equal(codeTextHash(a, "x"), codeTextHash(b, "x")) {
		t.Fatal("changing the document prefix must force re-embedding")
	}
	if len(codeTextHash(a, "x")) != 32 {
		t.Fatal("hash must be 32 bytes (the column CHECK)")
	}
}

func TestCodeIndexName(t *testing.T) {
	long := Model{Name: strings.Repeat("a", 90) + ":v2", Dimensions: 8}
	for _, m := range []Model{{Name: "nomic-embed-text", Dimensions: 768}, {Name: "bge-small-en-v1.5", Dimensions: 384}, long} {
		n := m.CodeIndexName()
		if len(n) > 63 || !strings.HasPrefix(n, "code_embeddings_") || n == m.IndexName() {
			t.Errorf("%s: code index name %q", m.Name, n)
		}
	}
	// Matches what migration 00014 derives in SQL for the default model.
	if got := (Model{Name: "nomic-embed-text"}).CodeIndexName(); got != "code_embeddings_nomic_embed_text_a4134b0e_hnsw" {
		t.Errorf("nomic code index = %s", got)
	}
}
