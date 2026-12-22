package embeddings

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type countingProvider struct {
	calls atomic.Int32
	gate  chan struct{} // when set, Embed waits for it
	fail  bool
}

func (p *countingProvider) Model() Model { return Model{Name: "test", Dimensions: 1} }

func (p *countingProvider) Embed(_ context.Context, texts []string) ([][]float32, error) {
	p.calls.Add(1)
	if p.gate != nil {
		<-p.gate
	}
	if p.fail {
		return nil, errors.New("down")
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = []float32{float32(len(t))}
	}
	return out, nil
}

func TestQueryCache(t *testing.T) {
	ctx := context.Background()
	p := &countingProvider{}
	c := NewQueryCache(p, 2, time.Minute)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }

	for range 3 {
		if v, err := EmbedQuery(ctx, c, "abc"); err != nil || v[0] != float32(len(queryText(c, "abc"))) {
			t.Fatalf("%v %v", v, err)
		}
	}
	if n := p.calls.Load(); n != 1 {
		t.Fatalf("one query, %d embeddings", n)
	}
	// A caller changing what it got doesn't change the cache.
	v, _ := EmbedQuery(ctx, c, "abc")
	v[0] = -1
	if v, _ := EmbedQuery(ctx, c, "abc"); v[0] == -1 {
		t.Fatal("the cache handed out its own slice")
	}
	// Batches pass through.
	if _, err := c.Embed(ctx, []string{"a", "b"}); err != nil || p.calls.Load() != 2 {
		t.Fatalf("batch: %v, %d calls", err, p.calls.Load())
	}
	// The least recently used goes past size; an entry expires after ttl.
	EmbedQuery(ctx, c, "d")
	EmbedQuery(ctx, c, "e") // abc goes
	EmbedQuery(ctx, c, "abc")
	if p.calls.Load() != 5 {
		t.Fatalf("eviction: %d calls", p.calls.Load())
	}
	now = now.Add(2 * time.Minute)
	EmbedQuery(ctx, c, "abc")
	if p.calls.Load() != 6 {
		t.Fatalf("expiry: %d calls", p.calls.Load())
	}
}

// queryText is the text EmbedQuery sends for q.
func queryText(p EmbeddingProvider, q string) string {
	return withPrefix(p.Model().QueryPrefix, []string{q})[0]
}

func TestQueryCacheConcurrent(t *testing.T) {
	ctx := context.Background()
	p := &countingProvider{gate: make(chan struct{})}
	c := NewQueryCache(p, 10, time.Minute)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := EmbedQuery(ctx, c, "same"); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(20 * time.Millisecond) // let them all ask
	close(p.gate)
	wg.Wait()
	if n := p.calls.Load(); n != 1 {
		t.Fatalf("eight at once, %d embeddings", n)
	}

	// A failure isn't cached.
	f := &countingProvider{fail: true}
	c = NewQueryCache(f, 10, time.Minute)
	for range 2 {
		if _, err := EmbedQuery(ctx, c, "q"); err == nil {
			t.Fatal("no error")
		}
	}
	if f.calls.Load() != 2 {
		t.Fatalf("failures cached: %d calls", f.calls.Load())
	}
}
