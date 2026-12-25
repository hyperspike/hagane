package cache

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// mapStore is a store in memory that can be made to fail.
type mapStore struct {
	mu   sync.Mutex
	m    map[string][]byte
	ttl  map[string]time.Duration
	fail bool
	sets int
}

func newMapStore() *mapStore {
	return &mapStore{m: map[string][]byte{}, ttl: map[string]time.Duration{}}
}

func (s *mapStore) get(_ context.Context, key string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return nil, false, errors.New("valkey is down")
	}
	b, ok := s.m[key]
	return b, ok, nil
}

func (s *mapStore) set(_ context.Context, key string, v []byte, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("valkey is down")
	}
	s.m[key], s.ttl[key] = append([]byte(nil), v...), ttl
	s.sets++
	return nil
}

var words = JSON[[]string]("test-words", 1, time.Minute)

// counter is a compute that counts its calls.
func counter(n *atomic.Int32, v []string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) {
		n.Add(1)
		return append([]string(nil), v...), nil
	}
}

// No Valkey: every Get computes.
func TestNoValkey(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int32
	for _, r := range []*Results{nil, NewResults(nil, 0)} {
		for range 2 {
			if v, err := Get(ctx, r, words, "k", counter(&n, []string{"a"})); err != nil || len(v) != 1 {
				t.Fatalf("got %v, %v", v, err)
			}
		}
	}
	if n.Load() != 4 {
		t.Fatalf("computed %d times, want every time (4)", n.Load())
	}
	if k := (*Results)(nil).Keys(); k != nil {
		t.Fatalf("no cache holds %q", k)
	}
}

// A miss computes and stores for the kind's TTL; a hit doesn't compute,
// and each caller's copy is its own.
func TestHitAndMiss(t *testing.T) {
	ctx := context.Background()
	s := newMapStore()
	r := newResults(s, 0)
	var n atomic.Int32
	v, err := Get(ctx, r, words, "k", counter(&n, []string{"a", "b"}))
	if err != nil || strings.Join(v, ",") != "a,b" {
		t.Fatalf("miss: %v, %v", v, err)
	}
	v[0] = "changed"
	w, err := Get(ctx, r, words, "k", counter(&n, []string{"x"}))
	if err != nil || strings.Join(w, ",") != "a,b" {
		t.Fatalf("hit: %v, %v; want the stored a,b, unchanged by the first caller", w, err)
	}
	if n.Load() != 1 {
		t.Fatalf("computed %d times, want once", n.Load())
	}
	key := "hagane:c:test-words:v1:k"
	if s.ttl[key] != time.Minute {
		t.Fatalf("stored at %v for %v, want %s for a minute", s.m, s.ttl[key], key)
	}
	// Another version is another key: never read as this one.
	if _, err := Get(ctx, r, JSON[[]string]("test-words", 2, time.Minute), "k", counter(&n, []string{"c"})); err != nil || n.Load() != 2 {
		t.Fatalf("version 2 computed %d times in all (%v), want its own miss", n.Load(), err)
	}
}

// A compute error is returned and nothing is stored; too large a value is
// returned and not stored; an unreadable value is computed again and
// overwritten; a kind without a TTL still expires.
func TestNotStored(t *testing.T) {
	ctx := context.Background()
	s := newMapStore()
	r := newResults(s, 16)
	boom := errors.New("boom")
	if _, err := Get(ctx, r, words, "err", func(context.Context) ([]string, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("got %v, want compute's error", err)
	}
	big := []string{strings.Repeat("x", 32)}
	if v, err := Get(ctx, r, words, "big", func(context.Context) ([]string, error) { return big, nil }); err != nil || len(v) != 1 {
		t.Fatalf("too large: %v, %v; want the value, unstored", v, err)
	}
	if s.sets != 0 {
		t.Fatalf("%d values stored, want none", s.sets)
	}
	s.m["hagane:c:test-words:v1:bad"] = []byte("{not json")
	var n atomic.Int32
	if v, err := Get(ctx, r, words, "bad", counter(&n, []string{"ok"})); err != nil || v[0] != "ok" || n.Load() != 1 {
		t.Fatalf("unreadable: %v, %v, computed %d", v, err, n.Load())
	}
	if string(s.m["hagane:c:test-words:v1:bad"]) != `["ok"]` {
		t.Fatalf("not overwritten: %q", s.m["hagane:c:test-words:v1:bad"])
	}
	forever := JSON[[]string]("test-forever", 1, 0)
	if _, err := Get(ctx, r, forever, "k", counter(&n, nil)); err != nil || s.ttl["hagane:c:test-forever:v1:k"] != time.Hour {
		t.Fatalf("a kind with no TTL stored for %v (%v), want an hour", s.ttl["hagane:c:test-forever:v1:k"], err)
	}
}

// When Valkey fails, Get computes, and Valkey is left alone for a while,
// then tried again.
func TestValkeyDown(t *testing.T) {
	ctx := context.Background()
	s := newMapStore()
	r := newResults(s, 0)
	now := time.Unix(1_700_000_000, 0)
	r.now = func() time.Time { return now }
	s.fail = true
	var n atomic.Int32
	for range 3 {
		if v, err := Get(ctx, r, words, "k", counter(&n, []string{"a"})); err != nil || v[0] != "a" {
			t.Fatalf("with Valkey down: %v, %v", v, err)
		}
	}
	if n.Load() != 3 {
		t.Fatalf("computed %d times, want each time (3)", n.Load())
	}
	s.fail = false
	if _, err := Get(ctx, r, words, "k", counter(&n, []string{"a"})); err != nil || s.sets != 0 {
		t.Fatalf("within %v of the failure Valkey was used (%d sets, %v)", downFor, s.sets, err)
	}
	now = now.Add(downFor + time.Second)
	if _, err := Get(ctx, r, words, "k", counter(&n, []string{"a"})); err != nil || s.sets != 1 {
		t.Fatalf("after %v Valkey wasn't tried again (%d sets, %v)", downFor, s.sets, err)
	}
}

// Concurrent misses on one key compute once; a caller whose leader's
// context ended computes for itself.
func TestShared(t *testing.T) {
	s := newMapStore()
	r := newResults(s, 0)
	var n atomic.Int32
	release := make(chan struct{})
	slow := func(context.Context) ([]string, error) {
		n.Add(1)
		<-release
		return []string{"v"}, nil
	}
	var wg sync.WaitGroup
	results := make([][]string, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = Get(context.Background(), r, words, "shared", slow)
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if n.Load() != 1 {
		t.Fatalf("computed %d times for 8 concurrent misses, want once", n.Load())
	}
	results[0][0] = "changed"
	for i, v := range results[1:] {
		if len(v) != 1 || v[0] != "v" {
			t.Fatalf("caller %d got %v", i+1, v)
		}
	}

	lctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	go func() {
		_, _ = Get(lctx, r, words, "cancelled", func(ctx context.Context) ([]string, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}()
	<-started
	done := make(chan []string)
	go func() {
		v, _ := Get(context.Background(), r, words, "cancelled", counter(&n, []string{"mine"}))
		done <- v
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if v := <-done; len(v) != 1 || v[0] != "mine" {
		t.Fatalf("after the leader's context ended, got %v, want its own value", v)
	}
}

// Protobuf kinds round-trip.
func TestProto(t *testing.T) {
	ctx := context.Background()
	r := newResults(newMapStore(), 0)
	k := Proto("test-proto", 1, time.Minute, func() *wrapperspb.StringValue { return &wrapperspb.StringValue{} })
	for range 2 {
		v, err := Get(ctx, r, k, "k", func(context.Context) (*wrapperspb.StringValue, error) { return wrapperspb.String("hello"), nil })
		if err != nil || v.GetValue() != "hello" {
			t.Fatalf("got %v, %v", v, err)
		}
	}
}

// Against Valkey itself: a value is stored with its TTL and read back.
func TestResultsValkey(t *testing.T) {
	if os.Getenv("HAGANE_TEST_NO_DOCKER") != "" {
		t.Skip("no Docker")
	}
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true,
		ContainerRequest: testcontainers.ContainerRequest{Image: "valkey/valkey:8.1-alpine", ExposedPorts: []string{"6379/tcp"},
			WaitingFor: wait.ForLog("Ready to accept connections").WithStartupTimeout(60 * time.Second)}})
	if err != nil {
		t.Fatalf("valkey: %v", err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(context.Background()) })
	ep, err := ctr.PortEndpoint(ctx, "6379/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Open(ctx, Config{URL: "valkey://" + ep})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := NewResults(c, 0)
	var n atomic.Int32
	for range 2 {
		if v, err := Get(ctx, r, words, "valkey", counter(&n, []string{"a"})); err != nil || v[0] != "a" {
			t.Fatalf("got %v, %v", v, err)
		}
	}
	if n.Load() != 1 {
		t.Fatalf("computed %d times, want once", n.Load())
	}
	ttl, err := c.Client.Do(ctx, c.Client.B().Pttl().Key(Key(words, "valkey")).Build()).AsInt64()
	if err != nil || ttl <= 0 || ttl > 60_000 {
		t.Fatalf("the key expires in %dms (%v), want within a minute", ttl, err)
	}
	// A miss in Valkey is a miss, not a failure.
	if _, err := Get(ctx, r, words, "other", counter(&n, []string{"b"})); err != nil || r.down.Load() != 0 {
		t.Fatalf("a miss marked Valkey down (%v)", err)
	}
}

// Local keeps the last n values in the process, in front of Results, and
// works without Results.
func TestLocal(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int32
	for _, r := range []*Results{nil, newResults(newMapStore(), 0)} {
		n.Store(0)
		l := NewLocal(r, words, 2)
		for _, k := range []string{"a", "a", "b", "c", "a"} {
			if _, err := l.Get(ctx, k, counter(&n, []string{k})); err != nil {
				t.Fatal(err)
			}
		}
		// a, b, c miss; a is the first evicted, so it is computed again
		// without Results and read from it with.
		want := int32(4)
		if r != nil {
			want = 3
		}
		if n.Load() != want {
			t.Fatalf("with Results %v: computed %d times, want %d", r != nil, n.Load(), want)
		}
	}
}
