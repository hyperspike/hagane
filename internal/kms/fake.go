package kms

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"sync"
	"sync/atomic"
)

// FakeKEK is a KEK in memory, for tests: it can be disabled and enabled
// as a KMS key can, made unreachable, and it counts its calls.
type FakeKEK struct {
	aead        cipher.AEAD
	disabled    atomic.Bool
	unreachable atomic.Bool
	calls       atomic.Int64
}

// NewFakeKEK is a FakeKEK on a new random key.
func NewFakeKEK() *FakeKEK {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	b, _ := aes.NewCipher(k)
	g, _ := cipher.NewGCM(b)
	return &FakeKEK{aead: g}
}

// SetDisabled disables or enables the key.
func (f *FakeKEK) SetDisabled(v bool) { f.disabled.Store(v) }

// SetUnreachable makes the KMS answer nothing, or answer again.
func (f *FakeKEK) SetUnreachable(v bool) { f.unreachable.Store(v) }

// Calls is how many wraps and unwraps were asked.
func (f *FakeKEK) Calls() int64 { return f.calls.Load() }

func (f *FakeKEK) check() error {
	f.calls.Add(1)
	if f.unreachable.Load() {
		return errors.New("fake kms: connection refused")
	}
	if f.disabled.Load() {
		return refused(errors.New("fake kms: DisabledException"))
	}
	return nil
}

func (f *FakeKEK) Wrap(_ context.Context, dek, aad []byte) ([]byte, error) {
	if err := f.check(); err != nil {
		return nil, err
	}
	n := make([]byte, f.aead.NonceSize())
	_, _ = rand.Read(n)
	return f.aead.Seal(n, n, dek, aad), nil
}

func (f *FakeKEK) Unwrap(_ context.Context, w, aad []byte) ([]byte, error) {
	if err := f.check(); err != nil {
		return nil, err
	}
	n := f.aead.NonceSize()
	if len(w) < n {
		return nil, refused(errors.New("fake kms: InvalidCiphertextException"))
	}
	pt, err := f.aead.Open(nil, w[:n], w[n:], aad)
	if err != nil {
		return nil, refused(errors.New("fake kms: InvalidCiphertextException"))
	}
	return pt, nil
}

// FakeKMS hands out a FakeKEK per key name, for Providers.Fake.
type FakeKMS struct {
	mu   sync.Mutex
	keys map[string]*FakeKEK
}

// Key is the fake key called name, made on first use.
func (m *FakeKMS) Key(name string) *FakeKEK {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.keys == nil {
		m.keys = map[string]*FakeKEK{}
	}
	k := m.keys[name]
	if k == nil {
		k = NewFakeKEK()
		m.keys[name] = k
	}
	return k
}

// Open is for Providers.Fake.
func (m *FakeKMS) Open(c Config) (KEK, error) { return m.Key(c.Key), nil }
