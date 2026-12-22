//go:build onnx

package embeddings

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sync"

	ort "github.com/yalue/onnxruntime_go"
)

// OnnxRuntimeAPIVersion is the onnxruntime release whose C API headers the
// bindings were built against; the shared library must match it.
const OnnxRuntimeAPIVersion = "1.31.0"

const onnxBuilt = true

// Local embeds text in-process with an ONNX encoder model through
// onnxruntime. It is built only with the onnx tag, because the bindings need
// cgo; the default codeboard binary stays static.
type Local struct {
	model   Model
	cfg     LocalConfig
	tok     *WordPiece
	sess    *ort.DynamicAdvancedSession
	inputs  []string
	typeIDs bool
	sem     chan struct{}
}

var (
	ortMu   sync.Mutex
	ortLib  string
	ortInit bool
)

// initRuntime loads the shared library once per process. onnxruntime has one
// environment per process, so every provider must use the same library.
func initRuntime(lib string) error {
	ortMu.Lock()
	defer ortMu.Unlock()
	if ortInit {
		if lib != ortLib {
			return fmt.Errorf("onnxruntime already loaded from %q, cannot also load %q", ortLib, lib)
		}
		return nil
	}
	if lib != "" {
		ort.SetSharedLibraryPath(lib)
	}
	if err := ort.InitializeEnvironment(); err != nil {
		return fmt.Errorf("load onnxruntime %s (%s): %w", OnnxRuntimeAPIVersion, lib, err)
	}
	ortLib, ortInit = lib, true
	return nil
}

// NewLocal loads the model in cfg.ModelDir. The model must take input_ids and
// attention_mask (and optionally token_type_ids) and return hidden states
// shaped [batch, sequence, m.Dimensions].
func NewLocal(m Model, cfg LocalConfig) (*Local, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Concurrency == 0 {
		cfg.Concurrency = 1
	}
	tok, err := LoadWordPiece(filepath.Join(cfg.ModelDir, "vocab.txt"), cfg.Lowercase)
	if err != nil {
		return nil, err
	}
	if err := initRuntime(cfg.LibraryPath); err != nil {
		return nil, err
	}
	path := filepath.Join(cfg.ModelDir, "model.onnx")
	ins, outs, err := ort.GetInputOutputInfo(path)
	if err != nil {
		return nil, fmt.Errorf("read onnx model: %w", err)
	}
	var names []string
	for _, in := range ins {
		names = append(names, in.Name)
	}
	for _, want := range []string{"input_ids", "attention_mask"} {
		if !slices.Contains(names, want) {
			return nil, fmt.Errorf("onnx model inputs %v lack %s", names, want)
		}
	}
	l := &Local{model: m, cfg: cfg, tok: tok, typeIDs: slices.Contains(names, "token_type_ids"),
		sem: make(chan struct{}, cfg.Concurrency)}
	l.inputs = []string{"input_ids", "attention_mask"}
	if l.typeIDs {
		l.inputs = append(l.inputs, "token_type_ids")
	}
	if len(ins) != len(l.inputs) {
		return nil, fmt.Errorf("onnx model has unsupported inputs %v", names)
	}
	output := ""
	for _, o := range outs {
		if o.Name == "last_hidden_state" {
			output = o.Name
		}
	}
	if output == "" && len(outs) > 0 {
		output = outs[0].Name
	}
	opts, err := ort.NewSessionOptions()
	if err != nil {
		return nil, err
	}
	defer func() { _ = opts.Destroy() }()
	if cfg.Threads > 0 {
		if err := opts.SetIntraOpNumThreads(cfg.Threads); err != nil {
			return nil, err
		}
	}
	// Idle pool threads would otherwise busy-wait for the next operator,
	// keeping every intra-op thread at 100% between batches. Embedding is
	// background throughput work, so the small latency cost is worth it.
	for _, key := range []string{"session.intra_op.allow_spinning", "session.inter_op.allow_spinning"} {
		if err := opts.AddSessionConfigEntry(key, "0"); err != nil {
			return nil, err
		}
	}
	l.sess, err = ort.NewDynamicAdvancedSession(path, l.inputs, []string{output}, opts)
	if err != nil {
		return nil, fmt.Errorf("load onnx model: %w", err)
	}
	return l, nil
}

func (l *Local) Model() Model { return l.model }

// Close releases the onnxruntime session.
func (l *Local) Close() error { return l.sess.Destroy() }

// Embed runs one batch. Inputs longer than MaxTokens are truncated, so very
// long memories are embedded from their beginning only (as with Ollama).
// Cancelling ctx terminates a running inference.
func (l *Local) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	select {
	case l.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-l.sem }()

	rows := make([][]int64, len(texts))
	for i, t := range texts {
		rows[i] = l.tok.Encode(t, l.cfg.MaxTokens)
	}
	ids, attn, types, mask, seq := padBatch(rows)
	shape := ort.NewShape(int64(len(rows)), int64(seq))
	var inputs []ort.Value
	defer func() {
		for _, v := range inputs {
			_ = v.Destroy()
		}
	}()
	for _, data := range [][]int64{ids, attn, types}[:len(l.inputs)] {
		t, err := ort.NewTensor(shape, data)
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, t)
	}
	outputs := []ort.Value{nil}
	if err := l.run(ctx, inputs, outputs); err != nil {
		return nil, err
	}
	defer func() { _ = outputs[0].Destroy() }()
	out, ok := outputs[0].(*ort.Tensor[float32])
	if !ok {
		return nil, fmt.Errorf("onnx model output is %T, want float32 tensor", outputs[0])
	}
	got := out.GetShape()
	if len(got) != 3 || got[0] != int64(len(rows)) || got[1] != int64(seq) {
		return nil, fmt.Errorf("onnx model output shape %v, want [%d %d dims]", got, len(rows), seq)
	}
	if int(got[2]) != l.model.Dimensions {
		return nil, fmt.Errorf("%w: model %s returned %d dimensions, configured %d",
			ErrDimensionMismatch, l.model.Name, got[2], l.model.Dimensions)
	}
	vecs := pool(out.GetData(), mask, seq, int(got[2]), l.cfg.Pooling)
	if err := checkVectors(l.model, len(texts), vecs); err != nil {
		return nil, err
	}
	return vecs, nil
}

// run executes the session, terminating it if ctx ends first.
func (l *Local) run(ctx context.Context, inputs, outputs []ort.Value) error {
	ro, err := ort.NewRunOptions()
	if err != nil {
		return err
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
			_ = ro.Terminate()
		case <-done:
		}
	}()
	err = l.sess.RunWithOptions(inputs, outputs, ro)
	close(done)
	wg.Wait()
	_ = ro.Destroy()
	if ctx.Err() != nil {
		if outputs[0] != nil {
			_ = outputs[0].Destroy()
			outputs[0] = nil
		}
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("onnx inference: %w", err)
	}
	return nil
}
