package cache

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/valkey-io/valkey-go"
	"golang.org/x/sync/singleflight"
	"google.golang.org/protobuf/proto"

	"github.com/hyperspike/hagane/internal/metrics"
)

// DefaultMaxValue is the largest encoded value Results stores, unless
// HAGANE_CACHE_MAX_VALUE says otherwise.
const DefaultMaxValue = 5 << 20

// The time a Valkey call may take before it counts as failed, and how long
// Valkey is left alone after a failure, so that a slow or missing Valkey
// costs a request at most one short wait every few seconds.
const (
	readTimeout  = 250 * time.Millisecond
	writeTimeout = time.Second
	downFor      = 5 * time.Second
)

// Results is the read-through cache of results that can be computed
// again: everything in it may be evicted or lost at any time and only
// costs a recompute. A nil *Results, or one without Valkey, computes every
// time. Nothing that must stay true may depend on it, and no secret goes
// in it (docs/design/caching.md).
type Results struct {
	s    store // nil: no Valkey
	max  int
	sf   singleflight.Group
	down atomic.Int64 // unix nanoseconds until which Valkey is skipped
	now  func() time.Time
}

// store is where Results keeps values: Valkey, or a map in tests.
type store interface {
	get(ctx context.Context, key string) ([]byte, bool, error)
	set(ctx context.Context, key string, v []byte, ttl time.Duration) error
}

// NewResults is a results cache in c, storing values of at most max bytes
// (DefaultMaxValue when max is 0). With a nil c it computes every time.
func NewResults(c *Cache, max int) *Results {
	if c == nil {
		return nil
	}
	return newResults(valkeyStore{c.Client}, max)
}

func newResults(s store, max int) *Results {
	if max <= 0 {
		max = DefaultMaxValue
	}
	return &Results{s: s, max: max, now: time.Now}
}

// Kind is one kind of result: its name in keys and metrics, its format
// version (raised whenever its encoding changes, so that old values are
// never read as new ones), how long a value is kept (an hour when TTL is
// 0: every key expires), and its encoding.
type Kind[T any] struct {
	Name    string
	Version int
	TTL     time.Duration
	Encode  func(T) ([]byte, error)
	Decode  func([]byte) (T, error)
}

// JSON is a kind encoded as JSON.
func JSON[T any](name string, version int, ttl time.Duration) Kind[T] {
	return Kind[T]{Name: name, Version: version, TTL: ttl,
		Encode: func(v T) ([]byte, error) { return json.Marshal(v) },
		Decode: func(b []byte) (T, error) {
			var v T
			err := json.Unmarshal(b, &v)
			return v, err
		}}
}

// Proto is a kind encoded as protobuf; newT makes an empty message.
func Proto[T proto.Message](name string, version int, ttl time.Duration, newT func() T) Kind[T] {
	return Kind[T]{Name: name, Version: version, TTL: ttl,
		Encode: func(v T) ([]byte, error) { return proto.MarshalOptions{Deterministic: true}.Marshal(v) },
		Decode: func(b []byte) (T, error) {
			v := newT()
			err := proto.Unmarshal(b, v)
			return v, err
		}}
}

// Key is the Valkey key of key in kind k.
func Key[T any](k Kind[T], key string) string {
	return "hagane:c:" + k.Name + ":v" + strconv.Itoa(k.Version) + ":" + key
}

// Get is key's value in kind k: from the cache, or else computed by
// compute, stored, and returned. A Valkey failure is a miss. compute's
// error is returned as it is, and nothing is stored.
//
// Concurrent misses on one key in this process share one computation, but
// each caller gets its own decoded copy, so a caller may change what it
// gets without changing another's.
func Get[T any](ctx context.Context, r *Results, k Kind[T], key string, compute func(context.Context) (T, error)) (T, error) {
	if r == nil || r.s == nil {
		return compute(ctx)
	}
	full := Key(k, key)
	var (
		mine T
		led  bool
	)
	b, err, _ := r.sf.Do(full, func() (any, error) {
		led = true
		if b, ok := r.read(ctx, k.Name, full); ok {
			v, err := k.Decode(b)
			if err == nil {
				metrics.CacheRequest(k.Name, "hit")
				mine = v
				return b, nil
			}
			// Unreadable: computed again and overwritten.
		}
		v, err := compute(ctx)
		if err != nil {
			return nil, err
		}
		mine = v
		enc, err := k.Encode(v)
		if err != nil || len(enc) > r.max {
			metrics.CacheRequest(k.Name, "skipped")
			return nil, nil
		}
		ttl := k.TTL
		if ttl <= 0 {
			ttl = time.Hour
		}
		r.write(ctx, k.Name, full, enc, ttl)
		return enc, nil
	})
	if led {
		return mine, err
	}
	// Another caller led. Its compute's error is its own when it was its
	// context that ended, and it left nothing to share when the value
	// wasn't stored: compute here then.
	if err != nil {
		if (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) && ctx.Err() == nil {
			return compute(ctx)
		}
		var zero T
		return zero, err
	}
	enc, _ := b.([]byte)
	if enc == nil {
		return compute(ctx)
	}
	v, derr := k.Decode(enc)
	if derr != nil {
		return compute(ctx)
	}
	return v, nil
}

// read is key's stored value, if Valkey has one and answers in time; a
// miss is counted here, a hit by the caller once it has decoded.
func (r *Results) read(ctx context.Context, kind, key string) ([]byte, bool) {
	if r.now().UnixNano() < r.down.Load() {
		metrics.CacheRequest(kind, "down")
		return nil, false
	}
	rctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	b, ok, err := r.s.get(rctx, key)
	switch {
	case err != nil:
		r.failed(ctx, err)
		metrics.CacheRequest(kind, "error")
		return nil, false
	case !ok:
		metrics.CacheRequest(kind, "miss")
		return nil, false
	}
	return b, true
}

// write stores v at key for ttl, without letting the request's end cancel
// it half way.
func (r *Results) write(ctx context.Context, kind, key string, v []byte, ttl time.Duration) {
	if r.now().UnixNano() < r.down.Load() {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := r.s.set(wctx, key, v, ttl); err != nil {
		r.failed(ctx, err)
		return
	}
	metrics.CacheStored(kind, len(v))
}

// failed counts a Valkey failure and leaves Valkey alone for a while; the
// request's own end is not Valkey's failure.
func (r *Results) failed(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	metrics.CacheError("cache")
	r.down.Store(r.now().Add(downFor).UnixNano())
	slog.WarnContext(ctx, "cache: valkey failed; computing without it for a while", "err", err, "for", downFor)
}

type valkeyStore struct{ c valkey.Client }

func (s valkeyStore) get(ctx context.Context, key string) ([]byte, bool, error) {
	b, err := s.c.Do(ctx, s.c.B().Get().Key(key).Build()).AsBytes()
	if valkey.IsValkeyNil(err) {
		return nil, false, nil
	}
	return b, err == nil, err
}

func (s valkeyStore) set(ctx context.Context, key string, v []byte, ttl time.Duration) error {
	return s.c.Do(ctx, s.c.B().Set().Key(key).Value(valkey.BinaryString(v)).Px(ttl).Build()).Error()
}

// NewMemoryResults is a results cache in this process's memory, holding at
// most n values (each expiring as in Valkey), for tests and for anything
// that wants to see what is stored (Keys).
func NewMemoryResults(n, max int) *Results {
	return newResults(&memoryStore{n: n, m: map[string]memoryValue{}, now: time.Now}, max)
}

// Keys is the keys a memory cache holds, unexpired; nil for any other.
func (r *Results) Keys() []string {
	if r == nil {
		return nil
	}
	m, ok := r.s.(*memoryStore)
	if !ok {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k, v := range m.m {
		if m.now().Before(v.until) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

type memoryValue struct {
	v     []byte
	until time.Time
}

type memoryStore struct {
	mu  sync.Mutex
	n   int
	m   map[string]memoryValue
	now func() time.Time
}

func (s *memoryStore) get(_ context.Context, key string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	if !ok || !s.now().Before(v.until) {
		return nil, false, nil
	}
	return v.v, true, nil
}

func (s *memoryStore) set(_ context.Context, key string, v []byte, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.m[key]; !ok && len(s.m) >= s.n {
		clear(s.m)
	}
	s.m[key] = memoryValue{v: slices.Clone(v), until: s.now().Add(ttl)}
	return nil
}
