package cache

import (
	"context"

	lru "github.com/hashicorp/golang-lru/v2"
)

// Local is a kind cached at two levels: the n values this process used
// last, then Results. Without Results it is the process's cache alone, as
// the per-process maps it replaces were. Values from the first level are
// shared by every caller: they must never be changed.
type Local[T any] struct {
	l1 *lru.Cache[string, T]
	r  *Results
	k  Kind[T]
}

// NewLocal is kind k cached in the n values this process used last, in
// front of r (nil: none).
func NewLocal[T any](r *Results, k Kind[T], n int) *Local[T] {
	l1, err := lru.New[string, T](max(n, 1))
	if err != nil {
		panic(err) // only for a size below 1
	}
	return &Local[T]{l1: l1, r: r, k: k}
}

// Get is key's value: from this process, from Results, or computed.
// compute's error is returned and nothing is kept.
func (l *Local[T]) Get(ctx context.Context, key string, compute func(context.Context) (T, error)) (T, error) {
	if v, ok := l.l1.Get(key); ok {
		return v, nil
	}
	v, err := Get(ctx, l.r, l.k, key, compute)
	if err != nil {
		return v, err
	}
	l.l1.Add(key, v)
	return v, nil
}
