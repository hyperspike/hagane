package embeddings

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
)

// Pooling turns a model's per-token hidden states into one vector.
type Pooling string

const (
	// PoolCLS takes the first ([CLS]) token's hidden state (BGE models).
	PoolCLS Pooling = "cls"
	// PoolMean averages the hidden states of non-padding tokens.
	PoolMean Pooling = "mean"
)

// LocalConfig configures the in-process ONNX provider. ModelDir holds
// model.onnx and vocab.txt (a BERT WordPiece vocab), as exported to
// Hugging Face's onnx/ layout.
type LocalConfig struct {
	ModelDir string
	// LibraryPath is the onnxruntime shared library (libonnxruntime.so.X.Y.Z).
	// Empty uses the platform loader's default search.
	LibraryPath string
	Pooling     Pooling
	// Lowercase lowercases and strips accents before WordPiece (uncased models).
	Lowercase bool
	// MaxTokens truncates inputs, including [CLS] and [SEP].
	MaxTokens int
	// Threads is onnxruntime's intra-op thread count (0: onnxruntime default).
	Threads int
	// Concurrency caps simultaneous inference calls (default 1). Each call
	// already uses Threads cores, so more rarely helps on CPU.
	Concurrency int
}

// ErrLocalUnsupported is returned by NewLocal in builds without the onnx tag.
var ErrLocalUnsupported = errors.New("this codeboard binary was built without ONNX support; build it with make build-onnx (tag onnx) or use CODEBOARD_OLLAMA_URL")

// knownLocal are ONNX settings for models in knownModels that run locally.
var knownLocal = map[string]LocalConfig{
	"bge-small-en-v1.5": {Pooling: PoolCLS, Lowercase: true, MaxTokens: 512},
}

// KnownLocal returns the built-in ONNX settings for a model name, if any.
func KnownLocal(name string) (LocalConfig, bool) {
	c, ok := knownLocal[name]
	return c, ok
}

// Validate checks the configuration and that the model files exist.
func (c LocalConfig) Validate() error {
	if c.ModelDir == "" {
		return errors.New("onnx provider needs a model directory")
	}
	for _, f := range []string{"model.onnx", "vocab.txt"} {
		if _, err := os.Stat(filepath.Join(c.ModelDir, f)); err != nil {
			return fmt.Errorf("onnx model directory: %w", err)
		}
	}
	if c.Pooling != PoolCLS && c.Pooling != PoolMean {
		return fmt.Errorf("onnx pooling %q must be %q or %q", c.Pooling, PoolCLS, PoolMean)
	}
	if c.MaxTokens < 2 {
		return fmt.Errorf("onnx max tokens %d must be at least 2", c.MaxTokens)
	}
	if c.Threads < 0 || c.Concurrency < 0 {
		return errors.New("onnx threads and concurrency must not be negative")
	}
	return nil
}

// pool reduces hidden states laid out as [batch][seq][dims] to one
// L2-normalized vector per row. mask[b][t] is 1 for real tokens.
func pool(hidden []float32, mask [][]int64, seq, dims int, how Pooling) [][]float32 {
	out := make([][]float32, len(mask))
	for b := range mask {
		row := hidden[b*seq*dims : (b+1)*seq*dims]
		v := make([]float32, dims)
		switch how {
		case PoolCLS:
			copy(v, row[:dims])
		case PoolMean:
			n := 0
			for t := 0; t < seq; t++ {
				if mask[b][t] == 0 {
					continue
				}
				n++
				for d := 0; d < dims; d++ {
					v[d] += row[t*dims+d]
				}
			}
			if n > 0 {
				for d := range v {
					v[d] /= float32(n)
				}
			}
		}
		out[b] = normalize(v)
	}
	return out
}

func normalize(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return v
	}
	inv := float32(1 / math.Sqrt(sum))
	for i := range v {
		v[i] *= inv
	}
	return v
}

// padBatch lays out token ids as a [batch][seq] matrix padded with id 0,
// returning flattened ids, attention mask and token types plus the 2-D mask.
func padBatch(rows [][]int64) (ids, attn, types []int64, mask [][]int64, seq int) {
	for _, r := range rows {
		seq = max(seq, len(r))
	}
	ids = make([]int64, len(rows)*seq)
	attn = make([]int64, len(rows)*seq)
	types = make([]int64, len(rows)*seq)
	mask = make([][]int64, len(rows))
	for b, r := range rows {
		copy(ids[b*seq:], r)
		m := attn[b*seq : (b+1)*seq]
		for t := range r {
			m[t] = 1
		}
		mask[b] = m
	}
	return ids, attn, types, mask, seq
}
