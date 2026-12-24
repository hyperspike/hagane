//go:build !onnx

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A binary without the onnx tag says how to get one, rather than
// starting without semantic search.
func TestSemanticNeedsOnnxBuild(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"model.onnx", "vocab.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HAGANE_OLLAMA_URL", "")
	t.Setenv("HAGANE_ONNX_MODEL_DIR", dir)
	if _, _, err := semantic(nil); err == nil || !strings.Contains(err.Error(), "make build-onnx") {
		t.Fatalf("err %v", err)
	}
}
