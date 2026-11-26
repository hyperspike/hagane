//go:build !onnx

package embeddings

import "context"

const onnxBuilt = false

// Local is the in-process ONNX provider. This build has no ONNX support;
// see onnx.go (build tag onnx).
type Local struct{}

// NewLocal reports ErrLocalUnsupported: the default build is pure Go and
// static, and onnxruntime needs cgo.
func NewLocal(Model, LocalConfig) (*Local, error) { return nil, ErrLocalUnsupported }

func (*Local) Model() Model { return Model{} }

func (*Local) Close() error { return nil }

func (*Local) Embed(context.Context, []string) ([][]float32, error) {
	return nil, ErrLocalUnsupported
}
